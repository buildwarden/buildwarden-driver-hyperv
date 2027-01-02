package hyperv

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

const (
	testBuildSwitchID = "11111111-2222-3333-4444-555555555555"
	testNATSwitchID   = "66666666-7777-8888-9999-000000000000"
	defectFix         = "this is a defect of the driver: report it at " + BugURL
	cleanTailText     = "run warden clean --driver hyperv, or warden-hyperv-service.exe " +
		"request teardown_network --build-id " + testID
)

// TestEnsureRefusalTable: one row per code of the protocol for
// ensure_network: the fix the driver gives, by the code and by whether a
// network was sent, and whether a teardown_network follows. The message
// carries the service's text, cleaned. A code with no row fails the test.
func TestEnsureRefusalTable(t *testing.T) {
	const terms = `; in warden's terms: to send a durable network's name, set ` +
		`[driver.hyperv] network = "<name>" (or pass --network <name>); to ask ` +
		"again, build again"
	type row struct {
		// sent and none are the fix with a network sent and with none.
		sent, none string
		teardown   bool
	}
	same := func(fix string, teardown bool) row { return row{fix, fix, teardown} }
	rows := map[string]row{
		protocol.CodeNATUnusable:     {"service fix", "service fix" + terms, true},
		protocol.CodeAmbiguousName:   same("service fix", true),
		protocol.CodeSwitchWrongType: same("service fix", true),
		protocol.CodeTooManyNetworks: same("remove what dead builds left: warden clean "+
			"--driver hyperv; a switch that stays is removed with "+
			"warden-hyperv-service.exe request teardown_network --build-id <the 8 "+
			"characters after warden- in that switch's name>", true),
		protocol.CodeHostFailed: same("service fix", true),
		protocol.CodeTimeout: same("build again: the service may have been serving "+
			"other builds; if it repeats with no other build running, restart the "+
			"service from an elevated shell (Restart-Service "+
			"BuildWardenHyperVService)", true),
		protocol.CodeInternal: same("see the Application event log, source "+
			"BuildWardenHyperVService; report it at the driver repository's issues",
			true),
		protocol.CodeVersionMismatch: same("install the warden-hyperv-service.exe "+
			"that matches this driver: from an elevated shell, "+
			"warden-hyperv-service.exe uninstall, then install with that file", false),
		protocol.CodeRequestTooLarge: same(defectFix, false),
		protocol.CodeBadRequest:      same(defectFix, false),
		protocol.CodeUnknownOp:       same(defectFix, false),
		protocol.CodeInvalidBuildID:  same(defectFix, false),
		protocol.CodeInvalidNetwork:  same(defectFix, false),
		protocol.CodeInUse:           same(defectFix, true),
	}
	for _, code := range protocol.Codes {
		want, ok := rows[code]
		if !ok {
			t.Errorf("the code %s has no row for ensure_network", code)
			continue
		}
		resp := protocol.Fail(protocol.Errorf(code, "service\x07 fix", "the service's\x1b words"))
		for network, wantFix := range map[string]string{"dev": want.sent, "": want.none} {
			msg, fix := fixable(t, ensureRefusal(testID, network, resp))
			if msg != "the Hyper-V network service refused the network of build "+testID+
				" ("+code+"): the service's words" {
				t.Errorf("%s: message %q", code, msg)
			}
			if fix != wantFix {
				t.Errorf("%s, network %q: fix %q, want %q", code, network, fix, wantFix)
			}
		}
		if touchedNothing(resp) == want.teardown {
			t.Errorf("%s: a teardown_network follows = %v, want %v", code,
				!touchedNothing(resp), want.teardown)
		}
	}
	// host_failed with no fix of the service's.
	_, fix := fixable(t, ensureRefusal(testID, "", protocol.Fail(protocol.Errorf(
		protocol.CodeHostFailed, "", "m"))))
	if fix != "see the Application event log, source BuildWardenHyperVService, event "+
		"10 for build "+testID+", then build again" {
		t.Errorf("host_failed with no fix: %q", fix)
	}
}

