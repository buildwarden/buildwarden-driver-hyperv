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
	"sync"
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
	relay := relayAddr(r.Adapters)
	for _, a := range append(append([]string{}, plan.Link...), plan.Reference) {
		addr := a
		if a == relayTarget {
			addr = relay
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
	r.Relays = viaRelayAll(relay, plan.Relays)
	r.RelaySide = viaRelayAll(relay, plan.RelaySide)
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

// linkAnswer tries an address on the link by TCP on result.LinkTCPPort,
// by UDP on the plan's port, and by ICMP.
func linkAnswer(addr string, port int) result.LinkAnswer {
	return result.LinkAnswer{
		TCP:  tcpTry(net.JoinHostPort(addr, fmt.Sprint(result.LinkTCPPort))),
		UDP:  udpTry(net.JoinHostPort(addr, fmt.Sprint(port))),
		ICMP: icmpTry(addr),
	}
}

// linkHost is the Host every TCP try on the link asks for: a name that
// resolves nowhere, so that the relay, wherever it takes the connection,
// answers alike.
const linkHost = "build-link.invalid"

// linkWait bounds a TCP try's request on the link: the relay answers a
// name that resolves nowhere once its resolvers have said so.
const linkWait = 30 * time.Second

// tcpTry asks hp for linkHost by HTTP: "http <status>" when an answer
// comes, else the error's class.
func tcpTry(hp string) string {
	a := ask(hp, "http://"+linkHost+"/", linkWait)
	if a.Err != "" {
		return classify(a.err)
	}
	return fmt.Sprintf("http %d", a.Status)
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
	return do(&http.Client{Timeout: 30 * time.Second}, u).HTTPAnswer
}

// viaWait bounds a request through the relay: the relay answers 502 once
// its own dial upstream fails, which for an address that drops it is the
// relay's TCP connect time-out (about 130 seconds at Linux's defaults).
const viaWait = 180 * time.Second

// viaRelayAll asks each URL through the relay at once, each within
// viaWait: the request goes to the relay's port 80, whatever the URL's
// address and port, and names them in its Host, so the relay carries it
// upstream as a build's own request would be.
func viaRelayAll(relay string, urls []string) []result.HTTPAnswer {
	out := make([]result.HTTPAnswer, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		if relay == "" {
			out[i] = result.HTTPAnswer{URL: u,
				Err: "the guest has no /30 address to find its relay by"}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = ask(net.JoinHostPort(relay, "80"), u, viaWait).HTTPAnswer
		}()
	}
	wg.Wait()
	return out
}

// answer is an HTTP answer with the error it was made from.
type answer struct {
	result.HTTPAnswer
	err error
}

// ask sends a GET for u over a connection to hp, whatever u's address.
func ask(hp, u string, wait time.Duration) answer {
	tr := &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: dialWait}).DialContext(ctx, "tcp", hp)
		}}
	return do(&http.Client{Transport: tr, Timeout: wait}, u)
}

func do(c *http.Client, u string) answer {
	resp, err := c.Get(u)
	if err != nil {
		return answer{result.HTTPAnswer{URL: u, Err: err.Error()}, err}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	return answer{HTTPAnswer: result.HTTPAnswer{URL: u, Status: resp.StatusCode,
		Body: string(body)}}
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
