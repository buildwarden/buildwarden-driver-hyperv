//go:build !windows

package hyperv

import "syscall"

// detachedAttr starts a child in its own session.
func detachedAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
