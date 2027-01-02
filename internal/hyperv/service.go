package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/buildwarden/buildwarden/driver"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Every build's network comes from the Hyper-V network service,
// BuildWardenHyperVService, over protocol 3 (specs/hyperv-service/v3.md).
// The driver holds no code that makes or removes a build's switch: it asks.

// serviceLink is the driver's way to the service: the client's checked dial
// and the service control manager's word on the service. Tests replace it
// with a service on an in-memory connection.
type serviceLink interface {
	// Dial opens the service's pipe. It returns a connection only when the
	// pipe's server is the registered service's process, and has sent
	// nothing until then. An error in whose chain errNotTheService is means
	// the pipe is served by another process.
	Dial(ctx context.Context) (net.Conn, error)
	// PID is the process the service control manager reports for the
	// service, 0 when it is not running. An error in whose chain
	// errNotRegistered is means no such service is registered.
	PID() (uint32, error)
	// Earlier reads whether the earlier service, WardenHyperV, is
	// registered, and its state as a word.
	Earlier() (state string, registered bool)
}

var (
	errNotTheService = errors.New("the pipe's server is not the service")
	errNotRegistered = errors.New("the service is not registered")
)

// tagged is an error of the link with the fact the driver acts on in its
// chain, so the driver never reads a message to tell two failures apart.
type tagged struct {
	error
	tag error
}

func (t tagged) Unwrap() []error { return []error{t.error, t.tag} }

// askError is a request the service did not answer, or answered with
// something that is not a response of this protocol.
type askError struct {
	err error
	// sent is false when the dial failed: nothing reached the service.
	sent bool
	// answered is true when a line came back and is not a response of
	// this protocol: one longer than a response may be, or one that does
	// not decode.
	answered bool
	// waited is true when the driver's own wait passed.
	waited bool
	wait   time.Duration
}

func (e *askError) Error() string { return e.err.Error() }
func (e *askError) Unwrap() error { return e.err }

