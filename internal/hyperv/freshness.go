package hyperv

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/winguest"
)

const prepareFix = "warden image prepare --driver hyperv"

func (pb PreparedBase) freshness() winguest.Freshness {
	return winguest.Freshness{PreparedAt: pb.PreparedAt, GraceEnd: pb.GraceEnd}
}

// refreshBase starts a background refresh of the store's active prepared
// base when one is due and no prepare holds the lock, and says on progress
// what it did; the build goes on with the current base either way. The
// grace refusal was the probe's.
func (d *Driver) refreshBase(p *buildPlan, configFile string, progress io.Writer) {
	pb, _, ok := p.store.activePrepared()
	if !ok || !p.image.Prepared {
		return
	}
	now := d.now()
	refresh, err := winguest.CheckFreshness(pb.freshness(), now, p.refreshAfter,
		p.minGrace, prepareFix)
	if err != nil || !refresh || prepareRunning() {
		return
	}
	logPath := filepath.Join(p.store.dir, "prepare.log")
	age := winguest.RoundAge(pb.freshness().Age(now))
	if err := d.startRefresh(p.store, configFile); err != nil {
		fmt.Fprintf(progress, "[warden] prepared base is %s old, and its "+
			"background refresh did not start: %v; run `%s` to refresh it\n",
			age, err, prepareFix)
		return
	}
	fmt.Fprintf(progress, "[warden] prepared base is %s old; refreshing it "+
		"in the background (log: %s)\n", age, logPath)
}

// refreshRequest is the image-prepare request a background refresh is
// given: the contract's, with no source and none of the run's flags.
type refreshRequest struct {
	Contract   int      `json:"contract"`
	OS         string   `json:"os"`
	Source     string   `json:"source"`
	ConfigFile string   `json:"config_file,omitempty"`
	Args       []string `json:"args"`
	Verbose    bool     `json:"verbose"`
}

// startRefreshProcess starts the driver's own executable detached, with
// the request as its standard input and its output in the log; tests
// replace it.
var startRefreshProcess = startDetachedPrepare

// startRefresh writes the request beside the store and starts the driver's
// own image-prepare on it, detached: the child is not the build's.
func (d *Driver) startRefresh(s store, configFile string) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	reqPath := filepath.Join(s.dir, "prepare-request.json")
	data, err := json.Marshal(refreshRequest{Contract: 1, OS: imageOS,
		ConfigFile: configFile, Args: []string{}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(reqPath, data, 0o600); err != nil {
		return err
	}
	return startRefreshProcess(reqPath, filepath.Join(s.dir, "prepare.log"),
		filepath.Join(s.dir, "prepare-result.json"))
}

// startDetachedPrepare starts os.Executable with the one argument
// image-prepare: the request file as standard input, output to the log,
// the result file named in the child's environment and the request
// variable removed from it.
func startDetachedPrepare(reqPath, logPath, resultPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(reqPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	argv, env := refreshChild(exe, resultPath, os.Environ())
	p, err := os.StartProcess(exe, argv,
		&os.ProcAttr{Files: []*os.File{in, log, log}, Env: env, Sys: detachedAttr()})
	if err != nil {
		fmt.Fprintf(log, "[warden] could not start %s: %v\n", exe, err)
		return err
	}
	return p.Release()
}

// refreshChild is the refresh child's command line and environment: the
// one argument image-prepare, the result file named, and the contract's
// request variable removed, so the child reads its request on standard
// input.
func refreshChild(exe, resultPath string, environ []string) (argv, env []string) {
	env = []string{"WARDEN_DRIVER_RESULT=" + resultPath}
	for _, kv := range environ {
		if !strings.HasPrefix(strings.ToUpper(kv), "WARDEN_DRIVER_REQUEST=") &&
			!strings.HasPrefix(strings.ToUpper(kv), "WARDEN_DRIVER_RESULT=") {
			env = append(env, kv)
		}
	}
	return []string{exe, drivercmd.CmdImagePrepare}, env
}

// prepareRunning reports whether a prepare holds the prepare lock.
func prepareRunning() bool {
	unlock, free, err := driver.TryHostLock(prepareLockName)
	if err != nil {
		return false
	}
	if free {
		unlock()
	}
	return !free
}
