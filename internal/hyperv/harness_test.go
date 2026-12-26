package hyperv

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver/relaysource"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// fakePS plays PowerShell: the first rule whose key a script contains
// answers it. Every script is recorded.
type fakePS struct {
	mu      sync.Mutex
	rules   []psRule
	scripts []string
	// values is what each script was given to read, beside scripts.
	values []psValues
	// starts is every start's step and limit, beside scripts.
	starts []psStart
	// hook, when set, sees each start before it is answered.
	hook func(step string, limit time.Duration, script string)
}

// psStart is one recorded start.
type psStart struct {
	step  string
	limit time.Duration
}

type psRule struct {
	key string
	out string
	err error
}

func (f *fakePS) on(key, out string) { f.rules = append(f.rules, psRule{key: key, out: out}) }

func (f *fakePS) run(_ context.Context, step string, limit time.Duration,
	script string, values psValues) (string, error) {
	if f.hook != nil {
		f.hook(step, limit, script)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts = append(f.scripts, script)
	f.values = append(f.values, values)
	f.starts = append(f.starts, psStart{step: step, limit: limit})
	for _, r := range f.rules {
		if strings.Contains(script, r.key) {
			return r.out, r.err
		}
	}
	return "", errors.New("fakePS: no rule for this script")
}

// count is how many recorded scripts contain key.
func (f *fakePS) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.scripts {
		if strings.Contains(s, key) {
			n++
		}
	}
	return n
}

// listKey is in the script that lists VMs by a prefix of their names, and
// in no other.
const listKey = "$_.Name.StartsWith($prefix"

// fakeService plays the network service over an in-memory connection:
// answer decides each request's response. Every request is recorded.
type fakeService struct {
	mu       sync.Mutex
	requests []protocol.Request
	answer   func(protocol.Request) protocol.Response
	// dialErr refuses the dial; pid and pidErr are the service's state.
	dialErr error
	pid     uint32
	pidErr  error
	earlier string
	// hook, when set, sees each request before it is answered.
	hook func(protocol.Request)
	// failDialFrom, when set, refuses that dial and every later one.
	failDialFrom int
	dials        int
	// serve, when set, is given the service's end of each connection and
	// its dial's number, from 1; when it returns true it has served it.
	serve func(dial int, server net.Conn) bool
}

func (f *fakeService) Dial(context.Context) (net.Conn, error) {
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	f.mu.Lock()
	f.dials++
	refused := f.failDialFrom > 0 && f.dials >= f.failDialFrom
	dial := f.dials
	f.mu.Unlock()
	if refused {
		return nil, errors.New("the pipe did not open")
	}
	client, server := net.Pipe()
	go func() {
		defer func() { _ = server.Close() }()
		if f.serve != nil && f.serve(dial, server) {
			return
		}
		line, err := protocol.ReadLine(server, protocol.MaxRequestBytes)
		if err != nil {
			return
		}
		req, perr := protocol.DecodeRequest(line)
		if perr != nil {
			_, _ = server.Write(protocol.EncodeResponse(protocol.Fail(perr)))
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		if f.hook != nil {
			f.hook(req)
		}
		resp := f.answer(req)
		if resp.Version != protocol.Version {
			// Another protocol's answer, as that service would write it.
			line, _ := json.Marshal(resp)
			_, _ = server.Write(append(line, '\n'))
			return
		}
		_, _ = server.Write(protocol.EncodeResponse(resp))
	}()
	return client, nil
}

func (f *fakeService) PID() (uint32, error) { return f.pid, f.pidErr }
func (f *fakeService) Earlier() (string, bool) {
	return f.earlier, f.earlier != ""
}

// ops lists the operations asked, in order.
func (f *fakeService) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Op)
	}
	return out
}

