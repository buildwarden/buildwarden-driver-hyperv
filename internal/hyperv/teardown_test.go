package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// fakeProcs plays the system's processes for endProcessOn.
type fakeProcs struct {
	// openErr refuses the open with the rights to end; readErr the open to
	// read only.
	openErr, readErr error
	is               process
	exitedAlready    bool
	terminateErr     error
	stays            bool
	// opens, terminated and closed record what was done.
	opens      []bool
	terminated int
	closed     int
	waited     time.Duration
}

type fakeHandle struct{ f *fakeProcs }

func (f *fakeProcs) open(_ int, end bool) (procHandle, error) {
	f.opens = append(f.opens, end)
	if end && f.openErr != nil {
		return nil, f.openErr
	}
	if !end && f.readErr != nil {
		return nil, f.readErr
	}
	return fakeHandle{f}, nil
}

func (h fakeHandle) identity() (process, error) { return h.f.is, nil }
func (h fakeHandle) exited() bool               { return h.f.exitedAlready }
func (h fakeHandle) terminate() error           { h.f.terminated++; return h.f.terminateErr }
func (h fakeHandle) gone(wait time.Duration) bool {
	h.f.waited = wait
	return !h.f.stays
}
func (h fakeHandle) close() { h.f.closed++ }

// TestEndProcessTable is the three-way rule: the run's process is ended
// only when its ID, creation time and image all equal the state file's, on
// the one handle the match was read on.
func TestEndProcessTable(t *testing.T) {
	p := process{PID: 42, Created: "133800000000000000", Image: `C:\w\driver.exe`}
	other := func(change func(*process)) process {
		q := p
		change(&q)
		return q
	}
	denied := tagged{error: errors.New("access is denied"), tag: errProcDenied}
	gone := tagged{error: errors.New("the parameter is incorrect"), tag: errNoProcess}
	cases := []struct {
		name       string
		sys        *fakeProcs
		ended      bool
		err        string
		terminated int
	}{
		{"all match", &fakeProcs{is: p}, true, "", 1},
		{"another creation time", &fakeProcs{is: other(func(q *process) {
			q.Created = "1"
		})}, false, "", 0},
		{"another image", &fakeProcs{is: other(func(q *process) {
			q.Image = `C:\other.exe`
		})}, false, "", 0},
		{"not found", &fakeProcs{openErr: gone}, false, "", 0},
		{"already ended, a handle still open", &fakeProcs{is: p, exitedAlready: true},
			false, "", 0},
		{"access denied, matching", &fakeProcs{openErr: denied, is: p}, false,
			"cannot end the build's driver, process 42", 0},
		{"access denied, not matching", &fakeProcs{openErr: denied,
			is: other(func(q *process) { q.Created = "1" })}, false, "", 0},
		{"access denied to read as well", &fakeProcs{openErr: denied, readErr: denied},
			false, "could not look at process 42", 0},
		{"access denied, gone at the second open", &fakeProcs{openErr: denied,
			readErr: gone}, false, "", 0},
		{"another open failure", &fakeProcs{openErr: errors.New("x")}, false,
			"could not look at process 42", 0},
		{"cannot be ended", &fakeProcs{is: p, terminateErr: errors.New("x")}, false,
			"cannot end the build's driver, process 42", 1},
		{"ended and not gone after the wait", &fakeProcs{is: p, stays: true}, false,
			"the build's driver, process 42, was ended and is not gone after 10s", 1},
	}
	for _, c := range cases {
		ended, err := endProcessOn(c.sys, p, killWait)
		if ended != c.ended || c.sys.terminated != c.terminated {
			t.Errorf("%s: ended %v, terminated %d", c.name, ended, c.sys.terminated)
		}
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "":
			msg, fix := fixable(t, err)
			if !strings.HasPrefix(msg, c.err) || fix == "" ||
				strings.Contains(c.err, "process 42") && c.terminated == 0 && fix !=
					"run warden clean from an elevated shell, or as the user who ran "+
						"the build" {
				t.Errorf("%s: %s / %s", c.name, msg, fix)
			}
		}
		opened := 0
		for range c.sys.opens {
			opened++
		}
		if c.sys.openErr != nil && c.sys.readErr != nil {
			opened = 0
		} else if c.sys.openErr != nil {
			opened--
		}
		if c.sys.closed != opened {
			t.Errorf("%s: %d handles opened, %d closed", c.name, opened, c.sys.closed)
		}
		if c.ended && c.sys.waited != killWait {
			t.Errorf("%s: waited %s", c.name, c.sys.waited)
		}
	}
}

// budgetDriver is a driver on a clock the test moves, with the driver's own
// waits: every PowerShell start takes its whole limit, and the service
// reads each request and never answers.
func budgetDriver(t *testing.T) (*Driver, *fakeClock, *fakePS) {
	t.Helper()
	d := testDriver(t)
	clock := &fakeClock{t: time.Now()}
	d.now, d.after, d.settle, d.waits = clock.now, clock.after, settleWait, New().waits
	ps := withPS(d)
	ps.hook = func(_ string, limit time.Duration, _ string) { clock.pass(limit) }
	ps.on("Remove-One", removalOut("removed", "removed"))
	ps.on("$all -contains", removalOut("absent", "absent"))
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	d.link = &fakeService{pid: 7, answer: func(req protocol.Request) protocol.Response {
		<-never
		return answering(req)
	}}
	return d, clock, ps
}

