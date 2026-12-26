package hyperv

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// serialPort plays the relay VM's serial port: it is not there until the VM
// is started, and its reader sees its end once the VM is off.
type serialPort struct {
	*fakeProv
	mu   sync.Mutex
	r    *io.PipeReader
	w    *io.PipeWriter
	pipe string
	// say is what the VM writes as it starts; states is what its state reads,
	// the last one for good, "Running" with none.
	say    []string
	states []string
}

func (p *serialPort) CreateRelayVM(_ context.Context, spec RelayVMSpec) error {
	p.mu.Lock()
	p.r, p.w = io.Pipe()
	p.pipe = spec.COMPipePath
	w := p.w
	p.mu.Unlock()
	for _, s := range p.say {
		_, _ = io.WriteString(w, s)
	}
	return nil
}

func (p *serialPort) VMState(_ context.Context, vm string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !strings.HasPrefix(vm, relayVMPrefix) || len(p.states) == 0 {
		return "Running", nil
	}
	state := p.states[0]
	if len(p.states) > 1 {
		p.states = p.states[1:]
	}
	if state != "Running" {
		_ = p.w.Close()
	}
	return state, nil
}

func (p *serialPort) open(_ context.Context, pipe string) (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.r == nil {
		return nil, errors.New("no such pipe")
	}
	if pipe != p.pipe {
		return nil, errors.New("another pipe: " + pipe)
	}
	return p.r, nil
}

// serialDriver is a run's driver whose relay VM has the serial port p.
func serialDriver(t *testing.T, p *serialPort) (*Driver, *driver.Start) {
	t.Helper()
	d, _, prov, start := runDriver(t)
	p.fakeProv = prov
	d.prov, d.openConsole = p, p.open
	old := vmPoll
	vmPoll = 5 * time.Millisecond
	t.Cleanup(func() { vmPoll = old })
	return d, start
}

// watchedHost is a warden whose claim ends as claim says; it records what the
// driver reports as exited.
type watchedHost struct {
	fakeHost
	claim  func(h *watchedHost) error
	exited chan string
}

func (h *watchedHost) ClaimRelay(context.Context, driver.RelayStarted) error { return h.claim(h) }
func (h *watchedHost) Exited(which driver.ExitedPart, detail string) {
	h.exited <- string(which) + ": " + detail
}

func relayLog(t *testing.T, start *driver.Start) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(start.DiagnosticsDir, "relay.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The relay VM's console is relay.log from its first line, though its pipe is
// there only once the VM runs, to what it says while it is turned off; the
// claim token is replaced, cut between two reads or not.
func TestRelayLog(t *testing.T) {
	p := &serialPort{}
	d, start := serialDriver(t, p)
	p.say = []string{"first line, " + start.ClaimToken[:20], start.ClaimToken[20:] + "\r\n"}
	removal := d.ps
	d.ps = func(ctx context.Context, step string, limit time.Duration, script string,
		v psValues) (string, error) {
		if strings.Contains(script, "Remove-One") {
			_, _ = io.WriteString(p.w, "last words\r\n")
			_ = p.w.Close()
		}
		return removal(ctx, step, limit, script, v)
	}
	if _, err := d.Run(context.Background(), start, &fakeHost{}); err != nil {
		t.Fatal(err)
	}
	if got := relayLog(t, start); got != "first line, <claim token>\r\nlast words\r\n" {
		t.Errorf("relay.log is %q", got)
	}
}

// With --keep-vms the relay VM stays on, and the reading of its console ends
// with the build all the same.
func TestRelayLogOfAKeptVM(t *testing.T) {
	p := &serialPort{say: []string{"up\n"}}
	d, start := serialDriver(t, p)
	start.Keep = true
	if _, err := d.Run(context.Background(), start, &fakeHost{}); err != nil {
		t.Fatal(err)
	}
	if got := relayLog(t, start); got != "up\n" {
		t.Errorf("relay.log is %q", got)
	}
}

// -v echoes what relay.log is given, the token replaced there too; a console
// that was never read, or not to its end, is said, and only of a VM that ran.
func TestRelayConsoleOnStandardError(t *testing.T) {
	const token = "0123456789"
	for _, tc := range []struct {
		name    string
		verbose bool
		open    func(context.Context, string) (io.ReadCloser, error)
		started bool
		want    string
	}{
		{name: "quiet", open: says("a " + token + "\n"), started: true},
		{name: "verbose", verbose: true, open: says("a " + token + "\n"), started: true,
			want: "a <claim token>\n"},
		{name: "never opened", open: refuses, started: true,
			want: "[warden] warning: the relay VM's console is not whole in <log>: denied\n"},
		{name: "never started", open: refuses},
		{name: "cut", open: func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(io.MultiReader(strings.NewReader("a\n"), broken{})), nil
		}, started: true,
			want: "[warden] warning: the relay VM's console is not whole in <log>: broken\n"},
	} {
		d := testDriver(t)
		d.Verbose, d.openConsole = tc.verbose, tc.open
		var stderr bytes.Buffer
		b := &build{id: testID, stderr: &stderr,
			start: &driver.Start{DiagnosticsDir: t.TempDir(), ClaimToken: token}}
		c, err := d.readRelayConsole(b)
		if err != nil {
			t.Fatal(err)
		}
		if tc.name != "never opened" && tc.name != "never started" {
			<-c.ended
		}
		c.close(tc.started, true, &stderr)
		if got := strings.ReplaceAll(stderr.String(), c.path, "<log>"); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func says(text string) func(context.Context, string) (io.ReadCloser, error) {
	return func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(text)), nil
	}
}

