package hyperv

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/hyperv/executor"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// hostWith is the one read's output on a healthy host, with more lines.
func hostWith(lines string) string {
	return strings.Replace(healthyHost, "DONE", lines+"DONE", 1)
}

// TestNetworkNameRule: a name the service does not take is refused with one
// text by run's probe, doctor and setup, before any read of the host, any
// request, and setup's check for elevation.
func TestNetworkNameRule(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"Bad_Name", "warden-0a1b2c3d",
		"buildwarden-hyperv-service", "-x", strings.Repeat("a", 33), "a'b"} {
		d, ps, start := readyDriver(t)
		d.token = func() tokenInfo { return tokenInfo{HyperVAdmin: true} }
		set := settings{m: map[string]string{"network": name, "cache-dir": t.TempDir()}}
		start.Settings = set
		wantMsg, wantFix := fixable(t, checkNetworkName(name))
		var out bytes.Buffer
		doctor := &drivercmd.DoctorRequest{Settings: set}
		doctor.Stdout = &out
		setup := &drivercmd.SetupRequest{Settings: set}
		setup.Stdout = &out
		_, doctorErr := d.Doctor(ctx, doctor)
		for command, err := range map[string]error{
			"run's probe": d.Preflight(ctx, start),
			"doctor":      doctorErr,
			"setup":       d.Setup(ctx, setup),
		} {
			if msg, fix := fixable(t, err); msg != wantMsg || fix != wantFix {
				t.Errorf("%q in %s: %s / %s", name, command, msg, fix)
			}
		}
		if len(ps.scripts) != 0 || len(serviceOf(d).ops()) != 0 || out.Len() != 0 {
			t.Errorf("%q: %d host reads, requests %v, output %q; want none", name,
				len(ps.scripts), serviceOf(d).ops(), out.String())
		}
	}
	msg, fix := fixable(t, checkNetworkName("Bad_Name"))
	if msg != `the durable network name "Bad_Name" is not one the Hyper-V network `+
		"service takes (1 to 32 lowercase letters, digits and inner hyphens; not "+
		"warden-<8 characters> and not buildwarden-hyperv-service)" ||
		fix != "choose a name that fits. A network made under the old name is not "+
			"renamed: once nothing uses it, from an elevated shell remove it "+
			`(Remove-NetNat -Name "<name>-nat"; Remove-VMSwitch -Name "<name>-nat"), `+
			"run warden setup --driver hyperv --network <new name>, and set "+
			"[driver.hyperv] network to the new name" {
		t.Errorf("the text: %s / %s", msg, fix)
	}
}

