package hyperv

import (
	"errors"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// procFix is the remedy when the process of a build's run cannot be ended
// or looked at.
const procFix = "run warden clean from an elevated shell, or as the user who ran the build"

// killWait is how long an ended run is waited for.
const killWait = 10 * time.Second

// process identifies one process: its ID, its creation time as the 64-bit
// count the system keeps, in decimal, and its image path as the system
// spells it. A run records itself and reap compares for exact equality, so
// both read the same two system values.
type process struct {
	PID     int    `json:"pid"`
	Created string `json:"created"`
	Image   string `json:"image"`
}

// processes is how the driver looks at and ends processes; tests replace it.
type processes struct {
	// self identifies this process.
	self func() (process, error)
	// end ends the process p names, through one handle: it is ended only
	// when the ID, the creation time and the image all match, and is then
	// waited for. ended is false for a process that is gone or is another.
	end func(p process, wait time.Duration) (ended bool, err error)
}

// procSystem opens processes; the Windows one is in procs_windows.go, and
// tests play one. An open handle pins the process, so its ID cannot be
// reused between the match and the end.
type procSystem interface {
	// open opens the process of pid: with the rights to read, end and wait
	// when end is set, else to read only. errNoProcess in the error's chain
	// is no such process, errProcDenied a process this account may not open.
	open(pid int, end bool) (procHandle, error)
}

// procHandle is one open handle to a process.
type procHandle interface {
	// identity reads the process's creation time and image on the handle.
	identity() (process, error)
	// exited reports a handle already signalled: the process has ended.
	exited() bool
	terminate() error
	// gone waits for the process's end and reports whether it came.
	gone(wait time.Duration) bool
	close()
}

var (
	errNoProcess  = errors.New("no such process")
	errProcDenied = errors.New("the process may not be opened")
)

func couldNotLookAt(pid int, err error) error {
	return driver.Fixable(procFix, "could not look at process %d: %v", pid, err)
}

func cannotEnd(pid int) error {
	return driver.Fixable(procFix, "cannot end the build's driver, process %d", pid)
}

// endProcessOn is processes.end over a procSystem: one handle with the
// rights to read, end and wait; the process is ended only when its ID,
// creation time and image all equal p's, and is then waited for.
func endProcessOn(sys procSystem, p process, wait time.Duration) (bool, error) {
	h, err := sys.open(p.PID, true)
	switch {
	case errors.Is(err, errNoProcess):
		return false, nil
	case errors.Is(err, errProcDenied):
		return false, deniedProcess(sys, p)
	case err != nil:
		return false, couldNotLookAt(p.PID, err)
	}
	defer h.close()
	if h.exited() {
		return false, nil
	}
	got, err := h.identity()
	if err != nil {
		return false, couldNotLookAt(p.PID, err)
	}
	if got != p {
		return false, nil
	}
	if err := h.terminate(); err != nil {
		return false, cannotEnd(p.PID)
	}
	if !h.gone(wait) {
		return false, driver.Fixable("run warden clean --driver hyperv again",
			"the build's driver, process %d, was ended and is not gone after %s",
			p.PID, wait)
	}
	return true, nil
}

// deniedProcess decides a process that may not be opened to end: when it is
// the build's, that is said; when it is another, it is left.
func deniedProcess(sys procSystem, p process) error {
	h, err := sys.open(p.PID, false)
	switch {
	case errors.Is(err, errNoProcess):
		return nil
	case err != nil:
		return couldNotLookAt(p.PID, err)
	}
	defer h.close()
	got, err := h.identity()
	if err != nil {
		return couldNotLookAt(p.PID, err)
	}
	if got != p {
		return nil
	}
	return cannotEnd(p.PID)
}
