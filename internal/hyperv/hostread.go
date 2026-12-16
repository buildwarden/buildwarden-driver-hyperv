package hyperv

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The probe, run and doctor read the host once, in one PowerShell start:
// the hypervisor, the Hyper-V management service and module, the account's
// group membership when the token lacks it, every NAT, the NAT the build
// would use with its switch and host addresses, the service's own switch,
// and the default route's resolvers.

// doctorFix sends a user to the command that shows every check.
const doctorFix = `run "warden doctor --driver hyperv"`

// hostNAT is one NAT of the host.
type hostNAT struct{ Name, Prefix string }

// hostFacts is what the one read printed.
type hostFacts struct {
	Hypervisor, VMMS, Module bool
	// Member is the account's membership of Hyper-V Administrators as the
	// group's own list has it, "yes", "no" or "unknown"; "" when the token
	// carries the group and nothing was asked.
	Member string
	NATs   []hostNAT
	// SwitchMissing: the candidate NAT exists and has no switch of its name.
	SwitchMissing bool
	// HostIPs are the IPv4 addresses of the candidate NAT's host adapter.
	HostIPs []string
	// ServiceSwitch: a switch named protocol.ServiceNAT exists.
	ServiceSwitch bool
	// DNS is the default route's resolvers, their source, or the refusal.
	DNS       []netip.Addr
	DNSSource string
	DNSErr    error
}

// candidateNAT is the NAT a build on network would use when it exists: the
// durable network's, or with none configured the service's own.
func candidateNAT(network string) string {
	if network == "" {
		return protocol.ServiceNAT
	}
	return protocol.NetworkNAT(network)
}

// hostReadScript is the one read. network has matched protocol.ValidNetwork
// or is empty; nothing else enters the script. A host without the Hyper-V
// module prints that fact; it does not fail the script.
func hostReadScript(network string, askMember bool) string {
	member := ""
	if askMember {
		member = `
$me = ([System.Security.Principal.WindowsIdentity]::GetCurrent()).User.Value
try {
    $sid = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-578')
    $g = $sid.Translate([System.Security.Principal.NTAccount]).Value.Split('\')[-1]
    $m = Get-LocalGroupMember -Group $g -ErrorAction Stop | Where-Object { $_.SID.Value -eq $me }
    if ($m) { 'MEMBER=yes' } else { 'MEMBER=no' }
} catch { 'MEMBER=unknown' }`
	}
	return fmt.Sprintf(`$ErrorActionPreference = 'SilentlyContinue'
"HYPERVISOR=$([bool](Get-CimInstance Win32_ComputerSystem).HypervisorPresent)"
"VMMS=$([bool](Get-Service vmms))"
$module = [bool](Get-Command Get-VMSwitch)
"MODULE=$module"%[3]s
Get-NetNat | ForEach-Object { "NAT=$($_.Name)|$($_.InternalIPInterfaceAddressPrefix)" }
$nat = '%[1]s'
if (Get-NetNat -Name $nat) {
    if ($module -and -not (Get-VMSwitch -Name $nat)) { 'NATSWITCH=missing' }
    Get-NetIPAddress -InterfaceAlias "vEthernet ($nat)" -AddressFamily IPv4 |
        ForEach-Object { "HOSTIP=$($_.IPAddress)" }
}
if ($module -and (Get-VMSwitch -Name '%[2]s')) { 'SERVICESWITCH=present' }
$r = Get-NetRoute -DestinationPrefix 0.0.0.0/0 -AddressFamily IPv4 |
    Sort-Object { $_.RouteMetric + $_.InterfaceMetric } | Select-Object -First 1
if (-not $r) { 'ROUTE=none' } else {
    "ALIAS=$($r.InterfaceAlias)"
    (Get-DnsClientServerAddress -InterfaceIndex $r.ifIndex -AddressFamily IPv4).ServerAddresses |
        ForEach-Object { "DNS=$_" }
}
'%[4]s'
`, psEscapeSingle(candidateNAT(network)), protocol.ServiceNAT, member, psDone)
}

// parseHostFacts reads the script's lines. Output without the three first
// facts is not the script's and cannot be used.
func parseHostFacts(out string) (hostFacts, error) {
	var f hostFacts
	seen := map[string]bool{}
	for _, kv := range keyValues(out) {
		k, v := kv[0], kv[1]
		seen[k] = true
		switch k {
		case "HYPERVISOR":
			f.Hypervisor = strings.EqualFold(v, "True")
		case "VMMS":
			f.VMMS = strings.EqualFold(v, "True")
		case "MODULE":
			f.Module = strings.EqualFold(v, "True")
		case "MEMBER":
			f.Member = v
		case "NAT":
			name, prefix, _ := strings.Cut(v, "|")
			f.NATs = append(f.NATs, hostNAT{Name: name, Prefix: prefix})
		case "NATSWITCH":
			f.SwitchMissing = v == "missing"
		case "HOSTIP":
			f.HostIPs = append(f.HostIPs, v)
		case "SERVICESWITCH":
			f.ServiceSwitch = v == "present"
		}
	}
	for _, k := range []string{"HYPERVISOR", "VMMS", "MODULE"} {
		if !seen[k] {
			return f, fmt.Errorf("its output names no %s: %s", k, psTail(out))
		}
	}
	f.DNS, f.DNSSource, f.DNSErr = parseDefaultRouteDNS(out)
	return f, nil
}