// TestTeardownBudget: against a service that never answers, with every
// step at its limit, run's teardown and a whole reap end inside 50 s by the
// driver's clock, reporting that the wait passed; the work directory stays.
func TestTeardownBudget(t *testing.T) {
	passed := func(t *testing.T, err error, seconds int) {
		t.Helper()
		msg, fix := fixable(t, err)
		want := fmt.Sprintf("the service did not say within %d s whether the switch "+
			"warden-%s was removed; it may be serving other builds, and the switch "+
			"may remain", seconds, testID)
		if !strings.Contains(msg, want) || !strings.Contains(fix, cleanTailText) {
			t.Errorf("%s / %s\nwant %s", msg, fix, want)
		}
	}
	limits := func(ps *fakePS) string {
		var out []string
		for _, s := range ps.starts {
			out = append(out, s.limit.String())
		}
		return strings.Join(out, ",")
	}
	for _, uncertain := range []bool{false, true} {
		t.Run(fmt.Sprintf("run's teardown, a creating start cut short: %v", uncertain),
			func(t *testing.T) {
				d, clock, ps := budgetDriver(t)
				root := t.TempDir()
				dir := filepath.Join(root, workDirPrefix(testID)+"1")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				began := clock.now()
				b := &build{id: testID, start: &driver.Start{}, root: root, workDir: dir,
					stderr: io.Discard, uncertain: uncertain}
				_, err := d.teardown(b)
				// The removal start ends at second 20; the service's wait at 45,
				// or at 35 when the second read is owed, connect included.
				wantLimits, wait := "20s", 20
				if uncertain {
					wantLimits, wait = "20s,10s", 10
				}
				passed(t, err, wait)
				if took := clock.now().Sub(began); took > teardownBudget {
					t.Errorf("the teardown took %s of the driver's clock", took)
				}
				if got := limits(ps); got != wantLimits {
					t.Errorf("the starts' limits: %s, want %s", got, wantLimits)
				}
				if _, err := os.Stat(dir); err != nil {
					t.Error("the work directory was removed with the switch not known")
				}
			})
	}
	t.Run("reap", func(t *testing.T) {
		d, clock, ps := budgetDriver(t)
		d.procs.end = func(_ process, wait time.Duration) (bool, error) {
			clock.pass(wait)
			return true, nil
		}
		root := t.TempDir()
		stateFile := filepath.Join(t.TempDir(), "state.json")
		if err := drivercmd.SaveState(stateFile, state{BuildID: testID, TmpRoot: root,
			Run: process{PID: 42, Created: "1", Image: "x"}}); err != nil {
			t.Fatal(err)
		}
		req := &drivercmd.ReapRequest{BuildID: testID, StateFile: stateFile}
		req.Stderr = io.Discard
		began := clock.now()
		n, err := d.Reap(context.Background(), req)
		passed(t, err, 1)
		// The kill wait to 10, the removal start to 30, the service to 35,
		// the settle to 40, the read to 45.
		if took := clock.now().Sub(began); took != 45*time.Second {
			t.Errorf("the reap took %s of the driver's clock, want 45s", took)
		}
		if got := limits(ps); got != "20s,5s" || n != 3 {
			t.Errorf("the starts' limits: %s; removed %d", got, n)
		}
	})
}

