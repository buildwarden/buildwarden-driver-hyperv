package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// removalOut is the removal start's output for testID: each VM's outcome.
func removalOut(build, relay string) string {
	return fmt.Sprintf("VM=warden-build-%[1]s|%[2]s|\nVM=warden-relay-%[1]s|%[3]s|\n"+
		"NATSWITCH=warden-%[1]s|absent|\nDONE\n", testID, build, relay)
}

// teardownAnswer is a service that answers teardown_network with resp.
func teardownAnswer(resp protocol.Response) func(protocol.Request) protocol.Response {
	return func(req protocol.Request) protocol.Response {
		if req.Op == protocol.OpTeardownNetwork {
			return resp
		}
		return answering(req)
	}
}

// TestRemovalScript: only names derived from the build IDs enter the
// script; it removes the two VMs of each and only reads the -nat switch.
func TestRemovalScript(t *testing.T) {
	s := removalScript([]string{testID, "zzzzzzzz"})
	for _, want := range []string{"Remove-One 'warden-build-0a1b2c3d'",
		"Remove-One 'warden-relay-0a1b2c3d'", "Remove-One 'warden-build-zzzzzzzz'",
		"Read-Nat 'warden-0a1b2c3d'", "Read-Nat 'warden-zzzzzzzz'", "'DONE'"} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if strings.Contains(s, "Remove-VMSwitch") || strings.Contains(s, "Remove-NetNat") {
		t.Error("the removal script removes a switch or a NAT")
	}
}

// TestRemoveBuilds: one start, one teardown_network whatever the start
// found, the work directory last and only when nothing stayed.
func TestRemoveBuilds(t *testing.T) {
	ctx := context.Background()
	newDir := func(root string) string {
		dir := filepath.Join(root, workDirPrefix(testID)+"123")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("all gone", func(t *testing.T) {
		d := testDriver(t)
		ps := withPS(d)
		ps.on("Remove-One", removalOut("removed", "removed"))
		root := t.TempDir()
		dir := newDir(root)
		var w bytes.Buffer
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: &w, root: root})[testID]
		if r.err() != nil || r.count != 4 {
			t.Errorf("count %d, err %v", r.count, r.err())
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("the work directory stayed")
		}
		if ops := serviceOf(d).ops(); len(ops) != 1 || len(ps.scripts) != 1 {
			t.Errorf("requests %v, starts %d; want one of each", ops, len(ps.scripts))
		}
		for _, line := range []string{"Removing the VM warden-build-" + testID,
			"Removing the switch warden-" + testID, "Removing " + dir} {
			if !strings.Contains(w.String(), line) {
				t.Errorf("no line %q in %q", line, w.String())
			}
		}
	})
	t.Run("a VM stayed", func(t *testing.T) {
		d := testDriver(t)
		withPS(d).on("Remove-One", strings.Replace(removalOut("present", "removed"),
			"present|", "present|access denied", 1))
		attached := 1
		d.link = &fakeService{answer: teardownAnswer(protocol.Response{
			Version: protocol.Version, Error: &protocol.Error{Code: protocol.CodeInUse,
				Message: "in use"}, Teardown: &protocol.Teardown{
				BuildSwitch: "warden-" + testID, Result: protocol.ResultNotRemoved,
				Attached: &attached}})}
		root := t.TempDir()
		dir := newDir(root)
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: &bytes.Buffer{},
			root: root})[testID]
		msg, fix := fixable(t, r.err())
		vm := "the VM warden-build-" + testID + " is still on the host after its " +
			"removal: access denied"
		sw := "the switch warden-" + testID + " still has 1 VM network adapter(s) " +
			"attached and was not removed"
		if !strings.HasPrefix(msg, vm+"; "+sw) ||
			!strings.Contains(fix, "Remove-VM -Name warden-build-"+testID+" -Force") ||
			!strings.Contains(fix, "request teardown_network --build-id "+testID) {
			t.Errorf("%s / %s", msg, fix)
		}
		if ops := serviceOf(d).ops(); len(ops) != 1 {
			t.Errorf("the service was asked %v, want once", ops)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Error("the work directory of a build with something left was removed")
		}
	})
	t.Run("no service", func(t *testing.T) {
		d := testDriver(t)
		withPS(d).on("Remove-One", removalOut("removed", "absent"))
		d.link = &fakeService{dialErr: errors.New("x"), pidErr: errNotRegistered}
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: &bytes.Buffer{},
			root: t.TempDir()})[testID]
		msg, fix := fixable(t, r.err())
		if r.count != 1 || !strings.HasPrefix(msg, "could not look for the switch warden-"+
			testID+": ") || !strings.Contains(fix, "warden-hyperv-service.exe install, "+
			"then run warden clean --driver hyperv, or warden-hyperv-service.exe request "+
			"teardown_network --build-id "+testID) {
			t.Errorf("count %d: %s / %s", r.count, msg, fix)
		}
	})
	t.Run("a start that reports nothing", func(t *testing.T) {
		d := testDriver(t)
		withPS(d).on("Remove-One", "DONE\n")
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: &bytes.Buffer{},
			root: t.TempDir()})[testID]
		if len(r.vms) != 2 {
			t.Errorf("a VM the start did not report on was read as gone: %v", r.vms)
		}
	})
	t.Run("a late VM and an earlier build's switch", func(t *testing.T) {
		d := testDriver(t)
		ps := withPS(d)
		ps.on("Remove-One", strings.Replace(removalOut("removed", "removed"),
			"|absent", "|present", 1))
		ps.on("$all -contains", "VM=warden-build-"+testID+"|present|\nVM=warden-relay-"+
			testID+"|absent|\nDONE\n")
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: &bytes.Buffer{},
			root: t.TempDir(), settle: true})[testID]
		msg, fix := fixable(t, r.err())
		if !strings.Contains(msg, "the switch warden-"+testID+"-nat was left by an "+
			"earlier build and is not this driver's to remove; the VM warden-build-"+
			testID+" appeared after the build's removal") ||
			!strings.Contains(fix, "Remove-NetNat -Name warden-"+testID+"-nat") ||
			!strings.Contains(fix, "run warden clean --driver hyperv again") {
			t.Errorf("%s / %s", msg, fix)
		}
		if ps.count("Remove-One") != 1 {
			t.Error("a VM read at the second read was removed in the same command")
		}
	})
}

