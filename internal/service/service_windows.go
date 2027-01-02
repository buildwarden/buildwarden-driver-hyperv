//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// PipeSDDL is the pipe's security descriptor: a protected DACL that
// inherits nothing, with one entry each for LocalSystem, which holds full
// control, and for the built-in Administrators and Hyper-V Administrators
// (S-1-5-32-578), which hold protocol.PipeAccess: read data, write data,
// read attributes, read control and synchronize. It names no owner.
const PipeSDDL = "D:P(A;;GA;;;SY)(A;;0x120083;;;BA)(A;;0x120083;;;S-1-5-32-578)"

// ErrPipeHeld is Listen's error when another process holds the pipe's name.
var ErrPipeHeld = errors.New("the pipe name is held by another process")

// Listen creates the first instance of the pipe path, for local clients
// only, with PipeSDDL. When the name already has an instance the service
// does not share it: that is ErrPipeHeld.
func Listen(path string) (net.Listener, error) {
	return listen(path, PipeSDDL)
}

// listen is Listen with the descriptor given: a test that does not run as
// LocalSystem adds an entry for itself, since the service's descriptor lets
// LocalSystem alone create the pipe's further instances.
func listen(path, sddl string) (net.Listener, error) {
	l, err := winio.ListenPipe(path, &winio.PipeConfig{SecurityDescriptor: sddl})
	switch {
	case err == nil:
		return l, nil
	case errors.Is(err, windows.ERROR_ACCESS_DENIED),
		errors.Is(err, windows.ERROR_ALREADY_EXISTS),
		errors.Is(err, windows.ERROR_PIPE_BUSY):
		return nil, fmt.Errorf("%w (%s): %w", ErrPipeHeld, path, err)
	}
	return nil, fmt.Errorf("listen on %s: %w", path, err)
}

// stopHintMillis tells the service control manager how long a stop may
// take: the wait for a request in progress, and a margin.
const stopHintMillis = 40_000

// eventSink writes the service's entries to the Application event log. An
// entry that cannot be written is dropped: the log is the service's only
// output.
type eventSink struct{ log *eventlog.Log }

func (e eventSink) Info(id uint32, text string)    { _ = e.log.Info(id, text) }
func (e eventSink) Warning(id uint32, text string) { _ = e.log.Warning(id, text) }
func (e eventSink) Error(id uint32, text string)   { _ = e.log.Error(id, text) }

// handler runs the server under the service control manager.
type handler struct{ version string }

// Execute implements svc.Handler: it listens, reports Running, and on a
// stop or a shutdown stops accepting and waits for the server, which gives
// a request in progress its time and then ends it.
func (h handler) Execute(
	_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status,
) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	log, err := eventlog.Open(protocol.ServiceName)
	if err != nil {
		return false, 1
	}
	defer func() { _ = log.Close() }()
	sink := eventSink{log}

	host, err := NewPowerShell()
	if err != nil {
		sink.Error(EventListenFailed, LogText(err.Error()))
		return false, 1
	}
	l, err := Listen(protocol.PipeName)
	if err != nil {
		sink.Error(EventListenFailed, LogText(err.Error()))
		return false, 1
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	server := NewServer(host, h.version, sink, DefaultLimits())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, l, protocol.PipeName) }()

	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				status <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{
					State: svc.StopPending, WaitHint: stopHintMillis}
				stop()
				<-served //nolint:errcheck // a stop on request is not a failure
				return false, 0
			}
		case <-served: //nolint:errcheck // Serve logged it; the exit code reports it
			return false, 1
		}
	}
}

// IsService reports whether the process was started by the service
// control manager.
func IsService() (bool, error) { return svc.IsWindowsService() }

// Run runs the service under the service control manager, answering a
// ping with version, and returns when the service has stopped.
func Run(version string) error {
	return svc.Run(protocol.ServiceName, handler{version: version})
}
