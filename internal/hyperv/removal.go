package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The removal's limits. Run's teardown and a whole reap each fit in
// teardownBudget, under warden's 60 s; the split inside it is budget's.
const (
	teardownBudget = 50 * time.Second
	// removalLimit bounds the one start that removes a build's VMs, in run's
	// teardown and in reap.
	removalLimit = 20 * time.Second
	// readBackLimit bounds the read after the settle in run's teardown, and
	// reapReadLimit in reap, whose budget also holds the kill wait.
	readBackLimit = 10 * time.Second
	reapReadLimit = 5 * time.Second
	// cleanStartLimit bounds each of clean's three starts, the listing, the
	// removal and the read-back: each spans every build of the sweep.
	cleanStartLimit = 120 * time.Second
	// settleWait is how long after the removal start a late VM is waited
	// for before the second read.
	settleWait = 10 * time.Second
)

// buildLockName is the host lock a build holds from its start to the end
// of its teardown; clean skips a build whose lock is held.
func buildLockName(id string) string { return "hyperv-build-" + id }

// workDirName is the name NewWorkDir is given for a build, and
// workDirPrefix what every work directory of the build starts with.
func workDirName(id string) string   { return "hyperv-" + id }
func workDirPrefix(id string) string { return "warden-" + workDirName(id) + "-" }

// vmNames are the two VMs of a build, the build VM first.
func vmNames(id string) []string {
	return []string{buildVMPrefix + id, relayVMPrefix + id}
}

// cleanTail is how a switch that stayed, or is not known, is removed later.
func cleanTail(id string) string {
	return "run warden clean --driver hyperv, or warden-hyperv-service.exe request " +
		"teardown_network --build-id " + id
}

// removal is what the removal routine found for one build.
type removal struct {
	id string
	// count is what this pass removed: each VM, the switch, each work
	// directory.
	count int
	// vms, sw, nat and late are the objects that stayed, or are not known,
	// in the order they are named: the VMs, the switch warden-<id>, a
	// switch warden-<id>-nat, then a VM that appeared after the removal.
	vms  []error
	sw   error
	nat  error
	late []error
	// natAlone is nat for a build no later clean finds: its fix does not
	// end by naming clean.
	natAlone error
	// dirErr is a work directory that could not be removed.
	dirErr error
}

// stayed lists every object of the build that is still there or not known.
func (r *removal) stayed() []error {
	out := append([]error(nil), r.vms...)
	if r.sw != nil {
		out = append(out, r.sw)
	}
	if r.nat != nil {
		out = append(out, r.nat)
	}
	out = append(out, r.late...)
	if r.dirErr != nil {
		out = append(out, r.dirErr)
	}
	return out
}

// err is one fixable error naming each object that stayed, or nil.
func (r *removal) err() error { return joinFixable(r.stayed()) }

// joinFixable makes one fixable error of several: the messages and the
// fixes, each in order.
func joinFixable(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	var msgs, fixes []string
	for _, e := range errs {
		msgs = append(msgs, e.Error())
		var fe *driver.FixableError
		if errors.As(e, &fe) && fe.Fix != "" {
			fixes = append(fixes, fe.Fix)
		}
	}
	return driver.Fixable(strings.Join(fixes, "; "), "%s", strings.Join(msgs, "; "))
}

// removeOpts are what the three callers of the routine differ in.
type removeOpts struct {
	// w takes one "Removing ..." line per object.
	w io.Writer
	// root is the directory the builds' work directories are in.
	root string
	// switchUntil, when set, is when the driver stops waiting for each
	// teardown_network; otherwise the specification's wait applies.
	switchUntil time.Time
	// settle is whether the settle and the second read are owed: always
	// for reap, when a creating start was cut short for run, and when
	// anything was removed for clean (settleIfRemoved).
	settle          bool
	settleIfRemoved bool
	// removalLimit and readLimit bound the removal start and the second
	// read; zero is run's teardown's (removalLimit, readBackLimit).
	removalLimit, readLimit time.Duration
}

