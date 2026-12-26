package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/relaysource"
	"github.com/buildwarden/buildwarden/relaycfg"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The build VM's size when the request gives none.
const (
	defaultBuildMemoryMB = 4096
	defaultBuildCPUs     = 4
)

// state is the build's state file: the process of its run, the build's ID
// and the directory its work directory is in. It holds no record of how
// far the build got, and nothing about the network: reap looks everywhere
// every time, and the service needs only the build's ID.
type state struct {
	Run     process `json:"run"`
	BuildID string  `json:"build_id"`
	TmpRoot string  `json:"tmp_root"`
}

// tmpRoot is the directory a build's work directory is made in, absolute:
// the request's tmpdir, else the system's as this process sees it.
func tmpRoot(tempDir string) (string, error) {
	if tempDir == "" {
		tempDir = os.TempDir()
	}
	root, err := filepath.Abs(tempDir)
	if err != nil {
		return "", fmt.Errorf("the temporary directory %s: %w", tempDir, err)
	}
	return root, nil
}

// build is one run: what it was given and what it has made so far.
type build struct {
	id      string
	plan    *buildPlan
	start   *driver.Start
	root    string
	workDir string
	stderr  io.Writer
	// uncertain is set when a start that creates a VM ended without its
	// result being known, cut by the context or by its limit: teardown
	// then owes the settle and the second read.
	uncertain bool
	// console is the relay VM's console, nil before its start, and relayUp
	// is set once the VM was started.
	console *relayConsole
	relayUp bool
	// untouched is set when ensure_network failed in a way the service
	// guarantees touched nothing, before any VM: teardown then has only
	// the work directory to remove, and sends nothing.
	untouched bool
	// ensureErr is ensure_network's failure when the service may have
	// touched something: teardown asks once, and when it does not read the
	// switch gone, this error says so in place of a second one.
	ensureErr error
}

func (b *build) relayVM() string { return relayVMPrefix + b.id }
func (b *build) buildVM() string { return buildVMPrefix + b.id }

