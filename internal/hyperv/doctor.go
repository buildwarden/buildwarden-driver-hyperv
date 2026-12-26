package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/resolvers"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/hyperv/executor"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// dotted returns "label " padded with dots to a fixed width, for aligned rows.
func dotted(label string) string {
	const width = 38
	s := label + " "
	for len(s) < width {
		s += "."
	}
	return s + " "
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// report is doctor's rows and the first reason the driver is not ready.
type report struct {
	w      io.Writer
	reason string
}

func (r *report) row(label, format string, args ...any) {
	fmt.Fprintf(r.w, "%s%s\n", dotted(label), fmt.Sprintf(format, args...))
}

// blocked is a BLOCKED row with the error and, for a fixable one, its fix.
func (r *report) blocked(label string, err error) {
	r.row(label, "BLOCKED: %v", err)
	var fe *driver.FixableError
	if errors.As(err, &fe) && fe.Fix != "" {
		fmt.Fprintf(r.w, "    -> %s\n", fe.Fix)
	}
	r.block(err.Error())
}

func (r *report) block(reason string) {
	if r.reason == "" {
		r.reason = reason
	}
}

// Doctor reports what a build on this host would meet, every check and not
// only the first that fails, and whether the driver is blocked. It changes
// nothing on the host. A network name outside the rule is the command's
// error, with no rows.
func (d *Driver) Doctor(ctx context.Context, req *drivercmd.DoctorRequest) (bool, error) {
	vm, err := vmSettings(req.VM)
	if err != nil {
		return false, err
	}
	var set driver.Settings = noSettings{}
	if req.Settings != nil {
		set = req.Settings
	}
	network := networkOf(set)
	if err := checkNetworkName(network); err != nil {
		return false, err
	}
	r := &report{w: stdoutOf(req.Streams)}
	link := vm.link.OrDefault()
	if driver.ReportBuildLink(r.w, link, vm.linkSource, nil) {
		r.block("the build link cannot be used on this host")
	}

	token := d.token()
	facts, readErr := d.readHost(ctx, network, !token.HyperVAdmin)
	d.platformRows(r, token, facts, readErr)

	if st := d.serviceState(ctx); st.State == svcAnswering {
		r.row("Network service", "%s answering, protocol %d, version %s",
			protocol.ServiceName, protocol.Version, st.Version)
	} else {
		r.blocked("Network service", st.err())
	}
	if state, ok := d.link.Earlier(); ok {
		r.row("Earlier service WardenHyperV", "registered (%s); not used by this "+
			"driver. Both can stay installed; on a host that runs both, run warden "+
			"setup once and configure the durable network", state)
	}

	if relay, err := d.relayRow(set); err != nil {
		r.blocked("Relay", err)
	} else {
		r.row("Relay", "%s", relay)
	}
	if _, err := d.executor(); err != nil {
		r.blocked("Guest executor", err)
	} else {
		r.row("Guest executor", "embedded, buildwarden %s", executor.Version())
	}
	d.storeRows(r, set)

	if token.canRunVMs() {
		via := "Hyper-V Administrators"
		if !token.HyperVAdmin {
			via = "a full Administrator token"
		}
		r.row("VM lifecycle", "OK (by %s)", via)
	} else {
		r.blocked("VM lifecycle", driver.Fixable(groupFix,
			"this account's token does not carry Hyper-V Administrators"))
	}
	d.networkRows(r, network, vm, facts, readErr)

	if r.reason != "" {
		fmt.Fprintf(r.w, "\nNot ready: %s\n", r.reason)
	}
	return r.reason != "", nil
}

// relayRow is the relay a build would run and the size of its VM. It downloads
// nothing, so a release's own memory is not known here.
func (d *Driver) relayRow(set driver.Settings) (string, error) {
	relay, err := relaySettings(set)
	if err != nil {
		return "", err
	}
	size, err := d.relaySize(relay, nil)
	if err != nil {
		return "", err
	}
	memory := "the release's memory"
	if relay.memory.Set {
		memory = fmt.Sprintf("%d MiB", size.MemoryMiB)
	}
	return fmt.Sprintf("%s from %s (%s), check %s, %d CPUs, %s",
		strings.Join(relay.shapes.Entries, ", "), relay.source, relay.where,
		relay.checkText(),
		size.CPUs, memory), nil
}

// platformRows are the hypervisor, the Hyper-V feature and the token.
func (d *Driver) platformRows(r *report, token tokenInfo, f hostFacts, readErr error) {
	if readErr != nil {
		r.blocked("Hyper-V hypervisor present", readErr)
	} else {
		r.row("Hyper-V hypervisor present", "%s", yesNo(f.Hypervisor))
		r.row("Hyper-V feature enabled", "%s", yesNo(f.VMMS && f.Module))
		if err := f.platformRefusal(); err != nil {
			var fe *driver.FixableError
			if errors.As(err, &fe) {
				fmt.Fprintf(r.w, "    -> %s\n", fe.Fix)
			}
			r.block(err.Error())
		}
	}
	scope := token.Scope
	if token.Err != "" {
		scope = "could not be read: " + token.Err
	}
	r.row("Token read", "%s", scope)
	note := "(covers: New-VM, Start-VM, Remove-VM, adapters, VHDX)"
	if !token.HyperVAdmin && f.Member == "yes" {
		note = "(account IS a member, but this process's token predates it - " +
			"stale token; sign out and in again)"
	}
	r.row("Hyper-V Administrators", "%-4s%s", yesNo(token.HyperVAdmin), note)
	r.row("Full Administrator", "%-4s(needed for: warden setup only)",
		yesNo(token.Elevated))
}

// storeRows are the cache directory and the prepared base. Doctor creates
// neither the directory nor a file in it: it looks at the files that exist.
func (d *Driver) storeRows(r *report, set driver.Settings) {
	s, err := d.storeOf(set)
	if err != nil {
		r.blocked("Image cache", err)
		return
	}
	if _, err := os.Stat(s.dir); errors.Is(err, os.ErrNotExist) {
		r.row("Image cache", "%s (%s; not created yet)", s.dir, s.source)
	} else {
		r.row("Image cache", "%s (%s)", s.dir, s.source)
	}
	st, err := s.status()
	if err != nil {
		r.blocked("Prepared base", err)
		return
	}
	var files []string
	if _, err := os.Stat(s.manifestPath()); err == nil {
		files = append(files, s.manifestPath())
	}
	if pb, base, ok := s.activePrepared(); ok {
		for _, p := range []string{base.Path, pb.Path} {
			if _, err := os.Stat(p); err == nil {
				files = append(files, p)
			}
		}
	}
	if err := checkFilesVisible(cacheVisibleFix, files...); err != nil {
		r.blocked("Image cache files", err)
	}
	if writeImageStatus(r.w, st, d.now()) {
		r.block("the prepared base is too close to the end of its evaluation grace")
	}
}

// networkRows are the NAT a build would use, its overlap with the build
// link when there is one, and the relay's resolvers.
func (d *Driver) networkRows(r *report, network string, vm sharedVM, f hostFacts,
	readErr error) {
	if readErr != nil {
		r.blocked("Build network", readErr)
		return
	}
	nat, err := predictNAT(f, network)
	if err != nil {
		r.blocked("Build network", err)
		return
	}
	switch {
	case network != "":
		r.row("Build network", "durable network %s: NAT %s (%s, host %s)", network,
			nat.Name, nat.Prefix, nat.HostIP)
	case nat.Name != "":
		r.row("Build network", "no durable network configured: the service's NAT "+
			"%s (%s, host %s)", nat.Name, nat.Prefix, nat.HostIP)
	default:
		r.row("Build network", "no durable network configured: none yet; the first "+
			"build's request makes it on %s", nat.Prefix)
	}
	link := vm.link.OrDefault()
	if err := checkNATOverlap(nat.Name, nat.Prefix, link); err != nil {
		r.blocked("NAT and build link", err)
	}
	list, source, err := f.resolvers(nat, link, vm.dns)
	if err != nil {
		r.blocked("Relay resolvers", err)
		return
	}
	r.row("Relay resolvers", "%s (from %s)", resolvers.Join(list), source)
}