// TestProbeBranches: each refusal of a probe is a fixable error with its
// text; a probe makes at most one PowerShell start, sends nothing but one
// ping, and creates nothing. Run refuses the same way, before its state
// file.
func TestProbeBranches(t *testing.T) {
	ctx := context.Background()
	dial := errors.New("the pipe did not open")
	// The client's own errors carry a fix, which the driver shows.
	clientErr := protocol.Errorf(protocol.CodeHostFailed, "the client's fix",
		"the client's words")
	read := func(out string, err error) func(*Driver, *driver.Start) {
		return func(d *Driver, _ *driver.Start) {
			ps := withPS(d)
			ps.rules = []psRule{{key: "HYPERVISOR=", out: out, err: err}}
		}
	}
	service := func(svc *fakeService) func(*Driver, *driver.Start) {
		return func(d *Driver, _ *driver.Start) { d.link = svc }
	}
	const readFailed = "could not read this host's Hyper-V state: "
	cases := []struct {
		name   string
		break_ func(*Driver, *driver.Start)
		// msg is the whole message, or its start when it ends in "...".
		msg string
		// fix is the whole fix, or "" for any.
		fix string
		// starts is how many PowerShell starts the probe makes.
		starts int
	}{
		{"PowerShell not started", read("", errors.New("powershell.exe: not found")),
			readFailed + "powershell.exe: not found", doctorFix, 1},
		{"no marker", read("HYPERVISOR=True\nVMMS=True\nMODULE=True\n", nil),
			readFailed + "the script stopped before its end...", doctorFix, 1},
		{"unparsable output", read("noise\nDONE\n", nil),
			readFailed + "its output names no HYPERVISOR...", doctorFix, 1},
		{"limit", read("", limitError("the read of this host's Hyper-V state",
			hostReadLimit)), readFailed + "PowerShell did not finish the read of " +
			"this host's Hyper-V state within 20s", doctorFix, 1},
		{"no module", read("HYPERVISOR=True\nVMMS=True\nMODULE=False\nDONE\n", nil),
			"this host has no Hyper-V management service or PowerShell module", "", 1},
		{"no hypervisor", read("HYPERVISOR=False\nVMMS=True\nMODULE=True\nDONE\n", nil),
			"this host has no hypervisor running", "", 1},

		{"service not registered", service(&fakeService{dialErr: dial,
			pidErr: errNotRegistered}),
			"the Hyper-V network service BuildWardenHyperVService is not installed; " +
				"every Hyper-V build asks it for its network",
			"install it from an elevated shell: warden-hyperv-service.exe install", 0},
		{"service not running", service(&fakeService{dialErr: dial}),
			"BuildWardenHyperVService is installed but not running",
			"from an elevated shell: Start-Service BuildWardenHyperVService", 0},
		{"service did not answer", service(&fakeService{dialErr: dial, pid: 9}),
			`BuildWardenHyperVService is running but did not answer on ` +
				`\\.\pipe\buildwarden-hyperv-service: the pipe did not open`,
			"try again: the service may be serving other builds. If your account is " +
				"not in Hyper-V Administrators, join the group and sign in again. If " +
				"it repeats with no build running, from an elevated shell: " +
				"Restart-Service BuildWardenHyperVService; see the Application event " +
				"log, source BuildWardenHyperVService", 0},
		{"service state unreadable", service(&fakeService{dialErr: clientErr,
			pidErr: errors.New("denied")}),
			"the client's words; its state could not be read: denied",
			"the client's fix", 0},
		{"not the service", service(&fakeService{dialErr: tagged{
			error: clientErr, tag: errNotTheService}}),
			"the client's words; nothing was sent", "the client's fix", 0},
		{"another protocol", service(&fakeService{answer: func(protocol.Request) protocol.Response {
			return protocol.Response{Version: 4, OK: true}
		}}), "BuildWardenHyperVService speaks protocol 4; this driver speaks protocol 3",
			"install the warden-hyperv-service.exe that matches this driver: from an " +
				"elevated shell, warden-hyperv-service.exe uninstall, then install with " +
				"that file", 0},

		{"another NAT and no network", read(hostWith("NAT=other-nat|10.0.0.0/24\n"), nil),
			"this host already has the NAT other-nat, and no durable network is " +
				"configured, so the service's own NAT cannot be made",
			`if warden setup made it, set [driver.hyperv] network = "<its name ` +
				`without -nat>" (or pass --network); otherwise remove it from an ` +
				"elevated shell (Remove-NetNat -Name other-nat) once nothing uses it", 1},
		{"the service's switch without its NAT",
			read(hostWith("SERVICESWITCH=present\n"), nil),
			"the switch buildwarden-hyperv-service-nat exists without its NAT, so " +
				"the service's own NAT cannot be made",
			"remove it from an elevated shell (Remove-VMSwitch -Name " +
				"buildwarden-hyperv-service-nat)", 1},
		{"the named NAT missing", func(_ *Driver, s *driver.Start) {
			set, _ := s.Settings.(settings)
			set.m["network"] = "dev"
		}, "the durable network dev has no NAT dev-nat",
			"run warden setup --driver hyperv --network dev from an elevated shell", 1},
		{"the NAT overlaps the build link", read(hostWith("NAT="+protocol.ServiceNAT+
			"|100.127.0.0/16\nHOSTIP=100.127.0.1\n"), nil),
			`the Hyper-V NAT "` + protocol.ServiceNAT + `" on this host ` +
				"(100.127.0.0/16) overlaps the build link 100.127.255.252/30", "", 1},

		{"a relay VM larger than the host", func(_ *Driver, s *driver.Start) {
			set, _ := s.Settings.(settings)
			set.m["relay-memory"] = "65538"
		}, "warden.toml [driver] relay-memory: 65538 is more than the 65536 MiB that " +
			"this host has", "set it to 65536 or less", 0},
		{"a relay VM's memory Hyper-V does not take", func(_ *Driver, s *driver.Start) {
			set, _ := s.Settings.(settings)
			set.m["relay-memory"] = "513"
		}, "warden.toml [driver] relay-memory: 513 MiB is not a multiple of 2, which " +
			"Hyper-V needs of a VM's memory", "set it to 512 or 514", 0},
		{"the stub executor", func(d *Driver, _ *driver.Start) { d.executor = executor.Bytes },
			"this warden-driver-hyperv.exe was built without the guest executor",
			"build it with 'make build' in this driver's source, which embeds " +
				"warden-io", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "the stub executor" {
				if _, err := executor.Bytes(); err == nil {
					t.Skip("this test binary embeds the executor")
				}
			}
			d, _, start := readyDriver(t)
			start.StateFile = filepath.Join(t.TempDir(), "state.json")
			c.break_(d, start)
			cache, _ := start.Settings.String("cache-dir")
			before, _ := os.ReadDir(cache)
			check := func(command string, err error) {
				t.Helper()
				msg, fix := fixable(t, err)
				want, whole := strings.CutSuffix(c.msg, "...")
				if whole && !strings.HasPrefix(msg, want) || !whole && msg != want {
					t.Errorf("%s: message %q, want %q", command, msg, c.msg)
				}
				if fix == "" || c.fix != "" && fix != c.fix {
					t.Errorf("%s: fix %q, want %q", command, fix, c.fix)
				}
				if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
					t.Errorf("%s created %v", command, entries)
				}
				if after, _ := os.ReadDir(cache); len(after) != len(before) {
					t.Errorf("%s changed the cache directory", command)
				}
				if _, err := os.Stat(start.StateFile); err == nil {
					t.Errorf("%s saved a state file", command)
				}
			}
			check("the probe", d.Preflight(ctx, start))
			if f := serviceOf(d); f != nil {
				for _, op := range f.ops() {
					if op != protocol.OpPing || len(f.ops()) > 1 {
						t.Errorf("the probe sent %v", f.ops())
					}
				}
			}
			starts := 0
			d.ps = countStarts(d.ps, &starts)
			_, err := d.Run(ctx, start, &fakeHost{})
			check("run", err)
			if starts != c.starts {
				t.Errorf("run made %d PowerShell starts before its refusal, want %d",
					starts, c.starts)
			}
		})
	}
}

