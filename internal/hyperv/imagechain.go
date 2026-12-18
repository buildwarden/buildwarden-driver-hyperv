package hyperv

import (
	"context"
	"strings"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// imageChainFix is the remedy of an --image whose chain is refused.
const imageChainFix = "pass --image a prepared disk whose chain is on a local volume " +
	"and outside any build's work directory, or none to use the prepared base"

// checkImageChain reads the chain of --image, as Hyper-V will open it, and
// refuses it where an element is not a file on a local volume or lies, links
// resolved, in a hyperv build's work directory: a kept build's overlay shows
// a later build what the earlier one wrote, and a parent on a share is
// served by an endpoint beyond the relay. Past the check the chain is only
// read.
func checkImageChain(ctx context.Context, prov Provisioner, image string) error {
	chain, err := prov.DiskChain(ctx, image)
	if err != nil {
		return driver.Fixable(
			imageChainFix,
			"the chain of the image %q cannot be read: %v",
			driver.EscapeOutside(image),
			err,
		)
	}
	resolved := make([]string, len(chain))
	for i, el := range chain {
		resolved[i] = el
		if final, ok := finalPath(el); ok {
			resolved[i] = final
		}
	}
	return chainRefusal(image, chain, resolved, localVolume)
}

// chainRefusal is the verdict on a chain: chain as Hyper-V names each
// element, resolved each element's real location, local whether a path
// with a drive letter is on a local volume.
func chainRefusal(image string, chain, resolved []string,
	local func(string) bool) error {
	for i, el := range chain {
		real := resolved[i]
		if !onLocalVolume(real, local) {
			return driver.Fixable(imageChainFix,
				"the image %q has %s in its chain, which is not on a local "+
					"volume",
				driver.EscapeOutside(image), driver.EscapeOutside(el))
		}
		if id, ok := inWorkDir(real); ok {
			return driver.Fixable(
				imageChainFix,
				"the image %q has %s in its chain, which is in the work "+
					"directory of hyperv build %s",
				driver.EscapeOutside(image),
				driver.EscapeOutside(el),
				id,
			)
		}
	}
	return nil
}

// onLocalVolume reports a path of a drive letter on a local volume: a UNC
// path, a device path or a drive that is not local is not.
func onLocalVolume(p string, local func(string) bool) bool {
	p = strings.ReplaceAll(p, "/", `\`)
	if rest, ok := strings.CutPrefix(p, `\\?\`); ok {
		p = rest
	}
	if len(p) < 3 || p[1] != ':' || p[2] != '\\' || !isLetter(p[0]) {
		return false
	}
	return local(p[:3])
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// inWorkDir finds a hyperv build's work directory, warden-hyperv-<id>-*, among
// the path's directories, and returns its build's ID.
func inWorkDir(p string) (string, bool) {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' })
	for _, part := range parts[:max(len(parts)-1, 0)] {
		rest, ok := strings.CutPrefix(strings.ToLower(part), "warden-hyperv-")
		if !ok {
			continue
		}
		id, _, ok := strings.Cut(rest, "-")
		if ok && protocol.ValidBuildID(id) {
			return id, true
		}
	}
	return "", false
}
