package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// fakeHost is the in-memory host. It records every call, and fails the
// test on a name or an Id that is not of the forms the service may hand
// the host: a build switch's name, the service's NAT, a durable network's
// NAT, a GUID, or the service's address constants.
type fakeHost struct {
	t *testing.T

	mu       sync.Mutex
	switches []Switch
	nats     []NAT
	addrs    map[string][]string
	attached map[string]int
	calls    []string
	seq      int

	// fail makes the named call return its error and change nothing.
	fail map[string]error
	// gate makes the named call wait for the channel, or for its context.
	gate map[string]chan struct{}
	// entered receives the name of each gated call as it starts to wait.
	entered chan string
	// address is what AddHostAddress stores instead of what it is given.
	address string
	// createdType is the type a created Private switch reads back as.
	createdType string
	// failCreate makes CreateSwitch fail for that one name.
	failCreate    string
	failCreateErr error
}

func newFake(t *testing.T) *fakeHost {
	return &fakeHost{t: t, addrs: map[string][]string{}, attached: map[string]int{},
		fail: map[string]error{}, gate: map[string]chan struct{}{},
		entered: make(chan string, 64)}
}

func (f *fakeHost) id() string {
	f.seq++
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", f.seq, f.seq)
}

// add puts a switch on the host and returns its Id.
func (f *fakeHost) add(name, typ string) string {
	sw := Switch{ID: f.id(), Name: name, Type: typ}
	f.switches = append(f.switches, sw)
	return sw.ID
}

// addNAT puts a NAT with its Internal switch and host addresses on the host.
func (f *fakeHost) addNAT(name, prefix string, addrs ...string) string {
	id := f.add(name, TypeInternal)
	f.nats = append(f.nats, NAT{Name: name, Prefix: prefix})
	f.addrs[id] = addrs
	return id
}

func (f *fakeHost) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeHost) snapshot() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprint(f.switches, f.nats, f.addrs)
}