// TestRunCancelledDuringEnsure: a context that ends while ensure_network is
// waited for closes the connection, and the build goes to its teardown,
// which asks once.
func TestRunCancelledDuringEnsure(t *testing.T) {
	d, ps, prov, start := runDriver(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	never := make(chan struct{})
	defer close(never)
	serviceOf(d).hook = func(req protocol.Request) {
		if req.Op == protocol.OpEnsureNetwork {
			cancel()
			<-never
		}
	}
	d.waits.ensure = time.Minute
	began := time.Now()
	_, err := d.Run(ctx, start, &fakeHost{})
	msg, _ := fixable(t, err)
	if !strings.Contains(msg, "the Hyper-V network service did not answer for the "+
		"network of build "+testID) || time.Since(began) > 30*time.Second {
		t.Errorf("%s (after %s)", msg, time.Since(began))
	}
	if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
		"ping,ensure_network,teardown_network" || ps.count("Remove-One") != 1 ||
		prov.createRelay.Load() != 0 {
		t.Errorf("asked %s; removal starts %d", ops, ps.count("Remove-One"))
	}
}

// TestEnsureStepFails: the fix of an ensure_network with no response says
// which step of the round trip failed. A request that could not be written
// and a connection that closed with no answer are a service to check; a
// line that came back and is not a response of protocol 3, or is longer
// than one may be, is a service of another version, with the reinstall
// fix. Each is followed by the build's one teardown_network.
func TestEnsureStepFails(t *testing.T) {
	const check = "check the service (Get-Service BuildWardenHyperVService; " +
		"Application event log), then build again"
	const reinstall = "install the warden-hyperv-service.exe that matches this " +
		"driver: from an elevated shell, warden-hyperv-service.exe uninstall, then " +
		"install with that file"
	const noAnswer = "the Hyper-V network service did not answer for the network of " +
		"build " + testID + ": "
	const notRead = "the Hyper-V network service's answer for the network of build " +
		testID + " is not one this driver reads: "
	read := func(server net.Conn) {
		_, _ = protocol.ReadLine(server, protocol.MaxRequestBytes)
	}
	for _, c := range []struct {
		name     string
		serve    func(server net.Conn)
		msg, fix string
	}{
		{"the write fails", func(net.Conn) {}, noAnswer + "write the request: ", check},
		{"no answer is read", read, noAnswer + "read the response: ", check},
		{"the answer does not decode", func(server net.Conn) {
			read(server)
			_, _ = server.Write([]byte(`{"version":3,"ok":true,"more":1}` + "\n"))
		}, notRead + "the response is not protocol 3: ", reinstall},
		{"the answer is longer than a response", func(server net.Conn) {
			read(server)
			_, _ = server.Write(bytes.Repeat([]byte("a"), protocol.MaxResponseBytes+1))
		}, notRead + "read the response: ", reinstall},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, ps, prov, start := runDriver(t)
			// The build's first request is its ping, its second ensure_network.
			serviceOf(d).serve = func(dial int, server net.Conn) bool {
				if dial == 2 {
					c.serve(server)
				}
				return dial == 2
			}
			_, err := d.Run(context.Background(), start, &fakeHost{})
			msg, fix := fixable(t, err)
			if !strings.HasPrefix(msg, c.msg) || fix != c.fix {
				t.Errorf("%s\n    -> %s", msg, fix)
			}
			if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
				"ping,teardown_network" || ps.count("Remove-One") != 1 ||
				prov.createRelay.Load() != 0 {
				t.Errorf("asked %s; removal starts %d", ops, ps.count("Remove-One"))
			}
		})
	}
}

