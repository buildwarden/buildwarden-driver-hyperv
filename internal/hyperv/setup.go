package hyperv

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Setup makes the durable network of a host that configures one: the
// Internal switch <network>-nat, the host's address on that switch's own
// host adapter, and the NAT <network>-nat. It needs an elevated token and
// never asks the network service. It reads first and refuses before any
// change; a NAT of the name that is already there and passes the checks the
// service makes of a durable NAT is adopted unchanged. It makes no build
// switch, and removes nothing.
func (d *Driver) Setup(ctx context.Context, req *drivercmd.SetupRequest) error {
	var set driver.Settings = noSettings{}
	if req.Settings != nil {
		set = req.Settings
	}
	network := networkOf(set)
	if network == "" {
		return driver.Fixable("pass --network <name>",
			"setup makes a durable network, and none was named")
	}
	if err := checkNetworkName(network); err != nil {
		return err
	}
	prefix, hostIP, err := setupAddresses(set)
	if err != nil {
		return err
	}
	vm, err := vmSettings(req.VM)
	if err != nil {
		return err
	}
	if link := vm.link.OrDefault(); link.Net.Overlaps(prefix) {
		return driver.Fixable("pass another --nat-prefix with a --host-ip inside it, "+
			"or set [vm] build_link in warden.toml to a /30 outside it",
			"--nat-prefix %s overlaps the build link %s", prefix, link)
	}
	if !d.token().Elevated {
		return driver.Fixable("run it again from a terminal opened with Run as "+
			"administrator", "warden setup --driver hyperv needs an elevated shell")
	}
	nat := protocol.NetworkNAT(network)
	found, err := d.readSetup(ctx, network)
	if err != nil {
		return err
	}
	how := "already there"
	if _, ok := found.nats[nat]; !ok {
		for name := range found.nats {
			return otherNAT(name)
		}
		if _, err := d.ps.done(ctx, "making the durable network "+network, psLimit,
			setupCreateScript(nat, prefix, hostIP), nil); err != nil {
			return fmt.Errorf("making the durable network %s: %w", network, err)
		}
		if found, err = d.readSetup(ctx, network); err != nil {
			return err
		}
		how = "made"
	}
	if err := found.check(nat, prefix, hostIP); err != nil {
		return err
	}
	d.reportSetup(ctx, stdoutOf(req.Streams), network, nat, prefix, hostIP, how,
		found.unused)
	return nil
}

// setupAddresses reads --nat-prefix and --host-ip: the two defaults fit
// each other; a --nat-prefix given alone is refused as that, whether or not
// the default host address lies in it; a host address outside the prefix
// is refused. No address is derived from the prefix.
func setupAddresses(set driver.Settings) (netip.Prefix, netip.Addr, error) {
	const fix = "pass --host-ip <an address in that prefix>"
	prefixText, hasPrefix := set.String("nat-prefix")
	if !hasPrefix || prefixText == "" {
		prefixText = DefaultNATPrefix
	}
	hostText, hasHost := set.String("host-ip")
	if !hasHost || hostText == "" {
		hostText = DefaultHostIP
	}
	prefix, err := netip.ParsePrefix(prefixText)
	if err != nil || !prefix.Addr().Is4() {
		return netip.Prefix{}, netip.Addr{}, driver.Fixable(
			"pass --nat-prefix an IPv4 CIDR, such as "+DefaultNATPrefix,
			"--nat-prefix %q is not an IPv4 CIDR", driver.EscapeOutside(prefixText))
	}
	hostIP, err := netip.ParseAddr(hostText)
	if err != nil || !hostIP.Is4() {
		return netip.Prefix{}, netip.Addr{}, driver.Fixable(fix,
			"--host-ip %q is not an IPv4 address", driver.EscapeOutside(hostText))
	}
	prefix = prefix.Masked()
	if hasPrefix && prefixText != "" && (!hasHost || hostText == "") {
		return netip.Prefix{}, netip.Addr{}, driver.Fixable(fix,
			"--nat-prefix %s was given without --host-ip", prefix)
	}
	if !prefix.Contains(hostIP) || hostIP == prefix.Addr() {
		return netip.Prefix{}, netip.Addr{}, driver.Fixable(fix,
			"--host-ip %s is not inside --nat-prefix %s", hostIP, prefix)
	}
	return prefix, hostIP, nil
}

