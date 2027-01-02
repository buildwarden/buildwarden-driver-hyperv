package hyperv

import (
	"bytes"
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// setupOn runs setup with the flags given and returns what it printed.
func setupOn(d *Driver, vm *driver.StartVM, m map[string]string) (string, error) {
	var out bytes.Buffer
	req := &drivercmd.SetupRequest{Settings: settings{m: m}, VM: vm}
	req.Stdout = &out
	err := d.Setup(context.Background(), req)
	return out.String(), err
}

// TestSetupScripts: the read changes nothing and lists the switches an
// earlier setup made for builds; the create makes the Internal switch, the
// host address and the NAT of the network's name and nothing else. No
// script of setup creates, changes or removes a slot or a build switch.
func TestSetupScripts(t *testing.T) {
	read := setupReadScript("dev")
	for _, want := range []string{"Get-NetNat | ForEach-Object",
		"Where-Object Name -eq 'dev-nat'",
		"Where-Object { $_.Name -eq 'dev' -or $_.Name -like 'dev-*' }", "'DONE'"} {
		if !strings.Contains(read, want) {
			t.Errorf("the read lacks %q", want)
		}
	}
	for _, verb := range []string{"New-", "Remove-", "Set-", "Add-", "Rename-",
		"Connect-", "Disconnect-"} {
		if strings.Contains(read, verb) {
			t.Errorf("the read changes the host: %s", verb)
		}
	}
	create := setupCreateScript("dev-nat", netip.MustParsePrefix("10.9.0.0/24"),
		netip.MustParseAddr("10.9.0.1"))
	want := `$ErrorActionPreference = 'Stop'
$sw = New-VMSwitch -Name 'dev-nat' -SwitchType Internal
$nic = Get-VMNetworkAdapter -ManagementOS | Where-Object SwitchId -eq $sw.Id
$a = Get-NetAdapter -IncludeHidden | Where-Object DeviceID -eq $nic.DeviceId
New-NetIPAddress -IPAddress '10.9.0.1' -PrefixLength 24 -InterfaceIndex $a.ifIndex | Out-Null
New-NetNat -Name 'dev-nat' -InternalIPInterfaceAddressPrefix '10.9.0.0/24' | Out-Null
'DONE'
`
	if create != want {
		t.Errorf("the create script:\n%s\nwant:\n%s", create, want)
	}
}

// TestSetupFlows: adopt, refuse and create, by what each starts and prints.
func TestSetupFlows(t *testing.T) {
	elevated := func(t *testing.T) (*Driver, *fakePS) {
		d := testDriver(t)
		d.token = func() tokenInfo { return tokenInfo{Elevated: true} }
		return d, withPS(d)
	}
	there := "NAT=dev-nat|192.168.240.0/20\nSWITCHES=1\nTYPE=Internal\n" +
		"HOSTIP=192.168.240.1\nSWITCH=dev-0\nSWITCH=dev-1\nSWITCH=dev-nat\nSWITCH=dev\n" +
		"SWITCH=dev-x\nDONE\n"
	t.Run("adopt", func(t *testing.T) {
		d, ps := elevated(t)
		ps.on("SWITCHES=", there)
		out, err := setupOn(d, nil, map[string]string{"network": "dev"})
		want := "Durable network ready.\n" +
			"  NAT (Internal switch, host address, NAT) .... dev-nat  (192.168.240.0/20, " +
			"host 192.168.240.1)  [already there]\n" +
			"  Not used by this driver, left as they are ... dev-0, dev-1, dev\n" +
			"Builds use it once it is configured:\n" +
			"  [driver.hyperv] network = \"dev\"   (or --network dev)\n" +
			"Network service .... BuildWardenHyperVService answering, " +
			"protocol 3\n"
		if err != nil || out != want {
			t.Errorf("err %v\n%s\nwant\n%s", err, out, want)
		}
		if len(ps.scripts) != 1 || strings.Join(serviceOf(d).ops(), ",") != "ping" {
			t.Errorf("adopting made %d starts and asked %v", len(ps.scripts),
				serviceOf(d).ops())
		}
	})
	refusals := []struct {
		name, read string
		flags      map[string]string
		msg        string
	}{
		{"another NAT", "NAT=other-nat|10.0.0.0/24\nSWITCHES=0\nDONE\n", nil,
			"this host already has the NAT other-nat; a host has one NAT in practice"},
		{"the service's own NAT", "NAT=" + protocol.ServiceNAT +
			"|192.168.240.0/20\nSWITCHES=0\nDONE\n", nil, "this host already has the NAT " +
			protocol.ServiceNAT + "; a host has one NAT in practice"},
		{"another host address", there, map[string]string{"host-ip": "192.168.240.9"},
			"the NAT dev-nat has the host address 192.168.240.1, not --host-ip " +
				"192.168.240.9"},
		{"another prefix", strings.Replace(there, "192.168.240.0/20", "192.168.240.0/24", 1),
			nil, "the NAT dev-nat already exists on 192.168.240.0/24, not --nat-prefix " +
				"192.168.240.0/20"},
		{"no switch", "NAT=dev-nat|192.168.240.0/20\nSWITCHES=0\nDONE\n", nil,
			"the NAT dev-nat has no vSwitch"},
		{"two switches", strings.Replace(there, "SWITCHES=1", "SWITCHES=2", 1), nil,
			"2 switches are named dev-nat"},
		{"not Internal", strings.Replace(there, "TYPE=Internal", "TYPE=Private", 1), nil,
			"the switch dev-nat is Private, not Internal"},
		{"no host address", strings.Replace(there, "HOSTIP=192.168.240.1\n", "", 1), nil,
			"the host vNIC of NAT dev-nat has no address in its prefix 192.168.240.0/20"},
		{"two host addresses", strings.Replace(there, "HOSTIP=192.168.240.1\n",
			"HOSTIP=192.168.240.1\nHOSTIP=192.168.240.2\n", 1), nil,
			"the host vNIC of NAT dev-nat has more than one address in its prefix " +
				"192.168.240.0/20"},
	}
	for _, c := range refusals {
		t.Run("refuse: "+c.name, func(t *testing.T) {
			d, ps := elevated(t)
			ps.on("SWITCHES=", c.read)
			flags := map[string]string{"network": "dev"}
			for k, v := range c.flags {
				flags[k] = v
			}
			out, err := setupOn(d, nil, flags)
			if msg, fix := fixable(t, err); msg != c.msg || fix == "" {
				t.Errorf("%s / %s", msg, fix)
			}
			if out != "" || len(ps.scripts) != 1 || ps.count("New-") != 0 {
				t.Errorf("a refused setup printed %q or changed the host (%d starts)", out,
					len(ps.scripts))
			}
		})
	}
	t.Run("create", func(t *testing.T) {
		d, ps := elevated(t)
		ps.on("New-VMSwitch", "DONE\n")
		reads := 0
		run := d.ps
		d.ps = func(ctx context.Context, step string, limit time.Duration, s string,
			v psValues) (string, error) {
			out, err := run(ctx, step, limit, s, v)
			if strings.Contains(s, "SWITCHES=") {
				reads++
				if reads == 1 {
					return "SWITCHES=0\nDONE\n", nil
				}
				return "NAT=dev-nat|10.9.0.0/24\nSWITCHES=1\nTYPE=Internal\n" +
					"HOSTIP=10.9.0.1\nSWITCH=dev-nat\nDONE\n", nil
			}
			return out, err
		}
		out, err := setupOn(d, nil, map[string]string{"network": "dev",
			"nat-prefix": "10.9.0.0/24", "host-ip": "10.9.0.1"})
		if err != nil || !strings.Contains(out, "dev-nat  (10.9.0.0/24, host 10.9.0.1)  "+
			"[made]\n") || strings.Contains(out, "Not used by this driver") {
			t.Errorf("err %v\n%s", err, out)
		}
		// Setup's read and its create each have the default limit of a start.
		for _, s := range ps.starts {
			if s.limit != 60*time.Second {
				t.Errorf("%s has %s, want 60s", s.step, s.limit)
			}
		}
		if len(ps.scripts) != 3 || !strings.Contains(ps.scripts[1], "New-VMSwitch -Name "+
			"'dev-nat' -SwitchType Internal") || ps.count("New-VMSwitch") != 1 {
			t.Errorf("creating made %d starts", len(ps.scripts))
		}
		for _, s := range ps.scripts {
			if strings.Contains(s, "Remove-") || strings.Contains(s, "'dev-0'") ||
				strings.Contains(s, "warden-") {
				t.Errorf("a script of setup touches a slot or a build switch:\n%s", s)
			}
		}
	})
}

// TestSetupRefusedBeforeAnyRead: the refusals that need no host, each with
// zero reads and before the check for elevation; then the elevation check
// itself; and --slots, which the kit refuses.
func TestSetupRefusedBeforeAnyRead(t *testing.T) {
	d := testDriver(t) // not elevated
	ps := withPS(d)
	linkFix := "pass another --nat-prefix with a --host-ip inside it, or set [vm] " +
		"build_link in warden.toml to a /30 outside it"
	cases := []struct {
		name     string
		vm       *driver.StartVM
		flags    map[string]string
		msg, fix string
	}{
		{"no name", nil, map[string]string{}, "setup makes a durable network, and none " +
			"was named", "pass --network <name>"},
		{"--nat-prefix alone", nil, map[string]string{"network": "dev",
			"nat-prefix": "10.9.0.0/24"}, "--nat-prefix 10.9.0.0/24 was given without " +
			"--host-ip", "pass --host-ip <an address in that prefix>"},
		// Given alone it is refused the same way when the default host
		// address lies inside it: no address is taken for a prefix that
		// was given.
		{"--nat-prefix alone, around the default host address", nil,
			map[string]string{"network": "dev", "nat-prefix": "192.168.240.0/24"},
			"--nat-prefix 192.168.240.0/24 was given without --host-ip",
			"pass --host-ip <an address in that prefix>"},
		{"the default --nat-prefix given alone", nil,
			map[string]string{"network": "dev", "nat-prefix": DefaultNATPrefix},
			"--nat-prefix 192.168.240.0/20 was given without --host-ip",
			"pass --host-ip <an address in that prefix>"},
		{"--host-ip outside --nat-prefix", nil, map[string]string{"network": "dev",
			"nat-prefix": "10.9.0.0/24", "host-ip": "10.8.0.1"}, "--host-ip 10.8.0.1 is " +
			"not inside --nat-prefix 10.9.0.0/24", "pass --host-ip <an address in that " +
			"prefix>"},
		{"the default build link", nil, map[string]string{"network": "dev",
			"nat-prefix": "100.127.255.0/24", "host-ip": "100.127.255.1"},
			"--nat-prefix 100.127.255.0/24 overlaps the build link 100.127.255.252/30",
			linkFix},
		{"a build link sent", &driver.StartVM{BuildLink: "192.168.250.4/30"},
			map[string]string{"network": "dev", "nat-prefix": "192.168.250.0/24",
				"host-ip": "192.168.250.1"},
			"--nat-prefix 192.168.250.0/24 overlaps the build link 192.168.250.4/30",
			linkFix},
		{"not elevated", nil, map[string]string{"network": "dev"},
			"warden setup --driver hyperv needs an elevated shell",
			"run it again from a terminal opened with Run as administrator"},
	}
	for _, c := range cases {
		out, err := setupOn(d, c.vm, c.flags)
		if msg, fix := fixable(t, err); msg != c.msg || fix != c.fix || out != "" {
			t.Errorf("%s: %s / %s (printed %q)", c.name, msg, fix, out)
		}
	}
	if len(ps.scripts) != 0 || len(serviceOf(d).ops()) != 0 {
		t.Errorf("refused setups read the host %d times and asked %v", len(ps.scripts),
			serviceOf(d).ops())
	}
	// A link sent that the prefix does not overlap passes that check.
	_, err := setupOn(d, &driver.StartVM{BuildLink: "192.168.250.4/30"},
		map[string]string{"network": "dev", "nat-prefix": "100.127.255.0/24",
			"host-ip": "100.127.255.1"})
	if msg, _ := fixable(t, err); !strings.Contains(msg, "needs an elevated shell") {
		t.Errorf("the link sent was not the one checked: %s", msg)
	}

	_, err = drivercmd.Resolve("hyperv", Settings, drivercmd.CmdSetup,
		[]string{"--network=dev", "--slots=4"}, "", nil)
	if msg, fix := fixable(t, err); !strings.Contains(msg, "--slots=4 is not a flag of "+
		`driver "hyperv" for setup`) || fix == "" {
		t.Errorf("--slots in a direct request's args: %s / %s", msg, fix)
	}
	if _, err := drivercmd.Resolve("hyperv", Settings, drivercmd.CmdSetup,
		[]string{"--network=dev", "--nat-prefix=10.9.0.0/24", "--host-ip=10.9.0.1"}, "",
		nil); err != nil {
		t.Errorf("setup's own flags: %v", err)
	}
}
