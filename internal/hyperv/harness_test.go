package hyperv

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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
}

type psRule struct {
	key string
	out string
	err error
}

func (f *fakePS) on(key, out string) { f.rules = append(f.rules, psRule{key: key, out: out}) }

func (f *fakePS) run(_ context.Context, _ string, _ time.Duration,
	script string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts = append(f.scripts, script)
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
}

func (f *fakeService) Dial(context.Context) (net.Conn, error) {
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	client, server := net.Pipe()
	go func() {
		defer func() { _ = server.Close() }()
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

// noRelay is a relay source with no disk.
type noRelay struct{}

func (noRelay) Relay(context.Context) (*relaysource.Relay, error) {
	return nil, relaysource.ErrNotFound
}

// testDriver is a Driver on a host that plays along: a member of Hyper-V
// Administrators, a service that answers, no PowerShell rule, no relay
// disk, a fixed executor, and no settle.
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
		link:         &fakeService{answer: answering, pid: 7},
		token:        func() tokenInfo { return tokenInfo{HyperVAdmin: true, Scope: "limited"} },
		relay:        noRelay{},
		relayDir:     `C:\tools\warden`,
		executor:     func() ([]byte, error) { return []byte("executor"), nil },
		userCacheDir: func() (string, error) { return t.TempDir(), nil },
		now:          time.Now,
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
