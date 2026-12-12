package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Limits are the service's time limits and its bound on connections.
type Limits struct {
	// Read is how long a connection has to send its request.
	Read time.Duration
	// Write is how long the client has to take the response.
	Write time.Duration
	// Ensure and Teardown bound an operation, its turn at the lock included.
	Ensure   time.Duration
	Teardown time.Duration
	// Rollback bounds a rollback, outside the operation's limit.
	Rollback time.Duration
	// Stop is how long a stop waits for a request in progress.
	Stop time.Duration
	// Connections is how many connections are served at once.
	Connections int
}

// DefaultLimits are the limits the service runs with.
func DefaultLimits() Limits {
	return Limits{
		Read: 5 * time.Second, Write: 5 * time.Second,
		Ensure: protocol.EnsureLimit, Teardown: protocol.TeardownLimit,
		Rollback: 30 * time.Second, Stop: 30 * time.Second, Connections: 16,
	}
}

// Server serves protocol 3 over a listener's connections, one request and
// one response each.
type Server struct {
	host    Host
	version string
	limits  Limits
	journal *journal
	now     func() time.Time

	// lock is held by the one ensure_network or teardown_network in
	// progress: finding no NAT and creating one are two steps.
	lock chan struct{}
	// work ends when a stop's wait is over: it stops a host command and
	// its rollback where they stand.
	work     context.Context
	stopWork context.CancelFunc
	conns    sync.WaitGroup
}

// NewServer returns a server over host that answers a ping with version
// and logs to sink.
func NewServer(host Host, version string, sink Sink, limits Limits) *Server {
	work, stopWork := context.WithCancel(context.Background())
	return &Server{
		host: host, version: version, limits: limits,
		journal: newJournal(sink, time.Now), now: time.Now,
		lock: make(chan struct{}, 1), work: work, stopWork: stopWork,
	}
}

// Serve accepts connections from l until ctx ends, which is the service's
// stop: it then accepts no more, waits up to the stop limit for the
// requests in progress, and ends what still runs. When Accept fails while
// the service runs, Serve ends the same way and returns that error, so
// that the service stops and is not left running with no listener. pipe
// names the listener in the log.
func (s *Server) Serve(ctx context.Context, l net.Listener, pipe string) error {
	s.journal.info(EventStarted, fmt.Sprintf(
		"started: version %s, protocol %d, pipe %s", s.version, protocol.Version, pipe))
	// serving ends at the stop or when the accept loop ends, whichever is
	// first: it closes the listener and ends the tick.
	serving, done := context.WithCancel(ctx)
	defer done()
	go func() {
		<-serving.Done()
		_ = l.Close() // unblocks Accept
	}()
	stopTick := s.tick(serving)
	slots := make(chan struct{}, s.limits.Connections)
	var acceptErr error
accepting:
	for {
		// The wait for a free slot ends at the stop too: with every slot
		// busy Serve is here, not in Accept.
		select {
		case slots <- struct{}{}:
		case <-serving.Done():
			break accepting
		}
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() == nil {
				acceptErr = fmt.Errorf("accept on %s: %w", pipe, err)
				s.journal.sink.Error(EventListenFailed, LogText(acceptErr.Error()))
			}
			break accepting
		}
		s.conns.Add(1)
		go func() {
			defer s.conns.Done()
			defer func() { <-slots }()
			s.ServeConn(conn)
		}()
	}
	done()
	s.finish()
	<-stopTick
	s.journal.roll(true)
	s.journal.info(EventStopped, "stopped")
	return acceptErr
}

// tick writes the minute's counted entries while the service runs.
func (s *Server) tick(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.journal.roll(false)
			}
		}
	}()
	return done
}

// finish waits for the requests in progress, up to the stop limit, then
// ends the work of those that remain and waits for them to return.
func (s *Server) finish() {
	idle := make(chan struct{})
	go func() {
		s.conns.Wait()
		close(idle)
	}()
	select {
	case <-idle:
	case <-time.After(s.limits.Stop):
	}
	s.stopWork()
	<-idle
}

