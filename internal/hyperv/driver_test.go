package hyperv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/relaysource"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

var update = flag.Bool("update", false, "rewrite the tracked describe")

const testID = "0a1b2c3d"

// healthyHost is the one read's output on a host with Hyper-V, no NAT and
// one resolver.
const healthyHost = "HYPERVISOR=True\nVMMS=True\nMODULE=True\nALIAS=Ethernet\n" +
	"DNS=9.9.9.9\nDONE\n"

// fixable returns err's message and fix, failing the test when err is not
// a fixable error.
func fixable(t *testing.T, err error) (msg, fix string) {
	t.Helper()
	var fe *driver.FixableError
	if !errors.As(err, &fe) {
		t.Fatalf("err = %v, want a fixable error", err)
	}
	return fe.Msg, fe.Fix
}

// settings is a request's settings from a map.
type settings struct {
	driver.Settings
	m map[string]string
}

func (s settings) String(name string) (string, bool) { v, ok := s.m[name]; return v, ok }
func (s settings) Bool(name string) (bool, bool)     { return s.m[name] == "true", s.m[name] != "" }
func (s settings) Age(name string) (time.Duration, bool) {
	d, err := time.ParseDuration(s.m[name])
	return d, err == nil
}

// TestDescribe holds what describe reports to a tracked file, and the
// commands to the functions that are set.
func TestDescribe(t *testing.T) {
	c := Command()
	desc := c.Describe
	desc.Version = ""
	got, err := json.MarshalIndent(desc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "describe.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("describe changed; run go test -run TestDescribe -update and read "+
			"the diff:\n%s", got)
	}
	if c.Run == nil || c.Preflight == nil || c.Reap == nil || c.Doctor == nil ||
		c.Setup == nil || c.Prepare == nil || c.List == nil || c.Verify == nil ||
		c.Clean == nil {
		t.Error("a command of the driver has no function")
	}
	if c.Attach != nil || c.Ext != nil || desc.Commands != nil || desc.Ext != nil {
		t.Error("the driver has no attach and no ext command")
	}
	for _, s := range Settings {
		if s.Name == "slots" || s.Flag == "slots" {
			t.Error("the driver declares no slots")
		}
	}
}

func TestCheckNetworkName(t *testing.T) {
	for _, ok := range []string{"", "warden-dev", "a", "net-1"} {
		if err := checkNetworkName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"Warden_Dev", "warden-0a1b2c3d", "-x",
		"buildwarden-hyperv-service", strings.Repeat("a", 33), "a'b"} {
		msg, fix := fixable(t, checkNetworkName(bad))
		if !strings.Contains(msg, "is not one the Hyper-V network service takes") ||
			!strings.Contains(fix, "warden setup --driver hyperv --network <new name>") {
			t.Errorf("%q: %s / %s", bad, msg, fix)
		}
	}
}

func TestParseHostFacts(t *testing.T) {
	f, err := parseHostFacts("HYPERVISOR=True\nVMMS=True\nMODULE=False\nMEMBER=yes\n" +
		"NAT=warden-dev-nat|192.168.240.0/20\nHOSTIP=192.168.240.1\n" +
		"SERVICESWITCH=present\nALIAS=Ethernet\nDNS=1.1.1.1\nDONE\n")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Hypervisor || !f.VMMS || f.Module || f.Member != "yes" || len(f.NATs) != 1 ||
		f.NATs[0].Name != "warden-dev-nat" || len(f.HostIPs) != 1 || !f.ServiceSwitch ||
		len(f.DNS) != 1 {
		t.Errorf("facts = %+v", f)
	}
	if _, err := parseHostFacts("noise\nDONE\n"); err == nil {
		t.Error("output that is not the script's was read")
	}
	if err := f.platformRefusal(); err == nil {
		t.Error("a host without the module was not refused")
	}
}

