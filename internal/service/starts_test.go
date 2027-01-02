package service

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// names is the calls the host has seen, each without its values.
func (f *fakeHost) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		name, _, _ := strings.Cut(c, " ")
		out = append(out, name)
	}
	return out
}

// Each call of Host is one start of PowerShell (TestScriptsAreConstants),
// so the calls an operation makes are what it costs. This pins them, in
// order, for every path of both operations: a change that adds a call to a
// path fails here.
func TestHostCallsOfEachPath(t *testing.T) {
	t.Parallel()
	const (
		read   = "ReadNetwork"
		create = "CreateSwitch"
	)
	boom := errors.New("the host said no")
	durable := func(f *fakeHost) { f.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1") }
	own := func(f *fakeHost) {
		f.addNAT(protocol.ServiceNAT, protocol.NATPrefix, protocol.HostIP)
	}
	name := "warden-" + buildA
	cases := []struct {
		name    string
		line    string
		setup   func(f *fakeHost)
		code    string
		want    []string
		remains bool
	}{
		// ensure_network that succeeds.
		{"ensure: the durable network's NAT is there", ensureLine(buildA, "warden-dev"),
			durable, "", []string{read, create, read}, false},
		{"ensure: the service's NAT is there", ensureLine(buildA, ""),
			own, "", []string{read, create, read}, false},
		{"ensure: the build switch is there already", ensureLine(buildA, "warden-dev"),
			func(f *fakeHost) { durable(f); f.add(name, TypePrivate) },
			"", []string{read, read}, false},
		{"ensure: the service's NAT is made", ensureLine(buildA, ""), func(*fakeHost) {},
			"", []string{read, create, create, "AddHostAddress", "CreateNAT", read}, false},

		// ensure_network refused by what it read: one call, and no change.
		{"ensure refused: the durable network has no NAT", ensureLine(buildA, "warden-dev"),
			func(*fakeHost) {}, protocol.CodeNATUnusable, []string{read}, false},
		{"ensure refused: another NAT", ensureLine(buildA, ""),
			durable, protocol.CodeNATUnusable, []string{read}, false},
		{"ensure refused: the NAT has no address in its prefix", ensureLine(buildA, ""),
			func(f *fakeHost) { f.addNAT(protocol.ServiceNAT, protocol.NATPrefix, "10.0.0.1") },
			protocol.CodeNATUnusable, []string{read}, false},
		{"ensure refused: the NAT's switch is held twice", ensureLine(buildA, "warden-dev"),
			func(f *fakeHost) { durable(f); f.add("warden-dev-nat", TypeInternal) },
			protocol.CodeAmbiguousName, []string{read}, false},
		{"ensure refused: the build switch is of another type", ensureLine(buildA, ""),
			func(f *fakeHost) { own(f); f.add(name, TypeInternal) },
			protocol.CodeSwitchWrongType, []string{read}, false},
		{"ensure refused: the cap", ensureLine(buildA, ""), func(f *fakeHost) {
			own(f)
			for i := range 64 {
				f.add("warden-000000"+string(rune('a'+i/26))+string(rune('a'+i%26)),
					TypePrivate)
			}
		}, protocol.CodeTooManyNetworks, []string{read}, false},
		{"ensure refused: the host cannot be read", ensureLine(buildA, ""),
			func(f *fakeHost) { f.fail[read] = boom },
			protocol.CodeHostFailed, []string{read}, false},

		// ensure_network that fails after a change: the rollback is one
		// call for each thing it removes, and one read for each thing whose
		// creating call failed.
		{"ensure rolled back: the build switch's creation failed", ensureLine(buildA, ""),
			func(f *fakeHost) { own(f); f.gateCreate(name, boom) },
			protocol.CodeHostFailed, []string{read, create, "SwitchesNamed"}, false},
		{"ensure rolled back: the read after the creation failed",
			ensureLine(buildA, "warden-dev"),
			func(f *fakeHost) { durable(f); f.failRead[2] = boom },
			protocol.CodeHostFailed, []string{read, create, read, "RemoveSwitch"}, false},
		{"ensure rolled back: the build switch read back as another type",
			ensureLine(buildA, "warden-dev"),
			func(f *fakeHost) { durable(f); f.createdType = "Internal" },
			protocol.CodeSwitchWrongType, []string{read, create, read, "RemoveSwitch"}, false},
		{"ensure rolled back: the NAT's switch's creation failed", ensureLine(buildA, ""),
			func(f *fakeHost) { f.gateCreate(protocol.ServiceNAT, boom) },
			protocol.CodeHostFailed,
			[]string{read, create, create, "SwitchesNamed", "RemoveSwitch"}, false},
		{"ensure rolled back: the address failed", ensureLine(buildA, ""),
			func(f *fakeHost) { f.fail["AddHostAddress"] = boom },
			protocol.CodeHostFailed,
			[]string{read, create, create, "AddHostAddress", "RemoveSwitch", "RemoveSwitch"},
			false},
		{"ensure rolled back: the NAT's creation failed", ensureLine(buildA, ""),
			func(f *fakeHost) { f.fail["CreateNAT"] = boom },
			protocol.CodeHostFailed,
			[]string{read, create, create, "AddHostAddress", "CreateNAT", "NATs",
				"RemoveSwitch", "RemoveSwitch"}, false},
		{"ensure rolled back: the NAT read back unusable", ensureLine(buildA, ""),
			func(f *fakeHost) { f.address = "10.1.1.1" },
			protocol.CodeNATUnusable,
			[]string{read, create, create, "AddHostAddress", "CreateNAT", read,
				"RemoveNAT", "RemoveSwitch", "RemoveSwitch"}, false},
		{"ensure rolled back: a removal failed", ensureLine(buildA, "warden-dev"),
			func(f *fakeHost) {
				durable(f)
				f.createdType = "Internal"
				f.fail["RemoveSwitch"] = boom
			},
			protocol.CodeSwitchWrongType, []string{read, create, read, "RemoveSwitch"}, true},

		// teardown_network.
		{"teardown: absent", teardownLine(buildA), own, "", []string{"SwitchesNamed"}, false},
		{"teardown: removed", teardownLine(buildA),
			func(f *fakeHost) { f.add(name, TypePrivate) },
			"", []string{"SwitchesNamed", "RemoveSwitchIfFree"}, false},
		{"teardown: in use", teardownLine(buildA),
			func(f *fakeHost) { f.attached[f.add(name, TypePrivate)] = 1 },
			protocol.CodeInUse, []string{"SwitchesNamed", "RemoveSwitchIfFree"}, false},
		{"teardown: the removal failed", teardownLine(buildA),
			func(f *fakeHost) { f.add(name, TypePrivate); f.fail["RemoveSwitchIfFree"] = boom },
			protocol.CodeHostFailed, []string{"SwitchesNamed", "RemoveSwitchIfFree"}, false},
		{"teardown refused: not Private", teardownLine(buildA),
			func(f *fakeHost) { f.add(name, TypeInternal) },
			protocol.CodeSwitchWrongType, []string{"SwitchesNamed"}, false},
		{"teardown refused: held twice", teardownLine(buildA),
			func(f *fakeHost) { f.add(name, TypePrivate); f.add(name, TypePrivate) },
			protocol.CodeAmbiguousName, []string{"SwitchesNamed"}, false},
		{"teardown refused: the host cannot be read", teardownLine(buildA),
			func(f *fakeHost) { f.fail["SwitchesNamed"] = boom },
			protocol.CodeHostFailed, []string{"SwitchesNamed"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newFake(t)
			c.setup(host)
			s, _ := newTestServer(host, testLimits())
			resp := ask(t, s, c.line)
			if code(resp) != c.code {
				t.Fatalf("got %+v", resp.Error)
			}
			if got := host.names(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the host calls are %v, want %v", got, c.want)
			}
			if resp.Error != nil &&
				strings.Contains(resp.Error.Message, "still on the host") != c.remains {
				t.Errorf("the message is %q", resp.Error.Message)
			}
		})
	}
}

// The read is one call for every request, whatever the host holds: the
// number of switches and NATs on the host adds none.
func TestEnsureCallsDoNotGrowWithTheHost(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
	for i := range 40 {
		host.add("warden-000000"+string(rune('a'+i/26))+string(rune('a'+i%26)), TypePrivate)
		host.add("lab-"+string(rune('a'+i/26))+string(rune('a'+i%26)), "External")
	}
	s, _ := newTestServer(host, testLimits())
	if resp := ask(t, s, ensureLine(buildA, "warden-dev")); !resp.OK {
		t.Fatalf("got %+v", resp.Error)
	}
	if got := host.names(); len(got) != 3 {
		t.Errorf("the host calls are %v", got)
	}
}

// A read that failed names the part of it that did, when the host said
// which, and the request changes nothing.
func TestEnsureNamesTheReadThatFailed(t *testing.T) {
	t.Parallel()
	boom := errors.New("the host said no")
	for want, err := range map[string]error{
		"read the switches: the host said no": &StepError{Step: StepSwitches, Err: boom},
		"read the NATs: the host said no":     &StepError{Step: StepNATs, Err: boom},
		"read the host addresses of warden-dev-nat: the host said no": &StepError{
			Step: StepAddresses, Err: boom},
		"read the network: the host said no": boom,
	} {
		host := newFake(t)
		host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
		host.failRead[1] = err
		before := host.snapshot()
		s, _ := newTestServer(host, testLimits())
		resp := ask(t, s, ensureLine(buildA, "warden-dev"))
		if code(resp) != protocol.CodeHostFailed || resp.Error.Message != want {
			t.Errorf("got %+v, want %q", resp.Error, want)
		}
		if host.snapshot() != before || len(host.names()) != 1 {
			t.Errorf("the refusal changed the host or read it again: %v", host.names())
		}
	}
}

// An Id the read returned that is not a GUID stops the request before it
// judges or changes anything, whichever switch holds it.
func TestEnsureChecksEveryIDOfTheRead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"warden-" + buildA, "warden-dev-nat", "unrelated"} {
		host := newFake(t)
		host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
		if name != "warden-dev-nat" {
			host.add(name, TypePrivate)
		}
		for i := range host.switches {
			if host.switches[i].Name == name {
				host.addrs["{not-a-guid}"] = host.addrs[host.switches[i].ID]
				host.switches[i].ID = "{not-a-guid}"
			}
		}
		s, _ := newTestServer(host, testLimits())
		resp := ask(t, s, ensureLine(buildA, "warden-dev"))
		if code(resp) != protocol.CodeHostFailed ||
			!strings.Contains(resp.Error.Message, "a switch Id that is not a GUID") {
			t.Errorf("%s: got %+v", name, resp.Error)
		}
		if got := host.names(); len(got) != 1 {
			t.Errorf("%s: the host calls are %v", name, got)
		}
	}
}

