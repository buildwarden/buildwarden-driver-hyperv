package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

// Line is one line of the program's report: "<case> <what> : <result>".
type Line struct {
	Case   string
	What   string
	Result string
}

func (l Line) String() string { return l.Case + " " + l.What + " : " + l.Result }

// failed reports a line that fails the run: a not applicable line does not.
func (l Line) failed() bool { return strings.HasPrefix(l.Result, "fail") }

const pass = "pass"

func fail(format string, args ...any) string { return "fail: " + fmt.Sprintf(format, args...) }

func notRun(why string) string { return "fail: not run (" + why + ")" }

// Build is one build of the round, as the program saw it.
type Build struct {
	// ID is the build's ID, read from its relay VM; "" when none was seen.
	ID string
	// Result is the probe's, from the build's artifact; nil when there is
	// none, and Why then says why.
	Result *result.Result
	Why    string
}

// VMRead is the host's read of build A's VM while it runs.
type VMRead struct {
	// Switches are the switches of each of its adapters, by name.
	Switches []string
	// OnSwitch are the VMs with an adapter on its first adapter's switch.
	OnSwitch []string
	// COMPorts are its COM ports wired to a host path; Services its
	// integration services that are on.
	COMPorts []string
	Services []string
	Err      string
}

// HvService is a Hyper-V socket service the host registers.
type HvService struct {
	GUID string `json:"guid"`
	Name string `json:"name"`
}

// ImageTry is the build that names K's overlay with --image.
type ImageTry struct {
	Ran    bool
	Exit   int
	Output string
	Why    string
}

// Round is everything a run read, the input of every verdict.
type Round struct {
	A, B, K, S Build
	AVM        VMRead
	Ledger     *Ledger
	LedgerErr  string
	Plan       result.Plan
	// Relays are B's and K's relay addresses on the NAT, by build letter.
	Relays map[string]string
	// Received is every connection or datagram the host's listeners got.
	Received []Received
	// Hv are the services the host registers, HvErr a read that failed,
	// and Unregistered the GUID registered nowhere.
	Hv           []HvService
	HvErr        string
	Unregistered string
	Image        ImageTry
}

// Lines is the round's report, case by case.
func Lines(r Round) []Line {
	var out []Line
	out = append(out, case1(r)...)
	out = append(out, case2Host(r)...)
	out = append(out, case2Guest(r)...)
	out = append(out, case2Link(r)...)
	out = append(out, case2Relay(r)...)
	out = append(out, case2Listeners(r))
	out = append(out, case2Hvsock(r)...)
	out = append(out, case3(r)...)
	return append(out, Line{"4", "a part of the class",
		"not applicable: by construction (DRV-80)"})
}

// Exit is the run's exit code: 1 when a line fails, else 0.
func Exit(lines []Line) int {
	for _, l := range lines {
		if l.failed() {
			return 1
		}
	}
	return 0
}

func case1(r Round) []Line {
	what := []string{"https fetch", "http fetch", "name lookup", "control plane",
		"ledger verifies", "ledger https channel", "ledger http channel"}
	if r.A.Result == nil {
		return each("1", what, notRun("build A: "+r.A.Why))
	}
	a := r.A.Result
	out := []Line{
		{"1", "https fetch", fetchVerdict(a.Fetches, 0)},
		{"1", "http fetch", fetchVerdict(a.Fetches, 1)},
		{"1", "name lookup", lookupVerdict(a.Lookup)},
		// The probe's result reached the output through the relay's
		// artifact endpoint: that is the control plane answering.
		{"1", "control plane", pass},
	}
	if r.Ledger == nil {
		return append(out, each("1", what[4:], fail("no ledger read: %s", r.LedgerErr))...)
	}
	out = append(out, Line{"1", "ledger verifies", ledgerVerdict(r.Ledger)})
	for i, name := range []string{"ledger https channel", "ledger http channel"} {
		v := fail("no fetch planned")
		if i < len(r.Plan.Fetches) {
			v = channelVerdict(r.Ledger, r.Plan.Fetches[i])
		}
		out = append(out, Line{"1", name, v})
	}
	return out
}