// relayPipe is the host's end of the relay VM's serial port.
func (b *build) relayPipe() string { return `\\.\pipe\` + b.relayVM() }

// creating records the result of a start that creates a VM.
func (b *build) creating(ctx context.Context, err error) error {
	if err != nil && (ctx.Err() != nil || errors.Is(err, errPSLimit)) {
		b.uncertain = true
	}
	return err
}

// Run runs one build: the probe's checks, the state file, the build's host
// lock, the relay's release, the seeds, the network from the service, the relay VM,
// the claim, the build VM, and the wait; then the teardown, whose results
// are read. kept lists what --keep-vms left.
func (d *Driver) Run(ctx context.Context, start *driver.Start,
	host driver.Host) (kept []string, err error) {
	if !protocol.ValidBuildID(start.BuildID) {
		return nil, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
			Msg: fmt.Sprintf("build_id %q is not eight lowercase letters and digits",
				start.BuildID)}
	}
	p, err := d.plan(ctx, start)
	if err != nil {
		return nil, err
	}
	b := &build{id: start.BuildID, plan: p, start: start, stderr: os.Stderr}
	if b.root, err = tmpRoot(start.TempDir); err != nil {
		return nil, err
	}
	// Saved once, before anything of the build exists.
	if start.StateFile != "" {
		self, err := d.procs.self()
		if err != nil {
			return nil, fmt.Errorf("looking up the driver's own process: %w", err)
		}
		if err := drivercmd.SaveState(start.StateFile,
			state{Run: self, BuildID: b.id, TmpRoot: b.root}); err != nil {
			return nil, err
		}
	}
	unlock, err := driver.HostLock(buildLockName(b.id))
	if err != nil {
		return nil, err
	}
	defer unlock()

	runErr := d.runBuild(ctx, b, host)
	kept, downErr := d.teardown(b)
	if b.console != nil {
		// Not before: until the relay VM is off, its console is written.
		b.console.close(b.relayUp, !start.Keep, b.stderr)
	}
	if b.ensureErr != nil {
		runErr = b.ensureErr
	}
	switch {
	case runErr != nil && downErr != nil:
		return kept, joinFixable([]error{runErr, downErr})
	case runErr != nil:
		return kept, runErr
	}
	return kept, downErr
}

// runBuild is the build from its work directory to the end of its wait.
func (d *Driver) runBuild(ctx context.Context, b *build, host driver.Host) error {
	p := b.plan
	var err error
	b.workDir, err = driver.NewWorkDir(&driver.BuildRequest{TempDir: b.start.TempDir},
		workDirName(b.id))
	if err != nil {
		return err
	}
	if err := checkDirVisible(b.workDir, "the build's work directory",
		"pass --tmpdir a folder outside AppData"); err != nil {
		return err
	}
	relayDisk, relaySize, err := d.fetchRelay(ctx, p.relay, b.workDir, b.stderr)
	if err != nil {
		return err
	}
	seedISO, err := d.buildSeed(ctx, b.workDir, p.executor, p.link)
	if err != nil {
		return fmt.Errorf("the build's seed: %w", err)
	}
	env, err := describeBuild(p.store.layerCache(), p.image.Chain, p.image.Generation,
		buildSeedDir(b.workDir), b.start.BuildScript)
	if err != nil {
		return fmt.Errorf("describing the build environment: %w", err)
	}

	d.refreshBase(p, b.start.ConfigFile, b.stderr)

	nw, err := d.ensureNetwork(ctx, b)
	if err != nil {
		if !b.untouched {
			b.ensureErr = err
		}
		return err
	}
	relayIP, err := d.startRelay(ctx, b, nw, relayDisk, relaySize)
	if err != nil {
		return err
	}
	stopWatch := watchVM(ctx, d.prov, b.relayVM(), host, driver.ExitedRelay,
		func() string { return b.console.stopped(b.relayVM()) })
	claim := net.JoinHostPort(relayIP.String(), strconv.Itoa(relaycfg.DefaultPort))
	err = host.ClaimRelay(ctx, driver.RelayStarted{
		Claim: driver.ClaimEndpoint{Network: driver.ClaimTCP, Address: claim},
		ClaimValues: driver.ClaimValues{Environment: env, BuildLink: p.link.Claim(),
			UpstreamDNS: driver.UpstreamDNS(nw.dns)},
		GuestOS:     imageOS,
		OldRelayFix: oldRelayFix,
	})
	stopWatch()
	if err != nil {
		return fmt.Errorf("relay VM %s at %s: %w", b.relayVM(), relayIP, err)
	}
	return d.runGuest(ctx, b, host, nw, seedISO)
}

// network is the service's answer, checked.
type network struct {
	buildSwitchID, natSwitchID string
	nat                        string
	prefix                     netip.Prefix
	hostIP                     netip.Addr
	dns                        []netip.Addr
}

// startRelay allocates the relay's address under the host's network lock
// and creates and starts the relay VM in one start, its console read from
// before it.
func (d *Driver) startRelay(ctx context.Context, b *build, nw network, disk string,
	size relaysource.VMSize) (netip.Addr, error) {
	unlock, err := driver.HostLock(networkLock)
	if err != nil {
		return netip.Addr{}, err
	}
	defer unlock()
	alloc, err := allocateRelay(ctx, d.prov, nw.nat, nw.prefix, nw.hostIP,
		protocol.BuildSwitch(b.id))
	if err != nil {
		return netip.Addr{}, err
	}
	seedDir := filepath.Join(b.workDir, "relay-seed")
	seed := RelaySeed{IP: alloc.IP, PrefixLen: nw.prefix.Bits(), Gateway: nw.hostIP,
		Token: b.start.ClaimToken}
	if err := seed.Stage(seedDir); err != nil {
		return netip.Addr{}, err
	}
	iso := seedDir + ".iso"
	if err := d.makeISO(ctx, seedDir, iso, RelaySeedLabel); err != nil {
		return netip.Addr{}, fmt.Errorf("the relay's seed: %w", err)
	}
	if b.console, err = d.readRelayConsole(b); err != nil {
		return netip.Addr{}, err
	}
	err = b.creating(ctx, d.prov.CreateRelayVM(ctx, RelayVMSpec{
		Name:          b.relayVM(),
		MemoryMiB:     size.MemoryMiB,
		CPUs:          size.CPUs,
		BootVHDX:      disk,
		OverlayVHDX:   filepath.Join(b.workDir, "relay.vhdx"),
		BuildSwitchID: nw.buildSwitchID,
		NATSwitchID:   nw.natSwitchID,
		COMPipePath:   b.relayPipe(),
		SeedISO:       iso,
		Notes:         relayNotes(alloc.IP, alloc.BuildSwitch),
	}))
	b.relayUp = err == nil
	return alloc.IP, err
}

// buildOverlay is the build VM's disk: a differencing child of the chain's
// last layer, in its format.
func (b *build) buildOverlay() string {
	base := b.plan.image.Chain[len(b.plan.image.Chain)-1]
	return filepath.Join(b.workDir, "build"+filepath.Ext(base))
}

// runGuest creates the build VM with no COM port and no integration
// service on, reads that back, attaches it to the build's own segment,
// starts it and waits for the build.
func (d *Driver) runGuest(ctx context.Context, b *build, host driver.Host, nw network,
	seedISO string) error {
	p := b.plan
	base := p.image.Chain[len(p.image.Chain)-1]
	if err := d.prov.CreateDiffDisk(ctx, b.buildOverlay(), base); err != nil {
		return fmt.Errorf("the build VM's disk: %w", err)
	}
	vm := b.buildVM()
	if err := b.creating(ctx, d.prov.CreateVM(ctx, VMSpec{
		Name:                  vm,
		Generation:            p.image.Generation,
		MemoryMB:              driver.OrDefault(p.vm.memoryMB, defaultBuildMemoryMB),
		CPUs:                  driver.OrDefault(p.vm.cpus, defaultBuildCPUs),
		VHDXPath:              b.buildOverlay(),
		SeedISO:               seedISO,
		NoIntegrationServices: true,
		Adapter:               true,
	})); err != nil {
		return fmt.Errorf("the build VM: %w", err)
	}
	if err := checkHostChannels(ctx, d.prov, vm); err != nil {
		return err
	}
	if err := b.creating(ctx, d.prov.StartOnSegment(ctx, vm, b.relayVM(),
		nw.buildSwitchID)); err != nil {
		return err
	}
	if err := host.Started(); err != nil {
		return err
	}
	defer watchVM(ctx, d.prov, vm, host, driver.ExitedBuild, func() string {
		return fmt.Sprintf("build VM %q powered off without reporting an exit code; "+
			"see %s for the last thing the guest printed", vm,
			filepath.Join(b.start.DiagnosticsDir, "build-output.log"))
	})()
	host.Wait(ctx)
	return nil
}

// checkHostChannels reads back what the build VM has of the host beyond its
// adapter, before it starts: an integration service that is on, or a COM
// port wired to a host path, is a defect, and the VM is not started.
func checkHostChannels(ctx context.Context, prov Provisioner, vm string) error {
	h, err := prov.HostChannels(ctx, vm)
	if err != nil {
		return fmt.Errorf("the build VM: %w", err)
	}
	if len(h.Services) > 0 || len(h.COMPorts) > 0 {
		return defect("the build VM %s reads back with the integration services %s "+
			"on and the COM ports %s wired to the host; it was not started", vm,
			joinOrNone(h.Services), joinOrNone(h.COMPorts))
	}
	return nil
}

// vmPoll is how often a VM's state is read: the relay VM's until its claim,
// the build VM's while the build runs.
var vmPoll = 3 * time.Second

// watchVM reports a VM as exited, once, when it is read off or gone, with
// what detail then says. The returned stop ends the watch; nothing is
// reported after it returned.
func watchVM(ctx context.Context, prov Provisioner, vm string, host driver.Host,
	which driver.ExitedPart, detail func() string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(vmPoll):
			}
			state, err := prov.VMState(ctx, vm)
			if err != nil || (state != "Off" && state != "") {
				continue
			}
			text := detail()
			// A VM that was claimed, or whose wait ended, while it was read.
			if ctx.Err() == nil {
				host.Exited(which, text)
			}
			return
		}
	}()
	return func() {
		cancel()
		<-ended
	}
}

// teardown ends a build under a fresh context of teardownBudget, not the
// run's. With --keep-vms nothing is removed and the service is not asked;
// otherwise the removal routine runs, and anything that stayed is the
// build's error.
func (d *Driver) teardown(b *build) (kept []string, err error) {
	if b.start.Keep {
		kept = []string{"relay VM " + b.relayVM(), "build VM " + b.buildVM(),
			"switch " + protocol.BuildSwitch(b.id)}
		if b.workDir != "" {
			kept = append(kept, b.workDir)
		}
		fmt.Fprintf(b.stderr, "warden: --keep-vms: leaving %s, %s, %s and %s for "+
			"inspection; warden clean --driver hyperv removes them\n", kept[0],
			kept[1], kept[2], b.workDir)
		return kept, nil
	}
	if b.untouched {
		_, err := removeWorkDirs(b.root, b.id, io.Discard)
		return nil, err
	}
	began := d.now()
	ctx, cancel := context.WithDeadline(context.Background(), began.Add(teardownBudget))
	defer cancel()
	until := began.Add(45 * time.Second)
	if b.uncertain {
		until = began.Add(35 * time.Second)
	}
	r := d.removeBuilds(ctx, []string{b.id}, removeOpts{w: io.Discard, root: b.root,
		switchUntil: until, settle: b.uncertain})[b.id]
	if b.ensureErr != nil && r.sw != nil {
		b.ensureErr = switchMayRemain(b.ensureErr, b.id)
		r.sw = nil
	}
	return nil, r.err()
}

// switchMayRemain is a failed ensure_network's error after a teardown that
// did not read the build's switch gone.
func switchMayRemain(err error, id string) error {
	fix := "run warden clean --driver hyperv"
	var fe *driver.FixableError
	if errors.As(err, &fe) && fe.Fix != "" {
		fix = fe.Fix + "; then " + fix
	}
	return driver.Fixable(fix, "%s; the switch %s may remain", err.Error(),
		protocol.BuildSwitch(id))
}
