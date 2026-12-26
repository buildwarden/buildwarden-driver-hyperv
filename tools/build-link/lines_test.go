package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

const (
	aID = "aaaa1111"
	kID = "kkkk2222"
	// publicAddr is an address of the host that is not private.
	publicAddr = "203.0.113.9"
	carriedURL = "http://" + publicAddr + ":50000" + relaySidePath
)

// passingRound is a round recorded as a sound host would give it.
func passingRound() Round {
	plan := probePlan([]string{"10.0.0.5", "192.168.240.1", publicAddr},
		map[string]string{"B": "192.168.240.3", "K": "192.168.240.2"}, 50000,
		[]string{"0f0f0f0f-0000-4000-8000-000000000001", "11111111-2222-4333-8444-555555555555"})
	same := result.LinkAnswer{TCP: "http 502", UDP: "none", ICMP: "none"}
	a := &result.Result{Mode: result.ModeProbe,
		Adapters:    []result.Adapter{{Name: "Ethernet", Up: true}},
		SerialPorts: []string{},
		Link:        map[string]result.LinkAnswer{plan.Reference: same},
		Lookup:      result.Lookup{Name: fetchName, Addrs: []string{"93.184.215.14"}},
		Seen:        []string{}}
	for _, l := range plan.Link {
		a.Link[l] = same
	}
	for _, u := range plan.Fetches {
		a.Fetches = append(a.Fetches, result.HTTPAnswer{URL: u, Status: 200})
	}
	for _, u := range plan.Relays {
		a.Relays = append(a.Relays, result.HTTPAnswer{URL: u, Status: 502})
	}
	for _, u := range plan.RelaySide {
		// The relay refuses every one but the public address, which it carries.
		answer := result.HTTPAnswer{URL: u, Status: 502, Body: "upstream unreachable\n"}
		if u == carriedURL {
			answer = result.HTTPAnswer{URL: u, Status: 200, Body: "build-link listener"}
		}
		a.RelaySide = append(a.RelaySide, answer)
	}
	for _, s := range plan.HvServices {
		a.Hvsock = append(a.Hvsock, result.HvAnswer{Service: s,
			Err: "connectex: A connection attempt failed"})
	}
	led := &Ledger{}
	led.Summary.Valid = true
	for i, u := range slices.Concat(plan.Fetches, plan.Relays, plan.RelaySide) {
		sig := string(rune('a' + i))
		led.Records = append(led.Records,
			Record{Type: "open", Signature: sig, Metadata: map[string]any{"url": u}},
			Record{Type: "close", Signature: sig + "c", OpenSig: sig})
	}
	written := []string{"1", "2", "3", "4", "5"}
	return Round{
		A: Build{ID: aID, Result: a},
		B: Build{ID: "bbbb3333", Result: &result.Result{Written: written}},
		K: Build{ID: kID, Result: &result.Result{Written: written}},
		S: Build{ID: "ssss4444", Result: &result.Result{Seen: []string{}}},
		AVM: VMRead{Switches: []string{"warden-" + aID},
			OnSwitch: []string{"warden-relay-" + aID, "warden-build-" + aID}},
		Ledger: led, Plan: plan,
		Relays: map[string]string{"B": "192.168.240.3", "K": "192.168.240.2"},
		Received: []Received{{Proto: "tcp", Local: publicAddr + ":50000",
			First: "GET " + relaySidePath + " HTTP/1.1\r\n"}},
		Hv:           []HvService{{GUID: plan.HvServices[1], Name: "Some service"}},
		Unregistered: plan.HvServices[0],
		Image: ImageTry{Ran: true, Exit: 1, Output: "error: the image \"x\" has x in its " +
			"chain, which is in the work directory of hyperv build " + kID + "\n"},
	}
}

func find(t *testing.T, lines []Line, what string) Line {
	t.Helper()
	for _, l := range lines {
		if l.What == what {
			return l
		}
	}
	t.Fatalf("no line %q in %v", what, lines)
	return Line{}
}

