// Command warden-driver-hyperv is the BuildWarden driver for Hyper-V: the
// driver contract's commands (specs/driver-contract/v1.md in
// buildwarden/buildwarden) for Windows guests on a Windows host. A build's
// network is made and removed by the Hyper-V network service,
// warden-hyperv-service.exe, which this driver asks over its pipe.
package main

import (
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/hyperv"
)

func main() {
	// The layer stamp of a prepared image carries the driver's version.
	driver.WardenVersion = hyperv.Version
	drivercmd.Main(hyperv.Command())
}
