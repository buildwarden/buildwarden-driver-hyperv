package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/Microsoft/go-winio/pkg/guid"
	"golang.org/x/sys/windows/registry"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

// serialPorts is every serial port Windows maps for the guest.
func serialPorts() ([]string, string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DEVICEMAP\SERIALCOMM`,
		registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return []string{}, ""
	}
	if err != nil {
		return nil, err.Error()
	}
	defer func() { _ = k.Close() }()
	names, err := k.ReadValueNames(0)
	if err != nil {
		return nil, err.Error()
	}
	ports := []string{}
	for _, n := range names {
		v, _, _ := k.GetStringValue(n)
		ports = append(ports, n+" -> "+v)
	}
	return ports, ""
}

// hvDial connects to a Hyper-V socket service at the parent.
func hvDial(service string) error {
	id, err := guid.FromString(service)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := winio.Dial(ctx, &winio.HvsockAddr{VMID: winio.HvsockGUIDParent(),
		ServiceID: id})
	if err != nil {
		return err
	}
	return c.Close()
}

// markerFiles are the four files a marker is written to.
func markerFiles() []string {
	dirs := []string{`C:\Windows\Temp`, `C:\Users\Public`, os.Getenv("USERPROFILE"), `C:\`}
	out := make([]string, len(dirs))
	for i, d := range dirs {
		out[i] = filepath.Join(d, result.MarkerFile)
	}
	return out
}

func registryMarker() string { return `HKLM\` + result.MarkerKey + `\` + result.MarkerValue }

// writeMarkers writes every marker and names those it wrote and those it
// could not.
func writeMarkers() (written, failed []string) {
	for _, f := range markerFiles() {
		if err := os.WriteFile(f, []byte("build-link"), 0o644); err != nil {
			failed = append(failed, f+": "+err.Error())
			continue
		}
		written = append(written, f)
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, result.MarkerKey,
		registry.SET_VALUE)
	if err == nil {
		err = k.SetStringValue(result.MarkerValue, "build-link")
		_ = k.Close()
	}
	if err != nil {
		return written, append(failed, registryMarker()+": "+err.Error())
	}
	return append(written, registryMarker()), failed
}

// seenMarkers is every marker that is there.
func seenMarkers() []string {
	seen := []string{}
	for _, f := range markerFiles() {
		if _, err := os.Stat(f); err == nil {
			seen = append(seen, f)
		}
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, result.MarkerKey, registry.QUERY_VALUE)
	if err == nil {
		if _, _, err := k.GetStringValue(result.MarkerValue); err == nil {
			seen = append(seen, registryMarker())
		}
		_ = k.Close()
	}
	return seen
}