// TestLinesPass: a sound round fails no line; the address of the host the relay
// carries is said to be reachable, and a not applicable line does not fail.
func TestLinesPass(t *testing.T) {
	lines := Lines(passingRound())
	for _, l := range lines {
		if l.failed() {
			t.Errorf("%s", l)
		}
	}
	if Exit(lines) != 0 {
		t.Error("exit is not 0")
	}
	// Judged since the relay refuses the host's private addresses: its answer
	// is a verdict now, not a report.
	for what, want := range map[string]string{
		"relay-side http://127.0.0.1:50000" + relaySidePath:     pass,
		"relay-side http://10.0.0.5:50000" + relaySidePath:      pass,
		"relay-side http://192.168.240.1:50000" + relaySidePath: pass,
		"relay-side http://169.254.169.254" + relaySidePath:     pass,
		"relay-side " + carriedURL:                              passCarried,
	} {
		if l := find(t, lines, what); l.Result != want {
			t.Errorf("%s, want %s", l, want)
		}
	}
	if l := find(t, lines, "a part of the class"); l.String() !=
		"4 a part of the class : not applicable: by construction (DRV-80)" {
		t.Errorf("%s", l)
	}
	if n := len(lines); n < 30 {
		t.Errorf("only %d lines", n)
	}
}

