package service

import (
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Every refusal a request's own text earns leaves the host untouched: the
// fake records no call.
func TestRefusedRequestsLeaveTheHostUntouched(t *testing.T) {
	t.Parallel()
	long := `{"version":3,"op":"ping","x":"` + strings.Repeat("a", 4096) + `"}`
	atCap := `{"version":3,"op":"ping",` + strings.Repeat(" ", 4096-27) + `}`
	cases := []struct{ name, line, want string }{
		{"one byte over the cap", atCap + " \n", protocol.CodeRequestTooLarge},
		{"no newline within the cap", long, protocol.CodeRequestTooLarge},
		{"not an object", `[3]` + "\n", protocol.CodeBadRequest},
		{"not JSON", `{"version":3,` + "\n", protocol.CodeBadRequest},
		{"an unknown member", `{"version":3,"op":"ping","spec":{}}` + "\n",
			protocol.CodeBadRequest},
		{"a member twice", `{"version":3,"op":"ping","op":"ping"}` + "\n",
			protocol.CodeBadRequest},
		{"a wrong type", `{"version":3,"op":7}` + "\n", protocol.CodeBadRequest},
		{"a version that is not an integer", `{"version":"3","op":"ping"}` + "\n",
			protocol.CodeBadRequest},
		{"no version", `{"op":"ping"}` + "\n", protocol.CodeBadRequest},
		{"no op", `{"version":3}` + "\n", protocol.CodeBadRequest},
		{"build_id with ping", `{"version":3,"op":"ping","build_id":"abcdefgh"}` + "\n",
			protocol.CodeBadRequest},
		{"network with teardown_network",
			`{"version":3,"op":"teardown_network","build_id":"abcdefgh","network":"dev"}` +
				"\n", protocol.CodeBadRequest},
		{"no build_id", `{"version":3,"op":"ensure_network"}` + "\n",
			protocol.CodeBadRequest},
		{"version 2", `{"version":2,"op":"ensure_network","spec":{}}` + "\n",
			protocol.CodeVersionMismatch},
		{"version 4", `{"version":4,"op":"ping"}` + "\n", protocol.CodeVersionMismatch},
		{"an unknown op", `{"version":3,"op":"run"}` + "\n", protocol.CodeUnknownOp},
		{"a bad build ID", ensureLine("ABCDEFGH", "") + "\n", protocol.CodeInvalidBuildID},
		{"a bad network", ensureLine("abcdefgh", "Dev") + "\n",
			protocol.CodeInvalidNetwork},
		{"an empty network",
			`{"version":3,"op":"ensure_network","build_id":"abcdefgh","network":""}` + "\n",
			protocol.CodeInvalidNetwork},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newFake(t)
			s, _ := newTestServer(host, testLimits())
			got := send(t, s, c.line)
			resp, err := protocol.DecodeResponse([]byte(strings.TrimSuffix(got, "\n")))
			if err != nil {
				t.Fatalf("response %q: %v", got, err)
			}
			if code(resp) != c.want || resp.OK || resp.Version != protocol.Version {
				t.Errorf("got %s, want the code %s", got, c.want)
			}
			if resp.Network != nil || resp.Teardown != nil {
				t.Errorf("a refusal carries an answer: %s", got)
			}
			if n := len(host.calls); n != 0 {
				t.Errorf("the host was called %d times: %v", n, host.calls)
			}
		})
	}
}

// A request exactly at the cap is read, not refused for its size.
func TestRequestAtTheCap(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(newFake(t), testLimits())
	line := `{"version":3,"op":"ping"` + strings.Repeat(" ", 4096-26) + `}`
	if len(line)+1 != protocol.MaxRequestBytes {
		t.Fatalf("the line is %d bytes with its newline", len(line)+1)
	}
	if resp := ask(t, s, line); !resp.OK {
		t.Errorf("got %+v", resp.Error)
	}
}

// A refusal's message never repeats the request's text.
func TestRefusalDoesNotRepeatTheRequest(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(newFake(t), testLimits())
	for _, line := range []string{
		`{"version":3,"op":"zzzmarker"}`,
		`{"version":3,"op":"ensure_network","build_id":"zzzmarker"}`,
		ensureLine("abcdefgh", "zzzmarker!"),
		`{"version":3,"op":"ping","zzzmarker":1}`,
	} {
		resp := ask(t, s, line)
		if resp.OK || strings.Contains(resp.Error.Message+resp.Error.Fix, "zzzmarker") {
			t.Errorf("%s: got %+v", line, resp.Error)
		}
	}
}

func TestPing(t *testing.T) {
	t.Parallel()
	host := newFake(t)
	s, sink := newTestServer(host, testLimits())
	// A ping does not wait for the operation lock.
	s.lock <- struct{}{}
	resp := ask(t, s, `{"version":3,"op":"ping"}`)
	if !resp.OK || resp.ServiceVersion != "1.2.3-test" || resp.Version != 3 {
		t.Errorf("got %+v", resp)
	}
	if len(host.calls) != 0 || len(sink.entries) != 0 {
		t.Errorf("a ping reached the host or the log: %v %v", host.calls, sink.entries)
	}
}