// The answer is the second read's, not the first's: what the host holds
// after the changes is what the request answers with or is refused by.
func TestEnsureAnswersFromTheSecondRead(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	id := host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
	host.gate["CreateSwitch"] = make(chan struct{})
	s, _ := newTestServer(host, testLimits())
	done := make(chan protocol.Response, 1)
	go func() { done <- ask(t, s, ensureLine(buildA, "warden-dev")) }()
	<-host.entered
	host.mu.Lock()
	host.addrs[id] = []string{"10.9.0.77"} // the NAT changes between the two reads
	host.mu.Unlock()
	close(host.gate["CreateSwitch"])
	if resp := <-done; !resp.OK || resp.Network.HostIP != "10.9.0.77" {
		t.Errorf("got %+v %+v", resp.Error, resp.Network)
	}

	// A NAT that is gone at the second read is a failure, and the build
	// switch this request created is removed.
	host = newFake(t)
	host.addNAT("warden-dev-nat", "10.9.0.0/24", "10.9.0.1")
	host.gate["CreateSwitch"] = make(chan struct{})
	s, _ = newTestServer(host, testLimits())
	go func() { done <- ask(t, s, ensureLine(buildA, "warden-dev")) }()
	<-host.entered
	host.mu.Lock()
	host.nats = nil
	host.mu.Unlock()
	close(host.gate["CreateSwitch"])
	resp := <-done
	if code(resp) != protocol.CodeHostFailed || resp.Error.Message !=
		"read the NAT warden-dev-nat: the host no longer has it" {
		t.Errorf("got %+v", resp.Error)
	}
	if sws, _ := host.SwitchesNamed(t.Context(), "warden-"+buildA); len(sws) != 0 {
		t.Error("the build switch was not rolled back")
	}
}

