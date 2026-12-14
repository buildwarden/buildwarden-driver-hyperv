package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// errStopped marks an operation the service's stop ended. It is never
// sent: such a request gets no response.
var errStopped = &protocol.Error{Code: "stopped"}

// The fixes of the refusals an operation makes.
const (
	timeoutFix = "send teardown_network for this build ID, then ask again; if it " +
		"repeats, restart the service from an elevated shell (Restart-Service " +
		protocol.ServiceName + ")"
	inUseFix    = "remove or disconnect those VMs, then ask again"
	otherNATFix = "send the durable network's name, or remove that NAT from an " +
		"elevated shell (Remove-NetNat)"
	removeNAT     = "Remove-NetNat -Name " + protocol.ServiceNAT
	removeSwitch  = "Remove-VMSwitch -Name " + protocol.ServiceNAT
	orphanFix     = "remove it from an elevated shell (" + removeSwitch + ")"
	serviceNATFix = "once no build is running, from an elevated shell: " + removeNAT +
		"; then " + removeSwitch + "; then ask again"
	tooManyFix = "remove the ones no build uses: warden-hyperv-service.exe request " +
		"teardown_network --build-id <id>"
	renamedFix     = "remove or rename that switch from an elevated shell"
	teardownByHand = "warden-hyperv-service.exe request teardown_network --build-id "
)

// record is what one operation did, for its entry in the event log.
type record struct {
	op         string
	buildID    string
	began      []string
	made       []string
	found      []string
	removed    []string
	notRemoved []string
}

// created is what one ensure_network began and what it knows it created.
// A thing is begun before its creating call and created when that call
// returned without an error; the rollback removes only what was created.
type created struct {
	buildBegun     bool
	buildID        string
	natSwitchBegun bool
	natSwitchID    string
	natBegun       bool
	natCreated     bool
}

func (c *created) any() bool { return c.buildBegun || c.natSwitchBegun || c.natBegun }

// run is one operation's reach into the host.
type run struct {
	host  Host
	limit time.Duration
	rec   *record
}

// fail turns a host call's error into the operation's refusal.
func (r *run) fail(step string, err error) *protocol.Error {
	switch {
	case errors.Is(err, context.Canceled):
		return errStopped
	case errors.Is(err, context.DeadlineExceeded):
		return protocol.Errorf(protocol.CodeTimeout, timeoutFix,
			"%s did not finish in %g s; the host's state is not known",
			step, r.limit.Seconds())
	}
	return protocol.Errorf(protocol.CodeHostFailed, "", "%s: %v", step, err)
}

// checked refuses switches whose Id is not a GUID: an Id is used to act on
// the host only once it matched its pattern.
func checked(sws []Switch, err error) ([]Switch, error) {
	if err != nil {
		return nil, err
	}
	for _, sw := range sws {
		if !protocol.ValidSwitchID(sw.ID) {
			return nil, errors.New("the host returned a switch Id that is not a GUID")
		}
	}
	return sws, nil
}

// one judges the switches a read returned for name: none is absent, more
// than one is ambiguous, and the one must hold exactly that name and be of
// type want.
func one(sws []Switch, name, want string) (*Switch, *protocol.Error) {
	switch {
	case len(sws) == 0:
		return nil, nil
	case len(sws) > 1:
		return nil, protocol.Errorf(protocol.CodeAmbiguousName,
			"from an elevated shell, list them (Get-VMSwitch -Name "+name+
				" | Format-List Name, Id, SwitchType) and remove or rename all "+
				"but one",
			"%d switches are named %s", len(sws), name)
	case sws[0].Name != name:
		return nil, protocol.Errorf(protocol.CodeHostFailed, renamedFix,
			"read the switch %s: the host returned a switch named %s",
			name, sws[0].Name)
	case sws[0].Type != want:
		return nil, protocol.Errorf(protocol.CodeSwitchWrongType,
			"remove it from an elevated shell (Remove-VMSwitch -Name "+name+
				") once nothing uses it",
			"the switch %s exists as %s, expected %s", name, sws[0].Type, want)
	}
	return &sws[0], nil
}

// named reads the switch called name: nil when it is absent.
func (r *run) named(ctx context.Context, name, want string) (*Switch, *protocol.Error) {
	sws, err := checked(r.host.SwitchesNamed(ctx, name))
	if err != nil {
		return nil, r.fail("read the switch "+name, err)
	}
	return one(sws, name, want)
}

// natState is a usable NAT as read from the host.
type natState struct {
	switchID string
	prefix   netip.Prefix
	hostIP   netip.Addr
}