// removalScript turns off and removes every VM of each name, reads the host
// again, and reads whether each build has a switch warden-<id>-nat. Only
// names derived from valid build IDs enter it. Each line it prints is what
// a read of the host found: a read that fails prints "unknown" with the
// host's text, never "absent".
func removalScript(ids []string) string {
	var b strings.Builder
	b.WriteString(`$ErrorActionPreference = 'Continue'
if (-not (Get-Command Get-VM -ErrorAction SilentlyContinue)) { 'NOMODULE=1'; '` +
		psDone + `'; exit }
function Text($e) { "$e" -replace '[\r\n|]+', ' ' }
function Remove-One($name) {
    try { $vms = @(Get-VM -ErrorAction Stop | Where-Object Name -eq $name) }
    catch { "VM=$name|unknown|$(Text $_)"; return }
    if ($vms.Count -eq 0) { "VM=$name|absent|"; return }
    $text = ''
    foreach ($vm in $vms) {
        try {
            Stop-VM -VM $vm -Force -TurnOff -ErrorAction SilentlyContinue
            Remove-VM -VM $vm -Force -ErrorAction Stop
        } catch { $text = "$_" }
    }
    try { $left = @(Get-VM -ErrorAction Stop | Where-Object Name -eq $name).Count }
    catch { "VM=$name|unknown|$(Text $_)"; return }
    if ($left -eq 0) { "VM=$name|removed|" } else { "VM=$name|present|$(Text $text)" }
}
function Read-Nat($name) {
    try { $n = @(Get-VMSwitch -ErrorAction Stop | Where-Object Name -eq "$name-nat").Count }
    catch { "NATSWITCH=$name|unknown|$(Text $_)"; return }
    if ($n -gt 0) { "NATSWITCH=$name|present|" } else { "NATSWITCH=$name|absent|" }
}
`)
	for _, id := range ids {
		for _, vm := range vmNames(id) {
			fmt.Fprintf(&b, "Remove-One '%s'\n", vm)
		}
		fmt.Fprintf(&b, "Read-Nat '%s'\n", protocol.BuildSwitch(id))
	}
	b.WriteString("'" + psDone + "'\n")
	return b.String()
}

// readBackScript reads which of the builds' VM names are on the host.
func readBackScript(ids []string) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n$all = @(Get-VM | " +
		"ForEach-Object { $_.Name })\n")
	for _, id := range ids {
		for _, vm := range vmNames(id) {
			fmt.Fprintf(&b, "if ($all -contains '%[1]s') { 'VM=%[1]s|present|' } "+
				"else { 'VM=%[1]s|absent|' }\n", vm)
		}
	}
	b.WriteString("'" + psDone + "'\n")
	return b.String()
}

// vmStayed is the error of a VM still on the host after its removal.
func vmStayed(name, text string) error {
	return driver.Fixable("run warden clean --driver hyperv; if it stays, from an "+
		"elevated shell: Remove-VM -Name "+name+" -Force",
		"the VM %s is still on the host after its removal: %s", name,
		protocol.CleanText(text))
}

// removeBuilds is the one removal routine of run's teardown, reap and
// clean. For the builds of ids, each a valid build ID: one start removes
// the VMs and reads them back; the service is asked once per build for the
// switch, whatever the start found; the settle and second read follow when
// owed; a build's work directories go last, and only when nothing of it
// stayed. Nothing is tried twice.
func (d *Driver) removeBuilds(ctx context.Context, ids []string,
	opt removeOpts) map[string]*removal {
	out := make(map[string]*removal, len(ids))
	for _, id := range ids {
		out[id] = &removal{id: id}
	}
	if len(ids) == 0 {
		return out
	}
	if opt.removalLimit == 0 {
		opt.removalLimit = removalLimit
	}
	if opt.readLimit == 0 {
		opt.readLimit = readBackLimit
	}
	d.removeVMs(ctx, ids, out, opt)
	removedAt := d.now()
	for _, id := range ids {
		r := out[id]
		removed, err := d.removeSwitch(ctx, id, opt.switchUntil)
		if removed {
			fmt.Fprintf(opt.w, "Removing the switch %s\n", protocol.BuildSwitch(id))
			r.count++
		}
		r.sw = err
	}
	any := false
	for _, r := range out {
		any = any || r.count > 0
	}
	if opt.settle || opt.settleIfRemoved && any {
		d.secondRead(ctx, ids, out, removedAt, opt.readLimit)
	}
	for _, id := range ids {
		r := out[id]
		if len(r.stayed()) > 0 {
			continue
		}
		n, err := removeWorkDirs(opt.root, id, opt.w)
		r.count += n
		r.dirErr = err
	}
	return out
}

// removeVMs is the removal start and what it printed.
func (d *Driver) removeVMs(ctx context.Context, ids []string, out map[string]*removal,
	opt removeOpts) {
	text, err := d.ps.done(ctx, "the removal of the builds' VMs", opt.removalLimit,
		removalScript(ids), nil)
	seen := map[string]bool{}
	if err == nil {
		err = readRemoval(text, out, seen, opt.w)
	}
	// A name the start did not report on is not known, which is stayed. A
	// start that failed says so once per VM, and not again for the switch.
	for _, id := range ids {
		for _, vm := range vmNames(id) {
			if !seen[vm] {
				reason := "the removal did not report on it"
				if err != nil {
					reason = err.Error()
				}
				out[id].vms = append(out[id].vms, vmNotKnown(vm, reason))
			}
		}
		if err == nil && !seen[protocol.BuildSwitch(id)+"-nat"] {
			out[id].natLeft(false, "the removal did not report on it")
		}
	}
}

