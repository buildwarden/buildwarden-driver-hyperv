package hyperv

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// Prepare is image-prepare: it readies the Windows base, then prepares the
// layer builds boot from, and returns the layer's path. The base comes
// from the source given, else [driver.hyperv] windows_image, else (the
// first time only) the registry's default URL. With no source given this
// is also the periodic refresh: a base that came from a URL is re-checked
// for new media unless windows_image_update is "reuse", a failed check
// only warns, and a base registered from a local path is never replaced
// unless the configuration names another. It needs no network and never
// asks the network service. It holds the host's prepare lock from before
// the fetch to the end; when another prepare holds that lock it fetches
// nothing, prepares nothing and returns no path.
func (d *Driver) Prepare(ctx context.Context, req *drivercmd.PrepareRequest) (string,
	error) {
	if req.OS != imageOS {
		return "", driver.Fixable("ask for the os "+imageOS,
			"the hyperv driver prepares no %s image", req.OS)
	}
	var set driver.Settings = noSettings{}
	if req.Settings != nil {
		set = req.Settings
	}
	s, err := d.storeOf(set)
	if err != nil {
		return "", err
	}
	if !d.token().canRunVMs() {
		return "", driver.Fixable(groupFix, "this account's token does not carry "+
			"Hyper-V Administrators, which preparing an image needs")
	}
	name, _ := set.String("name")
	if name = strings.TrimSpace(name); name == "" {
		name = DefaultEvalImage
	}
	o := sourceOptions{source: req.Source}
	o.windowsImage, _ = set.String("windows-image")
	o.update, _ = set.String("windows-image-update")
	o.sha256, _ = set.String("sha256")
	o.force, _ = set.Bool("force")
	keep, _ := set.Bool("keep-vms")
	switch o.update {
	case "", "auto", "reuse":
	default:
		return "", driver.Fixable(`set it to "auto" or "reuse"`, "%s = %q",
			"[driver.hyperv] windows_image_update", driver.EscapeOutside(o.update))
	}
	progress := stderrOf(req.Streams)
	// The lock is taken before the store is read: the fetch replaces the
	// base, so it runs under the same lock as the prepare that boots it.
	unlock, err := lockPrepare()
	if errors.Is(err, ErrPrepareRunning) {
		fmt.Fprintln(progress, "An image prepare holds this host's "+prepareLockName+
			" lock; nothing was prepared by this command.")
		fmt.Fprintln(progress, "If it is this driver's, its layer becomes the active "+
			"base when it ends: warden image list --driver hyperv")
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := s.status()
	if err != nil {
		return "", err
	}
	if src, fetch, tolerant := imageSource(o, st); fetch {
		_, err := s.FetchEvalImage(ctx, FetchOptions{Name: name, URL: src,
			SHA256: o.sha256, Force: o.force, Progress: progress})
		if err != nil && !tolerant {
			return "", err
		}
		if err != nil {
			fmt.Fprintf(progress, "warning: could not check the base image for new "+
				"media (%v); preparing the current base\n", err)
		}
	}
	pb, err := s.PrepareBase(ctx, d.prov,
		func(workDir string) (string, string, error) {
			return d.buildPrepareSeed(ctx, workDir)
		}, PrepareOptions{KeepVM: keep, Progress: progress})
	if err != nil {
		return "", err
	}
	return pb.Path, nil
}

// sourceOptions are what decides where the base comes from.
type sourceOptions struct {
	source, windowsImage, update, sha256 string
	force                                bool
}

// imageSource decides whether image prepare fetches a base first, from
// where ("" is the registry default), and whether a failed fetch may be
// skipped because a usable base is already active.
func imageSource(o sourceOptions, st ImageStatus) (src string, fetch, tolerant bool) {
	if o.source != "" || o.sha256 != "" || o.force || st.Base == "" {
		if o.source != "" {
			return o.source, true, false
		}
		return o.windowsImage, true, false
	}
	reuse := o.update == "reuse"
	if c := o.windowsImage; c != "" {
		if reuse && (c == st.Base || c == st.BaseURL) {
			return "", false, false
		}
		return c, true, true
	}
	if st.BaseURL != "" && !reuse {
		return st.BaseURL, true, true
	}
	return "", false, false
}
