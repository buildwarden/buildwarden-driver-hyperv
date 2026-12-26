package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Clean removes what builds left on this host: it finds builds by their VMs
// and by their work directories under the request's tmpdir, skips those
// warden names as live and those whose host lock is held, and runs the
// removal routine over the rest. It returns the number of builds fully
// cleaned, plus one when it removed the cache. A build with anything left
// keeps its work directory, is reported, and makes the command's error
// after the other builds are finished. It does not sweep by switch name.
func (d *Driver) Clean(ctx context.Context, req *drivercmd.CleanRequest) (int, error) {
	w := stderrOf(req.Streams)
	root, err := tmpRoot(req.TempDir)
	if err != nil {
		return 0, err
	}
	byVM, byDir, err := d.findBuilds(ctx, root)
	if err != nil {
		return 0, err
	}
	ids, notCleaned, unlock := selectBuilds(w, req.KeepIDs, byVM, byDir)
	// A build whose lock could not be checked is found again by a later
	// clean: it has a VM or a work directory.
	var fixes []string
	again := len(notCleaned) > 0
	results := d.removeBuilds(ctx, ids, removeOpts{w: w, root: root,
		settleIfRemoved: true, removalLimit: cleanStartLimit,
		readLimit: cleanStartLimit})
	cleaned := 0
	hasDir := map[string]bool{}
	for _, id := range byDir {
		hasDir[id] = true
	}
	for _, id := range ids {
		r := results[id]
		if len(r.stayed()) == 0 {
			cleaned++
			continue
		}
		line, fix, found := notCleanedLine(r, !hasDir[id])
		fmt.Fprintln(w, line)
		notCleaned = append(notCleaned, id)
		fixes = append(fixes, fix)
		again = again || found
	}
	// The sweep is over: its builds' locks are released before the cache is
	// looked at, which tries every build lock of the host and would find
	// this command's own held.
	unlock()
	var cacheErr error
	if req.Cache {
		removed, err := d.cleanCache(ctx, req, w)
		if removed {
			cleaned++
		}
		cacheErr = err
	}
	if len(notCleaned) > 0 {
		sort.Strings(notCleaned)
		// The fixes end by naming clean only when a later clean finds one
		// of these builds again, and then name it once: the ending stands
		// for the clean each build's own fix ends with.
		if again {
			fixes = withoutEndingClean(fixes)
			ending := "run warden clean --driver hyperv again"
			if len(fixes) > 0 {
				ending = "then " + ending
			}
			fixes = append(fixes, ending)
		}
		err := driver.Fixable(strings.Join(fixes, "; "),
			"not cleaned: build %s", strings.Join(notCleaned, ", build "))
		if cacheErr != nil {
			return cleaned, joinFixable([]error{err, cacheErr})
		}
		return cleaned, err
	}
	return cleaned, cacheErr
}

// withoutEndingClean is the builds' fixes, each without the steps it ends
// with that are warden clean --driver hyperv and nothing else; a fix made
// of such steps alone is left out. A clean step that another step follows
// stays, as the step after it may refer to it, and so does a step that
// names clean beside another command.
func withoutEndingClean(fixes []string) []string {
	var out []string
	for _, fix := range fixes {
		steps := strings.Split(fix, "; ")
		for len(steps) > 0 {
			last := steps[len(steps)-1]
			bare := strings.TrimSuffix(strings.TrimPrefix(last, "then "), " again")
			if bare != "run warden clean --driver hyperv" {
				break
			}
			steps = steps[:len(steps)-1]
		}
		if len(steps) > 0 {
			out = append(out, strings.Join(steps, "; "))
		}
	}
	return out
}

// notCleanedLine is the line and the fix of a build with something left,
// and whether a later clean finds the build again. byVMsAlone is a build
// with no work directory under the tmpdir: once its VMs are gone no later
// clean finds it, its line says so, and its fix does not end by naming
// clean.
func notCleanedLine(r *removal, byVMsAlone bool) (line, fix string, again bool) {
	alone := byVMsAlone && len(r.vms) == 0 && len(r.late) == 0
	if alone && r.nat != nil {
		r.nat = r.natAlone
	}
	err := r.err()
	var fe *driver.FixableError
	_ = errors.As(err, &fe)
	line = fmt.Sprintf("Not cleaned: build %s: %s", r.id, fe.Msg)
	switch {
	case alone && r.sw != nil:
		line += "; a later warden clean will not find this build: remove the switch " +
			"with warden-hyperv-service.exe request teardown_network --build-id " +
			r.id
	case alone && r.nat != nil:
		line += "; nothing else of this build remains, and a later warden clean will " +
			"not find it"
	}
	return line + "\n    -> " + fe.Fix, fe.Fix, !alone
}

// findBuilds lists the build IDs that have a VM on the host, and those
// that have a work directory under root. A listing that fails is the
// command's error: nothing is reported clean that was not looked at.
func (d *Driver) findBuilds(ctx context.Context, root string) (byVM, byDir []string,
	err error) {
	script, values := listVMsScript("warden-")
	out, err := d.ps.done(ctx, "listing the builds' VMs", cleanStartLimit, script,
		values)
	vms := nonEmptyLines(strings.TrimSuffix(strings.TrimSpace(out), psDone))
	if err != nil {
		return nil, nil, driver.Fixable(doctorFix+", then run warden clean --driver "+
			"hyperv again", "could not list this host's VMs: %v", err)
	}
	seen := map[string]bool{}
	for _, vm := range vms {
		for _, prefix := range []string{buildVMPrefix, relayVMPrefix} {
			id := strings.TrimPrefix(vm, prefix)
			if id != vm && protocol.ValidBuildID(id) && !seen[id] {
				seen[id] = true
				byVM = append(byVM, id)
			}
		}
	}
	byDir, err = dirBuilds(root)
	return byVM, byDir, err
}