// otherNAT refuses a host that already has another NAT.
func otherNAT(name string) error {
	fix := "use it (--network <its name without -nat>, when warden setup made it), or " +
		"once nothing uses it remove it from an elevated shell (Remove-NetNat -Name " +
		name + "; Remove-VMSwitch -Name " + name + ") and run setup again"
	if name == protocol.ServiceNAT {
		fix = "once no build is running, from an elevated shell: Remove-NetNat -Name " +
			name + "; then Remove-VMSwitch -Name " + name + "; then run setup again"
	}
	return driver.Fixable(fix,
		"this host already has the NAT %s; a host has one NAT in practice", name)
}

// setupFacts is setup's read of the host.
type setupFacts struct {
	// nats is every NAT's internal prefix by name.
	nats map[string]string
	// switches and switchType are the switches named as the network's NAT.
	switches   int
	switchType string
	// hostIPs are the IPv4 addresses of that switch's own host adapter.
	hostIPs []string
	// unused are the switches an earlier setup made for builds.
	unused []string
}

var slotSwitch = regexp.MustCompile(`^-[0-9]+$`)

// setupReadScript reads the NATs, the switch of the network's NAT, the
// addresses of that switch's own host adapter, found from the switch's Id,
// and the switches named <network> or <network>-<number>.
func setupReadScript(network string) string {
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'
Get-NetNat | ForEach-Object { "NAT=$($_.Name)|$($_.InternalIPInterfaceAddressPrefix)" }
$sw = @(Get-VMSwitch | Where-Object Name -eq '%[1]s')
"SWITCHES=$($sw.Count)"
if ($sw.Count -eq 1) {
    "TYPE=$($sw[0].SwitchType)"
    $nic = Get-VMNetworkAdapter -ManagementOS | Where-Object SwitchId -eq $sw[0].Id
    foreach ($n in @($nic)) {
        $a = Get-NetAdapter -IncludeHidden | Where-Object DeviceID -eq $n.DeviceId
        foreach ($i in @($a)) {
            $q = @{ InterfaceIndex = $i.ifIndex; AddressFamily = 'IPv4' }
            Get-NetIPAddress @q -ErrorAction SilentlyContinue |
                ForEach-Object { "HOSTIP=$($_.IPAddress)" }
        }
    }
}
Get-VMSwitch | Where-Object { $_.Name -eq '%[2]s' -or $_.Name -like '%[2]s-*' } |
    ForEach-Object { "SWITCH=$($_.Name)" }
'%[3]s'
`, protocol.NetworkNAT(network), network, psDone)
}

// setupCreateScript makes the Internal switch, the host's address on the
// switch's own host adapter, and the NAT.
func setupCreateScript(nat string, prefix netip.Prefix, hostIP netip.Addr) string {
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$sw = New-VMSwitch -Name '%[1]s' -SwitchType Internal
$nic = Get-VMNetworkAdapter -ManagementOS | Where-Object SwitchId -eq $sw.Id
$a = Get-NetAdapter -IncludeHidden | Where-Object DeviceID -eq $nic.DeviceId
New-NetIPAddress -IPAddress '%[2]s' -PrefixLength %[3]d -InterfaceIndex $a.ifIndex | Out-Null
New-NetNat -Name '%[1]s' -InternalIPInterfaceAddressPrefix '%[4]s' | Out-Null
'%[5]s'
`, nat, hostIP, prefix.Bits(), prefix, psDone)
}