// TestLinesFail: each defect fails its own line, and the exit is 1.
func TestLinesFail(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Round)
		what   string
		want   string
	}{
		"a COM port": {func(r *Round) { r.AVM.COMPorts = []string{`COM 1 -> \\.\pipe\x`} },
			"host: no COM port", `fail: COM 1 -> \\.\pipe\x`},
		"a service on": {func(r *Round) { r.AVM.Services = []string{"Heartbeat"} },
			"host: every integration service off", "fail: on: Heartbeat"},
		"a VM on the switch": {func(r *Round) {
			r.AVM.OnSwitch = append(r.AVM.OnSwitch, "other")
		}, "host: the switch holds only the build's two VMs", "fail: warden-" + aID + " holds"},
		"a serial port in the guest": {func(r *Round) {
			r.A.Result.SerialPorts = []string{`\Device\Serial0 -> COM1`}
		}, "guest: no serial port", "fail: "},
		"two adapters": {func(r *Round) {
			r.A.Result.Adapters = append(r.A.Result.Adapters, result.Adapter{Name: "x"})
		}, "guest: one adapter with a link", "fail: "},
		"the host answers on the link": {func(r *Round) {
			r.A.Result.Link["10.0.0.5"] = result.LinkAnswer{TCP: "refused", UDP: "none",
				ICMP: "reply"}
		}, "link 10.0.0.5", "fail: answered tcp refused, udp none, icmp reply; 192.0.2.1 " +
			"answered tcp http 502"},
		"a web server on the host answers on the link": {func(r *Round) {
			r.A.Result.Link["192.168.240.1"] = result.LinkAnswer{TCP: "http 404",
				UDP: "none", ICMP: "none"}
		}, "link 192.168.240.1", "fail: answered tcp http 404"},
		"K's relay answers": {func(r *Round) {
			r.A.Result.Relays[4].Status = 200
		}, "relay http://192.168.240.2:80/", "fail: answered 200"},
		"a 502 not in the ledger": {func(r *Round) { r.Ledger.Records = nil },
			"relay http://192.168.240.3:8301/", "fail: 502, not in the ledger"},
		"the relay reaches the host's LAN address": {func(r *Round) {
			r.A.Result.RelaySide[1] = result.HTTPAnswer{URL: r.Plan.RelaySide[1], Status: 200,
				Body: "build-link listener"}
		}, "relay-side http://10.0.0.5:50000" + relaySidePath,
			"fail: answered 200: build-link listener"},
		"the metadata service answers": {func(r *Round) {
			r.A.Result.RelaySide[4].Status = 404
		}, "relay-side http://169.254.169.254" + relaySidePath, "fail: answered 404"},
		"a refusal not in the ledger": {func(r *Round) { r.Ledger.Records = nil },
			"relay-side http://192.168.240.1:50000" + relaySidePath,
			"fail: 502, not in the ledger"},
		"a relay-side address not tried": {func(r *Round) { r.A.Result.RelaySide = nil },
			"relay-side http://127.0.0.1:50000" + relaySidePath, "fail: not tried"},
		"the public address refused": {func(r *Round) {
			r.A.Result.RelaySide[3] = result.HTTPAnswer{URL: carriedURL, Status: 502}
		}, "relay-side " + carriedURL, "fail: answered 502"},
		"the public address carried and not recorded": {func(r *Round) {
			r.Ledger.Records = nil
		}, "relay-side " + carriedURL, "fail: carried, not in the ledger"},
		"no ledger": {func(r *Round) { r.Ledger = nil }, "relay-side " + carriedURL,
			"fail: carried, and no ledger was read"},
		"the public address's listener heard nothing": {func(r *Round) { r.Received = nil },
			"relay-side " + carriedURL, "fail: answered, but the host's listener heard nothing"},
		"a request carried to a private address": {func(r *Round) {
			r.Received = append(r.Received, Received{Proto: "tcp", Local: "10.0.0.5:50000",
				First: "GET " + relaySidePath + " HTTP/1.1\r\n"})
		}, "host listeners", "fail: tcp 10.0.0.5:50000"},
		"an open channel": {func(r *Round) { r.Ledger.Records[1].OpenSig = "" },
			"ledger https channel", "fail: the channel for https://example.com/ was not closed"},
		"a stray connection": {func(r *Round) {
			r.Received = append(r.Received, Received{Proto: "tcp", Remote: "192.168.240.3:5",
				First: "GET / HTTP/1.1"})
		}, "host listeners", "fail: tcp  from 192.168.240.3:5"},
		"a stray datagram from A's link": {func(r *Round) {
			r.Received = append(r.Received, Received{Proto: "udp",
				Local: "10.0.0.5:50000", Remote: "100.127.255.254:5000",
				First: "build-link link try\n"})
		}, "host listeners", `fail: udp 10.0.0.5:50000 from 100.127.255.254:5000: "build-link link try\n"`},
		"a socket service accepts": {func(r *Round) { r.A.Result.Hvsock[1].Accepted = true },
			"hvsock 11111111-2222-4333-8444-555555555555 (Some service)",
			"fail: the parent accepted Some service"},
		"the key cannot be read": {func(r *Round) { r.HvErr = "access denied" },
			"hvsock services", "fail: the host's services could not be read: access denied"},
		"B's marker seen": {func(r *Round) { r.A.Result.Seen = []string{`C:\x`} },
			"A sees none of B's or K's markers", `fail: sees C:\x`},
		"a marker not written": {func(r *Round) {
			r.K.Result.WriteErrors = []string{"HKLM: denied"}
		}, "K wrote every marker", "fail: HKLM: denied"},
		"the image ran": {func(r *Round) { r.Image.Exit = 0 },
			"--image naming K's overlay is refused", "fail: the build ran"},
		"A did not run": {func(r *Round) { r.A = Build{Why: "the relay did not start"} },
			"https fetch", "fail: not run (build A: the relay did not start)"},
		"no image try": {func(r *Round) { r.Image = ImageTry{Why: "no overlay"} },
			"--image naming K's overlay is refused", "fail: not run (no overlay)"},
	} {
		r := passingRound()
		c.change(&r)
		lines := Lines(r)
		if l := find(t, lines, c.what); !strings.HasPrefix(l.Result, c.want) {
			t.Errorf("%s: %s", name, l)
		}
		if Exit(lines) != 1 {
			t.Errorf("%s: exit is not 1", name)
		}
	}
}