// TestReapCases: a reap of a build that ended cleanly still makes the
// removal start, the one request, the settle and the second read; the
// switch is counted only when the service removed it; with no service the
// VMs are still removed, and the reap then fails saying it could not look.
func TestReapCases(t *testing.T) {
	setup := func(t *testing.T) (*Driver, *fakePS, *fakeClock, *drivercmd.ReapRequest, string) {
		d := testDriver(t)
		clock := &fakeClock{t: time.Now()}
		d.now, d.settle = clock.now, settleWait
		// The settle is passed on the test's clock; the service's waits are real.
		d.after = func(w time.Duration) <-chan time.Time {
			if w <= settleWait {
				return clock.after(w)
			}
			return time.After(w)
		}
		d.waits = New().waits
		ps := withPS(d)
		ps.on("Remove-One", removalOut("removed", "removed"))
		ps.on("$all -contains", removalOut("absent", "absent"))
		root := t.TempDir()
		dir := filepath.Join(root, workDirPrefix(testID)+"1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stateFile := filepath.Join(t.TempDir(), "state.json")
		if err := drivercmd.SaveState(stateFile, state{BuildID: testID, TmpRoot: root,
			Run: process{PID: 42, Created: "1", Image: "x"}}); err != nil {
			t.Fatal(err)
		}
		req := &drivercmd.ReapRequest{BuildID: testID, StateFile: stateFile}
		req.Stderr = io.Discard
		return d, ps, clock, req, dir
	}
	t.Run("a build that ended cleanly", func(t *testing.T) {
		d, ps, clock, req, _ := setup(t)
		ps.rules = nil
		ps.on("Remove-One", removalOut("absent", "absent"))
		ps.on("$all -contains", removalOut("absent", "absent"))
		d.link = &fakeService{answer: teardownAnswer(protocol.Response{
			Version: protocol.Version, OK: true, Teardown: &protocol.Teardown{
				BuildSwitch: "warden-" + testID, Result: protocol.ResultAbsent}})}
		n, err := d.Reap(context.Background(), req)
		// Only the work directory was there.
		if n != 1 || err != nil {
			t.Fatalf("reap: %d, %v", n, err)
		}
		if ps.count("Remove-One") != 1 || ps.count("$all -contains") != 1 ||
			strings.Join(serviceOf(d).ops(), ",") != "teardown_network" {
			t.Errorf("starts %d and %d, asked %v", ps.count("Remove-One"),
				ps.count("$all -contains"), serviceOf(d).ops())
		}
		if len(clock.log) != 1 || clock.log[0] <= 0 || clock.log[0] > settleWait {
			t.Errorf("the settle: %v, want one wait of at most %s", clock.log, settleWait)
		}
		if ps.starts[0].limit != removalLimit || ps.starts[1].limit != reapReadLimit {
			t.Errorf("limits %+v", ps.starts)
		}
	})
	t.Run("the switch removed, and absent", func(t *testing.T) {
		d, _, _, req, _ := setup(t)
		n, err := d.Reap(context.Background(), req)
		if n != 4 || err != nil { // two VMs, the switch, the directory
			t.Errorf("removed: %d, %v", n, err)
		}
		d, _, _, req, _ = setup(t)
		d.link = &fakeService{answer: teardownAnswer(protocol.Response{
			Version: protocol.Version, OK: true, Teardown: &protocol.Teardown{
				BuildSwitch: "warden-" + testID, Result: protocol.ResultAbsent}})}
		n, err = d.Reap(context.Background(), req)
		if n != 3 || err != nil {
			t.Errorf("absent: %d, %v", n, err)
		}
	})
	t.Run("no service", func(t *testing.T) {
		d, ps, _, req, dir := setup(t)
		d.link = &fakeService{dialErr: errors.New("x")}
		n, err := d.Reap(context.Background(), req)
		msg, fix := fixable(t, err)
		if n != 2 || msg != "could not look for the switch warden-"+testID+
			": BuildWardenHyperVService is installed but not running" ||
			fix != "from an elevated shell: Start-Service BuildWardenHyperVService, "+
				"then "+cleanTailText {
			t.Errorf("removed %d: %s / %s", n, msg, fix)
		}
		if ps.count("Remove-One") != 1 || ps.count("$all -contains") != 1 {
			t.Error("with no service the VMs were not removed and read back")
		}
		if _, err := os.Stat(dir); err != nil {
			t.Error("the work directory was removed with the switch not looked for")
		}
	})
}

// cleanHost is a driver for clean on a host whose VM listing is vms, with
// work directories for dirs under the tmpdir it returns.
func cleanHost(t *testing.T, vms string, dirs ...string) (*Driver, *fakePS,
	*drivercmd.CleanRequest, *bytes.Buffer) {
	t.Helper()
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	d := testDriver(t)
	d.settle = 0
	ps := withPS(d)
	ps.on(listKey, vms+"DONE\n")
	root := t.TempDir()
	for _, id := range dirs {
		if err := os.MkdirAll(filepath.Join(root, workDirPrefix(id)+"1"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := &bytes.Buffer{}
	req := &drivercmd.CleanRequest{TempDir: root,
		Settings: settings{m: map[string]string{"cache-dir": filepath.Join(t.TempDir(), "cache")}}}
	req.Stderr = w
	return d, ps, req, w
}

// gone is the removal start's and the second read's output for builds
// whose every VM is in the state given.
func gone(state string, ids ...string) string {
	out := ""
	for _, id := range ids {
		out += fmt.Sprintf("VM=warden-build-%[1]s|%[2]s|\nVM=warden-relay-%[1]s|%[2]s|\n"+
			"NATSWITCH=warden-%[1]s|absent|\n", id, state)
	}
	return out + "DONE\n"
}

// TestCleanSweep: two builds are one removal start and one read-back start,
// each of clean's starts has 120 s, and each build's one teardown_network
// is waited for as the specification says.
func TestCleanSweep(t *testing.T) {
	d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\nwarden-relay-aaaaaaaa\n"+
		"warden-relay-bbbbbbbb\n", "bbbbbbbb")
	ps.on("Remove-One", gone("removed", "aaaaaaaa", "bbbbbbbb"))
	ps.on("$all -contains", gone("absent", "aaaaaaaa", "bbbbbbbb"))
	var mu sync.Mutex
	var waits []time.Duration
	d.waits = New().waits
	d.after = func(wait time.Duration) <-chan time.Time {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, wait)
		return time.After(wait)
	}
	n, err := d.Clean(context.Background(), req)
	if n != 2 || err != nil {
		t.Fatalf("clean: %d, %v\n%s", n, err, w.String())
	}
	if len(ps.starts) != 3 || ps.count("Remove-One 'warden-build-aaaaaaaa'") != 1 ||
		ps.count("Remove-One 'warden-build-bbbbbbbb'") != 1 ||
		ps.count("$all -contains") != 1 {
		t.Errorf("starts: %+v", ps.starts)
	}
	for _, s := range ps.starts {
		if s.limit != 120*time.Second {
			t.Errorf("%s has %s, want 120s", s.step, s.limit)
		}
	}
	if ops := strings.Join(serviceOf(d).ops(), ","); ops != "teardown_network,teardown_network" {
		t.Errorf("asked %s", ops)
	}
	spec := client.Wait(protocol.OpTeardownNetwork)
	if len(waits) != 2 || waits[0] != spec || waits[1] != spec || spec != 105*time.Second ||
		d.waits.connect != 5*time.Second {
		t.Errorf("the waits on the service: %v, want two of %s", waits, spec)
	}
	for _, line := range []string{"Removing the VM warden-build-aaaaaaaa",
		"Removing the switch warden-bbbbbbbb", "Removing " + req.TempDir} {
		if !strings.Contains(w.String(), line) {
			t.Errorf("no line %q in:\n%s", line, w.String())
		}
	}
}

// TestCleanCases: a build whose lock cannot be checked is reported and not
// counted; a listing that fails is the command's error; a build found by
// its VMs alone whose switch is not known says a later clean will not find
// it.
func TestCleanCases(t *testing.T) {
	ctx := context.Background()
	t.Run("a lock that cannot be checked", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "cccccccc")
		// A directory where the lock file would be cannot be opened as one.
		if err := os.MkdirAll(filepath.Join(driver.LockDir(),
			buildLockName("aaaaaaaa")+".lock"), 0o755); err != nil {
			t.Fatal(err)
		}
		ps.on("Remove-One", gone("absent", "cccccccc"))
		ps.on("$all -contains", gone("absent", "cccccccc"))
		n, err := d.Clean(ctx, req)
		msg, _ := fixable(t, err)
		if n != 1 || msg != "not cleaned: build aaaaaaaa" {
			t.Errorf("clean: %d, %s", n, msg)
		}
		if !strings.Contains(w.String(), "Not cleaned: build aaaaaaaa: its host lock "+
			"could not be checked: ") || ps.count("warden-build-aaaaaaaa'") != 0 {
			t.Errorf("the build was not reported, or was removed:\n%s", w.String())
		}
	})
	t.Run("a listing that fails", func(t *testing.T) {
		d, ps, req, _ := cleanHost(t, "", "cccccccc")
		ps.rules = []psRule{{key: listKey, err: errors.New("no Hyper-V")}}
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		if n != 0 || msg != "could not list this host's VMs: no Hyper-V" || fix == "" ||
			len(ps.scripts) != 1 || len(serviceOf(d).ops()) != 0 {
			t.Errorf("clean: %d, %s / %s; starts %d", n, msg, fix, len(ps.scripts))
		}
		if entries, _ := os.ReadDir(req.TempDir); len(entries) != 1 {
			t.Error("a work directory was removed after a listing that failed")
		}
	})
	t.Run("found by its VMs alone, the switch not known", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "cccccccc")
		ps.on("Remove-One", gone("removed", "aaaaaaaa", "cccccccc"))
		ps.on("$all -contains", gone("absent", "aaaaaaaa", "cccccccc"))
		d.link = &fakeService{dialErr: errors.New("x"), pidErr: errNotRegistered}
		n, err := d.Clean(ctx, req)
		msg, _ := fixable(t, err)
		if n != 0 || msg != "not cleaned: build aaaaaaaa, build cccccccc" {
			t.Errorf("clean: %d, %s", n, msg)
		}
		alone := "Not cleaned: build aaaaaaaa: could not look for the switch " +
			"warden-aaaaaaaa: the Hyper-V network service BuildWardenHyperVService is " +
			"not installed; every Hyper-V build asks it for its network; a later " +
			"warden clean will not find this build: remove the switch with " +
			"warden-hyperv-service.exe request teardown_network --build-id aaaaaaaa\n"
		if !strings.Contains(w.String(), alone) {
			t.Errorf("no line %q in:\n%s", alone, w.String())
		}
		for _, line := range strings.Split(w.String(), "\n") {
			if strings.Contains(line, "build cccccccc") && strings.Contains(line,
				"will not find") {
				t.Errorf("a build with a work directory says it will not be found: %s", line)
			}
		}
		if entries, _ := os.ReadDir(req.TempDir); len(entries) != 1 {
			t.Error("the work directory of a build not cleaned was removed")
		}
	})
}