// ServeConn serves one connection and closes it: it reads one request
// line, answers it, and reads nothing more of what the client sends.
func (s *Server) ServeConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(s.now().Add(s.limits.Read))
	line, err := protocol.ReadLine(conn, protocol.MaxRequestBytes)
	if errors.Is(err, protocol.ErrTooLarge) {
		s.refuse(conn, protocol.Errorf(protocol.CodeRequestTooLarge, "",
			"the request is larger than %d bytes", protocol.MaxRequestBytes))
		return
	}
	if err != nil {
		// No complete line in time: closed without a response.
		s.journal.refusal(protocol.CodeBadRequest)
		return
	}
	req, refusal := protocol.DecodeRequest(line)
	if refusal != nil {
		s.refuse(conn, refusal)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if req.Op == protocol.OpPing {
		s.write(conn, protocol.Response{OK: true, ServiceVersion: s.version})
		return
	}
	if resp, respond := s.operate(req, watch(conn)); respond {
		s.write(conn, resp)
	}
}

// watch reports, by closing the channel, that the client has gone. After
// its request a client sends nothing, so a byte or an end read here says
// only that, and the byte is thrown away, never read as a request.
func watch(conn net.Conn) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		var one [1]byte
		_, _ = conn.Read(one[:]) //nolint:errcheck // any return means the client left
		close(gone)
	}()
	return gone
}

func (s *Server) refuse(conn net.Conn, refusal *protocol.Error) {
	s.journal.refusal(refusal.Code)
	s.write(conn, protocol.Fail(refusal))
}

func (s *Server) write(conn net.Conn, resp protocol.Response) {
	_ = conn.SetWriteDeadline(s.now().Add(s.limits.Write))
	_, _ = conn.Write(protocol.EncodeResponse(resp)) //nolint:errcheck // the client left
}

// operate runs ensure_network or teardown_network, one at a time across
// the service, and returns its response with the lock already released.
// respond is false when there is no one to answer or the service stopped:
// the connection is then closed without a response.
func (s *Server) operate(
	req protocol.Request, gone <-chan struct{},
) (resp protocol.Response, respond bool) {
	limit := s.limits.Ensure
	if req.Op == protocol.OpTeardownNetwork {
		limit = s.limits.Teardown
	}
	start := s.now()
	rec := &record{op: req.Op, buildID: req.BuildID}
	r := &run{host: s.host, limit: limit, rec: rec}
	ctx, cancel := context.WithTimeout(s.work, limit)
	defer cancel()

	var refusal *protocol.Error
	select {
	case s.lock <- struct{}{}:
		select {
		case <-gone:
			<-s.lock
			s.journal.operation(EventDropped, fmt.Sprintf(
				"%s for build %s was dropped: its client left before its turn",
				rec.op, rec.buildID))
			return resp, false
		default:
		}
		resp, refusal = s.locked(ctx, r, req)
		<-s.lock
	case <-ctx.Done():
		refusal = r.fail("the wait for the request before this one", ctx.Err())
	}
	if refusal == errStopped {
		s.journal.warning(EventEnded, fmt.Sprintf(
			"%s for build %s was ended by the service's stop; begun: %s; made: %s",
			rec.op, rec.buildID, list(rec.began), list(rec.made)))
		return resp, false
	}
	s.journal.operation(EventOperation, rec.entry(refusal, s.now().Sub(start)))
	resp.OK, resp.Error = refusal == nil, refusal
	return resp, true
}

// locked is the operation itself, run while the lock is held.
func (s *Server) locked(
	ctx context.Context, r *run, req protocol.Request,
) (resp protocol.Response, refusal *protocol.Error) {
	if req.Op == protocol.OpTeardownNetwork {
		resp.Teardown, refusal = r.teardown(ctx, req.BuildID)
		return resp, refusal
	}
	c := &created{}
	resp.Network, refusal = r.ensure(ctx, req.BuildID, req.Network, c)
	if refusal == nil || refusal == errStopped || !c.any() {
		return resp, refusal
	}
	rollback, cancel := context.WithTimeout(s.work, s.limits.Rollback)
	defer cancel()
	remains, fixes, stopped := r.rollback(rollback, c, req.BuildID)
	if stopped {
		return resp, errStopped
	}
	return resp, withRemains(refusal, remains, fixes)
}