// countStarts counts a runner's starts.
func countStarts(run psRunner, n *int) psRunner {
	return func(ctx context.Context, step string, limit time.Duration, script string,
		values psValues) (string, error) {
		*n++
		return run(ctx, step, limit, script, values)
	}
}

// TestProbeOrder: a probe and a run each make the one read of the host
// once, with its 20 s limit, after the ping and, in a run, before the
// service is asked for the network.
func TestProbeOrder(t *testing.T) {
	ctx := context.Background()
	d, ps, _, start := runDriver(t)
	log := &eventLog{}
	ps.hook = func(step string, _ time.Duration, script string) {
		if strings.Contains(script, "HYPERVISOR=") {
			log.add("host read")
		}
	}
	serviceOf(d).hook = func(req protocol.Request) { log.add(req.Op) }
	if err := d.Preflight(ctx, start); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log.list, ","); got != "ping,host read" {
		t.Errorf("the probe: %s", got)
	}
	if len(ps.starts) != 1 || ps.starts[0].limit != hostReadLimit {
		t.Errorf("the probe's starts: %+v", ps.starts)
	}
	log.list = nil
	if _, err := d.Run(ctx, start, &fakeHost{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log.list, ","); got !=
		"ping,host read,ensure_network,teardown_network" {
		t.Errorf("the run: %s", got)
	}
}
