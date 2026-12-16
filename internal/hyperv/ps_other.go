//go:build !windows

package hyperv

import (
	"context"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// errNotWindows is what every command that needs the host answers on
// another system: the driver is built and released for Windows only.
func errNotWindows() error {
	return driver.Fixable("run it on a Windows host with Hyper-V",
		"the hyperv driver runs on Windows only")
}

// runPowerShell has no PowerShell to start off Windows.
func runPowerShell(context.Context, string, time.Duration, string,
	psValues) (string, error) {
	return "", errNotWindows()
}