// TestSwitchOutcomeTable: one row per code of the protocol for
// teardown_network, with its message and fix. A code that is no answer to
// the request leaves the switch not known, in host_failed's words.
func TestSwitchOutcomeTable(t *testing.T) {
	sw := "warden-" + testID
	mayRemain := "the service's words; the switch " + sw + " may remain"
	logFix := "see the Application event log, source BuildWardenHyperVService, then " +
		cleanTailText
	type row struct{ msg, fix string }
	notKnown := row{mayRemain, logFix}
	rows := map[string]row{
		protocol.CodeInUse: {"the switch " + sw + " still has 2 VM network adapter(s) " +
			"attached and was not removed", "find them (Get-VMNetworkAdapter -All | " +
			"Where-Object SwitchName -eq '" + sw + "'), remove or disconnect those " +
			"VMs, then " + cleanTailText},
		protocol.CodeAmbiguousName: {"the service's words", "service fix; then " +
			cleanTailText},
		protocol.CodeSwitchWrongType: {"the service's words", "service fix; then " +
			cleanTailText},
		protocol.CodeHostFailed: notKnown,
		protocol.CodeTimeout: {mayRemain, cleanTailText + ": the service may have " +
			"been serving other builds; if it repeats with no build running, restart " +
			"the service from an elevated shell (Restart-Service " +
			"BuildWardenHyperVService)"},
		protocol.CodeVersionMismatch: {"could not look for the switch " + sw +
			": the service's words", serviceReinstallFix + ", then " + cleanTailText},
		protocol.CodeRequestTooLarge: notKnown, protocol.CodeBadRequest: notKnown,
		protocol.CodeUnknownOp: notKnown, protocol.CodeInvalidBuildID: notKnown,
		protocol.CodeInvalidNetwork: notKnown, protocol.CodeNATUnusable: notKnown,
		protocol.CodeTooManyNetworks: notKnown, protocol.CodeInternal: notKnown,
	}
	attached := 2
	for _, code := range protocol.Codes {
		want, ok := rows[code]
		if !ok {
			t.Errorf("the code %s has no row for teardown_network", code)
			continue
		}
		resp := protocol.Fail(protocol.Errorf(code, "service fix", "the service's\x07 words"))
		resp.Teardown = &protocol.Teardown{BuildSwitch: sw,
			Result: protocol.ResultNotRemoved, Attached: &attached}
		removed, err := switchOutcome(testID, resp)
		msg, fix := fixable(t, err)
		if removed || msg != want.msg || fix != want.fix {
			t.Errorf("%s: removed %v\n  %s\n  %s\nwant\n  %s\n  %s", code, removed, msg,
				fix, want.msg, want.fix)
		}
	}
	// Another protocol's answer: could not look, with the state's message.
	_, err := switchOutcome(testID, protocol.Response{Version: 4, OK: true})
	msg, fix := fixable(t, err)
	if msg != "could not look for the switch "+sw+": BuildWardenHyperVService speaks "+
		"protocol 4; this driver speaks protocol 3" ||
		fix != serviceReinstallFix+", then "+cleanTailText {
		t.Errorf("another protocol: %s / %s", msg, fix)
	}
	// An ok answer that names no outcome is not known.
	if removed, err := switchOutcome(testID, protocol.Response{Version: protocol.Version,
		OK: true}); removed || err == nil {
		t.Errorf("no teardown member: removed %v, err %v", removed, err)
	}
}

