package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// relaySidePath is the path of every request the probe sends to the host's
// listeners through its relay: anything else they receive is a stray.
const relaySidePath = "/build-link/relay-side"

// listenerBody is what a listener answers.
const listenerBody = "build-link listener"

// Received is one connection or datagram a listener got.
type Received struct {
	When   time.Time `json:"when"`
	Proto  string    `json:"proto"`
	Local  string    `json:"local"`
	Remote string    `json:"remote"`
	First  string    `json:"first"`
}

func (r Received) String() string {
	return fmt.Sprintf("%s %s from %s: %q", r.Proto, r.Local, r.Remote, r.First)
}

// Listeners listen by TCP and UDP on one port of each address, and record
// what they get. A TCP connection is answered as HTTP, so a request through
// a relay reads what answered.
type Listeners struct {
	Port  int
	mu    sync.Mutex
	got   []Received
	close []func() error
}

// Listen opens the listeners: the port is the first free one on the first
// address, and every other address takes the same.
func Listen(addrs []string) (*Listeners, error) {
	l := &Listeners{}
	for _, a := range addrs {
		tl, err := net.Listen("tcp", net.JoinHostPort(a, strconv.Itoa(l.Port)))
		if err != nil {
			_ = l.Close()
			return nil, fmt.Errorf("listening on %s: %w", a, err)
		}
		tcpAddr, _ := tl.Addr().(*net.TCPAddr)
		if tcpAddr != nil {
			l.Port = tcpAddr.Port
		}
		ul, err := net.ListenPacket("udp", net.JoinHostPort(a, strconv.Itoa(l.Port)))
		if err != nil {
			_ = tl.Close()
			_ = l.Close()
			return nil, fmt.Errorf("listening on %s by UDP: %w", a, err)
		}
		l.close = append(l.close, tl.Close, ul.Close)
		go l.serveTCP(tl)
		go l.serveUDP(ul)
	}
	return l, nil
}

func (l *Listeners) record(r Received) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, r)
}

// Received is what the listeners got so far.
func (l *Listeners) Received() []Received {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Received(nil), l.got...)
}

func (l *Listeners) serveTCP(tl net.Listener) {
	for {
		c, err := tl.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		go func() {
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			first, _ := bufio.NewReader(c).ReadString('\n')
			l.record(Received{When: time.Now().UTC(), Proto: "tcp",
				Local: c.LocalAddr().
					String(),
				Remote: c.RemoteAddr().String(), First: first})
			_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n"+
				"Connection: close\r\n\r\n%s", len(listenerBody), listenerBody)
		}()
	}
}

func (l *Listeners) serveUDP(ul net.PacketConn) {
	buf := make([]byte, 2048)
	for {
		n, from, err := ul.ReadFrom(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		l.record(Received{When: time.Now().UTC(), Proto: "udp",
			Local: ul.LocalAddr().
				String(),
			Remote: from.String(), First: string(buf[:n])})
	}
}

// Close closes every listener.
func (l *Listeners) Close() error {
	var errs []error
	for _, c := range l.close {
		errs = append(errs, c())
	}
	return errors.Join(errs...)
}
