package hyperv

import "time"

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