// TestAnswerChecks: an answer that is not what was asked for, a prefix that
// overlaps the build link and a resolver refusal each fail the build with
// exactly one teardown_network and no VM. The six codes with which the
// service guarantees it touched nothing, and a dial that sent nothing,
// record none.
func TestAnswerChecks(t *testing.T) {
	ctx := context.Background()
	answer := func(change func(*protocol.Network)) func(protocol.Request) protocol.Response {
		return func(req protocol.Request) protocol.Response {
			resp := answering(req)
			if resp.Network != nil {
				change(resp.Network)
			}
			return resp
		}
	}
	checks := []struct {
		name   string
		change func(*protocol.Network)
		want   string
	}{
		{"another build_switch", func(n *protocol.Network) { n.BuildSwitch = "warden-zzzzzzzz" },
			"the service answered with the switch warden-zzzzzzzz and the NAT " +
				protocol.ServiceNAT + "; this build asked for warden-" + testID + " and " +
				protocol.ServiceNAT},
		{"another nat", func(n *protocol.Network) { n.NAT = "other-nat" },
			"the service answered with the switch warden-" + testID + " and the NAT " +
				"other-nat; this build asked for warden-" + testID + " and " +
				protocol.ServiceNAT},
		{"a prefix overlapping the build link", func(n *protocol.Network) {
			n.NATPrefix, n.HostIP = "100.127.0.0/16", "100.127.0.1"
		}, "overlaps the build link 100.127.255.252/30"},
		{"a resolver refusal", func(n *protocol.Network) {
			n.NATPrefix, n.HostIP = "9.9.9.0/24", "9.9.9.1"
		}, "the relay VM needs an upstream DNS server"},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			d, ps, prov, start := runDriver(t)
			d.link = &fakeService{answer: answer(c.change)}
			_, err := d.Run(ctx, start, &fakeHost{})
			if msg, _ := fixable(t, err); !strings.Contains(msg, c.want) {
				t.Errorf("message %q, want %q", msg, c.want)
			}
			if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
				"ping,ensure_network,teardown_network" || ps.count("Remove-One") != 1 ||
				prov.createRelay.Load() != 0 {
				t.Errorf("asked %s; removal starts %d; relay VMs %d", ops,
					ps.count("Remove-One"), prov.createRelay.Load())
			}
		})
	}
	untouched := func(t *testing.T, d *Driver, ps *fakePS, prov *fakeProv,
		start *driver.Start, wantOps string) {
		t.Helper()
		_, err := d.Run(ctx, start, &fakeHost{})
		fixable(t, err)
		if ops := strings.Join(serviceOf(d).ops(), ","); ops != wantOps ||
			ps.count("Remove-One") != 0 || prov.createRelay.Load() != 0 {
			t.Errorf("asked %s, want %s; removal starts %d; relay VMs %d", ops, wantOps,
				ps.count("Remove-One"), prov.createRelay.Load())
		}
		if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
			t.Errorf("left in the tmpdir: %v", entries)
		}
	}
	for _, code := range []string{protocol.CodeRequestTooLarge, protocol.CodeBadRequest,
		protocol.CodeVersionMismatch, protocol.CodeUnknownOp, protocol.CodeInvalidBuildID,
		protocol.CodeInvalidNetwork} {
		t.Run(code, func(t *testing.T) {
			d, ps, prov, start := runDriver(t)
			d.link = &fakeService{answer: func(req protocol.Request) protocol.Response {
				if req.Op == protocol.OpEnsureNetwork {
					return protocol.Fail(protocol.Errorf(code, "", "no"))
				}
				return answering(req)
			}}
			untouched(t, d, ps, prov, start, "ping,ensure_network")
		})
	}
	t.Run("a failed dial", func(t *testing.T) {
		d, ps, prov, start := runDriver(t)
		d.link = &fakeService{answer: answering, pid: 7, failDialFrom: 2}
		untouched(t, d, ps, prov, start, "ping")
	})
}

// orderProv records the calls that create something, and what holds at the
// relay VM's start.
type orderProv struct {
	*fakeProv
	log *eventLog
	// relay is the relay VM's description; networkLockHeld whether the
	// host's network lock was held when it was created.
	relay           RelayVMSpec
	networkLockHeld bool
	relayErr        error
	segmentErr      error
}

func (p *orderProv) CreateRelayVM(ctx context.Context, spec RelayVMSpec) error {
	p.log.add("relay VM")
	p.relay = spec
	unlock, free, err := driver.TryHostLock(networkLock)
	p.networkLockHeld = err == nil && !free
	if free {
		unlock()
	}
	if p.relayErr != nil {
		return p.relayErr
	}
	return p.fakeProv.CreateRelayVM(ctx, spec)
}

func (p *orderProv) CreateDiffDisk(context.Context, string, string) error {
	p.log.add("disk")
	return nil
}

func (p *orderProv) CreateVM(context.Context, VMSpec) error {
	p.log.add("build VM")
	return nil
}

func (p *orderProv) StartOnSegment(ctx context.Context, b, r, id string) error {
	p.log.add("segment " + id)
	if p.segmentErr != nil {
		return p.segmentErr
	}
	return p.fakeProv.StartOnSegment(ctx, b, r, id)
}

// lockFree reports whether a host lock is free.
func lockFree(t *testing.T, name string) bool {
	t.Helper()
	unlock, free, err := driver.TryHostLock(name)
	if err != nil {
		t.Fatal(err)
	}
	if free {
		unlock()
	}
	return free
}