// answering is a service that answers every request as a healthy one would
// on a host with no NAT but its own.
func answering(req protocol.Request) protocol.Response {
	resp := protocol.Response{Version: protocol.Version, OK: true}
	switch req.Op {
	case protocol.OpPing:
		resp.ServiceVersion = "v1.2.3"
	case protocol.OpEnsureNetwork:
		nat := protocol.ServiceNAT
		if req.HasNetwork {
			nat = protocol.NetworkNAT(req.Network)
		}
		resp.Network = &protocol.Network{
			BuildSwitch:   protocol.BuildSwitch(req.BuildID),
			BuildSwitchID: "11111111-2222-3333-4444-555555555555", NAT: nat,
			NATSwitchID: "66666666-7777-8888-9999-000000000000",
			NATPrefix:   protocol.NATPrefix, HostIP: protocol.HostIP,
			BuildSwitchCreated: true,
		}
	case protocol.OpTeardownNetwork:
		resp.Teardown = &protocol.Teardown{BuildSwitch: protocol.BuildSwitch(req.BuildID),
			Result: protocol.ResultRemoved}
	}
	return resp
}

// theRelease is a relay release that states its VM's memory, whose disk goes
// into the build's directory as relaysource.Get puts it there.
func theRelease(memoryMiB int) func(context.Context, relaysource.Request) (*relaysource.Relay,
	error) {
	return func(_ context.Context, q relaysource.Request) (*relaysource.Relay, error) {
		disk := filepath.Join(q.Dir, "relay-disk")
		if err := os.WriteFile(disk, []byte("the relay's disk"), 0o644); err != nil {
			return nil, err
		}
		return &relaysource.Relay{Origin: q.Source, Version: "9", Entry: relayEntry,
			MemoryMiB: memoryMiB, Files: map[relaysource.RelayRole]relaysource.RelayFile{
				relaysource.RelayDisk: {Path: disk}}}, nil
	}
}

// testDriver is a Driver on a host that plays along: a member of Hyper-V
// Administrators, a service that answers, no PowerShell rule, a relay
// release, a silent console, a fixed executor, and no settle.
func testDriver(t *testing.T) *Driver {
	t.Helper()
	ps := &fakePS{}
	return &Driver{
		ps:   ps.run,
		prov: psProvisioner{ps: ps.run},
		procs: processes{
			self: func() (process, error) {
				return process{PID: 42, Created: "1", Image: `C:\d.exe`}, nil
			},
			end: func(process, time.Duration) (bool, error) { return false, nil },
		},
		link:     &fakeService{answer: answering, pid: 7},
		token:    func() tokenInfo { return tokenInfo{HyperVAdmin: true, Scope: "limited"} },
		getRelay: theRelease(512),
		limits:   func() (hostLimits, error) { return hostLimits{cpus: 32, memoryMiB: 65536}, nil },
		openConsole: func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("")), nil
		},
		executor:     func() ([]byte, error) { return []byte("executor"), nil },
		userCacheDir: func() (string, error) { return t.TempDir(), nil },
		now:          time.Now,
		after:        time.After,
		waits: waits{connect: time.Second, ping: time.Second, ensure: time.Second,
			teardown: time.Second},
	}
}

// psOf and serviceOf reach a test driver's fakes.
func serviceOf(d *Driver) *fakeService {
	f, _ := d.link.(*fakeService)
	return f
}

// withPS gives the driver a new fake PowerShell and returns it.
func withPS(d *Driver) *fakePS {
	ps := &fakePS{}
	d.ps, d.prov = ps.run, psProvisioner{ps: ps.run}
	return ps
}

// eventLog is an ordered record several fakes share.
type eventLog struct {
	mu   sync.Mutex
	list []string
}

func (e *eventLog) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

// index is the place of the first event that contains s, or -1.
func (e *eventLog) index(s string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, ev := range e.list {
		if strings.Contains(ev, s) {
			return i
		}
	}
	return -1
}

// fakeClock is a clock a test moves: after passes the wait at once.
type fakeClock struct {
	mu  sync.Mutex
	t   time.Time
	log []time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// after records the wait, passes it and fires.
func (c *fakeClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.log = append(c.log, d)
	t := c.t
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- t
	return ch
}
