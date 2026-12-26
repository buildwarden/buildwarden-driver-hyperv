package hyperv

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// relayLogName is the relay VM's console in the build's output directory, one
// of the files a driver may write there (HYPERVVM-23).
const relayLogName = "relay.log"

const (
	// consoleRetry is how often the relay VM's pipe is looked for: the first
	// line comes within a second of the pipe, and what is written while
	// nobody reads is lost.
	consoleRetry = 20 * time.Millisecond
	// consoleDrain is how long the last output of a VM that is off is waited
	// for: its pipe closes with it, so this is hardly ever spent.
	consoleDrain = 2 * time.Second
)

// relayConsole is the relay VM's console on its way to relay.log. It is read
// from the first line, and until the VM is off: a pipe nobody empties would
// hold the relay up.
type relayConsole struct {
	*console
	path string
	log  *os.File
	stop context.CancelFunc
	// opened is closed once the pipe is open, and ended once nothing is
	// read any more; err, read after ended, is why, nil at the pipe's end.
	opened, ended chan struct{}
	err           error
}

// readRelayConsole starts reading the console of the build's relay VM, which
// does not exist yet, into relay.log and, with Verbose, to standard error.
func (d *Driver) readRelayConsole(b *build) (*relayConsole, error) {
	path := filepath.Join(b.start.DiagnosticsDir, relayLogName)
	log, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("creating the relay VM's log: %w", err)
	}
	outs := []io.Writer{log}
	if d.Verbose {
		outs = append(outs, b.stderr)
	}
	// Not the build's context: an interrupted build's relay says its last
	// until the teardown turns it off.
	ctx, cancel := context.WithCancel(context.Background())
	c := &relayConsole{console: newConsole(b.start.ClaimToken, outs...), path: path,
		log: log, stop: cancel, opened: make(chan struct{}), ended: make(chan struct{})}
	go func() {
		defer close(c.ended)
		c.err = c.read(ctx, b.relayPipe(), d.openConsole)
	}()
	return c, nil
}

// read opens the pipe once it is there and copies it to its end.
func (c *relayConsole) read(ctx context.Context, pipe string,
	open func(context.Context, string) (io.ReadCloser, error)) error {
	for {
		r, err := open(ctx, pipe)
		if err == nil {
			close(c.opened)
			defer context.AfterFunc(ctx, func() { _ = r.Close() })()
			defer func() { _ = r.Close() }()
			_, err = io.Copy(c.console, r)
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(consoleRetry):
		}
	}
}

// drain waits for the last output of a VM that is off.
func (c *relayConsole) drain() {
	select {
	case <-c.opened:
	default:
		return
	}
	select {
	case <-c.ended:
	case <-time.After(consoleDrain):
	}
}

// close ends the reading and relay.log. started is whether the relay VM was
// started, and off whether it is off by now. A console that was not read, or
// not to its end, is said: relay.log would pass for the whole of it.
func (c *relayConsole) close(started, off bool, stderr io.Writer) {
	if off {
		c.drain()
	}
	cut := true
	select {
	case <-c.ended:
		cut = false
	default:
	}
	c.stop()
	<-c.ended
	c.console.close()
	err := c.log.Close()
	select {
	case <-c.opened:
		// Stopping the reading is not an error of the console's.
		if !cut && c.err != nil {
			err = c.err
		}
	default:
		if started {
			err = c.err
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "[warden] warning: the relay VM's console is not whole in "+
			"%s: %v\n", c.path, err)
	}
}

// stopped says that the relay VM powered off and what it said last, which is
// its own reason: the image writes why a boot stopped before it powers the
// machine off (HYPERVVM-22).
func (c *relayConsole) stopped(vm string) string {
	c.drain()
	msg := "the relay VM " + vm + " powered off"
	if lines := c.lastLines(); len(lines) > 0 {
		msg += ": " + strings.Join(lines, " / ")
	}
	return msg + "; its console is in " + c.path
}
