package service

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

const short = 60 * time.Millisecond

// An operation whose host command is still running at its limit answers
// timeout, its rollback is bounded, and the lock is then free. The
// rollback's time ends while it removes the service's switch: the message
// names that switch and the build switch, which the rollback did not reach.
func TestOperationTimesOut(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.gate["CreateNAT"] = make(chan struct{})
	host.gate["RemoveSwitch"] = make(chan struct{}) // the rollback blocks too
	limits := testLimits()
	limits.Ensure, limits.Rollback = short, short
	s, sink := newTestServer(host, limits)

	resp := ask(t, s, ensureLine(buildA, ""))
	if code(resp) != protocol.CodeTimeout || resp.Error.Fix != timeoutFix {
		t.Fatalf("got %+v", resp.Error)
	}
	want := "create the NAT buildwarden-hyperv-service-nat did not finish in 0.06 s; " +
		"the host's state is not known; still on the host: " +
		"the switch buildwarden-hyperv-service-nat, the switch warden-" + buildA
	if resp.Error.Message != want {
		t.Errorf("the message is %q", resp.Error.Message)
	}
	if got := sink.with(EventOperation); len(got) != 1 || !strings.Contains(got[0],
		"the switch buildwarden-hyperv-service-nat, the switch warden-"+buildA) {
		t.Errorf("the log has %v", sink.entries)
	}
	select {
	case s.lock <- struct{}{}:
	default:
		t.Error("the lock is still held after the response")
	}
}

// A rollback whose time ends at its first removal names everything the
// request created, each with the command that removes it.
func TestRollbackOutOfTimeNamesEverything(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	// The read after every creation fails.
	host.failRead[2] = &StepError{Step: StepAddresses, Err: errors.New("the read failed")}
	host.gate["RemoveNAT"] = make(chan struct{})
	limits := testLimits()
	limits.Rollback = short
	s, _ := newTestServer(host, limits)

	resp := ask(t, s, ensureLine(buildA, ""))
	const nat = "buildwarden-hyperv-service-nat"
	want := "read the host addresses of " + nat + ": the read failed; still on the host: " +
		"the NAT " + nat + ", the switch " + nat + ", the switch warden-" + buildA
	if code(resp) != protocol.CodeHostFailed || resp.Error.Message != want {
		t.Errorf("got %+v", resp.Error)
	}
	fix := "remove what remains: " + removeNAT + "; " + removeSwitch + "; " +
		teardownByHand + buildA
	if resp.Error.Fix != fix {
		t.Errorf("the fix is %q", resp.Error.Fix)
	}
	if host.called("RemoveSwitch") != 0 {
		t.Errorf("a removal was started after the rollback's time: %v", host.calls)
	}
}

// The wait for the lock counts against the limit.
func TestWaitForTheLockCounts(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	limits := testLimits()
	limits.Teardown = short
	s, _ := newTestServer(host, limits)
	s.lock <- struct{}{}
	resp := ask(t, s, teardownLine(buildA))
	if code(resp) != protocol.CodeTimeout || len(host.calls) != 0 {
		t.Errorf("got %+v, host calls %v", resp.Error, host.calls)
	}
}

// The lock is released before the response is written: a client that
// never reads its response does not hold the next request, and its
// connection is closed when the time to write is over.
func TestLockIsFreeBeforeTheWrite(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	limits := testLimits()
	limits.Write = 4 * short
	s, _ := newTestServer(host, limits)

	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		s.ServeConn(server)
	}()
	if _, err := client.Write([]byte(ensureLine(buildA, "") + "\n")); err != nil {
		t.Fatal(err)
	}
	// The first request's response is unread; the second is served.
	if resp := ask(t, s, ensureLine(buildB, "")); !resp.OK {
		t.Fatalf("the second request got %+v", resp.Error)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the connection of a client that never reads stayed open")
	}
}

