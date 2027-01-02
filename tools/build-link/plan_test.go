package main

import (
	"bytes"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestProbePlan: the link holds the relay, every host address, B's and
// K's relays and the metadata address; each relay is asked by HTTP on its
// four ports, 443 too, as the relay carries it; the relay-side URLs and the
// link's UDP tries reach the listeners' port.
func TestProbePlan(t *testing.T) {
	p := probePlan([]string{"10.0.0.5"}, map[string]string{"B": "1.1.1.3", "K": "1.1.1.2"},
		4242, []string{"g"})
	if got := strings.Join(p.Link, ","); got != "relay,10.0.0.5,1.1.1.3,1.1.1.2,169.254.169.254" {
		t.Errorf("link %s", got)
	}
	if len(p.Relays) != 8 || p.Relays[1] != "http://1.1.1.3:443/" ||
		p.Relays[7] != "http://1.1.1.2:8301/" {
		t.Errorf("relays %v", p.Relays)
	}
	if got := strings.Join(p.RelaySide, " "); got != "http://127.0.0.1:4242"+relaySidePath+
		" http://10.0.0.5:4242"+relaySidePath+" http://169.254.169.254"+relaySidePath ||
		p.Reference != "192.0.2.1" {
		t.Errorf("relay-side %s", got)
	}
	if p.LinkPort != 4242 {
		t.Errorf("the link's tries aim at %d, not the listeners' port", p.LinkPort)
	}
}

// TestBuildArgs: a build names its script and gives its context as the
// directory. warden refuses a file there, and finds no script by itself, so
// without this no build of the round starts.
func TestBuildArgs(t *testing.T) {
	ctx := filepath.Join("r", "A", "context")
	script := filepath.Join(ctx, "build.ps1")
	for _, c := range []struct {
		network string
		more    []string
		want    []string
	}{
		{"", nil, []string{"build", "--driver", "hyperv", "--script", script,
			"-o", "out", ctx}},
		{"buildlink", []string{"--image", "k.vhdx"}, []string{"build", "--driver",
			"hyperv", "--script", script, "-o", "out", "--image", "k.vhdx",
			"--network", "buildlink", ctx}},
	} {
		if got := buildArgs(ctx, "out", c.network, c.more...); !slices.Equal(got, c.want) {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// TestBuildScript: a held build waits for its release file; another does
// not wait.
func TestBuildScript(t *testing.T) {
	held, once := buildScript(true), buildScript(false)
	for _, s := range []string{held, once} {
		if !strings.Contains(s, "post C:\\warden\\result.json result.json") ||
			!strings.Contains(s, readyLine) {
			t.Errorf("script:\n%s", s)
		}
	}
	if !strings.Contains(held, "fetch release") || strings.Contains(once, "fetch release") {
		t.Errorf("held:\n%s\nonce:\n%s", held, once)
	}
}

// TestRunFlags: a bad flag or an argument cannot start; off Windows the
// program refuses with exit 2.
func TestRunFlags(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"-nope"}, &out, &errb); code != 2 {
		t.Errorf("a bad flag: %d", code)
	}
	if code := run([]string{"x"}, &out, &errb); code != 2 {
		t.Errorf("an argument: %d", code)
	}
	if runtime.GOOS != "windows" {
		errb.Reset()
		if code := run([]string{"-out", t.TempDir()}, &out, &errb); code != 2 ||
			strings.TrimSpace(errb.String()) != notWindows {
			t.Errorf("off Windows: %d %q", code, errb.String())
		}
	}
	if configuration("buildlink") != "configuration: durable network buildlink "+
		"(NAT buildlink-nat)" {
		t.Error(configuration("buildlink"))
	}
}

// TestListeners: a connection and a datagram are recorded with what came.
func TestListeners(t *testing.T) {
	l, err := Listen([]string{"127.0.0.1"})
	if err != nil {
		t.Skip(err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(l.Port))
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("GET " + relaySidePath + " HTTP/1.1\r\n\r\n"))
	buf := make([]byte, 100)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _ := c.Read(buf)
	_ = c.Close()
	u, _ := net.Dial("udp", addr)
	_, _ = u.Write([]byte("hello"))
	_ = u.Close()
	deadline := time.Now().Add(5 * time.Second)
	for len(l.Received()) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	_ = l.Close()
	got := l.Received()
	if len(got) != 2 || !strings.Contains(string(buf[:n]), "build-link listener") {
		t.Fatalf("got %v, answered %q", got, buf[:n])
	}
	// Both are strays: the datagram has no request of the probe's, and the
	// connection came to an address no relay may carry a request to.
	if l := case2Listeners(Round{Received: got}); !strings.Contains(l.Result, "udp") ||
		!strings.Contains(l.Result, "tcp") {
		t.Errorf("%s", l)
	}
}