// vmNotKnown is the error of a VM the removal could not read.
func vmNotKnown(vm, reason string) error {
	return driver.Fixable("run warden clean --driver hyperv",
		"could not look for the VM %s: %s", vm, protocol.CleanText(reason))
}

// natLeft records the build's switch warden-<id>-nat, which an earlier
// build left and this driver never makes or removes: read on the host
// (present), or not known for the reason the read gave. A switch that is
// not known is treated as one that stayed.
func (r *removal) natLeft(present bool, reason string) {
	name := protocol.BuildSwitch(r.id) + "-nat"
	msg := "the switch " + name + " was left by an earlier build and is not this " +
		"driver's to remove"
	fix := "from an elevated shell: Remove-NetNat -Name " + name +
		"; Remove-VMSwitch -Name " + name + " -Force"
	if !present {
		msg = "could not look for the switch " + name + ", which an earlier build " +
			"may have left: " + protocol.CleanText(reason)
		fix = "see whether it is there (Get-VMSwitch -Name " + name + "); if it is, " + fix
	}
	r.nat = driver.Fixable(fix+"; then run warden clean --driver hyperv", "%s", msg)
	r.natAlone = driver.Fixable(fix, "%s", msg)
}

// secondRead waits the settle out, counted from the end of the removal
// start, and reads the VM names once more. A VM read then is reported and
// not removed by this command.
func (d *Driver) secondRead(ctx context.Context, ids []string, out map[string]*removal,
	removedAt time.Time, limit time.Duration) {
	if wait := d.settle - d.now().Sub(removedAt); wait > 0 {
		select {
		case <-ctx.Done():
		case <-d.after(wait):
		}
	}
	text, err := d.ps.done(ctx, "the second read of the builds' VMs", limit,
		readBackScript(ids), nil)
	seen := map[string]bool{}
	for _, kv := range keyValues(text) {
		f := strings.SplitN(kv[1], "|", 3)
		if err != nil || kv[0] != "VM" || len(f) != 3 {
			continue
		}
		seen[f[0]] = true
		r := out[f[0][strings.LastIndex(f[0], "-")+1:]]
		if r == nil || f[1] != "present" || stayedHas(r.vms, f[0]) {
			continue
		}
		r.late = append(r.late, driver.Fixable("run warden clean --driver hyperv again",
			"the VM %s appeared after the build's removal", f[0]))
	}
	for _, id := range ids {
		for _, vm := range vmNames(id) {
			if !seen[vm] {
				reason := "the read did not report on it"
				if err != nil {
					reason = err.Error()
				}
				out[id].late = append(out[id].late, driver.Fixable(
					"run warden clean --driver hyperv again",
					"could not read whether the VM %s appeared after the "+
						"build's removal: %s", vm, reason))
			}
		}
	}
}

// stayedHas reports whether a VM is already recorded as stayed.
func stayedHas(errs []error, vm string) bool {
	for _, e := range errs {
		if strings.Contains(e.Error(), "VM "+vm+" ") || strings.Contains(e.Error(),
			"VM "+vm+":") {
			return true
		}
	}
	return false
}

// removeSwitch sends the build's one teardown_network and reads the
// answer: removed reports a switch this request removed, and err is nil
// only when the switch is read gone.
func (d *Driver) removeSwitch(ctx context.Context, id string,
	until time.Time) (removed bool, err error) {
	wait := d.waits.teardown
	if !until.IsZero() {
		wait = max(until.Sub(d.now())-d.waits.connect, time.Second)
	}
	started := d.now()
	resp, askErr := d.ask(ctx, protocol.Request{Op: protocol.OpTeardownNetwork,
		BuildID: id, HasBuildID: true}, wait)
	var ae *askError
	switch {
	case askErr == nil:
		return switchOutcome(id, resp)
	case errors.As(askErr, &ae) && !ae.sent:
		return false, d.couldNotLook(ctx, id, askErr)
	case ae != nil && ae.waited || ctx.Err() != nil:
		return false, driver.Fixable(cleanTail(id),
			"the service did not say within %d s whether the switch %s was removed; "+
				"it may be serving other builds, and the switch may remain",
			int(d.now().Sub(started).Round(time.Second)/time.Second),
			protocol.BuildSwitch(id))
	}
	return false, driver.Fixable("check the service (Get-Service "+protocol.ServiceName+
		"; Application event log), then "+cleanTail(id),
		"the service did not answer about the switch %s: %s; the switch may remain",
		protocol.BuildSwitch(id), protocol.CleanText(askErr.Error()))
}