// teardown_network when the read after the removal cannot be taken: no
// teardown answer, and the message names the read, or the removal when
// that failed too.
func TestTeardownUnreadAfterTheRemoval(t *testing.T) {
	t.Parallel()
	name := "warden-" + buildA
	for want, removalFails := range map[string]bool{
		"read the switch " + name + ": the read failed":    false,
		"remove the switch " + name + ": the host said no": true,
	} {
		host := newFake(t)
		host.add(name, TypePrivate)
		host.failAfter["RemoveSwitchIfFree"] = errors.New("the read failed")
		if removalFails {
			host.fail["RemoveSwitchIfFree"] = errors.New("the host said no")
		}
		s, _ := newTestServer(host, testLimits())
		resp := ask(t, s, teardownLine(buildA))
		if code(resp) != protocol.CodeHostFailed || resp.Teardown != nil ||
			resp.Error.Message != want {
			t.Errorf("got %+v %+v, want %q", resp.Error, resp.Teardown, want)
		}
	}
	// A removal still running at the limit is a timeout that names it.
	host := newFake(t)
	host.add(name, TypePrivate)
	host.gate["RemoveSwitchIfFree"] = make(chan struct{})
	limits := testLimits()
	limits.Teardown = short
	s, _ := newTestServer(host, limits)
	resp := ask(t, s, teardownLine(buildA))
	if code(resp) != protocol.CodeTimeout || resp.Teardown != nil ||
		!strings.HasPrefix(resp.Error.Message, "remove the switch "+name+" did not finish") {
		t.Errorf("got %+v %+v", resp.Error, resp.Teardown)
	}
}

