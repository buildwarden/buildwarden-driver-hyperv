package hyperv

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// The per-build relay address and durable build switch (Decisions 4, 7). Both
// are read from Hyper-V itself, so every warden process sees the same state
// whether a relay VM is running, stopped, kept by --keep-vms or left by a
// crash: a relay VM's Notes record its address and switch, and an attached
// adapter holds a switch. StartRelay runs the allocation and creates the relay
// VM under driver.HostLock(networkLock), so two builds never pick the same
// address or switch.

// networkLock is the host lock the allocation and the relay VM's creation
// run under.
const networkLock = "hyperv-network"

const (
	notesIPKey     = "warden-relay-ip="
	notesSwitchKey = "warden-relay-switch="
)

// relayNotes is the Notes a relay VM is created with.
func relayNotes(ip netip.Addr, buildSwitch string) string {
	return notesIPKey + ip.String() + " " + notesSwitchKey + buildSwitch
}

// parseRelayNote reads a relay VM's Notes; a missing or malformed address is
// the zero Addr.
func parseRelayNote(notes string) (ip netip.Addr, buildSwitch string) {
	for _, f := range strings.Fields(notes) {
		switch {
		case strings.HasPrefix(f, notesIPKey):
			ip, _ = netip.ParseAddr(strings.TrimPrefix(f, notesIPKey))
		case strings.HasPrefix(f, notesSwitchKey):
			buildSwitch = strings.TrimPrefix(f, notesSwitchKey)
		}
	}
	return ip, buildSwitch
}

// allocRelayIP is the lowest host address of prefix that is not its network
// or broadcast address, the host's address on the NAT, or recorded in a relay
// VM's Notes. A prefix with none free is a fixable error naming the VMs that
// hold its addresses; nat is the NAT's name, for the fix.
func allocRelayIP(nat string, prefix netip.Prefix, hostIP netip.Addr,
	notes map[string]string) (netip.Addr, error) {
	prefix = prefix.Masked()
	taken := map[netip.Addr]bool{hostIP: true}
	var holders []string
	for vm, n := range notes {
		if ip, _ := parseRelayNote(n); ip.IsValid() && prefix.Contains(ip) {
			taken[ip] = true
			holders = append(holders, vm+" ("+ip.String()+")")
		}
	}
	base := prefix.Addr().As4()
	last := binary.BigEndian.Uint32(base[:]) | (1<<(32-prefix.Bits()) - 1)
	var bcast [4]byte
	binary.BigEndian.PutUint32(bcast[:], last)
	broadcast := netip.AddrFrom4(bcast)
	for a := prefix.Addr().Next(); a.IsValid() && a.Less(broadcast); a = a.Next() {
		if !taken[a] {
			return a, nil
		}
	}
	sort.Strings(holders)
	held := "none"
	if len(holders) > 0 {
		held = strings.Join(holders, ", ")
	}
	return netip.Addr{}, driver.Fixable(
		"wait for a running build to finish, remove VMs kept with --keep-vms "+
			"or left by a killed warden with `warden clean --driver hyperv`, or "+
			"put the NAT on a larger prefix: "+
			otherPrefixFix(nat, "<a larger prefix>"),
		"the NAT prefix %s has no free address for this build's relay "+
			"(host %s; relay VMs holding addresses: %s)", prefix, hostIP, held)
}

// relayAllocation is what one build holds on the network: the relay's
// address on the NAT and the build's own switch.
type relayAllocation struct {
	IP          netip.Addr
	BuildSwitch string
}

// allocateRelay reads the relay VMs' Notes and picks the relay's address on
// the NAT for the build's switch. The caller holds networkLock until the
// relay VM exists.
func allocateRelay(ctx context.Context, prov Provisioner, nat string,
	prefix netip.Prefix, hostIP netip.Addr, buildSwitch string) (relayAllocation, error) {
	if !prefix.Addr().Is4() {
		return relayAllocation{}, fmt.Errorf("relay allocation: NAT prefix %v is not IPv4",
			prefix)
	}
	notes, err := prov.RelayNotes(ctx)
	if err != nil {
		return relayAllocation{}, err
	}
	ip, err := allocRelayIP(nat, prefix, hostIP, notes)
	if err != nil {
		return relayAllocation{}, err
	}
	return relayAllocation{IP: ip, BuildSwitch: buildSwitch}, nil
}