// enter records a call, checks its values and applies fail and gate.
func (f *fakeHost) enter(ctx context.Context, call string, values ...string) error {
	f.mu.Lock()
	f.calls = append(f.calls, call+" "+strings.Join(values, " "))
	for _, v := range values {
		switch {
		case protocol.ValidBuildSwitch(v), protocol.ValidNAT(v), protocol.ValidSwitchID(v),
			v == TypePrivate, v == TypeInternal, v == protocol.NATPrefix, v == protocol.HostIP:
		default:
			f.t.Errorf("%s was handed %q, which is not a value the service may pass", call, v)
		}
	}
	err, gate := f.fail[call], f.gate[call]
	f.mu.Unlock()
	if gate != nil {
		f.entered <- call
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (f *fakeHost) SwitchesNamed(ctx context.Context, name string) ([]Switch, error) {
	if err := f.enter(ctx, "SwitchesNamed", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Switch
	for _, sw := range f.switches {
		if strings.EqualFold(sw.Name, name) {
			out = append(out, sw)
		}
	}
	return out, nil
}

func (f *fakeHost) SwitchByID(ctx context.Context, id string) ([]Switch, error) {
	if err := f.enter(ctx, "SwitchByID", id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, sw := range f.switches {
		if sw.ID == id {
			return []Switch{sw}, nil
		}
	}
	return nil, nil
}

func (f *fakeHost) CountBuildSwitches(ctx context.Context) (int, error) {
	if err := f.enter(ctx, "CountBuildSwitches"); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, sw := range f.switches {
		if protocol.ValidBuildSwitch(strings.ToLower(sw.Name)) {
			n++
		}
	}
	return n, nil
}

func (f *fakeHost) NATs(ctx context.Context) ([]NAT, error) {
	if err := f.enter(ctx, "NATs"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]NAT(nil), f.nats...), nil
}

func (f *fakeHost) HostAddresses(ctx context.Context, id string) ([]string, error) {
	if err := f.enter(ctx, "HostAddresses", id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.addrs[id]...), nil
}

func (f *fakeHost) CreateSwitch(ctx context.Context, name, typ string) (Switch, error) {
	if err := f.enter(ctx, "CreateSwitch", name, typ); err != nil {
		return Switch{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == f.failCreate {
		return Switch{}, f.failCreateErr
	}
	sw := Switch{ID: f.id(), Name: name, Type: typ}
	if typ == TypePrivate && f.createdType != "" {
		sw.Type = f.createdType
	}
	f.switches = append(f.switches, sw)
	return sw, nil
}

func (f *fakeHost) AddHostAddress(
	ctx context.Context, id, address string, prefixLen int,
) error {
	if err := f.enter(ctx, "AddHostAddress", id, address); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prefixLen != 20 {
		f.t.Errorf("AddHostAddress was handed the prefix length %d", prefixLen)
	}
	if f.address != "" {
		address = f.address
	}
	f.addrs[id] = append(f.addrs[id], address)
	return nil
}

func (f *fakeHost) CreateNAT(ctx context.Context, name, prefix string) error {
	if err := f.enter(ctx, "CreateNAT", name, prefix); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nats = append(f.nats, NAT{Name: name, Prefix: prefix})
	return nil
}

func (f *fakeHost) RemoveNAT(ctx context.Context, name string) error {
	if err := f.enter(ctx, "RemoveNAT", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, n := range f.nats {
		if n.Name == name {
			f.nats = append(f.nats[:i], f.nats[i+1:]...)
			return nil
		}
	}
	return errors.New("no such NAT")
}

func (f *fakeHost) remove(id string) {
	for i, sw := range f.switches {
		if sw.ID == id {
			f.switches = append(f.switches[:i], f.switches[i+1:]...)
			delete(f.addrs, id)
			return
		}
	}
}

func (f *fakeHost) RemoveSwitch(ctx context.Context, id string) error {
	if err := f.enter(ctx, "RemoveSwitch", id); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remove(id)
	return nil
}

func (f *fakeHost) RemoveSwitchIfFree(ctx context.Context, id string) (int, error) {
	if err := f.enter(ctx, "RemoveSwitchIfFree", id); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.attached[id]; n > 0 {
		return n, nil
	}
	f.remove(id)
	return 0, nil
}

// memSink keeps the log's entries.
type memSink struct {
	mu      sync.Mutex
	entries []string
}

func (m *memSink) add(level string, id uint32, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, fmt.Sprintf("%s %d %s", level, id, text))
}

func (m *memSink) Info(id uint32, text string)    { m.add("info", id, text) }
func (m *memSink) Warning(id uint32, text string) { m.add("warning", id, text) }
func (m *memSink) Error(id uint32, text string)   { m.add("error", id, text) }

func (m *memSink) with(id uint32) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.entries {
		if strings.Contains(e, fmt.Sprintf(" %d ", id)) {
			out = append(out, e)
		}
	}
	return out
}

func testLimits() Limits {
	l := DefaultLimits()
	l.Read, l.Write = 2*time.Second, 2*time.Second
	return l
}

func newTestServer(host Host, limits Limits) (*Server, *memSink) {
	sink := &memSink{}
	return NewServer(host, "1.2.3-test", sink, limits), sink
}

// send serves one connection with line as the client's bytes and returns
// what the client read back, which is empty when the service closed the
// connection without a response.
func send(t *testing.T, s *Server, line string) string {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeConn(server)
	}()
	go func() { _, _ = client.Write([]byte(line)) }()
	got, _ := bufio.NewReader(client).ReadString('\n')
	_ = client.Close()
	<-done
	return got
}

// ask sends one request line and decodes the response, strictly.
func ask(t *testing.T, s *Server, line string) protocol.Response {
	t.Helper()
	got := send(t, s, line+"\n")
	if got == "" {
		t.Fatalf("no response to %s", line)
	}
	if len(got) > protocol.MaxResponseBytes {
		t.Fatalf("the response is %d bytes", len(got))
	}
	resp, err := protocol.DecodeResponse([]byte(strings.TrimSuffix(got, "\n")))
	if err != nil {
		t.Fatalf("response %s: %v", got, err)
	}
	return resp
}

func ensureLine(id, network string) string {
	if network == "" {
		return fmt.Sprintf(`{"version":3,"op":"ensure_network","build_id":%q}`, id)
	}
	return fmt.Sprintf(
		`{"version":3,"op":"ensure_network","build_id":%q,"network":%q}`, id, network)
}

func teardownLine(id string) string {
	return fmt.Sprintf(`{"version":3,"op":"teardown_network","build_id":%q}`, id)
}

// code is the response's error code, "" when it is ok.
func code(resp protocol.Response) string {
	if resp.Error == nil {
		return ""
	}
	return resp.Error.Code
}