// cleanCache removes the driver's own cache directory, and only when no
// build or prepare can be using it: warden named no live build, no build's
// host lock is held, the prepare lock is free, and no VM on the host has a
// disk, or a parent of one, under it. Otherwise it removes nothing of the
// cache and says why. The relay's release is in warden's
// cache, not in this one.
func (d *Driver) cleanCache(ctx context.Context, req *drivercmd.CleanRequest,
	w io.Writer) (bool, error) {
	var set driver.Settings = noSettings{}
	if req.Settings != nil {
		set = req.Settings
	}
	s, err := d.storeOf(set)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if reason := d.cacheInUse(ctx, req, s); reason != "" {
		fmt.Fprintf(w, "Keeping the cache %s: %s\n", s.dir, reason)
		return false, driver.Fixable("run warden clean --driver hyperv --cache again "+
			"when no build and no image prepare is running",
			"the cache %s was kept: %s", s.dir, reason)
	}
	var size int64
	_ = filepath.WalkDir(s.dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if info, err := e.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	fmt.Fprintf(w, "Removing the cache %s (%d MB)\n", s.dir, size>>20)
	if err := os.RemoveAll(s.dir); err != nil {
		return false, driver.Fixable("remove it, as the user who owns it",
			"removing the cache %s: %v", s.dir, err)
	}
	return true, nil
}

// cacheInUse is why the cache must stay, or "".
func (d *Driver) cacheInUse(ctx context.Context, req *drivercmd.CleanRequest,
	s store) string {
	if len(req.KeepIDs) > 0 {
		return "build " + req.KeepIDs[0] + " is running from it"
	}
	// The lock directory is listed, not matched by a pattern: a directory
	// that cannot be listed keeps the cache, as a lock that cannot be tried.
	locks, err := os.ReadDir(driver.LockDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf("the builds' locks could not be listed: %v", err)
	}
	for _, lock := range locks {
		name, isLock := strings.CutSuffix(lock.Name(), ".lock")
		if !isLock || !strings.HasPrefix(name, "hyperv-build-") {
			continue
		}
		unlock, free, err := driver.TryHostLock(name)
		if err != nil {
			return fmt.Sprintf("the lock %s could not be checked: %v", name, err)
		}
		if !free {
			return "build " + strings.TrimPrefix(name, "hyperv-build-") +
				" is running from it"
		}
		unlock()
	}
	unlock, free, err := driver.TryHostLock(prepareLockName)
	switch {
	case err != nil:
		return fmt.Sprintf("the lock %s could not be checked: %v", prepareLockName, err)
	case !free:
		return "an image prepare is running"
	}
	defer unlock()
	users, err := diskUsers(ctx, d.ps)
	if err != nil {
		return fmt.Sprintf("the disks this host's VMs use could not be read: %v", err)
	}
	under := strings.ToLower(filepath.Clean(s.dir)) + string(filepath.Separator)
	for _, u := range users {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(u.Disk)), under) {
			return "VM " + u.VM + " uses " + u.Disk
		}
	}
	return ""
}

// dirBuilds lists the build IDs with a work directory under root.
func dirBuilds(root string) (byDir []string, err error) {
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, driver.Fixable("run warden clean --driver hyperv again, as "+
			"the user who ran the builds",
			"could not look in the temporary directory %s: %v", root, err)
	}
	seen := map[string]bool{}
	const prefix = "warden-hyperv-"
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !strings.HasPrefix(name, prefix) || len(name) < len(prefix)+9 {
			continue
		}
		id := name[len(prefix) : len(prefix)+8]
		if name[len(prefix)+8] == '-' && protocol.ValidBuildID(id) && !seen[id] {
			seen[id] = true
			byDir = append(byDir, id)
		}
	}
	return byDir, nil
}

// selectBuilds is the builds clean removes: every build found but those
// warden names as live and those whose host lock is held. It holds each
// selected build's lock until unlock is called. A build whose lock cannot
// be checked is reported and counts as not cleaned.
func selectBuilds(w io.Writer, keepIDs, byVM, byDir []string) (ids, notCleaned []string,
	unlock func()) {
	keep := map[string]bool{}
	for _, id := range keepIDs {
		keep[id] = true
	}
	var unlocks []func()
	seen := map[string]bool{}
	for _, id := range append(append([]string(nil), byVM...), byDir...) {
		if seen[id] || keep[id] {
			continue
		}
		seen[id] = true
		release, free, err := driver.TryHostLock(buildLockName(id))
		switch {
		case err != nil:
			fmt.Fprintf(w, "Not cleaned: build %s: its host lock could not be "+
				"checked: %v\n", id, err)
			notCleaned = append(notCleaned, id)
		case free:
			unlocks = append(unlocks, release)
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, notCleaned, func() {
		for _, u := range unlocks {
			u()
		}
	}
}
