package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

func TestTeardown(t *testing.T) {
	t.Parallel()
	name := "warden-" + buildA
	cases := []struct {
		name     string
		setup    func(f *fakeHost)
		want     string // the error's code, "" for ok
		result   string
		attached int
		gone     bool
	}{
		{"absent", func(*fakeHost) {}, "", protocol.ResultAbsent, 0, true},
		{"present and free", func(f *fakeHost) { f.add(name, TypePrivate) },
			"", protocol.ResultRemoved, 0, true},
		{"attached to a running VM", func(f *fakeHost) {
			f.attached[f.add(name, TypePrivate)] = 2
		}, protocol.CodeInUse, protocol.ResultNotRemoved, 2, false},
		{"attached to a stopped VM", func(f *fakeHost) {
			f.attached[f.add(name, TypePrivate)] = 1
		}, protocol.CodeInUse, protocol.ResultNotRemoved, 1, false},
		{"not Private", func(f *fakeHost) { f.add(name, TypeInternal) },
			protocol.CodeSwitchWrongType, protocol.ResultNotRemoved, 0, false},
		{"held twice", func(f *fakeHost) {
			f.add(name, TypePrivate)
			f.add(name, TypePrivate)
		}, protocol.CodeAmbiguousName, protocol.ResultNotRemoved, 0, false},
		{"a removal the host refuses", func(f *fakeHost) {
			f.add(name, TypePrivate)
			f.fail["RemoveSwitchIfFree"] = errors.New("the host said no")
		}, protocol.CodeHostFailed, protocol.ResultNotRemoved, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newFake(t)
			host.addNAT(protocol.ServiceNAT, protocol.NATPrefix, protocol.HostIP)
			host.add("warden-"+buildB, TypePrivate)
			c.setup(host)
			before := host.snapshot()
			s, _ := newTestServer(host, testLimits())
			resp := ask(t, s, teardownLine(buildA))
			td := resp.Teardown
			if code(resp) != c.want || resp.OK != (c.want == "") || td == nil ||
				td.BuildSwitch != name || td.Result != c.result {
				t.Fatalf("got %+v %+v %+v", resp, resp.Error, td)
			}
			if c.attached > 0 && (td.Attached == nil || *td.Attached != c.attached) {
				t.Errorf("attached is %v, want %d", td.Attached, c.attached)
			}
			if c.attached == 0 && td.Attached != nil {
				t.Errorf("attached is set: %d", *td.Attached)
			}
			sws, _ := host.SwitchesNamed(t.Context(), name)
			if c.gone != (len(sws) == 0) {
				t.Errorf("the host has %d switches named %s", len(sws), name)
			}
			if !c.gone && host.snapshot() != before {
				t.Error("a refused teardown changed the host")
			}
			// Teardown never names a NAT, and never touches another switch.
			for _, call := range host.calls {
				if strings.Contains(call, "NAT") || strings.Contains(call, "-nat") ||
					strings.Contains(call, buildB) {
					t.Errorf("teardown made the call %q", call)
				}
			}
			if len(host.nats) != 1 {
				t.Error("teardown removed a NAT")
			}
		})
	}
}

// in_use reads as the example of the specification, and a second teardown
// of a removed switch is ok with absent.
func TestTeardownMessagesAndRepeat(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	id := host.add("warden-"+buildA, TypePrivate)
	host.attached[id] = 1
	s, _ := newTestServer(host, testLimits())
	resp := ask(t, s, teardownLine(buildA))
	want := "the switch warden-" + buildA + " has 1 VM network adapter attached"
	if resp.Error.Message != want || resp.Error.Fix != inUseFix {
		t.Errorf("got %+v", resp.Error)
	}
	host.attached[id] = 0
	if resp := ask(t, s, teardownLine(buildA)); !resp.OK ||
		resp.Teardown.Result != protocol.ResultRemoved {
		t.Errorf("got %+v", resp)
	}
	if host.called("RemoveSwitchIfFree "+id) != 2 {
		t.Errorf("the switch was not removed by its Id: %v", host.calls)
	}
	if resp := ask(t, s, teardownLine(buildA)); !resp.OK ||
		resp.Teardown.Result != protocol.ResultAbsent {
		t.Errorf("a second teardown got %+v", resp)
	}
}

// A host that cannot be read gives no teardown answer at all.
func TestTeardownUnreadHost(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	host.fail["SwitchesNamed"] = errors.New("the host said no")
	s, _ := newTestServer(host, testLimits())
	resp := ask(t, s, teardownLine(buildA))
	if code(resp) != protocol.CodeHostFailed || resp.Teardown != nil {
		t.Errorf("got %+v %+v", resp.Error, resp.Teardown)
	}
}