// couldNotLook is the outcome when no service could be asked: the state's
// message and fix, then how the switch is removed later.
func (d *Driver) couldNotLook(ctx context.Context, id string, askErr error) error {
	st := d.serviceState(ctx)
	msg, fix := st.Msg, st.Fix
	if st.State == svcAnswering {
		msg, fix = protocol.CleanText(askErr.Error()), serviceRetryFix
	}
	return driver.Fixable(fix+", then "+cleanTail(id),
		"could not look for the switch %s: %s", protocol.BuildSwitch(id), msg)
}

// switchOutcome maps teardown_network's answer to the switch's outcome, by
// the answer's members and its error code only. The service's message is
// shown and never acted on.
func switchOutcome(id string, resp protocol.Response) (removed bool, err error) {
	sw := protocol.BuildSwitch(id)
	if resp.Version != protocol.Version {
		st := otherProtocol(resp.Version)
		return false, driver.Fixable(st.Fix+", then "+cleanTail(id),
			"could not look for the switch %s: %s", sw, st.Msg)
	}
	if resp.OK && resp.Teardown != nil {
		switch resp.Teardown.Result {
		case protocol.ResultRemoved:
			return true, nil
		case protocol.ResultAbsent:
			return false, nil
		}
	}
	code, msg, fix := "", "the service's answer names no outcome", ""
	if resp.Error != nil {
		code = resp.Error.Code
		msg = protocol.CleanText(resp.Error.Message)
		fix = protocol.CleanText(resp.Error.Fix)
	}
	switch code {
	case protocol.CodeVersionMismatch:
		return false, driver.Fixable(serviceReinstallFix+", then "+cleanTail(id),
			"could not look for the switch %s: %s", sw, msg)
	case protocol.CodeInUse:
		attached := 0
		if resp.Teardown != nil && resp.Teardown.Attached != nil {
			attached = *resp.Teardown.Attached
		}
		return false, driver.Fixable("find them (Get-VMNetworkAdapter -All | "+
			"Where-Object SwitchName -eq '"+sw+"'), remove or disconnect those VMs, "+
			"then "+cleanTail(id),
			"the switch %s still has %d VM network adapter(s) attached and was not "+
				"removed", sw, attached)
	case protocol.CodeAmbiguousName, protocol.CodeSwitchWrongType:
		return false, driver.Fixable(fix+"; then "+cleanTail(id), "%s", msg)
	case protocol.CodeTimeout:
		return false, driver.Fixable(cleanTail(id)+": the service may have been "+
			"serving other builds; if it repeats with no build running, restart the "+
			"service from an elevated shell (Restart-Service "+
			protocol.ServiceName+")",
			"%s; the switch %s may remain", msg, sw)
	}
	// host_failed, and every code that is no answer to this request: the
	// switch's state is not known.
	return false, driver.Fixable("see the Application event log, source "+
		protocol.ServiceName+", then "+cleanTail(id),
		"%s; the switch %s may remain", msg, sw)
}

// removeWorkDirs removes the build's work directories under root and
// returns how many it removed.
func removeWorkDirs(root, id string, w io.Writer) (int, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, driver.Fixable("run warden clean --driver hyperv again, as the "+
			"user who ran the build", "could not look in the temporary directory "+
			"%s: %v", root, err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), workDirPrefix(id)) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		fmt.Fprintf(w, "Removing %s\n", dir)
		if err := os.RemoveAll(dir); err != nil {
			return n, driver.Fixable("remove it, as the user who owns it, then run "+
				"warden clean --driver hyperv again",
				"removing the build's work directory: %v", err)
		}
		n++
	}
	return n, nil
}

// readRemoval reads the removal start's lines into out and marks in seen
// each VM name it reported on.
func readRemoval(text string, out map[string]*removal, seen map[string]bool,
	w io.Writer) error {
	for _, kv := range keyValues(text) {
		f := strings.SplitN(kv[1], "|", 3)
		switch {
		case kv[0] == "NOMODULE":
			return errors.New("this host has no Hyper-V PowerShell module")
		case kv[0] == "VM" && len(f) == 3:
			r := out[f[0][strings.LastIndex(f[0], "-")+1:]]
			if r == nil {
				continue
			}
			seen[f[0]] = true
			switch f[1] {
			case "removed":
				fmt.Fprintf(w, "Removing the VM %s\n", f[0])
				r.count++
			case "present":
				r.vms = append(r.vms, vmStayed(f[0], f[2]))
			case "unknown":
				r.vms = append(r.vms, vmNotKnown(f[0], f[2]))
			}
		case kv[0] == "NATSWITCH" && len(f) == 3:
			r := out[strings.TrimPrefix(f[0], "warden-")]
			if r == nil {
				continue
			}
			seen[f[0]+"-nat"] = true
			if f[1] != "absent" {
				r.natLeft(f[1] == "present", f[2])
			}
		}
	}
	return nil
}