// TestSwitchOutcome ranges over the service's codes: every answer to
// teardown_network but removed and absent leaves the switch stayed or not
// known, with a fix that names the switch's build and the direct command.
func TestSwitchOutcome(t *testing.T) {
	ok := func(result string) protocol.Response {
		return protocol.Response{Version: protocol.Version, OK: true,
			Teardown: &protocol.Teardown{Result: result}}
	}
	if removed, err := switchOutcome(testID, ok(protocol.ResultRemoved)); !removed ||
		err != nil {
		t.Errorf("removed: %v, %v", removed, err)
	}
	if removed, err := switchOutcome(testID, ok(protocol.ResultAbsent)); removed ||
		err != nil {
		t.Errorf("absent: %v, %v", removed, err)
	}
	for _, code := range protocol.Codes {
		removed, err := switchOutcome(testID, protocol.Response{Version: protocol.Version,
			Error: &protocol.Error{Code: code, Message: "the service's words",
				Fix: "the service's fix"}})
		if removed || err == nil {
			t.Errorf("%s: removed=%v err=%v", code, removed, err)
			continue
		}
		msg, fix := fixable(t, err)
		if !strings.Contains(fix, "request teardown_network --build-id "+testID) ||
			msg == "" {
			t.Errorf("%s: %s / %s", code, msg, fix)
		}
	}
	_, err := switchOutcome(testID, protocol.Response{Version: 4, OK: true})
	if msg, _ := fixable(t, err); !strings.Contains(msg, "speaks protocol 4") {
		t.Errorf("another protocol: %s", msg)
	}
}