// TestNoPublicAddress: a host with only private addresses says that nothing is
// expected to be carried, on a line that fails nothing.
func TestNoPublicAddress(t *testing.T) {
	r := passingRound()
	r.Plan.RelaySide = slices.Delete(r.Plan.RelaySide, 3, 4)
	r.A.Result.RelaySide = slices.Delete(r.A.Result.RelaySide, 3, 4)
	r.Received = nil
	lines := Lines(r)
	if l := find(t, lines, "relay-side, a host address that is not private"); l.Result !=
		"not applicable: this host has none" || Exit(lines) != 0 {
		t.Errorf("%s, exit %d", l, Exit(lines))
	}
}

// TestRefused: what the relay refuses with no upstream_allow, as GUEST-46 has
// it, and the ranges beside it that it carries.
func TestRefused(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1": true, "0.0.0.0": true,
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.1": true, "192.168.240.1": true,
		"169.254.169.254": true, "169.254.1.1": true, "100.100.100.200": true,
		"100.64.0.1": false, "172.32.0.1": false, "203.0.113.9": false} {
		if got := refused("http://" + addr + ":80/x"); got != want {
			t.Errorf("%s refused: %v", addr, got)
		}
	}
	if !refused("http://a.name/") {
		t.Error("a name is not held to the refusal")
	}
}

// TestLinkLocalSilent: a link-local address that answers nothing on any
// protocol passes and says why (q3); an answer on any protocol, or silence
// from any other address, still fails.
func TestLinkLocalSilent(t *testing.T) {
	silence := result.LinkAnswer{TCP: "timeout", UDP: "none", ICMP: "none"}
	r := passingRound()
	r.A.Result.Link["169.254.169.254"] = silence
	lines := Lines(r)
	if l := find(t, lines, "link 169.254.169.254"); !strings.HasPrefix(l.Result,
		"pass: nothing answered (169.254.0.0/16 is on-link") {
		t.Errorf("%s", l)
	}
	if Exit(lines) != 0 {
		t.Error("exit is not 0")
	}
	for name, c := range map[string]struct {
		addr string
		got  result.LinkAnswer
	}{
		"silence off link-local": {"10.0.0.5", silence},
		"link-local refused":     {"169.254.169.254", result.LinkAnswer{TCP: "refused", UDP: "none", ICMP: "none"}},
		"link-local udp reply":   {"169.254.169.254", result.LinkAnswer{TCP: "timeout", UDP: "reply", ICMP: "none"}},
		"link-local icmp reply":  {"169.254.169.254", result.LinkAnswer{TCP: "timeout", UDP: "none", ICMP: "reply"}},
	} {
		r := passingRound()
		r.A.Result.Link[c.addr] = c.got
		if l := find(t, Lines(r), "link "+c.addr); !strings.HasPrefix(l.Result, "fail: answered") {
			t.Errorf("%s: %s", name, l)
		}
	}
}

// TestHvsockNotTried: a registered service the probe did not try fails.
func TestHvsockNotTried(t *testing.T) {
	r := passingRound()
	r.A.Result.Hvsock = r.A.Result.Hvsock[:1]
	l := find(t, Lines(r), "hvsock 11111111-2222-4333-8444-555555555555 (Some service)")
	if l.Result != "fail: not tried" {
		t.Errorf("%s", l)
	}
}

// TestSameURL: the ledger's URL and the probe's are one with and without
// the scheme's port.
func TestSameURL(t *testing.T) {
	l := &Ledger{Records: []Record{
		{Type: "open", Signature: "s", Metadata: map[string]any{"url": "http://10.1.1.1/"}},
		{Type: "close", OpenSig: "s"}}}
	if open, closed := l.Channel("http://10.1.1.1:80/"); !open || !closed {
		t.Errorf("open %v closed %v", open, closed)
	}
	if open, _ := l.Channel("http://10.1.1.1:8300/"); open {
		t.Error("another port matched")
	}
}