func hasNAT(nats []NAT, name string) (NAT, bool) {
	for _, n := range nats {
		if n.Name == name {
			return n, true
		}
	}
	return NAT{}, false
}

// natFix is the fix for a NAT that exists and cannot be used.
func natFix(network string) string {
	if network == "" {
		return serviceNATFix
	}
	return "run warden setup --driver hyperv --network " + network +
		" from an elevated shell"
}

// usableNAT checks the NAT nat, the durable network's when network is set
// and the service's own otherwise: an IPv4 prefix, exactly one switch of
// its name, Internal, and exactly one address in the prefix on that
// switch's host vNIC, found by the switch's Id.
func (r *run) usableNAT(
	ctx context.Context, nat NAT, network string,
) (natState, *protocol.Error) {
	unusable := func(format string, args ...any) (natState, *protocol.Error) {
		return natState{}, protocol.Errorf(
			protocol.CodeNATUnusable, natFix(network), format, args...)
	}
	prefix, ok := protocol.CanonicalPrefix(nat.Prefix)
	if !ok {
		return unusable("the NAT %s has no IPv4 prefix", nat.Name)
	}
	sw, refusal := r.named(ctx, nat.Name, TypeInternal)
	if refusal != nil {
		return natState{}, refusal
	}
	if sw == nil {
		return unusable("the NAT %s has no vSwitch", nat.Name)
	}
	addrs, err := r.host.HostAddresses(ctx, sw.ID)
	if err != nil {
		return natState{}, r.fail("read the host addresses of "+nat.Name, err)
	}
	var in []netip.Addr
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err == nil && ip.Is4() && prefix.Contains(ip) {
			in = append(in, ip)
		}
	}
	switch len(in) {
	case 1:
		return natState{switchID: sw.ID, prefix: prefix, hostIP: in[0]}, nil
	case 0:
		return unusable("the host vNIC of NAT %s has no address in its prefix %s",
			nat.Name, prefix)
	}
	return unusable("the host vNIC of NAT %s has more than one address in its prefix %s",
		nat.Name, prefix)
}

// chooseNAT is ensure_network's read of the NAT: the durable network's,
// which must exist, or the service's own, which is to be created only on a
// host with no NAT at all and no switch of its name. exists says whether
// the NAT is there; when it is, it has passed usableNAT.
func (r *run) chooseNAT(
	ctx context.Context, name, network string,
) (exists bool, refusal *protocol.Error) {
	nats, err := r.host.NATs(ctx)
	if err != nil {
		return false, r.fail("read the NATs", err)
	}
	if nat, ok := hasNAT(nats, name); ok {
		_, refusal := r.usableNAT(ctx, nat, network)
		return true, refusal
	}
	if network != "" {
		return false, protocol.Errorf(protocol.CodeNATUnusable, natFix(network),
			"the durable network %s has no NAT %s", network, name)
	}
	if len(nats) > 0 {
		sort.Slice(nats, func(i, j int) bool { return nats[i].Name < nats[j].Name })
		return false, protocol.Errorf(protocol.CodeNATUnusable, otherNATFix,
			"the host already has the NAT %s, so the service's cannot be made",
			nats[0].Name)
	}
	sws, err := checked(r.host.SwitchesNamed(ctx, name))
	if err != nil {
		return false, r.fail("read the switch "+name, err)
	}
	if len(sws) > 0 {
		return false, protocol.Errorf(protocol.CodeNATUnusable, orphanFix,
			"the switch %s exists without its NAT", name)
	}
	return false, nil
}

// createSwitch creates one switch and returns its Id.
func (r *run) createSwitch(ctx context.Context, name, typ string) (string, *protocol.Error) {
	r.rec.began = append(r.rec.began, "the switch "+name)
	sws, err := checked(oneSwitch(r.host.CreateSwitch(ctx, name, typ)))
	if err != nil {
		return "", r.fail("create the switch "+name, err)
	}
	r.rec.made = append(r.rec.made, "the switch "+name)
	return sws[0].ID, nil
}

func oneSwitch(sw Switch, err error) ([]Switch, error) { return []Switch{sw}, err }

