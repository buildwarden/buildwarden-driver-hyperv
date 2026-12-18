package hyperv

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// buildImage is the build guest's disk chain, base first, and the VM
// generation it boots.
type buildImage struct {
	Chain      []string
	Generation int
	// Prepared: the chain is the store's active prepared base, not an
	// explicit --image.
	Prepared bool
}

// explicitImage reads --image: a prepared disk used as it is. The
// extension decides the generation, .vhd for 1 and .vhdx for 2; any other
// extension, or a file that cannot be read, is refused.
func explicitImage(image string) (buildImage, error) {
	const fix = "pass --image a prepared .vhd (generation 1) or .vhdx (generation " +
		"2) this account can read, or none to use the prepared base"
	gen := 0
	switch strings.ToLower(filepath.Ext(image)) {
	case ".vhd":
		gen = 1
	case ".vhdx":
		gen = 2
	default:
		return buildImage{}, driver.Fixable(fix,
			"the image %q is neither a .vhd nor a .vhdx; Hyper-V boots no other "+
				"format",
			driver.EscapeOutside(image))
	}
	f, err := os.Open(image)
	if err != nil {
		return buildImage{}, driver.Fixable(fix, "the image %q cannot be read: %v",
			driver.EscapeOutside(image), err)
	}
	_ = f.Close()
	abs, err := filepath.Abs(image)
	if err != nil {
		return buildImage{}, driver.Fixable(fix, "the image %q: %v",
			driver.EscapeOutside(image), err)
	}
	return buildImage{Chain: []string{abs}, Generation: gen}, nil
}

// preparedImage is the store's active prepared layer over its base. A base
// that was never prepared, and a chain whose files are gone, are refused:
// builds boot only prepared images.
func (s store) preparedImage() (buildImage, error) {
	if _, err := s.status(); err != nil {
		return buildImage{}, err
	}
	pb, base, ok := s.activePrepared()
	if !ok {
		if _, pinned := s.activeImage(); pinned {
			return buildImage{}, driver.Fixable(prepareFix,
				"the Hyper-V base image has not been prepared for builds yet")
		}
		return buildImage{}, driver.Fixable(
			prepareFix+" --source <eval-image-url-or-path> (or pass --image "+
				"<prepared disk>)",
			"no Hyper-V build-guest image")
	}
	for _, p := range []string{base.Path, pb.Path} {
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			return buildImage{}, driver.Fixable(prepareFix,
				"prepared Hyper-V image chain is incomplete: %s is missing "+
					"(was it moved or deleted?)", p)
		} else if err != nil {
			return buildImage{}, driver.Fixable(prepareFix,
				"prepared Hyper-V image chain: %v", err)
		}
	}
	return buildImage{Chain: []string{base.Path, pb.Path}, Generation: pb.Generation,
		Prepared: true}, nil
}
