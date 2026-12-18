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

// Reading is one read of everything ensure_network judges, taken by one
// host call.
type Reading struct {
	// Switches is every switch on the host.
	Switches []Switch
	// Build and NAT are the switches the host matched to the build
	// switch's name and to the NAT's name, as the host matches names.
	Build []Switch
	NAT   []Switch
	// BuildSwitches counts the switches, of any type, named as a build's.
	BuildSwitches int
	// NATs is every NAT on the host.
	NATs []NAT
	// Addresses holds, for the Id of each switch in NAT, the IPv4
	// addresses of the host's own vNIC on that switch.
	Addresses map[string][]string
}

// The parts of a host call that a StepError names.
const (
	StepSwitches  = "switches"
	StepNATs      = "nats"
	StepAddresses = "addresses"
	StepRead      = "read"
)

// StepError is the error of a host call that does more than one thing,
// with the part that failed.
type StepError struct {
	Step string
	Err  error
}

func (e *StepError) Error() string { return e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

// Removal is what RemoveSwitchIfFree saw. Attached is the count, and is
// returned with an error of the call too, when the count was taken before
// it. Failed is the error of the count or of the removal itself; After is
// the host read again after a removal, and is what is believed.
type Removal struct {
	Attached int
	Failed   error
	After    []Switch
}

// Host is the service's whole reach into the machine. Every name it is
// given is one the service derived or owns, every Id one the host returned
// and the service matched against the GUID pattern. Each method is one
// host call. An implementation returns the context's error when the
// context ends a call.
type Host interface {
	// ReadNetwork reads, changing nothing, what ensure_network judges for
	// the build switch named build and the NAT named nat. A failure names
	// its part: StepSwitches, StepNATs or StepAddresses.
	ReadNetwork(ctx context.Context, build, nat string) (Reading, error)
	// SwitchesNamed returns every switch named name, as the host matches
	// names.
	SwitchesNamed(ctx context.Context, name string) ([]Switch, error)
	// NATs returns every NAT on the host.
	NATs(ctx context.Context) ([]NAT, error)
	// CreateSwitch creates a switch and returns it as created.
	CreateSwitch(ctx context.Context, name, typ string) (Switch, error)
	// AddHostAddress gives the host's vNIC on that switch an address.
	AddHostAddress(ctx context.Context, switchID, address string, prefixLen int) error
	// CreateNAT creates a NAT on prefix.
	CreateNAT(ctx context.Context, name, prefix string) error
	// RemoveNAT removes the NAT of that name, then reads the host again
	// and returns every NAT it has. A removal that failed is not an error
	// of the call: the read is what is believed.
	RemoveNAT(ctx context.Context, name string) (after []NAT, err error)
	// RemoveSwitch removes the switch with that Id, then reads the host
	// again and returns the switch with that Id when it is still there. A
	// removal that failed is not an error of the call.
	RemoveSwitch(ctx context.Context, id string) (after []Switch, err error)
	// RemoveSwitchIfFree counts the VM network adapters attached to the
	// switch with that Id, in any VM state, and when there are none
	// removes the switch in the same call and reads the host again. An
	// error names StepRead when the read after the removal is what failed.
	RemoveSwitchIfFree(ctx context.Context, id string) (Removal, error)
}