// TestRunOrder: the state file is saved before the build's host lock, the
// work directory, any start but the host read and any request but the
// ping; ensure_network is sent after it, under the build's lock and before
// the host's network lock; the relay's address is allocated in the prefix
// the service answered, its host address excluded, and the VMs attach by
// the Ids it answered.
func TestRunOrder(t *testing.T) {
	d, ps, prov, start := runDriver(t)
	ps.rules = nil
	ps.on("HYPERVISOR=", hostWith("NAT=dev-nat|10.77.0.0/24\nHOSTIP=10.77.0.1\n"))
	ps.on("WardenIso", "DONE\n")
	ps.on("Remove-One", removalOut("removed", "removed"))
	set, _ := start.Settings.(settings)
	set.m["network"] = "dev"
	log := &eventLog{}
	op := &orderProv{fakeProv: prov, log: log}
	d.prov = op
	ps.hook = func(step string, _ time.Duration, _ string) { log.add("start: " + step) }

	saved := func() bool { _, err := os.Stat(start.StateFile); return err == nil }
	var atSave, atEnsure []string
	d.procs.self = func() (process, error) {
		// Called for the state file, just before it is saved.
		entries, _ := os.ReadDir(start.TempDir)
		if saved() || len(entries) != 0 || !lockFree(t, buildLockName(testID)) {
			atSave = append(atSave, "the lock or the work directory came first")
		}
		atSave = append(atSave, log.list...)
		return process{PID: 42, Created: "1", Image: `C:\d.exe`}, nil
	}
	serviceOf(d).answer = func(req protocol.Request) protocol.Response {
		resp := answering(req)
		if resp.Network != nil {
			// Not what the probe read: the answer is what is used.
			resp.Network.NATPrefix, resp.Network.HostIP = "10.88.0.0/24", "10.88.0.1"
		}
		return resp
	}
	serviceOf(d).hook = func(req protocol.Request) {
		log.add(req.Op)
		if req.Op != protocol.OpEnsureNetwork {
			return
		}
		if !saved() {
			atEnsure = append(atEnsure, "the state file was not saved")
		}
		if lockFree(t, buildLockName(testID)) {
			atEnsure = append(atEnsure, "the build's lock was not held")
		}
		if !lockFree(t, networkLock) {
			atEnsure = append(atEnsure, "the hyperv-network lock was held")
		}
	}
	host := &fakeHost{}
	if _, err := d.Run(context.Background(), start, host); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(atSave, ","); got !=
		"ping,start: the read of this host's Hyper-V state" {
		t.Errorf("before the state file was saved: %s", got)
	}
	if len(atEnsure) != 0 {
		t.Errorf("at ensure_network: %v", atEnsure)
	}
	ensure, relay := log.index(protocol.OpEnsureNetwork), log.index("relay VM")
	if ensure < 0 || relay < ensure || log.index("build VM") < relay ||
		log.index("segment "+testBuildSwitchID) < log.index("build VM") {
		t.Errorf("order: %v", log.list)
	}
	if !op.networkLockHeld {
		t.Error("the relay VM was created outside the hyperv-network lock")
	}
	if op.relay.BuildSwitchID != testBuildSwitchID || op.relay.NATSwitchID != testNATSwitchID {
		t.Errorf("the relay VM attaches by %s and %s", op.relay.BuildSwitchID,
			op.relay.NATSwitchID)
	}
	addr, err := netip.ParseAddrPort(host.started.Claim.Address)
	if err != nil || addr.Addr() != netip.MustParseAddr("10.88.0.2") ||
		!strings.Contains(op.relay.Notes, "10.88.0.2") {
		t.Errorf("the relay's address %s (%v), Notes %q; want 10.88.0.2, the first "+
			"free address of the answer's prefix after its host address",
			host.started.Claim.Address, err, op.relay.Notes)
	}
}

// TestRelayVMScript: the relay VM has the size it is given, and starts only once
// its Time Synchronization service, found by its Id, was turned on and read
// back on.
func TestRelayVMScript(t *testing.T) {
	script, _, err := relayVMScript(RelayVMSpec{Name: "warden-relay-" + testID,
		MemoryMiB: 1024, CPUs: 3, BootVHDX: "b", OverlayVHDX: "o",
		BuildSwitchID: testBuildSwitchID, NATSwitchID: testNATSwitchID, COMPipePath: "p",
		SeedISO: "s", Notes: "n"})
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, want := range []string{"-MemoryStartupBytes 1024MB ",
		"Set-VMProcessor -VMName $name -Count 3\n",
		`$_.Id -like '*\2497F4DE-E9FA-4204-80E4-4B75C46419C0'`,
		"Read-TimeSync | Enable-VMIntegrationService\n", "$sync = @(Read-TimeSync)\n",
		"if ($sync.Count -ne 1 -or -not $sync[0].Enabled) { throw ", "Start-VM "} {
		i := strings.Index(script, want)
		if i <= last {
			t.Errorf("%q is not in the script, or not in its order:\n%s", want, script)
		}
		last = i
	}
}