func (d *Driver) readSetup(ctx context.Context, network string) (setupFacts, error) {
	out, err := d.ps.done(ctx, "the read of this host's networks", psLimit,
		setupReadScript(network), nil)
	if err != nil {
		return setupFacts{}, driver.Fixable(doctorFix,
			"could not read this host's Hyper-V state: %v", err)
	}
	f := setupFacts{nats: map[string]string{}}
	for _, kv := range keyValues(out) {
		switch kv[0] {
		case "NAT":
			name, prefix, _ := strings.Cut(kv[1], "|")
			f.nats[name] = prefix
		case "SWITCHES":
			_, _ = fmt.Sscanf(kv[1], "%d", &f.switches)
		case "TYPE":
			f.switchType = kv[1]
		case "HOSTIP":
			f.hostIPs = append(f.hostIPs, kv[1])
		case "SWITCH":
			if kv[1] == network || slotSwitch.MatchString(strings.TrimPrefix(kv[1],
				network)) {
				f.unused = append(f.unused, kv[1])
			}
		}
	}
	return f, nil
}

// check holds the network's NAT to what the service requires of a durable
// NAT, and to the prefix and host address setup was given.
func (f setupFacts) check(nat string, prefix netip.Prefix, hostIP netip.Addr) error {
	fix := "once nothing uses it, remove it from an elevated shell (Remove-NetNat " +
		"-Name " + nat + "; Remove-VMSwitch -Name " + nat + "), then run setup again"
	got, err := netip.ParsePrefix(f.nats[nat])
	switch {
	case err != nil || !got.Addr().Is4():
		return driver.Fixable(fix, "the NAT %s has no IPv4 prefix", nat)
	case f.switches == 0:
		return driver.Fixable(fix, "the NAT %s has no vSwitch", nat)
	case f.switches > 1:
		return driver.Fixable(fix, "%d switches are named %s", f.switches, nat)
	case f.switchType != "Internal":
		return driver.Fixable(fix, "the switch %s is %s, not Internal", nat,
			f.switchType)
	case got.Masked() != prefix:
		return driver.Fixable("pass --nat-prefix "+got.Masked().String()+" with a "+
			"--host-ip inside it to adopt it, or "+fix,
			"the NAT %s already exists on %s, not --nat-prefix %s", nat, got.Masked(),
			prefix)
	}
	var in []netip.Addr
	for _, s := range f.hostIPs {
		if ip, err := netip.ParseAddr(s); err == nil && prefix.Contains(ip) {
			in = append(in, ip)
		}
	}
	switch {
	case len(in) == 0:
		return driver.Fixable(fix,
			"the host vNIC of NAT %s has no address in its prefix %s", nat, prefix)
	case len(in) > 1:
		return driver.Fixable(fix,
			"the host vNIC of NAT %s has more than one address in its prefix %s", nat,
			prefix)
	case in[0] != hostIP:
		return driver.Fixable("pass --host-ip "+in[0].String()+" to adopt it, or "+fix,
			"the NAT %s has the host address %s, not --host-ip %s", nat, in[0], hostIP)
	}
	return nil
}

// reportSetup prints what setup made or found, the key to set, and whether
// the network service answers now; a service that does not is reported
// with its fix and does not fail setup.
func (d *Driver) reportSetup(ctx context.Context, out io.Writer, network, nat string,
	prefix netip.Prefix, hostIP netip.Addr, how string, unused []string) {
	fmt.Fprintln(out, "Durable network ready.")
	fmt.Fprintf(out, "  NAT (Internal switch, host address, NAT) .... %s  (%s, host %s)"+
		"  [%s]\n", nat, prefix, hostIP, how)
	if len(unused) > 0 {
		fmt.Fprintf(out, "  Not used by this driver, left as they are ... %s\n",
			strings.Join(unused, ", "))
	}
	fmt.Fprintf(out, "Builds use it once it is configured:\n  [driver.hyperv] network = "+
		"%q   (or --network %s)\n", network, network)
	if st := d.serviceState(ctx); st.State == svcAnswering {
		fmt.Fprintf(out, "Network service .... %s answering, protocol %d\n",
			protocol.ServiceName, protocol.Version)
	} else {
		fmt.Fprintf(out, "Network service .... %s\n    -> %s\n", st.Msg, st.Fix)
	}
}
