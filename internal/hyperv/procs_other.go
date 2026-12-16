//go:build !windows

package hyperv

import "time"

// hostProcesses has no process lookup off Windows: every lookup is an
// error, so a state file that names a process is never read as "gone".
var hostProcesses = processes{
	self: func() (process, error) { return process{}, errNotWindows() },
	end:  func(process, time.Duration) (bool, error) { return false, errNotWindows() },
}