// TestPredictNAT: the NAT a build would get, as the service decides it.
func TestPredictNAT(t *testing.T) {
	dev := hostNAT{Name: "warden-dev-nat", Prefix: "192.168.240.0/20"}
	svc := hostNAT{Name: protocol.ServiceNAT, Prefix: "192.168.240.0/20"}
	ip := []string{"192.168.240.1"}
	cases := []struct {
		name    string
		f       hostFacts
		network string
		wantNAT string
		wantErr string
	}{
		{"durable", hostFacts{NATs: []hostNAT{dev}, HostIPs: ip}, "warden-dev",
			"warden-dev-nat", ""},
		{"durable absent", hostFacts{}, "warden-dev", "",
			"the durable network warden-dev has no NAT warden-dev-nat"},
		{"service's own", hostFacts{NATs: []hostNAT{svc}, HostIPs: ip}, "",
			protocol.ServiceNAT, ""},
		{"none yet", hostFacts{}, "", "", ""},
		{"another NAT", hostFacts{NATs: []hostNAT{dev}, HostIPs: ip}, "", "",
			"this host already has the NAT warden-dev-nat, and no durable network is " +
				"configured, so the service's own NAT cannot be made"},
		{"stray switch", hostFacts{ServiceSwitch: true}, "", "",
			"the switch buildwarden-hyperv-service-nat exists without its NAT, so the " +
				"service's own NAT cannot be made"},
		{"no host address", hostFacts{NATs: []hostNAT{dev}}, "warden-dev", "", "NAT"},
		{"no switch", hostFacts{NATs: []hostNAT{dev}, HostIPs: ip, SwitchMissing: true},
			"warden-dev", "", "has no switch"},
	}
	for _, c := range cases {
		plan, err := predictNAT(c.f, c.network)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
			} else if _, fix := fixable(t, err); fix == "" {
				t.Errorf("%s: no fix", c.name)
			}
		case plan.Name != c.wantNAT || plan.Prefix.String() != protocol.NATPrefix ||
			plan.HostIP.String() != protocol.HostIP:
			t.Errorf("%s: plan = %+v", c.name, plan)
		}
	}
}

// TestServiceState: each state a driver tells apart, with its message and
// fix, and never "not installed" for a state that could not be read.
func TestServiceState(t *testing.T) {
	ctx := context.Background()
	dial := errors.New("the pipe did not open")
	cases := []struct {
		name string
		svc  *fakeService
		want svcState
		msg  string
		fix  string
	}{
		{"answering", &fakeService{answer: answering}, svcAnswering, "", ""},
		{"not registered", &fakeService{dialErr: dial, pidErr: errNotRegistered},
			svcNotRegistered, "is not installed; every Hyper-V build asks it",
			"warden-hyperv-service.exe install"},
		{"not running", &fakeService{dialErr: dial}, svcNotRunning,
			"is installed but not running", "Start-Service " + protocol.ServiceName},
		{"no answer", &fakeService{dialErr: dial, pid: 9}, svcNoAnswer,
			"is running but did not answer on " + protocol.PipeName, "Restart-Service"},
		{"unreadable", &fakeService{dialErr: dial, pidErr: errors.New("denied")},
			svcUnreadable, "its state could not be read: denied", ""},
		{"not the service", &fakeService{dialErr: tagged{error: errors.New("another " +
			"server"), tag: errNotTheService}}, svcNotTheService, "nothing was sent", ""},
		{"another protocol", &fakeService{answer: func(protocol.Request) protocol.Response {
			return protocol.Response{Version: 4, OK: true}
		}}, svcOtherProtocol, "speaks protocol 4; this driver speaks protocol 3",
			"uninstall, then install with that file"},
	}
	for _, c := range cases {
		d := testDriver(t)
		d.link = c.svc
		st := d.serviceState(ctx)
		if st.State != c.want || !strings.Contains(st.Msg, c.msg) ||
			!strings.Contains(st.Fix, c.fix) {
			t.Errorf("%s: state %d, %q / %q", c.name, st.State, st.Msg, st.Fix)
		}
		if (st.err() == nil) != (c.want == svcAnswering) {
			t.Errorf("%s: err = %v", c.name, st.err())
		}
	}
}

// diskSource is a relay source with a disk at path, of the origin given.
type diskSource struct{ path, origin string }

func (s diskSource) Relay(context.Context) (*relaysource.Relay, error) {
	return &relaysource.Relay{Origin: s.origin, Files: map[relaysource.RelayRole]relaysource.RelayFile{
		relaysource.RelayDisk: {Path: s.path}}}, nil
}

