package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

const (
	buildA = "k3v9x2ab"
	buildB = "zz00yy11"
)

func TestEnsureOnAnEmptyHost(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.address = "192.168.240.7" // the answer is the read-back, not the constant
	s, sink := newTestServer(host, testLimits())

	resp := ask(t, s, ensureLine(buildA, ""))
	if !resp.OK {
		t.Fatalf("got %+v", resp.Error)
	}
	n := resp.Network
	if n.BuildSwitch != "warden-"+buildA || !n.BuildSwitchCreated || !n.NATCreated ||
		n.NAT != protocol.ServiceNAT || n.NATPrefix != protocol.NATPrefix ||
		n.HostIP != "192.168.240.7" {
		t.Errorf("got %+v", n)
	}
	sws, _ := host.SwitchByID(t.Context(), n.BuildSwitchID)
	if len(sws) != 1 || sws[0].Type != TypePrivate || sws[0].Name != n.BuildSwitch {
		t.Errorf("build_switch_id names %v", sws)
	}
	sws, _ = host.SwitchByID(t.Context(), n.NATSwitchID)
	if len(sws) != 1 || sws[0].Type != TypeInternal || sws[0].Name != protocol.ServiceNAT {
		t.Errorf("nat_switch_id names %v", sws)
	}

	// Again: the call is idempotent and creates nothing.
	before := host.snapshot()
	again := ask(t, s, ensureLine(buildA, ""))
	if !again.OK || again.Network.BuildSwitchCreated || again.Network.NATCreated ||
		again.Network.BuildSwitchID != n.BuildSwitchID || host.snapshot() != before {
		t.Errorf("the second call got %+v", again.Network)
	}
	if got := sink.with(EventOperation); len(got) != 2 ||
		!strings.Contains(got[0], "made: the switch warden-"+buildA) ||
		!strings.Contains(got[1], "found: the switch warden-"+buildA) {
		t.Errorf("the log has %v", got)
	}
}

func TestEnsureWithADurableNetwork(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	id := host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1", "169.254.3.4")
	s, _ := newTestServer(host, testLimits())
	resp := ask(t, s, ensureLine(buildA, "warden-dev"))
	if !resp.OK {
		t.Fatalf("got %+v", resp.Error)
	}
	n := resp.Network
	if n.NAT != "warden-dev-nat" || n.NATCreated || n.NATPrefix != "10.9.0.0/24" ||
		n.HostIP != "10.9.0.1" || n.NATSwitchID != id || !n.BuildSwitchCreated {
		t.Errorf("got %+v", n)
	}
	if host.called("CreateNAT") != 0 {
		t.Error("a NAT was created beside the durable network's")
	}
}

