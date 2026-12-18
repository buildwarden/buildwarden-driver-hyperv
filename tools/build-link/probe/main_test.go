package main

import (
	"errors"
	"testing"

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
