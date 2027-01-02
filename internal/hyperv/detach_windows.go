//go:build windows

package hyperv

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// detachedAttr starts a child with no console and in its own process group.
func detachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
}