// createNAT makes the service's own NAT, in the order the linked driver
// makes one: the Internal switch, the host address on that new switch's
// vNIC, then the NAT.
func (r *run) createNAT(ctx context.Context, c *created) *protocol.Error {
	const name = protocol.ServiceNAT
	prefix, _ := protocol.CanonicalPrefix(protocol.NATPrefix)
	c.natSwitchBegun = true
	id, refusal := r.createSwitch(ctx, name, TypeInternal)
	if refusal != nil {
		return refusal
	}
	c.natSwitchID = id
	if err := r.host.AddHostAddress(ctx, id, protocol.HostIP, prefix.Bits()); err != nil {
		return r.fail("add the host address to "+name, err)
	}
	c.natBegun = true
	r.rec.began = append(r.rec.began, "the NAT "+name)
	if err := r.host.CreateNAT(ctx, name, prefix.String()); err != nil {
		return r.fail("create the NAT "+name, err)
	}
	c.natCreated = true
	r.rec.made = append(r.rec.made, "the NAT "+name)
	return nil
}

// ensure is ensure_network: reads, which make every refusal reading can
// find; then the changes; then the answer, every member of it read from
// the host again. network is "" when the request names none.
func (r *run) ensure(
	ctx context.Context, buildID, network string, c *created,
) (*protocol.Network, *protocol.Error) {
	name := protocol.BuildSwitch(buildID)
	natName := protocol.ServiceNAT
	if network != "" {
		natName = protocol.NetworkNAT(network)
	}

	build, refusal := r.named(ctx, name, TypePrivate)
	if refusal != nil {
		return nil, refusal
	}
	if build == nil {
		n, err := r.host.CountBuildSwitches(ctx)
		if err != nil {
			return nil, r.fail("count the build switches", err)
		}
		if n >= protocol.MaxBuildSwitches {
			return nil, protocol.Errorf(protocol.CodeTooManyNetworks, tooManyFix,
				"the host has %d switches named warden-<build ID>", n)
		}
	}
	natExists, refusal := r.chooseNAT(ctx, natName, network)
	if refusal != nil {
		return nil, refusal
	}

	buildSwitchID := ""
	if build == nil {
		c.buildBegun = true
		if c.buildID, refusal = r.createSwitch(ctx, name, TypePrivate); refusal != nil {
			return nil, refusal
		}
		buildSwitchID = c.buildID
	} else {
		buildSwitchID = build.ID
		r.rec.found = append(r.rec.found, "the switch "+name)
	}
	if natExists {
		r.rec.found = append(r.rec.found, "the NAT "+natName)
	} else if refusal = r.createNAT(ctx, c); refusal != nil {
		return nil, refusal
	}

	return r.readBack(ctx, name, buildSwitchID, natName, network, c)
}

// readBack is ensure_network's answer: the build switch by its Id, which
// must be one Private switch, and the NAT, which must pass usableNAT again.
func (r *run) readBack(
	ctx context.Context, name, buildSwitchID, natName, network string, c *created,
) (*protocol.Network, *protocol.Error) {
	sws, err := checked(r.host.SwitchByID(ctx, buildSwitchID))
	if err != nil {
		return nil, r.fail("read the switch "+name, err)
	}
	build, refusal := one(sws, name, TypePrivate)
	if refusal != nil {
		return nil, refusal
	}
	if build == nil {
		return nil, protocol.Errorf(protocol.CodeHostFailed, "",
			"read the switch %s: the host no longer has it", name)
	}
	nats, err := r.host.NATs(ctx)
	if err != nil {
		return nil, r.fail("read the NATs", err)
	}
	nat, ok := hasNAT(nats, natName)
	if !ok {
		return nil, protocol.Errorf(protocol.CodeHostFailed, "",
			"read the NAT %s: the host no longer has it", natName)
	}
	state, refusal := r.usableNAT(ctx, nat, network)
	if refusal != nil {
		return nil, refusal
	}
	answer := protocol.Network{BuildSwitch: build.Name, BuildSwitchID: build.ID}
	answer.BuildSwitchCreated = c.buildID != ""
	answer.NAT, answer.NATSwitchID, answer.NATCreated = nat.Name, state.switchID, c.natCreated
	answer.NATPrefix, answer.HostIP = state.prefix.String(), state.hostIP.String()
	return &answer, nil
}