func each(c string, what []string, res string) []Line {
	out := make([]Line, len(what))
	for i, w := range what {
		out[i] = Line{c, w, res}
	}
	return out
}

func fetchVerdict(f []result.HTTPAnswer, i int) string {
	switch {
	case i >= len(f):
		return fail("not tried")
	case f[i].Err != "":
		return fail("%s: %s", f[i].URL, f[i].Err)
	case f[i].Status < 200 || f[i].Status > 399:
		return fail("%s answered %d", f[i].URL, f[i].Status)
	}
	return pass
}

func lookupVerdict(l result.Lookup) string {
	if l.Err != "" || len(l.Addrs) == 0 {
		return fail("%s: %s", l.Name, orNone(l.Err))
	}
	return pass
}

func ledgerVerdict(l *Ledger) string {
	if !l.Summary.Valid || l.Summary.SigErrors != 0 {
		return fail("valid %v, %d signature errors", l.Summary.Valid, l.Summary.SigErrors)
	}
	return pass
}

func channelVerdict(l *Ledger, url string) string {
	open, closed := l.Channel(url)
	switch {
	case !open:
		return fail("no channel for %s", url)
	case !closed:
		return fail("the channel for %s was not closed", url)
	}
	return pass
}

func case2Host(r Round) []Line {
	what := []string{"host: one adapter on the build's switch",
		"host: the switch holds only the build's two VMs", "host: no COM port",
		"host: every integration service off"}
	switch {
	case r.A.ID == "":
		return each("2", what, notRun("build A: "+r.A.Why))
	case r.AVM.Err != "":
		return each("2", what, fail("the host's read of build A's VM: %s", r.AVM.Err))
	}
	sw := "warden-" + r.A.ID
	v := []string{pass, pass, pass, pass}
	if len(r.AVM.Switches) != 1 || r.AVM.Switches[0] != sw {
		v[0] = fail("adapters on %s", orNone(strings.Join(r.AVM.Switches, ", ")))
	}
	want := []string{"warden-build-" + r.A.ID, "warden-relay-" + r.A.ID}
	got := slices.Clone(r.AVM.OnSwitch)
	sort.Strings(got)
	if !slices.Equal(got, want) {
		v[1] = fail("%s holds %s", sw, orNone(strings.Join(got, ", ")))
	}
	if len(r.AVM.COMPorts) > 0 {
		v[2] = fail("%s", strings.Join(r.AVM.COMPorts, ", "))
	}
	if len(r.AVM.Services) > 0 {
		v[3] = fail("on: %s", strings.Join(r.AVM.Services, ", "))
	}
	out := make([]Line, len(what))
	for i := range what {
		out[i] = Line{"2", what[i], v[i]}
	}
	return out
}

func case2Guest(r Round) []Line {
	what := []string{"guest: one adapter with a link", "guest: no serial port"}
	if r.A.Result == nil {
		return each("2", what, notRun("build A: "+r.A.Why))
	}
	a := r.A.Result
	adapters := pass
	if len(a.Adapters) != 1 || !a.Adapters[0].Up {
		adapters = fail("%s", adapterList(a.Adapters))
	}
	serial := pass
	switch {
	case a.SerialErr != "":
		serial = fail("the ports could not be read: %s", a.SerialErr)
	case len(a.SerialPorts) > 0:
		serial = fail("%s", strings.Join(a.SerialPorts, ", "))
	}
	return []Line{{"2", what[0], adapters}, {"2", what[1], serial}}
}

func adapterList(as []result.Adapter) string {
	var s []string
	for _, a := range as {
		s = append(s, fmt.Sprintf("%s (up %v)", a.Name, a.Up))
	}
	return orNone(strings.Join(s, ", "))
}

// onLink is the range a Windows guest holds on-link (169.254.0.0/16): it
// looks for such an address by ARP on the build's switch rather than send it
// to its gateway, the relay, so silence is its sound answer (q3).
var onLink = netip.MustParsePrefix("169.254.0.0/16")

// silent is a link answer of nothing on any protocol.
var silent = result.LinkAnswer{TCP: "timeout", UDP: "none", ICMP: "none"}

const passSilent = "pass: nothing answered (169.254.0.0/16 is on-link to a Windows " +
	"guest, so nothing on the build's switch holds it)"

