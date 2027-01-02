package hyperv

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
)

func TestRelayNotesRoundTrip(t *testing.T) {
	ip := netip.MustParseAddr("10.200.0.7")
	gotIP, gotSw := parseRelayNote(relayNotes(ip, "warden-dev-3"))
	if gotIP != ip || gotSw != "warden-dev-3" {
		t.Errorf("parsed %v %q", gotIP, gotSw)
	}
	if ip, sw := parseRelayNote("edited by hand warden-relay-ip=bogus"); ip.IsValid() ||
		sw != "" {
		t.Errorf("malformed notes parsed as %v %q", ip, sw)
	}
}

// TestAllocRelayIP: the lowest host of the prefix that is not the network,
// broadcast, host IP or recorded in a relay VM's Notes.
func TestAllocRelayIP(t *testing.T) {
	pfx := netip.MustParsePrefix("192.168.240.0/20")
	host := netip.MustParseAddr("192.168.240.1")
	tests := []struct {
		name  string
		notes map[string]string
		want  string
	}{
		{"empty host", nil, "192.168.240.2"},
		{"recorded skipped", map[string]string{
			"warden-relay-a": relayNotes(netip.MustParseAddr("192.168.240.2"), "w-a"),
			"warden-relay-b": relayNotes(netip.MustParseAddr("192.168.240.3"), "w-b"),
		}, "192.168.240.4"},
		{"a gap is reused", map[string]string{
			"warden-relay-b": relayNotes(netip.MustParseAddr("192.168.240.3"), "w-b"),
		}, "192.168.240.2"},
		{"outside the prefix ignored", map[string]string{
			"warden-relay-x": relayNotes(netip.MustParseAddr("172.31.0.2"), "w-x"),
		}, "192.168.240.2"},
	}
	for _, tt := range tests {
		got, err := allocRelayIP("dev-nat", pfx, host, tt.notes)
		if err != nil || got != netip.MustParseAddr(tt.want) {
			t.Errorf("%s: got %v, %v; want %s", tt.name, got, err, tt.want)
		}
	}
	// The host not at .1: the network address is never taken.
	got, err := allocRelayIP("dev-nat", netip.MustParsePrefix("10.200.0.0/24"),
		netip.MustParseAddr("10.200.0.9"), nil)
	if err != nil || got != netip.MustParseAddr("10.200.0.1") {
		t.Errorf("host at .9: got %v, %v", got, err)
	}
}

// TestAllocRelayIPFull: a /30 holds two hosts, the host IP and one relay; a
// second relay is refused naming the first's VM and `warden clean`, and the
// broadcast address is never handed out.
func TestAllocRelayIPFull(t *testing.T) {
	pfx := netip.MustParsePrefix("10.200.0.0/30")
	host := netip.MustParseAddr("10.200.0.1")
	got, err := allocRelayIP("dev-nat", pfx, host, nil)
	if err != nil || got != netip.MustParseAddr("10.200.0.2") {
		t.Fatalf("got %v, %v", got, err)
	}
	notes := map[string]string{"warden-relay-held": relayNotes(got, "warden-held")}
	_, err = allocRelayIP("dev-nat", pfx, host, notes)
	var fe *driver.FixableError
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "warden-relay-held (10.200.0.2)") ||
		!strings.Contains(fe.Fix, "warden clean --driver hyperv") ||
		!strings.Contains(fe.Fix, "--nat-prefix") {
		t.Fatalf("err = %v", err)
	}
}

// TestAllocateRelay: the relay's address is the lowest the NAT has free by
// the relay VMs' Notes, on the build's own switch.
func TestAllocateRelay(t *testing.T) {
	ctx := context.Background()
	pfx := netip.MustParsePrefix("192.168.240.0/20")
	host := netip.MustParseAddr("192.168.240.1")
	fp := &fakeProv{notes: map[string]string{"warden-relay-z": relayNotes(
		netip.MustParseAddr("192.168.240.2"), "warden-0a1b2c3d")}}
	got, err := allocateRelay(ctx, fp, "dev-nat", pfx, host, "warden-abc")
	if err != nil || got.IP != netip.MustParseAddr("192.168.240.3") ||
		got.BuildSwitch != "warden-abc" {
		t.Errorf("got %+v, %v", got, err)
	}
	v6 := netip.MustParsePrefix("fd00::/64")
	if _, err := allocateRelay(ctx, fp, "dev-nat", v6, host, "warden-abc"); err == nil {
		t.Error("an IPv6 prefix was accepted")
	}
}
