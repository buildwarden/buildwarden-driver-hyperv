// Package service is the Hyper-V network service: the handler of protocol
// 3, the names it derives, its operations and the interface to the host.
// Everything here but the Windows files is tested on any system against an
// in-memory host.
package service

import "context"

// The switch types the service names. A switch's Type is the host's own
// word for it, so another value is possible and is never one of these.
const (
	TypePrivate  = "Private"
	TypeInternal = "Internal"
)

// Switch is one virtual switch as the host reports it. Its Id, not its
// name, is its identity: two switches can hold one name.
type Switch struct {
	ID   string
	Name string
	Type string
}

// NAT is one NAT as the host reports it.
type NAT struct {
	Name   string
	Prefix string
}

// Host is the service's whole reach into the machine. Every name it is
// given is one the service derived or owns, every Id one the host returned
// and the service matched against the GUID pattern. An implementation
// returns the context's error when the context ends a call.
type Host interface {
	// SwitchesNamed returns every switch named name, as the host matches
	// names.
	SwitchesNamed(ctx context.Context, name string) ([]Switch, error)
	// SwitchByID returns the switch with that Id, or none.
	SwitchByID(ctx context.Context, id string) ([]Switch, error)
	// CountBuildSwitches counts the switches, of any type, named as a
	// build's.
	CountBuildSwitches(ctx context.Context) (int, error)
	// NATs returns every NAT on the host.
	NATs(ctx context.Context) ([]NAT, error)
	// HostAddresses returns the IPv4 addresses of the host's own vNIC on
	// the switch with that Id.
	HostAddresses(ctx context.Context, switchID string) ([]string, error)
	// CreateSwitch creates a switch and returns it as created.
	CreateSwitch(ctx context.Context, name, typ string) (Switch, error)
	// AddHostAddress gives the host's vNIC on that switch an address.
	AddHostAddress(ctx context.Context, switchID, address string, prefixLen int) error
	// CreateNAT creates a NAT on prefix.
	CreateNAT(ctx context.Context, name, prefix string) error
	// RemoveNAT removes the NAT of that name.
	RemoveNAT(ctx context.Context, name string) error
	// RemoveSwitch removes the switch with that Id.
	RemoveSwitch(ctx context.Context, id string) error
	// RemoveSwitchIfFree counts the VM network adapters attached to the
	// switch with that Id, in any VM state, and removes the switch in the
	// same call when there are none.
	RemoveSwitchIfFree(ctx context.Context, id string) (attached int, err error)
}
