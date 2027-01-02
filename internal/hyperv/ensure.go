package hyperv

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// ensureNetwork sends the build's one ensure_network, after the build's
// host lock, state file, disks and seeds and before the host's network
// lock, and checks the answer: the switch and the NAT are the ones asked
// for, the switch is one the service created for this build, and the
// NAT's prefix and the host's address in it, which the service
// read from the host, pass the build link's and the resolvers' checks.
func (d *Driver) ensureNetwork(ctx context.Context, b *build) (network, error) {
	p := b.plan
	resp, err := d.ask(ctx, protocol.Request{Op: protocol.OpEnsureNetwork,
		BuildID: b.id, HasBuildID: true, Network: p.network,
		HasNetwork: p.network != ""}, d.waits.ensure)
	if err != nil {
		var ae *askError
		if errors.As(err, &ae) && !ae.sent {
			// Nothing reached the service: the state says why.
			b.untouched = true
			if st := d.serviceState(ctx); st.State != svcAnswering {
				return network{}, st.err()
			}
		}
		if ae != nil && ae.answered {
			return network{}, driver.Fixable(serviceReinstallFix,
				"the Hyper-V network service's answer for the network of build "+
					"%s is not one this driver reads: %s", b.id,
				protocol.CleanText(err.Error()))
		}
		return network{}, driver.Fixable("check the service (Get-Service "+
			protocol.ServiceName+"; Application event log), then build again",
			"the Hyper-V network service did not answer for the network of build "+
				"%s: %s", b.id, protocol.CleanText(err.Error()))
	}
	if err := ensureRefusal(b.id, p.network, resp); err != nil {
		b.untouched = touchedNothing(resp)
		return network{}, err
	}
	n := resp.Network
	wantNAT := candidateNAT(p.network)
	prefix, perr := netip.ParsePrefix(n.NATPrefix)
	hostIP, herr := netip.ParseAddr(n.HostIP)
	if n.BuildSwitch != protocol.BuildSwitch(b.id) || n.NAT != wantNAT || perr != nil ||
		herr != nil {
		return network{}, defect("the service answered with the switch %s and the NAT "+
			"%s; this build asked for %s and %s", n.BuildSwitch, n.NAT,
			protocol.BuildSwitch(b.id), wantNAT)
	}
	if !n.BuildSwitchCreated {
		return network{}, driver.Fixable("remove that switch once nothing uses it "+
			"(warden-hyperv-service.exe request teardown_network --build-id "+b.id+
			"), then build again",
			"the switch %s was on the host before this build asked for its "+
				"network; a build uses only a switch made for it, and nothing "+
				"of it was started",
			n.BuildSwitch)
	}
	if d.Verbose {
		fmt.Fprintf(b.stderr, "warden: network of build %s: switch %s (created: %v), "+
			"NAT %s on %s, host %s (created: %v)\n", b.id, n.BuildSwitch,
			n.BuildSwitchCreated, n.NAT, prefix, hostIP, n.NATCreated)
	}
	nw := network{buildSwitchID: n.BuildSwitchID, natSwitchID: n.NATSwitchID,
		nat: n.NAT, prefix: prefix, hostIP: hostIP}
	if err := checkNATOverlap(nw.nat, nw.prefix, p.link); err != nil {
		return network{}, err
	}
	nw.dns, _, err = p.facts.resolvers(natPlan{Name: nw.nat, Prefix: nw.prefix,
		HostIP: nw.hostIP}, p.link, p.vm.dns)
	return nw, err
}

// defect is an outcome the driver's own code should have prevented,
// reported with the bug address.
func defect(format string, args ...any) error {
	return driver.Fixable("this is a defect of the driver: report it at "+BugURL,
		format, args...)
}

// ensureRefusal maps ensure_network's answer to the build's refusal, by
// the error's code and by whether a network was sent, never by the
// message, which is shown as the service wrote it.
func ensureRefusal(id, sentNetwork string, resp protocol.Response) error {
	if resp.Version != protocol.Version {
		return otherProtocol(resp.Version).err()
	}
	if resp.Error == nil {
		if resp.OK && resp.Network != nil {
			return nil
		}
		return defect("the Hyper-V network service answered ensure_network for build "+
			"%s with no network and no error", id)
	}
	code := resp.Error.Code
	fix := protocol.CleanText(resp.Error.Fix)
	switch code {
	case protocol.CodeVersionMismatch:
		fix = serviceReinstallFix
	case protocol.CodeNATUnusable:
		if sentNetwork == "" {
			fix += `; in warden's terms: to send a durable network's name, set ` +
				`[driver.hyperv] network = "<name>" (or pass --network <name>); ` +
				"to ask again, build again"
		}
	case protocol.CodeAmbiguousName, protocol.CodeSwitchWrongType:
	case protocol.CodeTooManyNetworks:
		fix = "remove what dead builds left: warden clean --driver hyperv; a switch " +
			"that stays is removed with warden-hyperv-service.exe request " +
			"teardown_network --build-id <the 8 characters after warden- in that " +
			"switch's name>"
	case protocol.CodeHostFailed:
		if fix == "" {
			fix = "see the Application event log, source " + protocol.ServiceName +
				", event 10 for build " + id + ", then build again"
		}
	case protocol.CodeTimeout:
		fix = "build again: the service may have been serving other builds; if it " +
			"repeats with no other build running, restart the service from an " +
			"elevated shell (Restart-Service " + protocol.ServiceName + ")"
	case protocol.CodeInternal:
		fix = "see the Application event log, source " + protocol.ServiceName +
			"; report it at the driver repository's issues"
	default:
		// The driver validated what it sent, and in_use is no answer to
		// this request: a defect.
		fix = "this is a defect of the driver: report it at " + BugURL
	}
	return driver.Fixable(fix,
		"the Hyper-V network service refused the network of build %s (%s): %s", id, code,
		protocol.CleanText(resp.Error.Message))
}

// touchedNothing reports an answer with which the service guarantees it
// changed nothing on the host: another protocol version, or one of the
// codes of the checks it makes before any operation.
func touchedNothing(resp protocol.Response) bool {
	if resp.Version != protocol.Version {
		return true
	}
	if resp.Error == nil {
		return false
	}
	switch resp.Error.Code {
	case protocol.CodeRequestTooLarge, protocol.CodeBadRequest,
		protocol.CodeVersionMismatch, protocol.CodeUnknownOp,
		protocol.CodeInvalidBuildID, protocol.CodeInvalidNetwork:
		return true
	}
	return false
}