// stampedDisk writes a relay disk and its stamp of the channel given, 0
// for none, and returns the disk's path.
func stampedDisk(t *testing.T, channel string) string {
	t.Helper()
	disk := filepath.Join(t.TempDir(), relayDiskName)
	if err := os.WriteFile(disk, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if channel != "" {
		if err := os.WriteFile(relayStampPath(disk),
			[]byte("WARDEN_LINK_CHANNEL="+channel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return disk
}

// TestRelayDisk: accepted only beside the driver, a regular file, with the
// stamp of this driver's channel; each refusal names the recipe and no
// release or download.
func TestRelayDisk(t *testing.T) {
	ctx := context.Background()
	good := stampedDisk(t, "2")
	if disk, err := relayDisk(ctx, diskSource{good, "bundled"}, "dir"); err != nil ||
		disk != good {
		t.Fatalf("a stamped disk: %q, %v", disk, err)
	}
	cases := map[string]struct {
		src  relaysource.RelaySource
		want string
	}{
		"missing":      {noRelay{}, "is not beside the driver (looked in dir)"},
		"source tree":  {diskSource{good, "source tree"}, "is not beside the driver"},
		"a directory":  {diskSource{t.TempDir(), "bundled"}, "is not beside the driver"},
		"no stamp":     {diskSource{stampedDisk(t, ""), "bundled"}, "has no link-channel stamp"},
		"other stamp":  {diskSource{stampedDisk(t, "1"), "bundled"}, "holds link channel 1; this driver needs 2"},
		"broken stamp": {diskSource{stampedDisk(t, "x"), "bundled"}, "the relay boot disk"},
	}
	for name, c := range cases {
		_, err := relayDisk(ctx, c.src, "dir")
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		msg, fix := fixable(t, err)
		if !strings.Contains(msg, c.want) ||
			!strings.Contains(fix, "tools/relay-disk/make-disk.sh") ||
			strings.Contains(fix, "http") || strings.Contains(fix, "release") {
			t.Errorf("%s: %s / %s", name, msg, fix)
		}
	}
}

func TestStoreOf(t *testing.T) {
	d := testDriver(t)
	abs := t.TempDir()
	s, err := d.storeOf(settings{m: map[string]string{"cache-dir": abs}})
	if err != nil || s.dir != abs || s.source != cacheKey {
		t.Errorf("configured: %+v, %v", s, err)
	}
	s, err = d.storeOf(settings{m: map[string]string{"cache-dir": ""}})
	if err != nil || filepath.Base(s.dir) != "hyperv" ||
		filepath.Base(filepath.Dir(s.dir)) != "buildwarden" || s.source != "default" {
		t.Errorf("default: %+v, %v", s, err)
	}
	_, err = d.storeOf(settings{m: map[string]string{"cache-dir": "rel/dir"}})
	if msg, fix := fixable(t, err); !strings.Contains(msg, `cache_dir = "rel/dir"`) ||
		!strings.Contains(fix, "absolute path") {
		t.Errorf("relative: %s / %s", msg, fix)
	}
	d.userCacheDir = func() (string, error) { return "", errors.New("none") }
	if _, err := d.storeOf(noSettings{}); err == nil {
		t.Error("no cache directory and no key: accepted")
	}
}

// TestListAndManifest: an empty store prints nothing; the count is the
// lines printed; a manifest that cannot be read is an error naming it.
func TestListAndManifest(t *testing.T) {
	d := testDriver(t)
	dir := t.TempDir()
	set := settings{m: map[string]string{"cache-dir": dir}}
	var out bytes.Buffer
	req := &drivercmd.ListRequest{Settings: set}
	req.Stdout = &out
	if n, err := d.List(req); n != 0 || err != nil || out.Len() != 0 {
		t.Fatalf("empty store: %d, %v, %q", n, err, out.String())
	}
	s := store{dir: dir}
	m, _ := s.loadManifest()
	m.Images["w"] = evalManifestEntry{Name: "w", Path: `C:\c\w.vhdx`}
	m.Active = "w"
	m.Prepared = []PreparedBase{{Path: "old.vhdx"}, {Path: "new.vhdx",
		PreparedAt: time.Now().UTC().Format(time.RFC3339)}}
	m.ActivePrepared = "new.vhdx"
	if err := s.saveManifest(m); err != nil {
		t.Fatal(err)
	}
	n, err := d.List(req)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if err != nil || n != 3 || len(lines) != 3 ||
		!strings.HasPrefix(lines[0], `hyperv  windows  base     C:\c\w.vhdx (UNPINNED)`) ||
		!strings.HasPrefix(lines[1], "hyperv  windows  prepared new.vhdx") ||
		lines[2] != "hyperv  windows  older    old.vhdx (deleted by the next prepare)" {
		t.Errorf("list: %d, %v\n%s", n, err, out.String())
	}
	if err := os.WriteFile(s.manifestPath(), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = d.List(req)
	if msg, _ := fixable(t, err); !strings.Contains(msg, s.manifestPath()) {
		t.Errorf("unreadable manifest: %s", msg)
	}
}

// readyDriver is a test driver whose every check of a build passes: a
// stamped relay disk, a prepared base in the store, a healthy host.
func readyDriver(t *testing.T) (*Driver, *fakePS, *driver.Start) {
	t.Helper()
	d := testDriver(t)
	ps := withPS(d)
	ps.on("HYPERVISOR=", healthyHost)
	d.relay = diskSource{stampedDisk(t, "2"), "bundled"}
	dir := t.TempDir()
	s := store{dir: dir}
	base := filepath.Join(dir, "base.vhdx")
	layer := filepath.Join(dir, "layer.vhdx")
	for _, p := range []string{base, layer} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, _ := s.loadManifest()
	m.Images["w"] = evalManifestEntry{Name: "w", Path: base, Generation: 2}
	m.Active = "w"
	m.Prepared = []PreparedBase{{Path: layer, Base: "w", Generation: 2,
		PreparedAt: time.Now().UTC().Format(time.RFC3339)}}
	m.ActivePrepared = layer
	if err := s.saveManifest(m); err != nil {
		t.Fatal(err)
	}
	start := &driver.Start{BuildID: testID, TempDir: t.TempDir(),
		ClaimToken: strings.Repeat("ab", 32),
		Settings:   settings{m: map[string]string{"cache-dir": dir}}}
	return d, ps, start
}

// TestPreflight: the checks in order, cheapest first; the first that fails
// is the refusal; a probe creates nothing and sends nothing but a ping.
func TestPreflight(t *testing.T) {
	ctx := context.Background()
	d, ps, start := readyDriver(t)
	if err := d.Preflight(ctx, start); err != nil {
		t.Fatalf("a ready host: %v", err)
	}
	if ops := serviceOf(d).ops(); len(ops) != 1 || ops[0] != protocol.OpPing {
		t.Errorf("the probe sent %v, want one ping", ops)
	}
	if len(ps.scripts) != 1 {
		t.Errorf("the probe made %d PowerShell starts, want 1", len(ps.scripts))
	}
	if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
		t.Errorf("the probe created %v", entries)
	}

	// Each later check is broken in turn, from the last to the first: the
	// refusal is always the earliest broken check's.
	steps := []struct {
		name   string
		break_ func(d *Driver, start *driver.Start)
		want   string
	}{
		{"host read", func(d *Driver, _ *driver.Start) {
			withPS(d).on("HYPERVISOR=", "noise")
		}, "could not read this host's Hyper-V state"},
		{"service", func(d *Driver, _ *driver.Start) {
			d.link = &fakeService{dialErr: errors.New("x"), pidErr: errNotRegistered}
		}, "is not installed"},
		{"token", func(d *Driver, _ *driver.Start) {
			d.token = func() tokenInfo { return tokenInfo{} }
		}, "does not carry Hyper-V Administrators"},
		{"executor", func(d *Driver, _ *driver.Start) {
			d.executor = func() ([]byte, error) {
				return nil, driver.Fixable("f", "built without the guest executor")
			}
		}, "built without the guest executor"},
		{"relay disk", func(d *Driver, _ *driver.Start) { d.relay = noRelay{} },
			"is not beside the driver"},
		{"image", func(_ *Driver, s *driver.Start) { s.Image = "guest.qcow2" },
			"neither a .vhd nor a .vhdx"},
		{"network name", func(_ *Driver, s *driver.Start) {
			s.Settings = settings{m: map[string]string{"network": "Bad_Name"}}
		}, "is not one the Hyper-V network service takes"},
	}
	for _, step := range steps {
		step.break_(d, start)
		err := d.Preflight(ctx, start)
		if err == nil {
			t.Fatalf("%s broken: the probe passed", step.name)
		}
		if msg, _ := fixable(t, err); !strings.Contains(msg, step.want) {
			t.Errorf("%s broken: %s", step.name, msg)
		}
	}
}

// TestDoctor: every row of a ready host, in order, and not blocked; then a
// host where nothing is ready: every check is shown, not only the first.
func TestDoctor(t *testing.T) {
	ctx := context.Background()
	d, _, start := readyDriver(t)
	serviceOf(d).earlier = "running"
	var out bytes.Buffer
	req := &drivercmd.DoctorRequest{Settings: start.Settings}
	req.Stdout = &out
	blocked, err := d.Doctor(ctx, req)
	if err != nil || blocked {
		t.Fatalf("a ready host: blocked=%v, %v\n%s", blocked, err, out.String())
	}
	last := -1
	for _, row := range []string{"Hyper-V hypervisor present", "Hyper-V feature enabled",
		"Token read", "Hyper-V Administrators", "Full Administrator",
		"Network service ...................... BuildWardenHyperVService answering, " +
			"protocol 3, version v1.2.3",
		"Earlier service WardenHyperV ......... registered (running); not used by this driver",
		"Relay boot disk", "(link channel 2)",
		"Guest executor ....................... embedded, buildwarden",
		"Image cache", "Prepared base", "VM lifecycle",
		"Build network ........................ no durable network configured: none " +
			"yet; the first build's request makes it on 192.168.240.0/20",
		"Relay resolvers"} {
		i := strings.Index(out.String(), row)
		if i < 0 || i < last {
			t.Errorf("row %q missing or out of order in:\n%s", row, out.String())
		}
		last = max(last, i)
	}
	if strings.Contains(out.String(), "Not ready") {
		t.Errorf("a ready host is reported not ready:\n%s", out.String())
	}

	d = testDriver(t)
	withPS(d).on("HYPERVISOR=", strings.Replace(healthyHost, "DONE",
		"NAT=other-nat|10.0.0.0/24\nDONE", 1))
	d.token = func() tokenInfo { return tokenInfo{Scope: "limited"} }
	d.link = &fakeService{dialErr: errors.New("x")}
	d.executor = func() ([]byte, error) { return nil, driver.Fixable("f", "no executor") }
	out.Reset()
	req.Settings = settings{m: map[string]string{"cache-dir": t.TempDir()}}
	blocked, err = d.Doctor(ctx, req)
	if err != nil || !blocked {
		t.Fatalf("blocked=%v, %v", blocked, err)
	}
	for _, row := range []string{
		"Network service ...................... BLOCKED: BuildWardenHyperVService is " +
			"installed but not running",
		`Relay boot disk ...................... BLOCKED: not beside the driver (C:\tools\warden)`,
		"Guest executor ....................... BLOCKED: no executor",
		"VM lifecycle ......................... BLOCKED",
		"Build network ........................ BLOCKED: this host already has the NAT other-nat",
		"Not ready: BuildWardenHyperVService is installed but not running"} {
		if !strings.Contains(out.String(), row) {
			t.Errorf("row %q missing in:\n%s", row, out.String())
		}
	}
	if strings.Contains(out.String(), "Earlier service") {
		t.Error("the earlier service's row is shown when it is not registered")
	}

	req.Settings = settings{m: map[string]string{"network": "Bad_Name"}}
	out.Reset()
	if _, err := d.Doctor(ctx, req); err == nil || out.Len() != 0 {
		t.Errorf("a name outside the rule: err %v, rows %q", err, out.String())
	}
}