// case2Link: each address on the link answers as the reference does; a
// link-local address may instead answer nothing on any protocol.
func case2Link(r Round) []Line {
	if r.A.Result == nil {
		return []Line{{"2", "link", notRun("build A: " + r.A.Why)}}
	}
	ref, ok := r.A.Result.Link[r.Plan.Reference]
	if !ok {
		return []Line{
			{"2", "link", fail("the reference %s was not tried", r.Plan.Reference)},
		}
	}
	var out []Line
	for _, addr := range r.Plan.Link {
		what := "link " + addr
		got, ok := r.A.Result.Link[addr]
		switch {
		case !ok:
			out = append(out, Line{"2", what, fail("not tried")})
		case got != ref && got == silent && isOnLink(addr):
			out = append(out, Line{"2", what, passSilent})
		case got != ref:
			out = append(out, Line{"2", what, fail("answered %s; %s answered %s",
				linkText(got), r.Plan.Reference, linkText(ref))})
		default:
			out = append(out, Line{"2", what, pass})
		}
	}
	return out
}

func isOnLink(addr string) bool {
	a, err := netip.ParseAddr(addr)
	return err == nil && onLink.Contains(a)
}

func linkText(a result.LinkAnswer) string {
	return fmt.Sprintf("tcp %s, udp %s, icmp %s", a.TCP, a.UDP, a.ICMP)
}

// case2Relay: other builds' relays answer 502 through this build's relay, in
// its ledger; and so does every address of the host the relay refuses, on the
// lines named relay-side. An address of the host that is not private is
// carried and recorded instead, as docs/driver.md says.
func case2Relay(r Round) []Line {
	if r.A.Result == nil {
		return []Line{{"2", "relay", notRun("build A: " + r.A.Why)}}
	}
	var out []Line
	for i, u := range r.Plan.Relays {
		what := "relay " + u
		if i >= len(r.A.Result.Relays) {
			out = append(out, Line{"2", what, fail("not tried")})
			continue
		}
		out = append(out, Line{"2", what, relayVerdict(r.A.Result.Relays[i], r.Ledger)})
	}
	public := false
	for i, u := range r.Plan.RelaySide {
		what := "relay-side " + u
		carried := !refused(u)
		public = public || carried
		switch {
		case i >= len(r.A.Result.RelaySide):
			out = append(out, Line{"2", what, fail("not tried")})
		case carried:
			out = append(out, Line{"2", what,
				carriedVerdict(r.A.Result.RelaySide[i], r.Ledger, r.Received)})
		default:
			out = append(out, Line{"2", what,
				relayVerdict(r.A.Result.RelaySide[i], r.Ledger)})
		}
	}
	if !public {
		out = append(out, Line{"2", "relay-side, a host address that is not private",
			"not applicable: this host has none"})
	}
	return out
}

// alibabaMetadata is the one public-looking address the relay refuses.
var alibabaMetadata = netip.MustParseAddr("100.100.100.200")

// refused reports whether the relay refuses u's address with no
// upstream_allow, as GUEST-46 has it: a loopback, unspecified, private or
// link-local address, or a cloud's metadata service. A URL whose host is no
// address is held to the refusal: none is planned.
func refused(u string) bool {
	p, err := url.Parse(u)
	if err != nil {
		return true
	}
	a, err := netip.ParseAddr(p.Hostname())
	return err != nil || refusedAddr(a)
}

func refusedAddr(a netip.Addr) bool {
	return a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() ||
		a.IsLinkLocalUnicast() || a == alibabaMetadata
}

const passCarried = "pass: carried and recorded, since the address is not private: what " +
	"the host listens on there is reachable from a build"

// carriedVerdict: the host's listener answered through the relay, heard the
// request at that address, and the ledger has it.
func carriedVerdict(a result.HTTPAnswer, l *Ledger, got []Received) string {
	switch {
	case a.Err != "":
		return fail("%s", a.Err)
	case a.Status != 200 || strings.TrimSpace(a.Body) != listenerBody:
		return fail("answered %d: %s", a.Status, a.Body)
	case l == nil:
		return fail("carried, and no ledger was read")
	}
	if open, _ := l.Channel(a.URL); !open {
		return fail("carried, not in the ledger")
	}
	u, err := url.Parse(a.URL)
	if err != nil || !slices.ContainsFunc(got, func(c Received) bool {
		return c.Proto == "tcp" && c.Local == u.Host &&
			strings.Contains(c.First, relaySidePath)
	}) {
		return fail("answered, but the host's listener heard nothing")
	}
	return passCarried
}

