//go:build windows

package hyperv

import (
	"errors"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/windows"

	"github.com/buildwarden/buildwarden/driver"
)

var hostProcesses = processes{self: selfProcess, end: endProcess}

// identity reads the two values of a process on an open handle.
func identity(h windows.Handle, pid int) (process, error) {
	var created, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exit, &kernel, &user); err != nil {
		return process{}, err
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return process{}, err
	}
	count := uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
	return process{PID: pid, Created: strconv.FormatUint(count, 10),
		Image: windows.UTF16ToString(buf[:n])}, nil
}

func selfProcess() (process, error) {
	return identity(windows.CurrentProcess(), os.Getpid())
}

func couldNotLookAt(pid int, err error) error {
	return driver.Fixable(procFix, "could not look at process %d: %v", pid, err)
}

func cannotEnd(pid int) error {
	return driver.Fixable(procFix, "cannot end the build's driver, process %d", pid)
}

// endProcess opens the process once with the rights to read, end and wait,
// so its ID cannot be reused between the match and the end.
func endProcess(p process, wait time.Duration) (bool, error) {
	pid := uint32(p.PID) //nolint:gosec // a process ID read from this driver's state file
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|
		windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	switch {
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return false, nil // no such process
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return false, deniedProcess(p, pid)
	case err != nil:
		return false, couldNotLookAt(p.PID, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	// A handle already signalled is a process that has ended.
	if ev, _ := windows.WaitForSingleObject(h, 0); ev == windows.WAIT_OBJECT_0 {
		return false, nil
	}
	got, err := identity(h, p.PID)
	if err != nil {
		return false, couldNotLookAt(p.PID, err)
	}
	if got != p {
		return false, nil
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return false, cannotEnd(p.PID)
	}
	ms := uint32(wait / time.Millisecond) //nolint:gosec // a constant of seconds
	if ev, _ := windows.WaitForSingleObject(h, ms); ev != windows.WAIT_OBJECT_0 {
		return false, driver.Fixable("run warden clean --driver hyperv again",
			"the build's driver, process %d, was ended and is not gone after %s",
			p.PID, wait)
	}
	return true, nil
}

// deniedProcess decides a process that may not be opened to end: when it is
// the build's, that is said; when it is another, it is left.
func deniedProcess(p process, pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	switch {
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return nil
	case err != nil:
		return couldNotLookAt(p.PID, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	got, err := identity(h, p.PID)
	if err != nil {
		return couldNotLookAt(p.PID, err)
	}
	if got != p {
		return nil
	}
	return cannotEnd(p.PID)
}
