package hyperv

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Version is the driver's own version, set at link time by the Makefile: a
// release's, else what git describe says; "dev" for a build without it.
var Version = "dev"

// BugURL is where a problem with this driver is reported.
const BugURL = "https://github.com/buildwarden/buildwarden-driver-hyperv/issues/new"

// releaseVersion is how a release's version begins: its tag's, without the v.
// Of the other versions, git describe's have the tag's v or are a commit, and
// dev is a word.
var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+`)

// instructions is the page describe gives for what the driver needs on the
// host: this repository's page of the network service, whose install it says;
// at the tag of a released version, so that it says what that driver needs
// whatever later ones do, and on main for any other build.
func instructions(version string) string {
	ref := "main"
	if releaseVersion.MatchString(version) {
		ref = "v" + version
	}
	return "https://github.com/buildwarden/buildwarden-driver-hyperv/blob/" + ref +
		"/docs/service.md"
}

// imageOS is the one guest and image system of this driver.
const imageOS = "windows"

// guest is the one guest describe states. Its architecture is written out and
// not the build's: the guest executor the driver embeds is built for amd64
// alone (the Makefile's executor).
const guest = "vm:" + imageOS + "/amd64"

// Command is the hyperv driver's command over the kit
// (specs/driver-contract/v1.md). The kit lists the commands whose function
// is set.
func Command() *drivercmd.Driver {
	return &drivercmd.Driver{
		Describe: drivercmd.Describe{Name: "hyperv", Version: Version,
			Vendor: "buildwarden", BugURL: BugURL,
			Guests: []string{guest},
			// The service by the name install registers it under, from the
			// protocol both sides share, so that the two cannot differ.
			External: &drivercmd.External{Services: []string{protocol.ServiceName},
				Instructions: instructions(Version)},
			Capabilities: drivercmd.Capabilities{Keep: "running",
				Exited: true, Containerfile: "ignore",
				ImageOS: []string{imageOS}, DefaultImageOS: imageOS,
				RelayShapes: []string{relayEntry}},
			Settings: Settings},
		Preflight: func(ctx context.Context, start *driver.Start) error {
			return New().Preflight(ctx, start)
		},
		Run: func(ctx context.Context, start *driver.Start,
			host driver.Host) ([]string, error) {
			d := New()
			d.Verbose = start.Verbose
			return d.Run(ctx, start, host)
		},
		Reap: func(ctx context.Context, req *drivercmd.ReapRequest) (int, error) {
			return New().Reap(ctx, req)
		},
		Clean: func(ctx context.Context, req *drivercmd.CleanRequest) (int, error) {
			return New().Clean(ctx, req)
		},
		Setup: func(ctx context.Context, req *drivercmd.SetupRequest) error {
			return New().Setup(ctx, req)
		},
		Prepare: func(ctx context.Context, req *drivercmd.PrepareRequest) (string, error) {
			return New().Prepare(ctx, req)
		},
		Doctor: func(ctx context.Context, req *drivercmd.DoctorRequest) (bool, error) {
			return New().Doctor(ctx, req)
		},
		List: func(_ context.Context, req *drivercmd.ListRequest) (int, error) {
			return New().List(req)
		},
		Verify: func(_ context.Context, req *drivercmd.VerifyRequest) (int, int, error) {
			return New().Verify(req)
		},
	}
}

// sharedVM is the shared VM settings warden reads and passes.
type sharedVM struct {
	cpus, memoryMB int
	link           buildlink.Link
	linkSource     string
	dns            []netip.Addr
}

// vmSettings reads the shared VM settings of a request. A build link or a
// resolver that cannot be parsed is the caller's error.
func vmSettings(vm *driver.StartVM) (sharedVM, error) {
	out := sharedVM{linkSource: "default"}
	if vm == nil {
		return out, nil
	}
	out.cpus, out.memoryMB = vm.CPUs, vm.MemoryMB
	if vm.BuildLinkSource != "" {
		out.linkSource = vm.BuildLinkSource
	}
	if vm.BuildLink != "" {
		link, err := buildlink.Parse(vm.BuildLink)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.build_link %q: %v", vm.BuildLink, err)}
		}
		out.link = link
	}
	for _, s := range vm.DNS {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.dns entry %q: %v", s, err)}
		}
		out.dns = append(out.dns, a)
	}
	return out, nil
}

// checkNetworkName refuses a durable network name the network service does
// not take. It is made first in run, doctor and setup: before any read of
// the host and before the name enters any script. An empty name is none
// configured.
func checkNetworkName(name string) error {
	if name == "" || protocol.ValidNetwork(name) {
		return nil
	}
	return driver.Fixable("choose a name that fits. A network made under the old name "+
		"is not renamed: once nothing uses it, from an elevated shell remove it "+
		`(Remove-NetNat -Name "<name>-nat"; Remove-VMSwitch -Name "<name>-nat"), run `+
		"warden setup --driver hyperv --network <new name>, and set [driver.hyperv] "+
		"network to the new name",
		"the durable network name %q is not one the Hyper-V network service takes "+
			"(1 to 32 lowercase letters, digits and inner hyphens; not warden-<8 "+
			"characters> and not buildwarden-hyperv-service)",
		driver.EscapeOutside(name))
}

// List prints the store's images, one line each, and returns the number of
// lines. An empty store prints nothing. It changes nothing on the host.
func (d *Driver) List(req *drivercmd.ListRequest) (int, error) {
	s, err := d.storeOf(req.Settings)
	if err != nil {
		return 0, err
	}
	st, err := s.status()
	if err != nil || st.Base == "" {
		return 0, err
	}
	out := stdoutOf(req.Streams)
	pin := "pinned"
	if !st.Pinned {
		pin = "UNPINNED"
	}
	fmt.Fprintf(out, "hyperv  windows  base     %s (%s)\n", st.Base, pin)
	fmt.Fprintf(out, "hyperv  windows  prepared %s\n", st.Summary(d.now()))
	for _, p := range st.Older {
		fmt.Fprintf(out, "hyperv  windows  older    %s (deleted by the next prepare)\n",
			p.Path)
	}
	return 2 + len(st.Older), nil
}

// Verify checks the store's recorded layers against their files.
func (d *Driver) Verify(req *drivercmd.VerifyRequest) (int, int, error) {
	s, err := d.storeOf(req.Settings)
	if err != nil {
		return 0, 0, err
	}
	return s.layerCache().Report(stdoutOf(req.Streams), "hyperv")
}

func stdoutOf(s drivercmd.Streams) io.Writer {
	if s.Stdout == nil {
		return os.Stdout
	}
	return s.Stdout
}

func stderrOf(s drivercmd.Streams) io.Writer {
	if s.Stderr == nil {
		return os.Stderr
	}
	return s.Stderr
}