// ask sends one request and returns the service's response. It waits
// protocol.ConnectWait to connect, then wait for the answer, and closes the
// connection when ctx ends or the wait passes; it never asks twice. It
// makes the round trip's steps itself, so its error says which one failed:
// the request is not checked, and the response is decoded strictly.
func (d *Driver) ask(ctx context.Context, req protocol.Request,
	wait time.Duration) (protocol.Response, error) {
	req.Version = protocol.Version
	dialCtx, cancel := context.WithTimeout(ctx, d.waits.connect)
	conn, err := d.link.Dial(dialCtx)
	cancel()
	if err != nil {
		return protocol.Response{}, &askError{err: err}
	}
	// The wait is the driver's clock's; when it passes, or ctx ends, the
	// connection is closed and the request is not known to have been served.
	var waited atomic.Bool
	done := make(chan struct{})
	passed := d.after(wait)
	go func() {
		select {
		case <-passed:
			waited.Store(true)
			_ = conn.Close()
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	resp, answered, err := roundTrip(conn, req)
	close(done)
	_ = conn.Close()
	if err != nil {
		return protocol.Response{}, &askError{err: err, sent: true, answered: answered,
			waited: ctx.Err() == nil && waited.Load(), wait: wait}
	}
	return resp, nil
}

// roundTrip writes req to conn as one line and reads and decodes the one
// response. answered reports, with an error, that a line came back: the
// error is then about the answer, not about the lack of one.
func roundTrip(conn io.ReadWriter, req protocol.Request) (resp protocol.Response,
	answered bool, err error) {
	line, err := protocol.EncodeRequest(req)
	if err != nil {
		return protocol.Response{}, false, err
	}
	if _, err := conn.Write(line); err != nil {
		return protocol.Response{}, false, fmt.Errorf("write the request: %w", err)
	}
	answer, err := protocol.ReadLine(conn, protocol.MaxResponseBytes)
	if errors.Is(err, protocol.ErrTooLarge) {
		return protocol.Response{}, true, fmt.Errorf("read the response: %w", err)
	}
	if err != nil {
		return protocol.Response{}, false, fmt.Errorf("read the response: %w", err)
	}
	resp, err = protocol.DecodeResponse(answer)
	return resp, err != nil, err
}

// The states of the service a driver can tell apart without reading a
// message. Every state but svcAnswering refuses a build.
type svcState int

const (
	svcAnswering svcState = iota
	svcNotRegistered
	svcNotRunning
	svcNoAnswer
	svcUnreadable
	svcNotTheService
	svcOtherProtocol
)

// serviceStatus is the service's state with what a user is told about it.
type serviceStatus struct {
	State svcState
	// Version is the service's own version, when it answers.
	Version string
	Msg     string
	Fix     string
}

// err is the fixable refusal of a state that is not answering.
func (s serviceStatus) err() error {
	if s.State == svcAnswering {
		return nil
	}
	return driver.Fixable(s.Fix, "%s", s.Msg)
}

// The fixes of the service's states.
const (
	serviceInstallFix = "install it from an elevated shell: warden-hyperv-service.exe install"
	serviceStartFix   = "from an elevated shell: Start-Service " + protocol.ServiceName
	serviceRetryFix   = "try again: the service may be serving other builds. If your " +
		"account is not in Hyper-V Administrators, join the group and sign in again. " +
		"If it repeats with no build running, from an elevated shell: Restart-Service " +
		protocol.ServiceName + "; see the Application event log, source " +
		protocol.ServiceName
	serviceReinstallFix = "install the warden-hyperv-service.exe that matches this " +
		"driver: from an elevated shell, warden-hyperv-service.exe uninstall, then " +
		"install with that file"
)

// clientFix is the fix the client gave with an error, or "".
func clientFix(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) {
		return protocol.CleanText(pe.Fix)
	}
	return ""
}

// otherProtocol is the state of a service that answered in another
// protocol version.
func otherProtocol(version int) serviceStatus {
	return serviceStatus{State: svcOtherProtocol, Fix: serviceReinstallFix,
		Msg: fmt.Sprintf("%s speaks protocol %d; this driver speaks protocol %d",
			protocol.ServiceName, version, protocol.Version)}
}

// serviceState asks the service one ping and, when it does not answer,
// the service control manager why. It starts no PowerShell. A failed read
// of the state is never reported as not installed.
func (d *Driver) serviceState(ctx context.Context) serviceStatus {
	resp, err := d.ask(ctx, protocol.Request{Op: protocol.OpPing}, d.waits.ping)
	if err == nil {
		switch {
		case resp.Version != protocol.Version ||
			resp.Error != nil && resp.Error.Code == protocol.CodeVersionMismatch:
			return otherProtocol(resp.Version)
		case resp.Error != nil:
			return d.noAnswer(errors.New(protocol.CleanText(resp.Error.Message)))
		}
		return serviceStatus{State: svcAnswering, Version: resp.ServiceVersion}
	}
	if errors.Is(err, errNotTheService) {
		return serviceStatus{State: svcNotTheService, Fix: clientFix(err),
			Msg: protocol.CleanText(err.Error()) + "; nothing was sent"}
	}
	pid, perr := d.link.PID()
	switch {
	case errors.Is(perr, errNotRegistered):
		return serviceStatus{State: svcNotRegistered, Fix: serviceInstallFix,
			Msg: "the Hyper-V network service " + protocol.ServiceName +
				" is not installed; every Hyper-V build asks it for its network"}
	case perr != nil:
		return serviceStatus{State: svcUnreadable, Fix: clientFix(err),
			Msg: fmt.Sprintf("%s; its state could not be read: %s",
				protocol.CleanText(err.Error()), protocol.CleanText(perr.Error()))}
	case pid == 0:
		return serviceStatus{State: svcNotRunning, Fix: serviceStartFix,
			Msg: protocol.ServiceName + " is installed but not running"}
	}
	return d.noAnswer(err)
}

// noAnswer is the state of a running service whose pipe did not open or
// whose ping was not answered in its wait.
func (d *Driver) noAnswer(err error) serviceStatus {
	return serviceStatus{State: svcNoAnswer, Fix: serviceRetryFix,
		Msg: fmt.Sprintf("%s is running but did not answer on %s: %s",
			protocol.ServiceName, protocol.PipeName, protocol.CleanText(err.Error()))}
}
