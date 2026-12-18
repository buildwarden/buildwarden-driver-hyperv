//go:build windows

package hyperv

import (
	"errors"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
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

// winProcs is the procSystem of this host.
type winProcs struct{}

// winHandle is an open process handle.
type winHandle struct {
	h   windows.Handle
	pid int
}

func (winProcs) open(pid int, end bool) (procHandle, error) {
	rights := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION)
	if end {
		rights |= windows.PROCESS_TERMINATE | windows.SYNCHRONIZE
	}
	id := uint32(pid) //nolint:gosec // a process ID read from this driver's state file
	h, err := windows.OpenProcess(rights, false, id)
	switch {
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return nil, tagged{error: err, tag: errNoProcess}
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return nil, tagged{error: err, tag: errProcDenied}
	case err != nil:
		return nil, err
	}
	return winHandle{h: h, pid: pid}, nil
}

func (w winHandle) identity() (process, error) { return identity(w.h, w.pid) }

func (w winHandle) exited() bool {
	ev, _ := windows.WaitForSingleObject(w.h, 0)
	return ev == windows.WAIT_OBJECT_0
}

func (w winHandle) terminate() error { return windows.TerminateProcess(w.h, 1) }

func (w winHandle) gone(wait time.Duration) bool {
	ms := uint32(wait / time.Millisecond) //nolint:gosec // a constant of seconds
	ev, _ := windows.WaitForSingleObject(w.h, ms)
	return ev == windows.WAIT_OBJECT_0
}

func (w winHandle) close() { _ = windows.CloseHandle(w.h) }

// endProcess is processes.end on this host.
func endProcess(p process, wait time.Duration) (bool, error) {
	return endProcessOn(winProcs{}, p, wait)
}