// A connection that sends no complete line is closed without a response
// and counted as bad_request.
func TestNoCompleteLine(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	limits := testLimits()
	limits.Read = short
	s, sink := newTestServer(host, limits)
	if got := send(t, s, `{"version":3,"op":"ensure_network"`); got != "" {
		t.Errorf("got the response %q", got)
	}
	s.journal.roll(true)
	if got := sink.with(EventRefusals); len(got) != 1 ||
		!strings.Contains(got[0], "bad_request 1") {
		t.Errorf("the log has %v", sink.entries)
	}
	if len(host.calls) != 0 {
		t.Errorf("the host was called: %v", host.calls)
	}
}

// A request whose client left while it waited for the lock makes no host
// call, and is logged.
func TestClientGoneBeforeItsTurn(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	s, sink := newTestServer(host, testLimits())
	s.lock <- struct{}{}

	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeConn(server)
	}()
	if _, err := client.Write([]byte(ensureLine(buildA, "") + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	time.Sleep(short) // the server sees the close while it waits
	<-s.lock
	<-done
	if len(host.calls) != 0 {
		t.Errorf("the host was called: %v", host.calls)
	}
	if got := sink.with(EventDropped); len(got) != 1 {
		t.Errorf("the log has %v", sink.entries)
	}
}

// memListener hands Serve the server ends of in-memory connections.
type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func newMemListener() *memListener {
	return &memListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, errors.New("the listener is closed")
	}
}

func (l *memListener) Close() error   { close(l.closed); return nil }
func (l *memListener) Addr() net.Addr { return nil }

func (l *memListener) dial() net.Conn {
	client, server := net.Pipe()
	l.conns <- server
	return client
}

// A stop during an operation ends it when the stop's wait is over: its
// host command is stopped, no rollback runs, one entry names what it had
// begun and made, and the client gets no response.
func TestStopEndsAnOperation(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.gate["CreateNAT"] = make(chan struct{})
	limits := testLimits()
	limits.Stop = short
	s, sink := newTestServer(host, limits)
	l := newMemListener()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l, "test") }()

	client := l.dial()
	defer func() { _ = client.Close() }()
	if _, err := client.Write([]byte(ensureLine(buildA, "") + "\n")); err != nil {
		t.Fatal(err)
	}
	if call := <-host.entered; call != "CreateNAT" {
		t.Fatalf("the operation waits in %s", call)
	}
	stop()
	if got, _ := bufio.NewReader(client).ReadString('\n'); got != "" {
		t.Errorf("the client got the response %q", got)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	if host.called("Remove") != 0 {
		t.Errorf("a rollback ran: %v", host.calls)
	}
	ended := sink.with(EventEnded)
	if len(ended) != 1 || !strings.Contains(ended[0], "begun: the switch warden-"+buildA+
		", the switch buildwarden-hyperv-service-nat, the NAT buildwarden-hyperv-service-nat") ||
		!strings.Contains(ended[0], "made: the switch warden-"+buildA+
			", the switch buildwarden-hyperv-service-nat") {
		t.Errorf("the log has %v", sink.entries)
	}
	if len(sink.with(EventOperation)) != 0 {
		t.Errorf("the ended operation has an operation entry: %v", sink.entries)
	}
	if len(sink.with(EventStarted)) != 1 || len(sink.with(EventStopped)) != 1 {
		t.Errorf("start and stop are not logged once each: %v", sink.entries)
	}
}

