package hyperv

import (
	"context"
	"fmt"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Reap removes what the build of req.BuildID left and returns how many
// objects it removed: the run's process, each VM, the switch, each work
// directory. With no state file it removes nothing: the file is saved
// before anything of a build exists. With one it always looks everywhere,
// whatever the build did: the process, the removal routine over both VM
// names and the switch, the settle and the second read, the directories.
// It ends without error only when everything is read gone.
func (d *Driver) Reap(_ context.Context, req *drivercmd.ReapRequest) (int, error) {
	var st state
	found, err := drivercmd.LoadState(req.StateFile, &st)
	if err != nil || !found {
		return 0, err
	}
	if st.BuildID != req.BuildID || !protocol.ValidBuildID(st.BuildID) {
		return 0, driver.Fixable("remove the file if the build left nothing",
			"the state file %s is of build %q, not of build %s", req.StateFile,
			st.BuildID, req.BuildID)
	}
	if st.TmpRoot == "" {
		return 0, driver.Fixable("remove the file if the build left nothing",
			"the state file %s names no temporary directory to look in", req.StateFile)
	}
	began := d.now()
	ctx, cancel := context.WithDeadline(context.Background(), began.Add(teardownBudget))
	defer cancel()
	w := stderrOf(req.Streams)
	removed := 0
	if st.Run.PID > 0 {
		ended, err := d.procs.end(st.Run, killWait)
		if err != nil {
			return 0, err
		}
		if ended {
			fmt.Fprintf(w, "Removing the build's driver, process %d (%s)\n",
				st.Run.PID, st.Run.Image)
			removed++
		}
	}
	r := d.removeBuilds(ctx, []string{st.BuildID}, removeOpts{w: w, root: st.TmpRoot,
		switchUntil: began.Add(35 * time.Second), settle: true,
		readLimit: reapReadLimit})[st.BuildID]
	return removed + r.count, r.err()
}