// Every refusal that reading can find comes before the first change: the
// host is as it was, the build switch included.
func TestEnsureRefusalsChangeNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		network string
		setup   func(f *fakeHost)
		want    string
		message string
	}{
		{"the durable network's NAT is absent", "warden-dev", func(*fakeHost) {},
			protocol.CodeNATUnusable, "the durable network warden-dev has no NAT warden-dev-nat"},
		{"another NAT on the service's prefix", "", func(f *fakeHost) {
			f.addNAT("other", protocol.NATPrefix, protocol.HostIP)
		}, protocol.CodeNATUnusable, "the host already has the NAT other"},
		{"another NAT on another prefix", "", func(f *fakeHost) {
			f.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
		}, protocol.CodeNATUnusable, "the host already has the NAT warden-dev-nat"},
		{"the service's switch without its NAT", "", func(f *fakeHost) {
			f.add(protocol.ServiceNAT, TypeInternal)
		}, protocol.CodeNATUnusable, "exists without its NAT"},
		{"a NAT whose switch is absent", "", func(f *fakeHost) {
			f.nats = append(f.nats, NAT{Name: protocol.ServiceNAT, Prefix: protocol.NATPrefix})
		}, protocol.CodeNATUnusable, "has no vSwitch"},
		{"a NAT whose switch is held twice", "warden-dev", func(f *fakeHost) {
			f.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
			f.add("warden-dev-nat", TypeInternal)
		}, protocol.CodeAmbiguousName, "2 switches are named warden-dev-nat"},
		{"a NAT whose switch is External", "warden-dev", func(f *fakeHost) {
			f.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
			f.switches[0].Type = "External"
		}, protocol.CodeSwitchWrongType, "exists as External, expected Internal"},
		{"a NAT with no IPv4 prefix", "warden-dev", func(f *fakeHost) {
			f.addNAT("warden-dev-nat", "fd00::/64", "10.9.0.1")
		}, protocol.CodeNATUnusable, "has no IPv4 prefix"},
		{"a NAT with no address in its prefix", "", func(f *fakeHost) {
			f.addNAT(protocol.ServiceNAT, protocol.NATPrefix, "10.0.0.1")
		}, protocol.CodeNATUnusable, "has no address in its prefix 192.168.240.0/20"},
		{"a NAT with two addresses in its prefix", "", func(f *fakeHost) {
			f.addNAT(protocol.ServiceNAT, protocol.NATPrefix, "192.168.240.1", "192.168.240.2")
		}, protocol.CodeNATUnusable, "has more than one address in its prefix"},
		{"a build switch of the wrong type", "", func(f *fakeHost) {
			f.add("warden-"+buildA, TypeInternal)
		}, protocol.CodeSwitchWrongType, "exists as Internal, expected Private"},
		{"a build switch held twice", "", func(f *fakeHost) {
			f.add("warden-"+buildA, TypePrivate)
			f.add("warden-"+buildA, TypePrivate)
		}, protocol.CodeAmbiguousName, "2 switches are named warden-" + buildA},
		{"a build switch whose name differs in case", "", func(f *fakeHost) {
			f.add("WARDEN-"+buildA, TypePrivate)
		}, protocol.CodeHostFailed, "the host returned a switch named WARDEN-"},
		{"the 65th build switch", "", func(f *fakeHost) {
			for i := range 63 {
				f.add("warden-000000"+string(rune('a'+i/26))+string(rune('a'+i%26)),
					TypePrivate)
			}
			f.add("warden-zzzzzzzz", TypeInternal) // any type counts
		}, protocol.CodeTooManyNetworks, "the host has 64 switches named warden-<build ID>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newFake(t)
			c.setup(host)
			before := host.snapshot()
			s, _ := newTestServer(host, testLimits())
			resp := ask(t, s, ensureLine(buildA, c.network))
			if code(resp) != c.want || !strings.Contains(resp.Error.Message, c.message) {
				t.Errorf("got %+v, want %s %q", resp.Error, c.want, c.message)
			}
			if resp.Network != nil || host.snapshot() != before {
				t.Errorf("the refusal changed the host or carries an answer")
			}
			for _, call := range []string{"Create", "Add", "Remove"} {
				if host.called(call) != 0 {
					t.Errorf("the refusal made a %s call: %v", call, host.calls)
				}
			}
		})
	}
}

// An existing build switch passes at the cap: the cap bounds creation.
func TestEnsureExistingSwitchAtTheCap(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	for i := range 63 {
		host.add("warden-000000"+string(rune('a'+i/26))+string(rune('a'+i%26)), TypePrivate)
	}
	host.add("warden-"+buildA, TypePrivate)
	s, _ := newTestServer(host, testLimits())
	if resp := ask(t, s, ensureLine(buildA, "")); !resp.OK || resp.Network.BuildSwitchCreated {
		t.Errorf("got %+v %+v", resp.Error, resp.Network)
	}
	if resp := ask(t, s, ensureLine(buildB, "")); code(resp) != protocol.CodeTooManyNetworks {
		t.Errorf("a 65th switch got %+v", resp.Error)
	}
}

