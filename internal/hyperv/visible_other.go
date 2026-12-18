//go:build !windows

package hyperv

// App-package redirection is Windows-only; elsewhere nothing is redirected.

func finalPath(string) (string, bool) { return "", false }

func probeNewFile(string) (string, bool) { return "", false }

// localVolume: elsewhere a drive letter names no remote volume.
func localVolume(string) bool { return true }
