// Package hyperv is the BuildWarden driver for Windows Hyper-V: the code
// behind warden-driver-hyperv.exe, which speaks driver contract v1 through
// the kit. A build runs in a Windows VM whose only network is a relay VM;
// the build's switch comes from the Hyper-V network service
// (specs/hyperv-service/v3.md), which every build asks.
//
// The code without a build tag runs on every system against the seams of
// Driver, so it is linted and tested on Linux; everything that touches
// Windows is in *_windows.go files, each with a stub beside it. Only a
// Windows binary is built.
package hyperv

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/buildwarden/buildwarden/driver/relaysource"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/hyperv/executor"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Driver is the driver with the seams its code reaches the host through.
// New fills them for this host; tests replace them.
type Driver struct {
	// Verbose echoes the relay VM's console and the network's details.
	Verbose bool

	// ps starts PowerShell: the driver's one way to Hyper-V.
	ps psRunner
	// prov is the VM operations, over ps.
	prov Provisioner
	// procs looks at and ends the process of a build's run.
	procs processes
	// settle is how long after a removal a late VM is waited for.
	settle time.Duration
	// link reaches the network service.
	link serviceLink
	// token reads this process's token.
	token func() tokenInfo
	// getRelay gets the relay's release: relaysource.Get.
	getRelay func(context.Context, relaysource.Request) (*relaysource.Relay, error)
	// limits reads the most a VM of this host can be given.
	limits func() (hostLimits, error)
	// openConsole opens the named pipe of a VM's serial port, which exists
	// from the VM's start.
	openConsole func(ctx context.Context, pipe string) (io.ReadCloser, error)
	// executor returns the guest executor's bytes, or the refusal of a
	// build without one.
	executor func() ([]byte, error)
	// userCacheDir is the user's cache directory, the default store's
	// parent.
	userCacheDir func() (string, error)
	now          func() time.Time
	// after is the clock's timer: every wait of the driver on the service
	// and the settle go through it, so a test's clock can pass them.
	after func(time.Duration) <-chan time.Time
	waits waits
}

// waits are how long the driver waits on the service. All are constants of
// the driver; tests shorten them.
type waits struct {
	// connect bounds the dial of the service's pipe.
	connect time.Duration
	// ping bounds a ping's answer.
	ping time.Duration
	// ensure bounds ensure_network's answer, the specification's wait.
	ensure time.Duration
	// teardown bounds teardown_network's answer in clean, the
	// specification's wait. Run's teardown and reap wait less (removal.go).
	teardown time.Duration
}

// New returns the driver of this host.
func New() *Driver {
	return &Driver{
		ps:           runPowerShell,
		prov:         psProvisioner{ps: runPowerShell},
		procs:        hostProcesses,
		settle:       settleWait,
		link:         newLink(),
		token:        readToken,
		getRelay:     relaysource.Get,
		limits:       readHostLimits,
		openConsole:  openPipe,
		executor:     executor.Bytes,
		userCacheDir: os.UserCacheDir,
		now:          time.Now,
		after:        time.After,
		waits: waits{
			connect:  protocol.ConnectWait,
			ping:     protocol.PingWait,
			ensure:   client.Wait(protocol.OpEnsureNetwork),
			teardown: client.Wait(protocol.OpTeardownNetwork),
		},
	}
}

// tokenInfo is what this process's token allows.
type tokenInfo struct {
	// Elevated is a full Administrator token, which only setup needs.
	Elevated bool
	// HyperVAdmin is membership of Hyper-V Administrators, which covers
	// every VM operation.
	HyperVAdmin bool
	// Scope describes the token for doctor.
	Scope string
	// Err is why the token could not be read, or "".
	Err string
}

// canRunVMs reports whether the token covers a build's VM operations.
func (t tokenInfo) canRunVMs() bool { return t.Elevated || t.HyperVAdmin }