// teardown_network on a switch with adapters attached answers in_use with
// the count when the call that counted returned an error after the count.
func TestTeardownInUseWhenTheCallFailedAfterTheCount(t *testing.T) {
	t.Parallel()
	name := "warden-" + buildA
	host := newFake(t)
	host.attached[host.add(name, TypePrivate)] = 2
	host.failAfter["RemoveSwitchIfFree"] = errors.New("the read failed")
	s, _ := newTestServer(host, testLimits())
	resp := ask(t, s, teardownLine(buildA))
	if code(resp) != protocol.CodeInUse || resp.Teardown == nil ||
		resp.Teardown.BuildSwitch != name ||
		resp.Teardown.Result != protocol.ResultNotRemoved ||
		resp.Teardown.Attached == nil || *resp.Teardown.Attached != 2 {
		t.Fatalf("got %+v %+v", resp.Error, resp.Teardown)
	}
	if len(host.withID(host.switches[0].ID)) != 1 {
		t.Error("the switch was removed")
	}
}

// A rollback whose removing call cannot read the host again reports the
// thing as still there.
func TestRollbackUnreadAfterARemoval(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.address = "10.1.1.1" // the NAT reads back unusable
	host.failAfter["RemoveNAT"] = errors.New("the read failed")
	s, _ := newTestServer(host, testLimits())
	resp := ask(t, s, ensureLine(buildA, ""))
	if code(resp) != protocol.CodeNATUnusable || !strings.HasSuffix(resp.Error.Message,
		"; still on the host: the NAT "+protocol.ServiceNAT) {
		t.Errorf("got %+v", resp.Error)
	}
}