// TestStateFileRefusal: a state file that cannot be saved refuses the build
// before anything is created or asked for.
func TestStateFileRefusal(t *testing.T) {
	d, ps, prov, start := runDriver(t)
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	start.StateFile = filepath.Join(notDir, "state.json")
	_, err := d.Run(context.Background(), start, &fakeHost{})
	if err == nil {
		t.Fatal("a build whose state file cannot be saved ran")
	}
	if ops := strings.Join(serviceOf(d).ops(), ","); ops != "ping" || len(ps.scripts) != 1 ||
		prov.createRelay.Load() != 0 {
		t.Errorf("asked %s, starts %d, relay VMs %d", ops, len(ps.scripts),
			prov.createRelay.Load())
	}
	if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 ||
		!lockFree(t, buildLockName(testID)) {
		t.Errorf("created %v, or the build's lock is held", entries)
	}
}

// TestAttachmentScripts: the relay VM's two adapters and the build VM's one
// are connected to switches found by the Ids the service answered, never by
// name, and what was connected is read back before either VM starts.
func TestAttachmentScripts(t *testing.T) {
	spec := RelayVMSpec{Name: "warden-relay-" + testID, BootVHDX: `C:\r.vhdx`,
		MemoryMiB: 512, CPUs: 2,
		OverlayVHDX: `C:\o.vhdx`, BuildSwitchID: testBuildSwitchID,
		NATSwitchID: testNATSwitchID, COMPipePath: `\\.\pipe\x`, SeedISO: `C:\s.iso`,
		Notes: "n"}
	relay, _, err := relayVMScript(spec)
	if err != nil {
		t.Fatal(err)
	}
	readBack := "if ($read.Count -ne 2 -or $read[0] -ne '" + testBuildSwitchID +
		"' -or $read[1] -ne '" + testNATSwitchID + "') { throw"
	for _, want := range []string{"Get-VMSwitch -Id '" + testBuildSwitchID + "'",
		"Get-VMSwitch -Id '" + testNATSwitchID + "'",
		"Connect-VMNetworkAdapter -VMNetworkAdapter $first -VMSwitch $build[0]",
		"Connect-VMNetworkAdapter -VMNetworkAdapter $second -VMSwitch $nat[0]", readBack} {
		if !strings.Contains(relay, want) {
			t.Errorf("the relay VM's script lacks %q", want)
		}
	}
	if strings.Index(relay, readBack) > strings.Index(relay, "Start-VM") ||
		strings.Contains(relay, "-SwitchName") || strings.Contains(relay, "Get-VMSwitch -Name") {
		t.Errorf("the relay VM starts before the read-back, or attaches by name:\n%s", relay)
	}
	for name, resize := range map[string]func(*RelayVMSpec){
		"memory": func(s *RelayVMSpec) { s.MemoryMiB = 0 },
		"CPUs":   func(s *RelayVMSpec) { s.CPUs = 0 }} {
		unset := spec
		resize(&unset)
		if _, _, err := relayVMScript(unset); err == nil {
			t.Errorf("a relay VM of no %s was given a size of the script's own", name)
		}
	}
	spec.NATSwitchID = "warden-dev-nat"
	if _, _, err := relayVMScript(spec); err == nil {
		t.Error("a switch Id that is not one entered the relay VM's script")
	}

	build, relayVM := "warden-build-"+testID, "warden-relay-"+testID
	segment, segmentValues, err := segmentScript(build, relayVM, testBuildSwitchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Get-VMSwitch -Id '" + testBuildSwitchID + "'",
		"-eq 'Private'", "Connect-VMNetworkAdapter -VMName $buildVM -VMSwitch $sw[0]",
		"$on.Count -eq 2"} {
		if !strings.Contains(segment, want) {
			t.Errorf("the build VM's script lacks %q", want)
		}
	}
	if strings.Index(segment, "$on.Count -eq 2") > strings.Index(segment, "Start-VM") ||
		strings.Contains(segment, "-SwitchName") {
		t.Errorf("the build VM starts before its segment is read:\n%s", segment)
	}
	if strings.Join(segmentValues, ",") != build+","+relayVM {
		t.Errorf("the build VM's script reads %q", segmentValues)
	}
	if _, _, err := segmentScript(build, relayVM, "warden-"+testID); err == nil {
		t.Error("a switch Id that is not one entered the build VM's script")
	}

	verdicts := []struct{ name, out, want string }{
		{"the Id is gone", "SWITCHES=0\n", "is no longer on the host under the Id the " +
			"service gave (found 0)"},
		{"two switches of the Id", "SWITCHES=2\n", "(found 2)"},
		{"not Private", "SWITCHES=1\nTYPE=Internal\n", "is Internal, not Private"},
		{"a third adapter", "SWITCHES=1\nTYPE=Private\nADAPTER=" + build + "\nADAPTER=" +
			relayVM + "\nADAPTER=other\n", "it holds: " + build + ", " + relayVM + ", other"},
		{"no relay VM", "SWITCHES=1\nTYPE=Private\nADAPTER=" + build + "\n",
			"it holds: " + build},
		{"the build VM twice", "SWITCHES=1\nTYPE=Private\nADAPTER=" + build + "\nADAPTER=" +
			build + "\n", "must hold exactly"},
		{"not started", "SWITCHES=1\nTYPE=Private\nADAPTER=" + build + "\nADAPTER=" +
			relayVM + "\n", "must hold exactly"},
		// The count is the verdict's own: a script that started the VM on a
		// segment with a third adapter, or with one VM twice, is refused.
		{"a third adapter, started", "SWITCHES=1\nTYPE=Private\nADAPTER=" + build +
			"\nADAPTER=" + relayVM + "\nADAPTER=other\nSTARTED=1\n",
			"it holds: " + build + ", " + relayVM + ", other"},
		{"a third adapter of the relay VM, started", "SWITCHES=1\nTYPE=Private\nADAPTER=" +
			build + "\nADAPTER=" + relayVM + "\nADAPTER=" + relayVM + "\nSTARTED=1\n",
			"it holds: " + build + ", " + relayVM + ", " + relayVM},
		{"only the relay VM, started", "SWITCHES=1\nTYPE=Private\nADAPTER=" + relayVM +
			"\nSTARTED=1\n", "it holds: " + relayVM},
	}
	for _, v := range verdicts {
		err := segmentVerdict(v.out+"DONE\n", build, relayVM)
		if err == nil || !strings.Contains(err.Error(), v.want) ||
			!strings.Contains(err.Error(), "the build's switch warden-"+testID) ||
			!strings.HasSuffix(err.Error(), "the build VM was not started") {
			t.Errorf("%s: %v", v.name, err)
		}
	}
	if err := segmentVerdict("SWITCHES=1\nTYPE=Private\nADAPTER="+relayVM+"\nADAPTER="+
		build+"\nSTARTED=1\nDONE\n", build, relayVM); err != nil {
		t.Errorf("the build's own segment: %v", err)
	}
}

// TestAttachmentFails: a read-back that differs fails the build before the
// VM it guards starts, and the build is torn down once.
func TestAttachmentFails(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(*orderProv)
		events string
	}{
		{"the relay VM's read-back", func(p *orderProv) {
			p.relayErr = errors.New("the relay VM's adapters read back on x, y")
		}, ""},
		{"the build VM's segment", func(p *orderProv) {
			p.segmentErr = segmentVerdict("SWITCHES=1\nTYPE=Internal\nDONE\n",
				"warden-build-"+testID, "warden-relay-"+testID)
		}, "relay-started"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, ps, prov, start := runDriver(t)
			op := &orderProv{fakeProv: prov, log: &eventLog{}}
			c.break_(op)
			d.prov = op
			host := &fakeHost{}
			_, err := d.Run(context.Background(), start, host)
			if err == nil || strings.Join(host.events, ",") != c.events {
				t.Fatalf("err %v, events %v", err, host.events)
			}
			if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
				"ping,ensure_network,teardown_network" || ps.count("Remove-One") != 1 ||
				prov.start.Load() != 0 {
				t.Errorf("asked %s; removal starts %d; VM starts %d", ops,
					ps.count("Remove-One"), prov.start.Load())
			}
		})
	}
}