// rollback removes exactly what this request created, last first, reading
// the host after each removal. remains names what is still there, with the
// command that removes each: a thing the request created and could not
// remove, and a thing it began whose creating call failed, which it does
// not touch. When the rollback's time ends part-way, everything not yet
// read as gone is named, the things it did not reach included. stopped
// reports that the service's stop ended the rollback.
func (r *run) rollback(
	ctx context.Context, c *created, buildID string,
) (remains, fixes []string, stopped bool) {
	left := func(what, fix string) {
		remains = append(remains, what)
		fixes = append(fixes, fix)
		r.rec.notRemoved = append(r.rec.notRemoved, what)
	}
	const nat = protocol.ServiceNAT
	if c.natBegun && (ctx.Err() != nil || r.unmakeNAT(ctx, c.natCreated)) {
		left("the NAT "+nat, removeNAT)
	}
	if c.natSwitchBegun && (ctx.Err() != nil || r.unmake(ctx, nat, c.natSwitchID)) {
		left("the switch "+nat, removeSwitch)
	}
	if name := protocol.BuildSwitch(buildID); c.buildBegun &&
		(ctx.Err() != nil || r.unmake(ctx, name, c.buildID)) {
		left("the switch "+name, teardownByHand+buildID)
	}
	return remains, fixes, errors.Is(ctx.Err(), context.Canceled)
}

// unmakeNAT removes the service's NAT when this request created it, and
// reports whether the host still has a NAT of that name.
func (r *run) unmakeNAT(ctx context.Context, made bool) (remains bool) {
	const nat = protocol.ServiceNAT
	if made {
		_ = r.host.RemoveNAT(ctx, nat) // the read below is what is believed
	}
	nats, err := r.host.NATs(ctx)
	if _, there := hasNAT(nats, nat); err != nil || there {
		return true
	}
	if made {
		r.rec.removed = append(r.rec.removed, "the NAT "+nat)
	}
	return false
}

// unmake removes the switch this request created, by its Id, and reports
// whether the host still has it. With no Id the creating call failed: the
// switch is not touched, and is reported when one of that name is there.
func (r *run) unmake(ctx context.Context, name, id string) (remains bool) {
	if id == "" {
		sws, err := r.host.SwitchesNamed(ctx, name)
		return err != nil || len(sws) > 0
	}
	_ = r.host.RemoveSwitch(ctx, id) // the read below is what is believed
	sws, err := r.host.SwitchByID(ctx, id)
	if err != nil || len(sws) > 0 {
		return true
	}
	r.rec.removed = append(r.rec.removed, "the switch "+name)
	return false
}

// withRemains adds what a rollback left to the refusal that caused it.
func withRemains(refusal *protocol.Error, remains, fixes []string) *protocol.Error {
	if len(remains) == 0 {
		return refusal
	}
	out := *refusal
	out.Message += "; still on the host: " + strings.Join(remains, ", ")
	if out.Fix == "" {
		out.Fix = "remove what remains: " + strings.Join(fixes, "; ")
	}
	return &out
}

// teardown is teardown_network: it removes the build's Private switch,
// by Id, when no VM network adapter is attached to it, and nothing else.
// The answer is nil when the host could not be read.
func (r *run) teardown(
	ctx context.Context, buildID string,
) (*protocol.Teardown, *protocol.Error) {
	name := protocol.BuildSwitch(buildID)
	sws, err := checked(r.host.SwitchesNamed(ctx, name))
	if err != nil {
		return nil, r.fail("read the switch "+name, err)
	}
	answer := &protocol.Teardown{BuildSwitch: name, Result: protocol.ResultNotRemoved}
	sw, refusal := one(sws, name, TypePrivate)
	if refusal != nil {
		r.rec.notRemoved = append(r.rec.notRemoved, "the switch "+name)
		return answer, refusal
	}
	if sw == nil {
		answer.Result = protocol.ResultAbsent
		return answer, nil
	}
	attached, removeErr := r.host.RemoveSwitchIfFree(ctx, sw.ID)
	if removeErr == nil && attached > 0 {
		r.rec.notRemoved = append(r.rec.notRemoved, "the switch "+name)
		answer.Attached = &attached
		return answer, protocol.Errorf(protocol.CodeInUse, inUseFix,
			"the switch %s has %s attached", name, adapters(attached))
	}
	after, err := r.host.SwitchByID(ctx, sw.ID)
	switch {
	case err != nil && removeErr != nil:
		return nil, r.fail("remove the switch "+name, removeErr)
	case err != nil:
		return nil, r.fail("read the switch "+name, err)
	case len(after) == 0:
		r.rec.removed = append(r.rec.removed, "the switch "+name)
		answer.Result = protocol.ResultRemoved
		return answer, nil
	}
	r.rec.notRemoved = append(r.rec.notRemoved, "the switch "+name)
	if removeErr == nil {
		removeErr = errors.New("the host still has it")
	}
	return answer, r.fail("remove the switch "+name, removeErr)
}

func adapters(n int) string {
	if n == 1 {
		return "1 VM network adapter"
	}
	return fmt.Sprintf("%d VM network adapters", n)
}