// TestEnsureRefusal ranges over the service's codes: each has a refusal
// with a fix, chosen by the code and by whether a network was sent.
func TestEnsureRefusal(t *testing.T) {
	for _, code := range protocol.Codes {
		for _, network := range []string{"", "warden-dev"} {
			resp := protocol.Response{Version: protocol.Version,
				Error: &protocol.Error{Code: code, Message: "words", Fix: "service fix"}}
			msg, fix := fixable(t, ensureRefusal(testID, network, resp))
			want := "the Hyper-V network service refused the network of build " + testID +
				" (" + code + "): words"
			if msg != want || fix == "" {
				t.Errorf("%s, network %q: %s / %s", code, network, msg, fix)
			}
			untouched := map[string]bool{protocol.CodeRequestTooLarge: true,
				protocol.CodeBadRequest: true, protocol.CodeVersionMismatch: true,
				protocol.CodeUnknownOp: true, protocol.CodeInvalidBuildID: true,
				protocol.CodeInvalidNetwork: true}
			if touchedNothing(resp) != untouched[code] {
				t.Errorf("%s: touchedNothing = %v", code, touchedNothing(resp))
			}
		}
	}
	nat := func(network string) string {
		_, fix := fixable(t, ensureRefusal(testID, network, protocol.Response{
			Version: protocol.Version, Error: &protocol.Error{
				Code: protocol.CodeNATUnusable, Message: "m", Fix: "service fix"}}))
		return fix
	}
	if nat("warden-dev") != "service fix" || !strings.HasPrefix(nat(""), "service fix; in "+
		`warden's terms: to send a durable network's name, set [driver.hyperv] network`) {
		t.Errorf("nat_unusable: %q / %q", nat("warden-dev"), nat(""))
	}
	_, fix := fixable(t, ensureRefusal(testID, "", protocol.Response{
		Version: protocol.Version, Error: &protocol.Error{Code: protocol.CodeTimeout,
			Message: "m", Fix: "service fix"}}))
	if !strings.HasPrefix(fix, "build again: the service may have been serving other builds") {
		t.Errorf("timeout: %q", fix)
	}
}

// fakeHost plays warden for a run: it records the order of the events and
// stops the build at once.
type fakeHost struct {
	events   []string
	started  driver.RelayStarted
	claimErr error
}

func (h *fakeHost) ClaimRelay(_ context.Context, r driver.RelayStarted) error {
	h.events, h.started = append(h.events, "relay-started"), r
	return h.claimErr
}
func (h *fakeHost) Started() error                   { h.events = append(h.events, "started"); return nil }
func (h *fakeHost) Exited(driver.ExitedPart, string) {}
func (h *fakeHost) Wait(context.Context) string      { return "stop" }

// runDriver is a ready driver whose VM operations are a fake's.
func runDriver(t *testing.T) (*Driver, *fakePS, *fakeProv, *driver.Start) {
	t.Helper()
	t.Setenv("LocalAppData", t.TempDir()) // the host locks
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	d, ps, start := readyDriver(t)
	ps.on("WardenIso", "DONE\n")
	ps.on("Remove-One", removalOut("removed", "removed"))
	prov := &fakeProv{}
	d.prov = prov
	start.StateFile = filepath.Join(t.TempDir(), "state.json")
	return d, ps, prov, start
}

// TestRun: one build end to end against the fakes. The state file is saved
// with the run's process, the build's ID and the tmp root; the service is
// asked for the network once and for the teardown once; the relay is
// claimed on the address allocated in the service's prefix; nothing of the
// build is left.
func TestRun(t *testing.T) {
	d, _, prov, start := runDriver(t)
	host := &fakeHost{}
	kept, err := d.Run(context.Background(), start, host)
	if err != nil || len(kept) != 0 {
		t.Fatalf("Run: kept %v, err %v", kept, err)
	}
	var st state
	if found, err := drivercmd.LoadState(start.StateFile, &st); !found || err != nil ||
		st.BuildID != testID || st.Run.PID != 42 || st.TmpRoot != start.TempDir {
		t.Errorf("state = %+v, %v, %v", st, found, err)
	}
	raw, _ := os.ReadFile(start.StateFile)
	if strings.Contains(string(raw), "switch") || strings.Contains(string(raw), "nat") {
		t.Errorf("the state file records the network: %s", raw)
	}
	ops := strings.Join(serviceOf(d).ops(), ",")
	if ops != "ping,ensure_network,teardown_network" {
		t.Errorf("the service was asked %s", ops)
	}
	if req := serviceOf(d).requests[1]; req.HasNetwork || req.BuildID != testID {
		t.Errorf("ensure_network = %+v; no network was configured", req)
	}
	if strings.Join(host.events, ",") != "relay-started,started" ||
		!strings.HasPrefix(host.started.Claim.Address, "192.168.240.2:") ||
		host.started.GuestOS != "windows" {
		t.Errorf("events %v, claim %+v", host.events, host.started.Claim)
	}
	if prov.createRelay.Load() != 1 || prov.start.Load() != 1 {
		t.Errorf("relay VMs %d, segment starts %d", prov.createRelay.Load(),
			prov.start.Load())
	}
	if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
		t.Errorf("left in the tmpdir: %v", entries)
	}
}

