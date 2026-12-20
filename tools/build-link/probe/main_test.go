package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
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

// relay is a stand-in for the relay's port 80: it answers 502 to every
// request and keeps each request's Host.
func relay(t *testing.T) (addr string, hosts chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	hosts = make(chan string, 16)
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hosts <- r.Host
			http.Error(w, "upstream unreachable", http.StatusBadGateway)
		})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return l.Addr().String(), hosts
}

// TestTCPTryAsksTheRelay: a link's TCP try is an HTTP request for a name
// that resolves nowhere, read as the status that answered.
func TestTCPTryAsksTheRelay(t *testing.T) {
	addr, hosts := relay(t)
	if got := tcpTry(addr); got != "http 502" {
		t.Errorf("tcp %s", got)
	}
	if got := <-hosts; got != linkHost {
		t.Errorf("the relay was asked for %q", got)
	}
}

// TestUDPTryLandsOnPort: the link's UDP try goes to the plan's port, so a
// direct datagram to the host's listeners is seen there.
func TestUDPTryLandsOnPort(t *testing.T) {
	ul, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = ul.Close() }()
	ua, ok := ul.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("the listener's address %v", ul.LocalAddr())
	}
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 100)
		_ = ul.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, _, err := ul.ReadFrom(buf)
		if err != nil {
			got <- err.Error()
			return
		}
		got <- string(buf[:n])
	}()
	_ = udpTry(net.JoinHostPort("127.0.0.1", fmt.Sprint(ua.Port)))
	if g := <-got; g != linkTry {
		t.Errorf("the listener's udp got %q", g)
	}
}

// TestAskThroughRelay: a URL is asked at the relay's address, whatever its
// own address and port, with them in its Host.
func TestAskThroughRelay(t *testing.T) {
	addr, hosts := relay(t)
	for _, u := range []string{"http://192.0.2.7:443/", "http://192.0.2.7:8300/"} {
		if a := ask(addr, u, 10*time.Second); a.Status != 502 || a.URL != u {
			t.Errorf("%s: %+v", u, a.HTTPAnswer)
		}
	}
	if got := []string{<-hosts, <-hosts}; got[0] != "192.0.2.7:443" ||
		got[1] != "192.0.2.7:8300" {
		t.Errorf("hosts %v", got)
	}
}

// TestViaRelayNoRelay: with no relay address, nothing is asked and each
// URL says why.
func TestViaRelayNoRelay(t *testing.T) {
	for _, a := range viaRelayAll("", []string{"http://192.0.2.7:80/"}) {
		if a.Err != "the guest has no /30 address to find its relay by" {
			t.Errorf("%+v", a)
		}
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