// A request that fails after it created something removes exactly what it
// created, last first, and leaves the host as it was.
func TestEnsureRollsBack(t *testing.T) {
	t.Parallel()
	boom := errors.New("the host said no")
	cases := []struct {
		name  string
		setup func(f *fakeHost)
		want  string
	}{
		{"the NAT's switch", func(f *fakeHost) {
			f.gateCreate(protocol.ServiceNAT, boom)
		}, protocol.CodeHostFailed},
		{"the address", func(f *fakeHost) { f.fail["AddHostAddress"] = boom },
			protocol.CodeHostFailed},
		{"the NAT", func(f *fakeHost) { f.fail["CreateNAT"] = boom },
			protocol.CodeHostFailed},
		{"the read-back of the address", func(f *fakeHost) { f.address = "10.1.1.1" },
			protocol.CodeNATUnusable},
		{"the read-back of the build switch", func(f *fakeHost) {
			f.createdType = "Internal"
		}, protocol.CodeSwitchWrongType},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newFake(t)
			other := host.add("warden-"+buildB, TypePrivate)
			c.setup(host)
			before := host.snapshot()
			s, _ := newTestServer(host, testLimits())
			resp := ask(t, s, ensureLine(buildA, ""))
			if code(resp) != c.want || resp.Network != nil {
				t.Fatalf("got %+v", resp)
			}
			if strings.Contains(resp.Error.Message, "still on the host") {
				t.Errorf("the rollback left something: %s", resp.Error.Message)
			}
			if host.snapshot() != before {
				t.Errorf("the host is %s, was %s", host.snapshot(), before)
			}
			if sws, _ := host.SwitchByID(t.Context(), other); len(sws) != 1 {
				t.Error("the rollback removed a switch the request did not create")
			}
		})
	}
}

// gateCreate makes CreateSwitch fail for one name only.
func (f *fakeHost) gateCreate(name string, err error) {
	f.failCreate, f.failCreateErr = name, err
}

// When a removal fails, the message names what remains and the fix removes
// it.
func TestEnsureRollbackNamesWhatRemains(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.fail["CreateNAT"] = errors.New("the host said no")
	host.fail["RemoveSwitch"] = errors.New("still no")
	s, sink := newTestServer(host, testLimits())
	resp := ask(t, s, ensureLine(buildA, ""))
	want := "create the NAT buildwarden-hyperv-service-nat: the host said no; " +
		"still on the host: the switch buildwarden-hyperv-service-nat, " +
		"the switch warden-" + buildA
	if code(resp) != protocol.CodeHostFailed || resp.Error.Message != want {
		t.Errorf("got %+v", resp.Error)
	}
	if !strings.Contains(resp.Error.Fix, "Remove-VMSwitch -Name buildwarden-hyperv-service-nat") ||
		!strings.Contains(resp.Error.Fix, "teardown_network --build-id "+buildA) {
		t.Errorf("the fix is %q", resp.Error.Fix)
	}
	if got := sink.with(EventOperation); len(got) != 1 ||
		!strings.Contains(got[0], "not removed: the switch buildwarden-hyperv-service-nat") {
		t.Errorf("the log has %v", got)
	}
}

// Two ensure_network calls started together on an empty host make one NAT.
func TestEnsureOneAtATime(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	s, _ := newTestServer(host, testLimits())
	results := make(chan protocol.Response, 2)
	for _, id := range []string{buildA, buildB} {
		go func() { results <- ask(t, s, ensureLine(id, "")) }()
	}
	created := 0
	for range 2 {
		resp := <-results
		if !resp.OK {
			t.Fatalf("got %+v", resp.Error)
		}
		if resp.Network.NATCreated {
			created++
		}
	}
	if created != 1 || host.called("CreateNAT") != 1 {
		t.Errorf("%d answers say the NAT was created; CreateNAT ran %d times",
			created, host.called("CreateNAT"))
	}
}