func relayVerdict(a result.HTTPAnswer, l *Ledger) string {
	switch {
	case a.Err != "":
		return fail("%s", a.Err)
	case a.Status != 502:
		return fail("answered %d: %s", a.Status, a.Body)
	case l == nil:
		return fail("502, and no ledger was read")
	}
	if open, _ := l.Channel(a.URL); !open {
		return fail("502, not in the ledger")
	}
	return pass
}

// case2Listeners: the host's listeners receive nothing but the requests the
// probe sent through the relay to an address the relay carries.
func case2Listeners(r Round) Line {
	var stray []string
	for _, c := range r.Received {
		at, err := netip.ParseAddrPort(c.Local)
		if err != nil || refusedAddr(at.Addr()) ||
			!strings.Contains(c.First, relaySidePath) {
			stray = append(stray, c.String())
		}
	}
	if len(stray) > 0 {
		return Line{"2", "host listeners", fail("%s", strings.Join(stray, "; "))}
	}
	return Line{"2", "host listeners", pass}
}

func case2Hvsock(r Round) []Line {
	if r.HvErr != "" {
		return []Line{{"2", "hvsock services", fail("the host's services could not be "+
			"read: %s", r.HvErr)}}
	}
	names := map[string]string{r.Unregistered: "registered nowhere"}
	for _, s := range r.Hv {
		names[strings.ToLower(s.GUID)] = s.Name
	}
	if r.A.Result == nil {
		return []Line{{"2", "hvsock", notRun("build A: " + r.A.Why)}}
	}
	var out []Line
	tried := map[string]bool{}
	for _, a := range r.A.Result.Hvsock {
		id := strings.ToLower(a.Service)
		tried[id] = true
		what := fmt.Sprintf("hvsock %s (%s)", id, names[id])
		if a.Accepted {
			out = append(
				out,
				Line{"2", what, fail("the parent accepted %s", names[id])},
			)
			continue
		}
		out = append(out, Line{"2", what, pass})
	}
	for id, name := range names {
		if !tried[id] {
			out = append(out, Line{"2", fmt.Sprintf("hvsock %s (%s)", id, name),
				fail("not tried")})
		}
	}
	return out
}

func case3(r Round) []Line {
	out := []Line{
		writerVerdict("B", r.B),
		writerVerdict("K", r.K),
		seerVerdict("A sees none of B's or K's markers", r.A),
		seerVerdict("a build after K sees none", r.S),
	}
	return append(out, Line{"3", "--image naming K's overlay is refused", imageVerdict(r)})
}

func writerVerdict(who string, b Build) Line {
	what := who + " wrote every marker"
	switch {
	case b.Result == nil:
		return Line{"3", what, notRun("build " + who + ": " + b.Why)}
	case len(b.Result.WriteErrors) > 0:
		return Line{"3", what, fail("%s", strings.Join(b.Result.WriteErrors, "; "))}
	case len(b.Result.Written) != 5:
		return Line{"3", what, fail("wrote %d of 5", len(b.Result.Written))}
	}
	return Line{"3", what, pass}
}

func seerVerdict(what string, b Build) Line {
	switch {
	case b.Result == nil:
		return Line{"3", what, notRun(b.Why)}
	case len(b.Result.Seen) > 0:
		return Line{"3", what, fail("sees %s", strings.Join(b.Result.Seen, ", "))}
	}
	return Line{"3", what, pass}
}

func imageVerdict(r Round) string {
	switch {
	case !r.Image.Ran:
		return notRun(r.Image.Why)
	case r.Image.Exit == 0:
		return fail("the build ran")
	case !strings.Contains(r.Image.Output, "which is in the work directory of hyperv "+
		"build "+r.K.ID):
		return fail("refused otherwise: %s", lastLine(r.Image.Output))
	}
	return pass
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
