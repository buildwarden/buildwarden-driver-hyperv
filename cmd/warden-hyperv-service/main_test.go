//go:build windows

package main

import (
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

func TestCommands(t *testing.T) {
	t.Parallel()
	const refusal = "ERROR: run is started by the service control manager\n" +
		"To fix: install the service: warden-hyperv-service.exe install (elevated)\n"
	cases := []struct {
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{nil, exitUsage, "", usage},
		{[]string{"bogus"}, exitUsage, "", usage},
		{[]string{"--help"}, exitDone, usage, ""},
		{[]string{"--help", "extra"}, exitUsage, "", usage},
		{[]string{"help"}, exitUsage, "", usage},
		{[]string{"-h"}, exitUsage, "", usage},
		{[]string{"-help"}, exitUsage, "", usage},
		{[]string{"/?"}, exitUsage, "", usage},
		{[]string{"version"}, exitDone, "warden-hyperv-service dev (protocol 3)\n", ""},
		{[]string{"version", "extra"}, exitUsage, "", usage},
		{[]string{"install", "--force"}, exitUsage, "", usage},
		{[]string{"run"}, exitFailed, "", refusal},
		{[]string{"request"}, exitUsage, "", usage},
		{[]string{"request", "run_script"}, exitUsage, "", usage},
		{[]string{"request", "ping", "--build-id"}, exitUsage, "", usage},
		{[]string{"request", "ping", "--other", "x"}, exitUsage, "", usage},
		{[]string{"request", "--help"}, exitUsage, "", usage},
		{[]string{"request", "ensure_network", "--build-id=k3v9x2ab"}, exitUsage, "", usage},
		{[]string{"request", "ensure_network", "--build-id", "k3v9x2ab", "--network=dev"},
			exitUsage, "", usage},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			t.Parallel()
			var stdout, stderr strings.Builder
			if got := run(c.args, &stdout, &stderr); got != c.code {
				t.Errorf("exit code %d, want %d", got, c.code)
			}
			if stdout.String() != c.stdout || stderr.String() != c.stderr {
				t.Errorf("printed %q and %q", stdout.String(), stderr.String())
			}
		})
	}
}

// request sends what it is given, unchecked, spelled as on the wire.
func TestParseRequest(t *testing.T) {
	t.Parallel()
	req, ok := parseRequest([]string{"ensure_network", "--build-id", "NOT valid",
		"--network", ""})
	want := protocol.Request{Version: 3, Op: protocol.OpEnsureNetwork, BuildID: "NOT valid",
		HasBuildID: true, HasNetwork: true}
	if !ok || req != want {
		t.Errorf("got %+v %v", req, ok)
	}
	req, ok = parseRequest([]string{"ping"})
	if want := (protocol.Request{Version: 3, Op: protocol.OpPing}); !ok || req != want {
		t.Errorf("got %+v %v", req, ok)
	}
}

// A flag takes its value as the next argument and in no other spelling.
func TestParseRequestRefuses(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"ensure_network", "--build-id=k3v9x2ab"},
		{"ensure_network", "--network=dev", "--build-id", "k3v9x2ab"},
		{"ensure_network", "--build-id"},
		{"ensure_network", "-build-id", "k3v9x2ab"},
		{"ensure_network", "k3v9x2ab"},
	} {
		if req, ok := parseRequest(args); ok {
			t.Errorf("%q was taken as %+v", args, req)
		}
	}
}
