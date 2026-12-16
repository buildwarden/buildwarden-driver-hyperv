package hyperv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// psRunner starts PowerShell once with script and returns what it printed.
// Every start is tied to a context and has a limit: when either ends, the
// process is stopped. step names the start for the error of one that passed
// its limit. It is the driver's one way to run PowerShell; tests replace it
// with one that records each start.
type psRunner func(ctx context.Context, step string, limit time.Duration,
	script string) (string, error)

// The limits of the PowerShell starts. Each is a constant of the driver.
const (
	// hostReadLimit bounds the probe's and doctor's one read of the host,
	// under the 30 s warden gives a probe.
	hostReadLimit = 20 * time.Second
	// psLimit bounds every start with no limit of its own.
	psLimit = 60 * time.Second
	// psWaitDelay is how long a stopped start's pipes are waited for.
	psWaitDelay = 5 * time.Second
)

// errPSLimit is in the chain of a start that passed its limit: what the
// start did is then not known.
var errPSLimit = errors.New("PowerShell passed its limit")

// limitError is a start that passed its limit.
func limitError(step string, limit time.Duration) error {
	return tagged{tag: errPSLimit, error: driver.Fixable(
		`run "warden doctor --driver hyperv", then try again`,
		"PowerShell did not finish %s within %s", step, limit)}
}

// psDone is the line a script prints last. `powershell -Command` exits with
// the success of the script's last statement, so a script ending on an
// -ErrorAction SilentlyContinue lookup that finds nothing exits 1 with an
// empty stderr; a final string literal makes a script that ran to its end
// exit 0, and its absence says the script stopped early.
const psDone = "DONE"

// psTailLines bounds how much of a script's stdout an error repeats.
const psTailLines = 10

// psTail is the last psTailLines non-empty lines of out, joined by "; ", or
// "" when out has none.
func psTail(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > psTailLines {
		lines = lines[len(lines)-psTailLines:]
	}
	return strings.Join(lines, "; ")
}

// psError is the error of a failed start: stderr when there is any, else
// the exit error with the tail of stdout, so a failure is never only an exit
// status.
func psError(stdout, stderr string, err error) error {
	if msg := strings.TrimSpace(stderr); msg != "" {
		return fmt.Errorf("powershell: %s", msg)
	}
	if tail := psTail(stdout); tail != "" {
		return fmt.Errorf("powershell: %w, with no stderr; stdout ended: %s", err, tail)
	}
	return fmt.Errorf("powershell: %w, with no output", err)
}

// psDoneCheck refuses the output of a script that did not print psDone as
// its last line, naming what it did print.
func psDoneCheck(out string) error {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if strings.TrimSpace(lines[len(lines)-1]) == psDone {
		return nil
	}
	if tail := psTail(out); tail != "" {
		return fmt.Errorf("the script stopped before its end; it printed: %s", tail)
	}
	return fmt.Errorf("the script stopped before its end, printing nothing")
}

// done runs a script that prints psDone last: a start that exits 0 without
// it stopped early, and that is an error too.
func (run psRunner) done(ctx context.Context, step string, limit time.Duration,
	script string) (string, error) {
	out, err := run(ctx, step, limit, script)
	if err != nil {
		return out, err
	}
	return out, psDoneCheck(out)
}

// keyValues reads a script's KEY=value lines in order, ignoring anything
// else it printed.
func keyValues(out string) [][2]string {
	var kv [][2]string
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv = append(kv, [2]string{k, v})
		}
	}
	return kv
}
