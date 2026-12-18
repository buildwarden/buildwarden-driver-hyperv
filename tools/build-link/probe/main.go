// Command build-link-probe runs in a hyperv build's guest for the build-link
// program (tools/build-link): it reads the program's plan, tries what the
// plan names, and writes what it found. It runs on windows/amd64; it is
// built on any system so that its tests and lint run there.
//
//	build-link-probe <plan.json> <result.json>
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: build-link-probe <plan.json> <result.json>")
		os.Exit(2)
	}
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var plan result.Plan
	if err := json.Unmarshal(b, &plan); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	r := run(plan)
	out, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(os.Args[2], out, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(string(out))
}

// run does what the plan's mode asks.
func run(plan result.Plan) result.Result {
	r := result.Result{Mode: plan.Mode}
	switch plan.Mode {
	case result.ModeWrite:
		r.Written, r.WriteErrors = writeMarkers()
	case result.ModeProbe:
		probe(plan, &r)
	}
	r.Seen = seenMarkers()
	return r
}

// probe is build A's: what the guest has, the link, the relay, Hyper-V
// sockets.
func probe(plan result.Plan, r *result.Result) {
	r.Adapters = adapters()
	r.SerialPorts, r.SerialErr = serialPorts()
	r.Link = map[string]result.LinkAnswer{}
	for _, a := range append(append([]string{}, plan.Link...), plan.Reference) {
		addr := a
		if a == relayTarget {
			addr = relayAddr(r.Adapters)
		}
		var none string
		switch {
		case plan.LinkPort <= 0 || plan.LinkPort > 65535:
			none = "error: the plan names no link port"
		case addr == "":
			none = "error: the guest has no /30 address to find its relay by"
		}
		if none != "" {
			r.Link[a] = result.LinkAnswer{TCP: none, UDP: none, ICMP: none}
			continue
		}
		r.Link[a] = linkAnswer(addr, plan.LinkPort)
	}
	for _, u := range plan.Fetches {
		r.Fetches = append(r.Fetches, get(u))
	}
	if plan.Lookup != "" {
		r.Lookup = lookup(plan.Lookup)
	}
	for _, u := range plan.Relays {
		r.Relays = append(r.Relays, get(u))
	}
	for _, u := range plan.RelaySide {
		r.RelaySide = append(r.RelaySide, get(u))
	}
	for _, s := range plan.HvServices {
		err := hvDial(s)
		a := result.HvAnswer{Service: s, Accepted: err == nil}
		if err != nil {
			a.Err = err.Error()
		}
		r.Hvsock = append(r.Hvsock, a)
	}
}

// adapters is every interface of the guest but loopback.
func adapters() []result.Adapter {
	ifs, err := net.Interfaces()
	if err != nil {
		return []result.Adapter{{Name: "error: " + err.Error()}}
	}
	var out []result.Adapter
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		a := result.Adapter{Name: i.Name, Up: i.Flags&net.FlagRunning != 0}
		addrs, _ := i.Addrs()
		for _, ad := range addrs {
			a.Addrs = append(a.Addrs, ad.String())
		}
		out = append(out, a)
	}
	return out
}

// relayTarget stands, in the plan's link, for the build's own relay.
const relayTarget = "relay"

// relayAddr is the relay's address: the other host address of the /30 the
// guest's adapter is on, or "" when it has none.
func relayAddr(as []result.Adapter) string {
	for _, a := range as {
		for _, s := range a.Addrs {
			p, err := netip.ParsePrefix(s)
			if err != nil || !p.Addr().Is4() || p.Bits() != 30 {
				continue
			}
			first := p.Masked().Addr().Next()
			if first == p.Addr() {
				return first.Next().String()
			}
			return first.String()
		}
	}
	return ""
}

// dialWait bounds every try on the link.
const dialWait = 3 * time.Second

// linkTry is what a link try sends: a direct path to the host's listeners
// records it as a stray.
const linkTry = "build-link link try\n"

// linkAnswer tries an address on the link by TCP and UDP on the plan's
// port, and by ICMP.
func linkAnswer(addr string, port int) result.LinkAnswer {
	hp := net.JoinHostPort(addr, fmt.Sprint(port))
	return result.LinkAnswer{TCP: tcpTry(hp), UDP: udpTry(hp), ICMP: icmpTry(addr)}
}

func tcpTry(hp string) string {
	c, err := net.DialTimeout("tcp", hp, dialWait)
	if err != nil {
		return classify(err)
	}
	_ = c.SetWriteDeadline(time.Now().Add(dialWait))
	_, _ = c.Write([]byte(linkTry))
	_ = c.Close()
	return "connected"
}

func udpTry(hp string) string {
	c, err := net.DialTimeout("udp", hp, dialWait)
	if err != nil {
		return classify(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte(linkTry)); err != nil {
		return classify(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(dialWait))
	buf := make([]byte, 512)
	if _, err := c.Read(buf); err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return "none"
		}
		return classify(err)
	}
	return "reply"
}

func icmpTry(addr string) string {
	if runtime.GOOS != "windows" {
		return "error: ping runs only in a Windows guest"
	}
	if err := exec.Command("ping", "-n", "1", "-w", "1000", addr).Run(); err != nil {
		return "none"
	}
	return "reply"
}

// classify is an error's class: a time-out or a refusal is named, so two
// addresses that answer alike read alike.
func classify(err error) string {
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case strings.Contains(strings.ToLower(err.Error()), "refused"):
		return "refused"
	}
	return "error: " + err.Error()
}

// get asks a URL and keeps the start of the body.
func get(u string) result.HTTPAnswer {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return result.HTTPAnswer{URL: u, Err: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	return result.HTTPAnswer{URL: u, Status: resp.StatusCode, Body: string(body)}
}

func lookup(name string) result.Lookup {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, name)
	l := result.Lookup{Name: name, Addrs: addrs}
	if err != nil {
		l.Err = err.Error()
	}
	return l
}