// readHost makes the one read. Every failure is a fixable error: PowerShell
// that does not start, ends without its last line, prints what cannot be
// read, or passes its limit.
func (d *Driver) readHost(ctx context.Context, network string,
	askMember bool) (hostFacts, error) {
	out, err := d.ps.done(ctx, "the read of this host's Hyper-V state", hostReadLimit,
		hostReadScript(network, askMember))
	if err == nil {
		var f hostFacts
		if f, err = parseHostFacts(out); err == nil {
			return f, nil
		}
	}
	return hostFacts{}, driver.Fixable(doctorFix,
		"could not read this host's Hyper-V state: %v", err)
}

// platformRefusal refuses a host that cannot run a VM.
func (f hostFacts) platformRefusal() error {
	switch {
	case !f.Hypervisor:
		return driver.Fixable("enable Hyper-V and restart; "+doctorFix,
			"this host has no hypervisor running")
	case !f.VMMS || !f.Module:
		return driver.Fixable("enable the Hyper-V role with its PowerShell module "+
			"(Enable-WindowsOptionalFeature -Online -FeatureName "+
			"Microsoft-Hyper-V -All, from an elevated shell); "+doctorFix,
			"this host has no Hyper-V management service or PowerShell module")
	}
	return nil
}

// natPlan is the NAT a build would use, predicted from the host read. The
// service stays the authority: the build still asks it.
type natPlan struct {
	// Name is the NAT, "" when the host has none and the service would
	// make its own on Prefix.
	Name   string
	Prefix netip.Prefix
	HostIP netip.Addr
}

// setupFix is the fix that makes or repairs a durable network.
func setupFix(network string) string {
	return "run warden setup --driver hyperv --network " + network +
		" from an elevated shell"
}

// predictNAT is the service's NAT rule (HVS-22) applied to the host read,
// shared by run's probe and doctor. A configured network must have its NAT.
// With none configured: the service's own NAT when it exists; on a host
// with no NAT, none yet, unless the service's switch exists without its NAT;
// else the refusal naming the other NAT.
func predictNAT(f hostFacts, network string) (natPlan, error) {
	find := func(name string) (hostNAT, bool) {
		for _, n := range f.NATs {
			if n.Name == name {
				return n, true
			}
		}
		return hostNAT{}, false
	}
	if network != "" {
		nat, ok := find(protocol.NetworkNAT(network))
		if !ok {
			return natPlan{}, driver.Fixable(setupFix(network),
				"the durable network %s has no NAT %s", network,
				protocol.NetworkNAT(network))
		}
		return f.addressing(nat, setupFix(network))
	}
	if nat, ok := find(protocol.ServiceNAT); ok {
		return f.addressing(nat, "once no build is running, from an elevated shell: "+
			"Remove-NetNat -Name "+protocol.ServiceNAT+"; Remove-VMSwitch -Name "+
			protocol.ServiceNAT+"; then build again")
	}
	if len(f.NATs) > 0 {
		name := f.NATs[0].Name
		return natPlan{}, driver.Fixable(
			`if warden setup made it, set [driver.hyperv] network = "<its name `+
				`without -nat>" (or pass --network); otherwise remove it from an `+
				`elevated shell `+
				"(Remove-NetNat -Name "+name+") once nothing uses it",
			"this host already has the NAT %s, and no durable network is configured, "+
				"so the service's own NAT cannot be made", name)
	}
	if f.ServiceSwitch {
		return natPlan{}, driver.Fixable("remove it from an elevated shell "+
			"(Remove-VMSwitch -Name "+protocol.ServiceNAT+")",
			"the switch %s exists without its NAT, so the service's own NAT cannot "+
				"be made", protocol.ServiceNAT)
	}
	return natPlan{Prefix: netip.MustParsePrefix(protocol.NATPrefix),
		HostIP: netip.MustParseAddr(protocol.HostIP)}, nil
}

// addressing is nat's prefix and the host's one address in it. A NAT with
// no switch, no IPv4 prefix, or not exactly one host address in its prefix
// is refused with fix.
func (f hostFacts) addressing(nat hostNAT, fix string) (natPlan, error) {
	if f.SwitchMissing {
		return natPlan{}, driver.Fixable(fix, "the NAT %s has no switch of its name",
			nat.Name)
	}
	prefix, err := netip.ParsePrefix(nat.Prefix)
	if err != nil || !prefix.Addr().Is4() {
		return natPlan{}, driver.Fixable(fix,
			"the NAT %s has no IPv4 internal prefix (read %q)", nat.Name, nat.Prefix)
	}
	prefix = prefix.Masked()
	var in []string
	var host netip.Addr
	for _, s := range f.HostIPs {
		if ip, err := netip.ParseAddr(s); err == nil && prefix.Contains(ip) {
			in, host = append(in, s), ip
		}
	}
	if len(in) != 1 {
		held := "none"
		if len(f.HostIPs) > 0 {
			held = strings.Join(f.HostIPs, ", ")
		}
		return natPlan{}, driver.Fixable(fix,
			"the host adapter of the NAT %s must hold exactly one address in its "+
				"prefix %s (it has: %s)", nat.Name, prefix, held)
	}
	return natPlan{Name: nat.Name, Prefix: prefix, HostIP: host}, nil
}
