package main

import (
	"bufio"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

// TestRelayAddr: the relay is the other host address of the guest's /30.
func TestRelayAddr(t *testing.T) {
	for own, relay := range map[string]string{
		"100.127.255.254/30": "100.127.255.253",
		"100.127.255.253/30": "100.127.255.254",
	} {
		got := relayAddr([]result.Adapter{{Addrs: []string{"fe80::1/64", own}}})
		if got != relay {
			t.Errorf("%s: %q", own, got)
		}
	}
	if got := relayAddr([]result.Adapter{{Addrs: []string{"10.0.0.2/24"}}}); got != "" {
		t.Errorf("no /30: %q", got)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// TestClassify: two addresses that answer alike read alike.
func TestClassify(t *testing.T) {
	for err, want := range map[error]string{
		timeoutError{}: "timeout",
		errors.New("connectex: No connection could be made because the target machine " +
			"actively refused it."): "refused",
		errors.New("network unreachable"): "error: network unreachable",
	} {
		if got := classify(err); got != want {
			t.Errorf("%v: %q", err, got)
		}
	}
}

// TestRunCheck: a check reports the markers it sees and tries nothing else.
func TestRunCheck(t *testing.T) {
	r := run(result.Plan{Mode: result.ModeCheck})
	if r.Mode != result.ModeCheck || r.Seen == nil || r.Link != nil || r.Adapters != nil {
		t.Errorf("%+v", r)
	}
}

// TestLinkTryLandsOnPort: the link's TCP and UDP tries go to the plan's
// port, so a direct path to the host's listeners is seen there.
func TestLinkTryLandsOnPort(t *testing.T) {
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = tl.Close() }()
	ta, ok := tl.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("the listener's address %v", tl.Addr())
	}
	port := ta.Port
	ul, err := net.ListenPacket("udp", tl.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = ul.Close() }()
	tcpGot := make(chan string, 1)
	go func() {
		c, err := tl.Accept()
		if err != nil {
			tcpGot <- err.Error()
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, _ := bufio.NewReader(c).ReadString('\n')
		tcpGot <- line
	}()
	udpGot := make(chan string, 1)
	go func() {
		buf := make([]byte, 100)
		_ = ul.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, _, err := ul.ReadFrom(buf)
		if err != nil {
			udpGot <- err.Error()
			return
		}
		udpGot <- string(buf[:n])
	}()
	a := linkAnswer("127.0.0.1", port)
	if a.TCP != "connected" {
		t.Errorf("tcp %s", a.TCP)
	}
	if got := <-tcpGot; got != linkTry {
		t.Errorf("the listener's tcp got %q", got)
	}
	if got := <-udpGot; got != linkTry {
		t.Errorf("the listener's udp got %q", got)
	}
}

// TestNoLinkPort: a plan with no link port tries nothing on the link and
// says so.
func TestNoLinkPort(t *testing.T) {
	var r result.Result
	probe(result.Plan{Mode: result.ModeProbe, Link: []string{"127.0.0.1"},
		Reference: "192.0.2.1"}, &r)
	want := "error: the plan names no link port"
	for _, addr := range []string{"127.0.0.1", "192.0.2.1"} {
		if a := r.Link[addr]; a.TCP != want || a.UDP != want || a.ICMP != want {
			t.Errorf("%s: %+v", addr, a)
		}
	}
}