// A stop is seen while every connection slot is busy: Serve is then
// waiting for a slot, not in Accept. The operation that holds the one slot
// is ended when the stop's wait is over, long before its own limit, with
// no rollback, one entry and no response.
func TestStopWithEverySlotBusy(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.gate["CreateNAT"] = make(chan struct{})
	limits := testLimits()
	limits.Connections, limits.Stop, limits.Ensure = 1, short, time.Minute
	s, sink := newTestServer(host, limits)
	l := newMemListener()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l, "test") }()

	client := l.dial()
	defer func() { _ = client.Close() }()
	if _, err := client.Write([]byte(ensureLine(buildA, "") + "\n")); err != nil {
		t.Fatal(err)
	}
	if call := <-host.entered; call != "CreateNAT" {
		t.Fatalf("the operation waits in %s", call)
	}
	// Serve has asked for the next slot once a second connection waits
	// to be accepted beside the first.
	accepted := make(chan struct{})
	go func() {
		waiting, server := net.Pipe()
		defer func() { _, _ = waiting.Close(), server.Close() }()
		select {
		case l.conns <- server:
			close(accepted)
		case <-l.closed:
		}
	}()
	select {
	case <-accepted:
		t.Fatal("a second connection was accepted beside the first")
	case <-time.After(short):
	}
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(10 * time.Second): // far under the operation's minute
		t.Fatal("Serve did not return at the stop while every slot was busy")
	}
	if got, _ := bufio.NewReader(client).ReadString('\n'); got != "" {
		t.Errorf("the client got the response %q", got)
	}
	if host.called("Remove") != 0 {
		t.Errorf("a rollback ran: %v", host.calls)
	}
	if len(sink.with(EventEnded)) != 1 || len(sink.with(EventOperation)) != 0 {
		t.Errorf("the log has %v", sink.entries)
	}
}

// A stop waits for a request in progress that ends in time, and it is
// answered.
func TestStopWaitsForARequest(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	gate := make(chan struct{})
	host.gate["CreateNAT"] = gate
	s, _ := newTestServer(host, testLimits())
	l := newMemListener()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l, "test") }()

	client := l.dial()
	defer func() { _ = client.Close() }()
	if _, err := client.Write([]byte(ensureLine(buildA, "") + "\n")); err != nil {
		t.Fatal(err)
	}
	<-host.entered
	stop()
	close(gate)
	got, _ := bufio.NewReader(client).ReadString('\n')
	resp, err := protocol.DecodeResponse([]byte(strings.TrimSuffix(got, "\n")))
	if err != nil || !resp.OK {
		t.Errorf("got %q: %v", got, err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

// No more than the limit of connections are served at once: the next one
// waits to be accepted.
func TestConnectionsAreBounded(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	limits.Connections = 1
	s, _ := newTestServer(newFake(t), limits)
	l := newMemListener()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l, "test") }()

	first := l.dial() // sends nothing yet, and holds the one slot
	second := make(chan net.Conn)
	go func() { second <- l.dial() }()
	select {
	case <-second:
		t.Fatal("a second connection was accepted beside the first")
	case <-time.After(short):
	}
	if _, err := first.Write([]byte(`{"version":3,"op":"ping"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := bufio.NewReader(first).ReadString('\n'); !strings.Contains(got, `"ok":true`) {
		t.Errorf("got %q", got)
	}
	_ = first.Close()
	c := <-second
	_ = c.Close()
	stop()
	if err := <-served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

// failListener is a listener whose Accept fails.
type failListener struct{ closed chan struct{} }

func (l failListener) Accept() (net.Conn, error) {
	return nil, errors.New("no further instance of the pipe")
}
func (l failListener) Close() error   { close(l.closed); return nil }
func (l failListener) Addr() net.Addr { return nil }

// When Accept fails while the service runs, Serve logs the failure, closes
// the listener and returns the error with no stop asked: the service then
// stops instead of running with no listener.
func TestServeReturnsWhenAcceptFails(t *testing.T) {
	t.Parallel()
	s, sink := newTestServer(newFake(t), testLimits())
	l := failListener{closed: make(chan struct{})}
	served := make(chan error, 1)
	go func() { served <- s.Serve(context.Background(), l, "test") }()
	select {
	case err := <-served:
		const want = "accept on test: no further instance of the pipe"
		if err == nil || err.Error() != want {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after Accept failed")
	}
	select {
	case <-l.closed:
	case <-time.After(10 * time.Second):
		t.Error("the listener was not closed")
	}
	if len(sink.with(EventListenFailed)) != 1 || len(sink.with(EventStopped)) != 1 {
		t.Errorf("the log has %v", sink.entries)
	}
}
