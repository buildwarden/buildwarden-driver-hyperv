// Command build-link proves the hyperv driver's build-link guarantee on a
// Windows host with Hyper-V: DRV-83's cases 1 to 4, in one configuration,
// the service's NAT or a durable network's (-network). It runs dist\warden.exe
// and the driver beside it, as the session's account, and writes its
// evidence under -out. `make build-link` builds and runs it.
//
// It exits 0 when no line fails, 1 when one does, and 2 when it cannot start.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Config is what a run is told.
type Config struct {
	// Dist holds warden.exe, the driver, its relay disk and the probe.
	Dist string
	// Out is where the evidence goes.
	Out string
	// Network is the durable network, "" for the service's NAT.
	Network string
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("build-link", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c Config
	fs.StringVar(
		&c.Dist,
		"dist",
		"dist",
		"the directory of warden.exe, the driver and the probe",
	)
	fs.StringVar(&c.Out, "out", "", "the evidence directory "+
		`(default: <dist>\build-link-evidence\<UTC time>)`)
	fs.StringVar(&c.Network, "network", "", "the durable network to run on "+
		"(default: the service's NAT)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "build-link takes no arguments, got %q\n", fs.Args())
		return 2
	}
	if c.Out == "" {
		c.Out = filepath.Join(c.Dist, "build-link-evidence",
			time.Now().UTC().Format("20060102T150405Z"))
	}
	return runRound(c, stdout, stderr)
}

// configuration is the run's first line.
func configuration(network string) string {
	if network == "" {
		return "configuration: service NAT buildwarden-hyperv-service-nat"
	}
	return fmt.Sprintf("configuration: durable network %s (NAT %s-nat)", network, network)
}