// TestCleanCache: with cache: true the driver's cache directory is removed
// and counted only when no build and no prepare can be using it; for each
// reason it is kept, nothing is counted, the reason is printed and the
// command fails.
func TestCleanCache(t *testing.T) {
	ctx := context.Background()
	newCache := func(t *testing.T, req *drivercmd.CleanRequest) string {
		t.Helper()
		dir, _ := req.Settings.String("cache-dir")
		if err := os.MkdirAll(filepath.Join(dir, "images"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "images", "base.vhdx"),
			make([]byte, 3<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		req.Cache = true
		return dir
	}
	t.Run("removed", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "")
		dir := newCache(t, req)
		ps.on("DISK=", `DISK=other|C:\elsewhere\x.vhdx`+"\nDONE\n")
		n, err := d.Clean(ctx, req)
		if n != 1 || err != nil {
			t.Fatalf("clean: %d, %v", n, err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) ||
			!strings.Contains(w.String(), "Removing the cache "+dir+" (3 MB)\n") {
			t.Errorf("the cache stayed, or no line:\n%s", w.String())
		}
	})
	t.Run("no cache directory", func(t *testing.T) {
		d, _, req, _ := cleanHost(t, "")
		req.Cache = true
		if n, err := d.Clean(ctx, req); n != 0 || err != nil {
			t.Errorf("clean: %d, %v", n, err)
		}
	})
	kept := []struct {
		name   string
		break_ func(t *testing.T, ps *fakePS, req *drivercmd.CleanRequest, dir string)
		reason string
	}{
		{"a build warden names as live", func(_ *testing.T, _ *fakePS,
			req *drivercmd.CleanRequest, _ string) {
			req.KeepIDs = []string{"eeeeeeee"}
		}, "build eeeeeeee is running from it"},
		{"a held lock of a build the sweep did not list", func(t *testing.T, _ *fakePS,
			_ *drivercmd.CleanRequest, _ string) {
			unlock, err := driver.HostLock(buildLockName("ffffffff"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}, "build ffffffff is running from it"},
		{"a build lock that cannot be tried", func(t *testing.T, _ *fakePS,
			_ *drivercmd.CleanRequest, _ string) {
			if err := os.MkdirAll(filepath.Join(driver.LockDir(),
				buildLockName("ffffffff")+".lock"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "the lock hyperv-build-ffffffff could not be checked: ..."},
		{"an image prepare", func(t *testing.T, _ *fakePS, _ *drivercmd.CleanRequest,
			_ string) {
			unlock, err := driver.HostLock(prepareLockName)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}, "an image prepare is running"},
		{"a VM on a disk under it", func(_ *testing.T, ps *fakePS,
			_ *drivercmd.CleanRequest, dir string) {
			ps.on("DISK=", "DISK=warden-build-ffffffff|"+
				filepath.Join(dir, "images", "base.vhdx")+"\nDONE\n")
		}, "VM warden-build-ffffffff uses <cache>" + string(filepath.Separator) +
			filepath.Join("images", "base.vhdx")},
		{"the disks could not be read", func(_ *testing.T, ps *fakePS,
			_ *drivercmd.CleanRequest, _ string) {
			ps.rules = append(ps.rules, psRule{key: "DISK=", err: errors.New("no")})
		}, "the disks this host's VMs use could not be read: no"},
	}
	for _, c := range kept {
		t.Run("kept: "+c.name, func(t *testing.T) {
			d, ps, req, w := cleanHost(t, "")
			dir := newCache(t, req)
			c.break_(t, ps, req, dir)
			if len(ps.rules) == 1 {
				ps.on("DISK=", "DONE\n")
			}
			n, err := d.Clean(ctx, req)
			msg, fix := fixable(t, err)
			reason, whole := strings.CutSuffix(strings.ReplaceAll(c.reason, "<cache>", dir),
				"...")
			line := "Keeping the cache " + dir + ": " + reason
			if !whole {
				line += "\n"
			}
			if n != 0 || !strings.Contains(w.String(), line) ||
				!strings.HasPrefix(msg, "the cache "+dir+" was kept: "+reason) || fix == "" {
				t.Errorf("clean: %d, %s / %s\n%s", n, msg, fix, w.String())
			}
			if _, err := os.Stat(filepath.Join(dir, "images", "base.vhdx")); err != nil {
				t.Error("a kept cache lost a file")
			}
		})
	}
}

// TestCleanCacheAfterSweep: the locks of the builds a sweep cleaned are
// released before the cache is looked at, so a clean that removed a dead
// build removes the cache in the same command; a build of the sweep that
// was not cleaned no longer holds the cache by its lock either, only by a
// disk a VM of it still uses.
func TestCleanCacheAfterSweep(t *testing.T) {
	ctx := context.Background()
	newCache := func(t *testing.T, req *drivercmd.CleanRequest) string {
		t.Helper()
		dir, _ := req.Settings.String("cache-dir")
		if err := os.MkdirAll(filepath.Join(dir, "images"), 0o755); err != nil {
			t.Fatal(err)
		}
		req.Cache = true
		return dir
	}
	t.Run("a dead build cleaned", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\nwarden-relay-aaaaaaaa\n",
			"aaaaaaaa")
		dir := newCache(t, req)
		ps.on("Remove-One", gone("removed", "aaaaaaaa"))
		ps.on("$all -contains", gone("absent", "aaaaaaaa"))
		ps.on("DISK=", "DONE\n")
		n, err := d.Clean(ctx, req)
		if n != 2 || err != nil {
			t.Fatalf("clean: %d, %v\n%s", n, err, w.String())
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) ||
			strings.Contains(w.String(), "Keeping the cache") {
			t.Errorf("the cache stayed after a sweep that cleaned a build:\n%s", w.String())
		}
		// The build's lock is free once clean has returned.
		unlock, free, err := driver.TryHostLock(buildLockName("aaaaaaaa"))
		if err != nil || !free {
			t.Fatalf("the build's lock after clean: free %v, %v", free, err)
		}
		unlock()
	})
	t.Run("a build not cleaned, its VM on a disk of the cache", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "aaaaaaaa")
		dir := newCache(t, req)
		ps.on("Remove-One", strings.Replace(gone("removed", "aaaaaaaa"),
			"VM=warden-build-aaaaaaaa|removed|", "VM=warden-build-aaaaaaaa|present|no", 1))
		ps.on("$all -contains", gone("absent", "aaaaaaaa"))
		disk := filepath.Join(dir, "images", "base.vhdx")
		ps.on("DISK=", "DISK=warden-build-aaaaaaaa|"+disk+"\nDONE\n")
		n, err := d.Clean(ctx, req)
		msg, _ := fixable(t, err)
		if n != 0 || !strings.Contains(msg, "not cleaned: build aaaaaaaa") ||
			!strings.Contains(msg, "the cache "+dir+" was kept: VM warden-build-aaaaaaaa "+
				"uses "+disk) {
			t.Errorf("clean: %d, %s\n%s", n, msg, w.String())
		}
	})
	t.Run("the lock directory cannot be listed", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "")
		dir := newCache(t, req)
		ps.on("DISK=", "DONE\n")
		// A file where the lock directory would be.
		if err := os.MkdirAll(filepath.Dir(driver.LockDir()), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(driver.LockDir(), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		n, err := d.Clean(ctx, req)
		msg, _ := fixable(t, err)
		// Windows reads a file in the directory's place as a path that is
		// not there, and the prepare lock, which needs the directory, then
		// cannot be tried: the cache is kept either way. Elsewhere the
		// listing fails, and that is the reason given.
		listed := "the cache " + dir + " was kept: the builds' locks could not be listed: "
		tried := "the cache " + dir + " was kept: the lock " + prepareLockName +
			" could not be checked: "
		if n != 0 || !strings.HasPrefix(msg, listed) &&
			(runtime.GOOS != "windows" || !strings.HasPrefix(msg, tried)) {
			t.Errorf("clean: %d, %s\n%s", n, msg, w.String())
		}
		if _, err := os.Stat(dir); err != nil {
			t.Error("the cache was removed with locks that could not be looked at")
		}
	})
}

// TestCleanFixEnding: clean's error ends its fixes with "then run warden
// clean --driver hyperv again" only when a later clean finds one of the
// builds it names, and that ending stands for the clean each build's own
// fix ends with; a clean step that other steps follow stays where it is,
// and a fix that is the ending alone does not begin with "then". A build
// found by its VMs alone, whose VMs are gone and which leaves a switch, is
// not found again, and its fix ends at its own commands.
func TestCleanFixEnding(t *testing.T) {
	ctx := context.Background()
	const again = "then run warden clean --driver hyperv again"
	withNat := func(ids ...string) string {
		out := gone("removed", ids...)
		for _, id := range ids {
			out = strings.Replace(out, "NATSWITCH=warden-"+id+"|absent|",
				"NATSWITCH=warden-"+id+"|present|", 1)
		}
		return out
	}
	natFix := func(id string) string {
		return "from an elevated shell: Remove-NetNat -Name warden-" + id +
			"-nat; Remove-VMSwitch -Name warden-" + id + "-nat -Force"
	}
	t.Run("only a build no later clean finds", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n")
		ps.on("Remove-One", withNat("aaaaaaaa"))
		ps.on("$all -contains", gone("absent", "aaaaaaaa"))
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		if n != 0 || msg != "not cleaned: build aaaaaaaa" || fix != natFix("aaaaaaaa") {
			t.Errorf("clean: %d, %s / %s", n, msg, fix)
		}
		if !strings.Contains(w.String(), "; nothing else of this build remains, and a "+
			"later warden clean will not find it\n    -> "+natFix("aaaaaaaa")+"\n") {
			t.Errorf("the build's line:\n%s", w.String())
		}
	})
	t.Run("the service does not answer for a build found by its VMs alone",
		func(t *testing.T) {
			d, ps, req, _ := cleanHost(t, "warden-build-aaaaaaaa\n")
			ps.on("Remove-One", gone("removed", "aaaaaaaa"))
			ps.on("$all -contains", gone("absent", "aaaaaaaa"))
			d.link = &fakeService{dialErr: errors.New("x"), pidErr: errNotRegistered}
			_, err := d.Clean(ctx, req)
			if _, fix := fixable(t, err); strings.Contains(fix, again) ||
				!strings.HasSuffix(fix, "teardown_network --build-id aaaaaaaa") {
				t.Errorf("fix: %s", fix)
			}
		})
	t.Run("a build with a work directory beside it", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "cccccccc")
		ps.on("Remove-One", withNat("aaaaaaaa", "cccccccc"))
		ps.on("$all -contains", gone("absent", "aaaaaaaa", "cccccccc"))
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		want := natFix("aaaaaaaa") + "; " + natFix("cccccccc") + "; " + again
		if n != 0 || msg != "not cleaned: build aaaaaaaa, build cccccccc" || fix != want {
			t.Errorf("clean: %d, %s / %s", n, msg, fix)
		}
		// The build's own line keeps its own fix, which names clean.
		if !strings.Contains(w.String(), "\n    -> "+natFix("cccccccc")+
			"; then run warden clean --driver hyperv\n") {
			t.Errorf("the build's line:\n%s", w.String())
		}
	})
	// The fix of a VM that stayed begins with clean and goes on from it:
	// it stays whole and in its order, before the ending.
	const stayedOut = "VM=warden-build-aaaaaaaa|present|access denied\n" +
		"VM=warden-relay-aaaaaaaa|removed|\nNATSWITCH=warden-aaaaaaaa|absent|\n"
	const stayedFix = "run warden clean --driver hyperv; if it stays, from an " +
		"elevated shell: Remove-VM -Name warden-build-aaaaaaaa -Force"
	t.Run("a VM that stayed", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "aaaaaaaa")
		ps.on("Remove-One", stayedOut+"DONE\n")
		ps.on("$all -contains", "VM=warden-build-aaaaaaaa|present|\n"+
			"VM=warden-relay-aaaaaaaa|absent|\nDONE\n")
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		if n != 0 || msg != "not cleaned: build aaaaaaaa" || fix != stayedFix+"; "+again {
			t.Errorf("clean: %d, %s / %s", n, msg, fix)
		}
		if !strings.Contains(w.String(), "\n    -> "+stayedFix+"\n") {
			t.Errorf("the build's line:\n%s", w.String())
		}
	})
	t.Run("a build whose only fix is clean", func(t *testing.T) {
		d, ps, req, w := cleanHost(t, "warden-build-aaaaaaaa\n", "aaaaaaaa")
		ps.on("Remove-One", gone("removed", "aaaaaaaa"))
		ps.on("$all -contains", gone("present", "aaaaaaaa"))
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		if n != 0 || msg != "not cleaned: build aaaaaaaa" ||
			fix != "run warden clean --driver hyperv again" {
			t.Errorf("clean: %d, %s / %s", n, msg, fix)
		}
		if !strings.Contains(w.String(), "\n    -> run warden clean --driver hyperv "+
			"again; run warden clean --driver hyperv again\n") {
			t.Errorf("the build's line:\n%s", w.String())
		}
	})
	t.Run("several builds with mixed fixes", func(t *testing.T) {
		// aaaaaaaa's VM stayed, bbbbbbbb's VMs appeared after the removal,
		// cccccccc leaves a switch warden-cccccccc-nat, and dddddddd, found
		// by its VMs alone, leaves one too.
		d, ps, req, _ := cleanHost(t, "warden-build-aaaaaaaa\nwarden-build-bbbbbbbb\n"+
			"warden-build-dddddddd\n", "aaaaaaaa", "bbbbbbbb", "cccccccc")
		ps.on("Remove-One", stayedOut+strings.TrimSuffix(gone("removed", "bbbbbbbb"),
			"DONE\n")+withNat("cccccccc", "dddddddd"))
		ps.on("$all -contains", "VM=warden-build-aaaaaaaa|present|\n"+
			"VM=warden-relay-aaaaaaaa|absent|\n"+strings.TrimSuffix(gone("present",
			"bbbbbbbb"), "DONE\n")+gone("absent", "cccccccc", "dddddddd"))
		n, err := d.Clean(ctx, req)
		msg, fix := fixable(t, err)
		want := stayedFix + "; " + natFix("cccccccc") + "; " + natFix("dddddddd") +
			"; " + again
		if n != 0 || msg != "not cleaned: build aaaaaaaa, build bbbbbbbb, build "+
			"cccccccc, build dddddddd" || fix != want {
			t.Errorf("clean: %d, %s / %s", n, msg, fix)
		}
	})
	t.Run("a build whose lock could not be checked", func(t *testing.T) {
		d, _, req, _ := cleanHost(t, "warden-build-aaaaaaaa\n")
		if err := os.MkdirAll(filepath.Join(driver.LockDir(),
			buildLockName("aaaaaaaa")+".lock"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := d.Clean(ctx, req)
		if msg, fix := fixable(t, err); msg != "not cleaned: build aaaaaaaa" ||
			fix != "run warden clean --driver hyperv again" {
			t.Errorf("%s / %s", msg, fix)
		}
	})
}

// TestRemovalNotKnown: a VM or a switch warden-<id>-nat the removal start
// could not read is not known, which is stayed: the build keeps its work
// directory and the outcome names the object with the host's text. A start
// that printed no line for the switch did not read it.
func TestRemovalNotKnown(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, out string) (*removal, string) {
		t.Helper()
		d := testDriver(t)
		withPS(d).on("Remove-One", out)
		root := t.TempDir()
		dir := filepath.Join(root, workDirPrefix(testID)+"1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		r := d.removeBuilds(ctx, []string{testID}, removeOpts{w: io.Discard, root: root})[testID]
		if _, err := os.Stat(dir); err != nil {
			t.Error("the work directory was removed with an object not known")
		}
		msg, _ := fixable(t, r.err())
		return r, msg
	}
	vms := "VM=warden-build-" + testID + "|removed|\nVM=warden-relay-" + testID
	_, msg := run(t, vms+"|unknown|Hyper-V was unable to find| a service\n"+
		"NATSWITCH=warden-"+testID+"|absent|\nDONE\n")
	if msg != "could not look for the VM warden-relay-"+testID+": Hyper-V was unable to "+
		"find| a service" {
		t.Errorf("a VM not known: %s", msg)
	}
	r, msg := run(t, vms+"|removed|\nNATSWITCH=warden-"+testID+"|unknown|access denied\n"+
		"DONE\n")
	if msg != "could not look for the switch warden-"+testID+"-nat, which an earlier "+
		"build may have left: access denied" {
		t.Errorf("a switch not known: %s", msg)
	}
	if _, fix := fixable(t, r.nat); fix != "see whether it is there (Get-VMSwitch -Name "+
		"warden-"+testID+"-nat); if it is, from an elevated shell: Remove-NetNat -Name "+
		"warden-"+testID+"-nat; Remove-VMSwitch -Name warden-"+testID+"-nat -Force; "+
		"then run warden clean --driver hyperv" {
		t.Errorf("its fix: %s", fix)
	}
	if _, msg = run(t, vms+"|removed|\nDONE\n"); !strings.Contains(msg, "could not look "+
		"for the switch warden-"+testID+"-nat") ||
		!strings.Contains(msg, "the removal did not report on it") {
		t.Errorf("no line for the switch: %s", msg)
	}
}