// TestRunNetwork: a configured network is the only case a name is sent;
// an answer that is not what was asked for fails the build after one
// teardown_network; a refusal that touched nothing sends none.
func TestRunNetwork(t *testing.T) {
	ctx := context.Background()
	t.Run("configured", func(t *testing.T) {
		d, ps, _, start := runDriver(t)
		ps.rules = nil
		ps.on("HYPERVISOR=", strings.Replace(healthyHost, "DONE",
			"NAT=warden-dev-nat|192.168.240.0/20\nHOSTIP=192.168.240.1\nDONE", 1))
		ps.on("WardenIso", "DONE\n")
		ps.on("Remove-One", removalOut("removed", "removed"))
		set, _ := start.Settings.(settings)
		set.m["network"] = "warden-dev"
		if _, err := d.Run(ctx, start, &fakeHost{}); err != nil {
			t.Fatal(err)
		}
		if req := serviceOf(d).requests[1]; !req.HasNetwork || req.Network != "warden-dev" {
			t.Errorf("ensure_network = %+v", req)
		}
	})
	t.Run("another network answered", func(t *testing.T) {
		d, _, prov, start := runDriver(t)
		d.link = &fakeService{answer: func(req protocol.Request) protocol.Response {
			resp := answering(req)
			if resp.Network != nil {
				resp.Network.NAT = "other-nat"
			}
			return resp
		}}
		_, err := d.Run(ctx, start, &fakeHost{})
		if err == nil || !strings.Contains(err.Error(), "the service answered with the "+
			"switch warden-"+testID+" and the NAT other-nat; this build asked for warden-"+
			testID+" and "+protocol.ServiceNAT) {
			t.Fatalf("err = %v", err)
		}
		if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
			"ping,ensure_network,teardown_network" || prov.createRelay.Load() != 0 {
			t.Errorf("asked %s; relay VMs %d", ops, prov.createRelay.Load())
		}
	})
	t.Run("refused and the switch not read gone", func(t *testing.T) {
		d, _, _, start := runDriver(t)
		d.link = &fakeService{answer: func(req protocol.Request) protocol.Response {
			code := protocol.CodeHostFailed
			if req.Op == protocol.OpTeardownNetwork {
				code = protocol.CodeTimeout
			}
			if req.Op == protocol.OpPing {
				return answering(req)
			}
			return protocol.Fail(protocol.Errorf(code, "", "no"))
		}}
		_, err := d.Run(ctx, start, &fakeHost{})
		var fe *driver.FixableError
		if !errors.As(err, &fe) {
			t.Fatalf("err = %v", err)
		}
		if n := strings.Count(fe.Error(), "; the switch warden-"+testID+" may remain"); n != 1 ||
			!strings.Contains(fe.Error(), "(host_failed)") ||
			strings.Contains(fe.Error(), "(timeout)") {
			t.Errorf("message = %s", fe.Error())
		}
		if !strings.HasSuffix(fe.Fix, "; then run warden clean --driver hyperv") {
			t.Errorf("fix = %s", fe.Fix)
		}
		if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
			"ping,ensure_network,teardown_network" {
			t.Errorf("asked %s", ops)
		}
	})
	t.Run("refused untouched", func(t *testing.T) {
		d, ps, _, start := runDriver(t)
		d.link = &fakeService{answer: func(req protocol.Request) protocol.Response {
			if req.Op == protocol.OpEnsureNetwork {
				return protocol.Fail(protocol.Errorf(protocol.CodeInvalidNetwork, "", "no"))
			}
			return answering(req)
		}}
		_, err := d.Run(ctx, start, &fakeHost{})
		if err == nil || !strings.Contains(err.Error(), "(invalid_network)") {
			t.Fatalf("err = %v", err)
		}
		if ops := strings.Join(serviceOf(d).ops(), ","); ops != "ping,ensure_network" ||
			ps.count("Remove-One") != 0 {
			t.Errorf("asked %s, removal starts %d", ops, ps.count("Remove-One"))
		}
		if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
			t.Errorf("left in the tmpdir: %v", entries)
		}
	})
	t.Run("kept", func(t *testing.T) {
		d, ps, _, start := runDriver(t)
		start.Keep = true
		kept, err := d.Run(ctx, start, &fakeHost{})
		if err != nil || len(kept) != 4 || kept[2] != "switch warden-"+testID {
			t.Fatalf("kept %v, err %v", kept, err)
		}
		if ops := strings.Join(serviceOf(d).ops(), ","); ops != "ping,ensure_network" ||
			ps.count("Remove-One") != 0 {
			t.Errorf("a kept build asked %s, removal starts %d", ops,
				ps.count("Remove-One"))
		}
	})
	t.Run("teardown left something", func(t *testing.T) {
		d, ps, _, start := runDriver(t)
		ps.rules = nil
		ps.on("HYPERVISOR=", healthyHost)
		ps.on("WardenIso", "DONE\n")
		ps.on("Remove-One", removalOut("present", "removed"))
		_, err := d.Run(ctx, start, &fakeHost{})
		if err == nil || !strings.Contains(err.Error(), "the VM warden-build-"+testID+
			" is still on the host after its removal") {
			t.Fatalf("err = %v", err)
		}
		if entries, _ := os.ReadDir(start.TempDir); len(entries) != 1 {
			t.Errorf("the work directory must stay to lead a later clean: %v", entries)
		}
	})
}