func refuses(context.Context, string) (io.ReadCloser, error) { return nil, errors.New("denied") }

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("broken") }

// A relay VM read off, or gone, before its claim is reported once, with what
// its console said last and where the whole of it is. warden then ends the
// claim, and the build is torn down.
func TestRelayStopsBeforeItsClaim(t *testing.T) {
	for name, state := range map[string]string{"off": "Off", "gone": ""} {
		t.Run(name, func(t *testing.T) {
			p := &serialPort{say: []string{"init: keys\n", "init: stopped: no lease\n"},
				states: []string{"Running", "Running", state}}
			d, start := serialDriver(t, p)
			var got string
			h := &watchedHost{exited: make(chan string, 2), claim: func(h *watchedHost) error {
				select {
				case got = <-h.exited:
				case <-time.After(20 * time.Second):
				}
				return errors.New("the relay exited before it was claimed")
			}}
			if _, err := d.Run(context.Background(), start, h); err == nil {
				t.Error("no error from a relay that was not claimed")
			}
			want := "relay: the relay VM warden-relay-" + testID + " powered off: " +
				"init: keys / init: stopped: no lease; its console is in " +
				filepath.Join(start.DiagnosticsDir, "relay.log")
			if got != want {
				t.Errorf("exited %q, want %q", got, want)
			}
			if len(h.exited) != 0 {
				t.Errorf("exited again: %q", <-h.exited)
			}
			if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
				t.Errorf("the build left %v", entries)
			}
		})
	}
}

// lateRead is a relay VM whose state is being read when the claim returns, and
// reads off only then.
type lateRead struct {
	*serialPort
	reading chan struct{}
	once    sync.Once
}

func (p *lateRead) VMState(ctx context.Context, vm string) (string, error) {
	if strings.HasPrefix(vm, relayVMPrefix) {
		p.once.Do(func() { close(p.reading) })
		<-ctx.Done()
	}
	return "Off", nil
}

// Once the claim has returned, whichever way, the relay VM's end, which the
// driver itself brings about, is not reported.
func TestNoRelayExitAfterTheClaim(t *testing.T) {
	for name, claim := range map[string]error{"claimed": nil,
		"refused": errors.New("claim refused")} {
		t.Run(name, func(t *testing.T) {
			d, start := serialDriver(t, &serialPort{})
			port, _ := d.prov.(*serialPort)
			p := &lateRead{serialPort: port, reading: make(chan struct{})}
			d.prov = p
			h := &watchedHost{exited: make(chan string, 4), claim: func(*watchedHost) error {
				<-p.reading
				return claim
			}}
			if _, err := d.Run(context.Background(), start, h); !errors.Is(err, claim) {
				t.Fatalf("%v, want %v", err, claim)
			}
			for len(h.exited) != 0 {
				if e := <-h.exited; strings.HasPrefix(e, "relay") {
					t.Errorf("exited %q", e)
				}
			}
		})
	}
}