// TestReap: no state file removes nothing; a file of another build is
// refused; with a file everything is looked at every time, the settle and
// the second read included, and a second reap removes nothing more.
func TestReap(t *testing.T) {
	ctx := context.Background()
	d := testDriver(t)
	ps := withPS(d)
	stateFile := filepath.Join(t.TempDir(), "state.json")
	req := &drivercmd.ReapRequest{BuildID: testID, StateFile: stateFile}
	req.Stderr = &bytes.Buffer{}
	if n, err := d.Reap(ctx, req); n != 0 || err != nil || len(ps.scripts) != 0 ||
		len(serviceOf(d).ops()) != 0 {
		t.Fatalf("no state file: %d, %v", n, err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workDirPrefix(testID)+"1"), 0o755); err != nil {
		t.Fatal(err)
	}
	save := func(id string) {
		t.Helper()
		if err := drivercmd.SaveState(stateFile, state{BuildID: id, TmpRoot: root,
			Run: process{PID: 42, Created: "1", Image: "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	save("zzzzzzzz")
	if _, err := d.Reap(ctx, req); err == nil {
		t.Error("a state file of another build was used")
	}
	save(testID)
	ended := 0
	d.procs.end = func(p process, wait time.Duration) (bool, error) {
		ended++
		return p.PID == 42 && wait == killWait, nil
	}
	ps.on("Remove-One", removalOut("removed", "removed"))
	ps.on("$all -contains", removalOut("absent", "absent"))
	n, err := d.Reap(ctx, req)
	if err != nil || n != 5 || ended != 1 {
		t.Fatalf("reap: %d, %v (process checks %d)", n, err, ended)
	}
	if ps.count("Remove-One") != 1 || ps.count("$all -contains") != 1 ||
		strings.Join(serviceOf(d).ops(), ",") != "teardown_network" {
		t.Errorf("starts %d and %d, asked %v", ps.count("Remove-One"),
			ps.count("$all -contains"), serviceOf(d).ops())
	}
	d.procs.end = func(process, time.Duration) (bool, error) { return false, nil }
	d.link = &fakeService{answer: teardownAnswer(protocol.Response{
		Version: protocol.Version, OK: true,
		Teardown: &protocol.Teardown{BuildSwitch: "warden-" + testID,
			Result: protocol.ResultAbsent}})}
	ps.rules = nil
	ps.on("Remove-One", removalOut("absent", "absent"))
	ps.on("$all -contains", removalOut("absent", "absent"))
	if n, err := d.Reap(ctx, req); n != 0 || err != nil {
		t.Errorf("a second reap: %d, %v", n, err)
	}
	d.procs.end = func(process, time.Duration) (bool, error) {
		return false, driver.Fixable(procFix, "cannot end the build's driver, process 42")
	}
	if _, err := d.Reap(ctx, req); err == nil {
		t.Error("a run that cannot be ended was passed over")
	}
}

// TestClean: builds are found by VM name and by work directory; a build
// warden names as live, and one whose lock is held, are skipped; a build
// with something left is not counted, keeps its directory, and is named in
// the error after the others are finished.
func TestClean(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ctx := context.Background()
	d := testDriver(t)
	ps := withPS(d)
	root := t.TempDir()
	for _, id := range []string{"aaaaaaaa", "cccccccc", "dddddddd"} {
		if err := os.MkdirAll(filepath.Join(root, workDirPrefix(id)+"1"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ps.on(listKey, "warden-build-aaaaaaaa\nwarden-relay-bbbbbbbb\n"+
		"warden-prepare-20261216t1\nwarden-build-eeeeeeee\nDONE\n")
	out := ""
	for _, id := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"} {
		state := "removed"
		if id == "bbbbbbbb" {
			state = "present"
		}
		out += fmt.Sprintf("VM=warden-build-%[1]s|absent|\nVM=warden-relay-%[1]s|%[2]s|\n"+
			"NATSWITCH=warden-%[1]s|absent|\n", id, state)
	}
	ps.on("Remove-One", out+"DONE\n")
	ps.on("$all -contains", "DONE\n")
	held, err := driver.HostLock(buildLockName("dddddddd"))
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	var w bytes.Buffer
	req := &drivercmd.CleanRequest{KeepIDs: []string{"eeeeeeee"}, TempDir: root}
	req.Stderr = &w
	d.settle = 0
	n, err := d.Clean(ctx, req)
	if n != 0 || err == nil {
		t.Fatalf("clean: %d, %v\n%s", n, err, w.String())
	}
	// The second read reported on no VM, so nothing is read gone.
	ps.rules = ps.rules[:2]
	second := ""
	for _, id := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"} {
		second += fmt.Sprintf("VM=warden-build-%[1]s|absent|\nVM=warden-relay-%[1]s|absent|\n", id)
	}
	ps.on("$all -contains", second+"DONE\n")
	for _, id := range []string{"aaaaaaaa", "cccccccc"} {
		if err := os.MkdirAll(filepath.Join(root, workDirPrefix(id)+"1"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.Reset()
	n, err = d.Clean(ctx, req)
	msg, _ := fixable(t, err)
	if n != 2 || msg != "not cleaned: build bbbbbbbb" {
		t.Fatalf("clean: %d, %v\n%s", n, err, w.String())
	}
	script := ""
	for _, s := range ps.scripts {
		if strings.Contains(s, "Remove-One 'warden") {
			script = s
		}
	}
	if strings.Contains(script, "dddddddd") || strings.Contains(script, "eeeeeeee") ||
		strings.Contains(script, "prepare") {
		t.Errorf("a live build or a prepare VM entered the removal:\n%s", script)
	}
	if !strings.Contains(w.String(), "Not cleaned: build bbbbbbbb: the VM "+
		"warden-relay-bbbbbbbb is still on the host") {
		t.Errorf("no not-cleaned line:\n%s", w.String())
	}
	if _, err := os.Stat(filepath.Join(root, workDirPrefix("dddddddd")+"1")); err != nil {
		t.Error("a running build's work directory was removed")
	}
	if _, err := os.Stat(filepath.Join(root, workDirPrefix("aaaaaaaa")+"1")); err == nil {
		t.Error("a cleaned build's work directory stayed")
	}
}

// TestNotCleanedLine: a build found by its VMs alone says that no later
// clean will find it.
func TestNotCleanedLine(t *testing.T) {
	r := &removal{id: testID, sw: driver.Fixable("f", "the switch may remain")}
	line, _, again := notCleanedLine(r, true)
	if !strings.Contains(line, "; a later warden clean will not find this build: remove "+
		"the switch with warden-hyperv-service.exe request teardown_network --build-id "+
		testID) || again {
		t.Errorf("line = %s; found again: %v", line, again)
	}
	for _, present := range []bool{true, false} {
		r = &removal{id: testID}
		r.natLeft(present, "the host's text")
		line, fix, again := notCleanedLine(r, true)
		if !strings.Contains(line, "; nothing else of this build remains, and a later "+
			"warden clean will not find it") || strings.Contains(fix, "warden clean") ||
			again {
			t.Errorf("line = %s\nfix = %s\nfound again: %v", line, fix, again)
		}
		r = &removal{id: testID}
		r.natLeft(present, "the host's text")
		line, fix, again = notCleanedLine(r, false)
		if strings.Contains(line, "will not find") || !again ||
			!strings.HasSuffix(fix, "then run warden clean --driver hyperv") {
			t.Errorf("line = %s\nfix = %s\nfound again: %v", line, fix, again)
		}
	}
	// A build found by its VMs alone that still has a VM is found again.
	r = &removal{id: testID, vms: []error{vmStayed("warden-build-"+testID, "x")}}
	if _, _, again := notCleanedLine(r, true); !again {
		t.Error("a build with a VM left is not found again")
	}
}

// TestSetup: the refusals come before any read, in order; a NAT that is
// there and passes is adopted unchanged; a host with another NAT is
// refused; otherwise the network is made and read back.
func TestSetup(t *testing.T) {
	ctx := context.Background()
	run := func(d *Driver, m map[string]string) (string, error) {
		var out bytes.Buffer
		req := &drivercmd.SetupRequest{Settings: settings{m: m}}
		req.Stdout = &out
		err := d.Setup(ctx, req)
		return out.String(), err
	}
	d := testDriver(t)
	ps := withPS(d)
	refusals := []struct {
		m    map[string]string
		want string
	}{
		{map[string]string{}, "none was named"},
		{map[string]string{"network": "Bad_Name"}, "is not one the Hyper-V network service takes"},
		{map[string]string{"network": "dev", "nat-prefix": "10.9.0.0/24"},
			"--host-ip 192.168.240.1 is not inside --nat-prefix 10.9.0.0/24"},
		{map[string]string{"network": "dev", "nat-prefix": "100.127.255.0/24",
			"host-ip": "100.127.255.1"}, "overlaps the build link"},
		{map[string]string{"network": "dev"}, "needs an elevated shell"},
	}
	for _, c := range refusals {
		_, err := run(d, c.m)
		if msg, _ := fixable(t, err); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.m, msg)
		}
	}
	if len(ps.scripts) != 0 {
		t.Errorf("a refused setup read the host %d times", len(ps.scripts))
	}
	d.token = func() tokenInfo { return tokenInfo{Elevated: true} }
	there := "NAT=dev-nat|192.168.240.0/20\nSWITCHES=1\nTYPE=Internal\n" +
		"HOSTIP=192.168.240.1\nSWITCH=dev-0\nSWITCH=dev-nat\nSWITCH=dev\nDONE\n"
	ps.on("SWITCHES=", there)
	out, err := run(d, map[string]string{"network": "dev"})
	if err != nil || !strings.Contains(out, "[already there]") ||
		!strings.Contains(out, "dev-0, dev") || strings.Contains(out, "dev-nat, ") ||
		!strings.Contains(out, `[driver.hyperv] network = "dev"   (or --network dev)`) ||
		!strings.Contains(out, "answering, protocol 3") || ps.count("New-VMSwitch") != 0 {
		t.Errorf("adopt: %v\n%s", err, out)
	}
	_, err = run(d, map[string]string{"network": "dev", "host-ip": "192.168.240.9"})
	if msg, _ := fixable(t, err); msg != "the NAT dev-nat has the host address "+
		"192.168.240.1, not --host-ip 192.168.240.9" {
		t.Errorf("another host address: %s", msg)
	}
	ps.rules = nil
	ps.on("SWITCHES=", "NAT=other-nat|10.0.0.0/24\nSWITCHES=0\nDONE\n")
	_, err = run(d, map[string]string{"network": "dev"})
	if msg, _ := fixable(t, err); !strings.Contains(msg, "this host already has the NAT "+
		"other-nat; a host has one NAT in practice") || ps.count("New-VMSwitch") != 0 {
		t.Errorf("another NAT: %s", msg)
	}
	ps.rules = nil
	made := false
	d.ps = func(c context.Context, step string, limit time.Duration, s string,
		v psValues) (string, error) {
		_, _ = ps.run(c, step, limit, s, v)
		switch {
		case strings.Contains(s, "New-VMSwitch"):
			made = true
			return "DONE\n", nil
		case made:
			return there, nil
		}
		return "SWITCHES=0\nDONE\n", nil
	}
	d.link = &fakeService{dialErr: errors.New("x"), pidErr: errNotRegistered}
	out, err = run(d, map[string]string{"network": "dev"})
	if err != nil || !strings.Contains(out, "[made]") ||
		!strings.Contains(out, "is not installed") {
		t.Errorf("make: %v\n%s", err, out)
	}
}

func TestImageSource(t *testing.T) {
	base := ImageStatus{Base: `C:\b.vhdx`, BaseURL: "https://example.test/b"}
	cases := []struct {
		o        sourceOptions
		st       ImageStatus
		src      string
		fetch    bool
		tolerant bool
	}{
		{sourceOptions{source: "s", windowsImage: "c"}, base, "s", true, false},
		{sourceOptions{windowsImage: "c"}, ImageStatus{}, "c", true, false},
		{sourceOptions{}, ImageStatus{}, "", true, false},
		{sourceOptions{windowsImage: "c"}, base, "c", true, true},
		{sourceOptions{windowsImage: base.BaseURL, update: "reuse"}, base, "", false, false},
		{sourceOptions{}, base, base.BaseURL, true, true},
		{sourceOptions{update: "reuse"}, base, "", false, false},
		{sourceOptions{}, ImageStatus{Base: `C:\b.vhdx`}, "", false, false},
	}
	for i, c := range cases {
		src, fetch, tolerant := imageSource(c.o, c.st)
		if src != c.src || fetch != c.fetch || tolerant != c.tolerant {
			t.Errorf("case %d: %q %v %v", i, src, fetch, tolerant)
		}
	}
	d := testDriver(t)
	_, err := d.Prepare(context.Background(), &drivercmd.PrepareRequest{OS: "linux"})
	if msg, fix := fixable(t, err); msg != "the hyperv driver prepares no linux image" ||
		fix != "ask for the os windows" {
		t.Errorf("--os linux: %s / %s", msg, fix)
	}
}

// TestSourceRules holds three rules of the package's source: PowerShell
// and every other child is started with a context; the driver reads no
// environment variable; and nothing but the one status query names the
// earlier service.
func TestSourceRules(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	getenv := regexp.MustCompile(`os\.(Getenv|LookupEnv)\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		if strings.Contains(src, "exec.Command(") {
			t.Errorf("%s starts a child without a context", f)
		}
		if getenv.MatchString(src) {
			t.Errorf("%s reads an environment variable", f)
		}
		for _, name := range []string{"WARDEN_HYPERV_", "WARDEN_RELAY_BOOT_VHDX"} {
			if strings.Contains(src, name) {
				t.Errorf("%s names the variable %s", f, name)
			}
		}
		if strings.Contains(src, "WardenHyperV") && f != "service_windows.go" &&
			f != "service.go" && f != "doctor.go" {
			t.Errorf("%s names the earlier service", f)
		}
	}
}
