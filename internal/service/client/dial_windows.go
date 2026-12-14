//go:build windows

package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The fixes of a dial that fails.
const (
	absentFix = "install it from an elevated shell (warden-hyperv-service.exe install), " +
		"or start it (Start-Service " + protocol.ServiceName + ")"
	memberFix = ", or join the Hyper-V Administrators group and sign in again"
	strayFix  = "from an elevated shell: Get-Service " + protocol.ServiceName +
		"; start it, or uninstall and install"
)

// ErrNotTheService is in the chain of Dial's error when the pipe's server
// is not the registered service's process.
var ErrNotTheService = errors.New("the pipe's server is not the service")

// Target is the pipe a client dials and the process that must serve it.
type Target struct {
	// Pipe is the pipe's path.
	Pipe string
	// ServicePID returns the process id the service control manager
	// reports for the service.
	ServicePID func() (uint32, error)
}

// Service is the service's own pipe, served by the registered service.
func Service() Target {
	return Target{Pipe: protocol.PipeName, ServicePID: ServicePID}
}

// Dial opens the pipe with exactly protocol.PipeAccess, at the anonymous
// impersonation level, and returns the connection only when the pipe's
// server is the service's process: until then the client has sent nothing.
func (t Target) Dial(ctx context.Context) (net.Conn, error) {
	conn, err := winio.DialPipeAccess(ctx, t.Pipe, protocol.PipeAccess)
	if err != nil {
		fix := absentFix
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			fix += memberFix
		}
		return nil, protocol.Errorf("", fix,
			"the service does not answer on %s: %v", t.Pipe, err)
	}
	if err := t.served(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// served checks that the pipe's server process is the service's.
func (t Target) served(conn net.Conn) error {
	stray := &protocol.Error{Fix: strayFix, Message: fmt.Sprintf(
		"the pipe %s is not served by %s", t.Pipe, protocol.ServiceName)}
	server, err := ServerPID(conn)
	if err != nil {
		return fmt.Errorf("%w: %w: %w", stray, ErrNotTheService, err)
	}
	service, err := t.ServicePID()
	if err != nil {
		return fmt.Errorf("%w: %w: %w", stray, ErrNotTheService, err)
	}
	if server == 0 || server != service {
		return fmt.Errorf("%w: %w", stray, ErrNotTheService)
	}
	return nil
}

// ServerPID is the process id of the server of the pipe conn is on.
func ServerPID(conn net.Conn) (uint32, error) {
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("the connection is not a named pipe")
	}
	var pid uint32
	err := windows.GetNamedPipeServerProcessId(windows.Handle(file.Fd()), &pid)
	if err != nil {
		return 0, fmt.Errorf("read the pipe's server process: %w", err)
	}
	return pid, nil
}

// ServicePID is the process id the service control manager reports for
// the service, 0 when it is not running. It asks for the rights to connect
// and to query a status only, which a non-elevated process may hold.
func ServicePID() (uint32, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return 0, fmt.Errorf("open the service control manager: %w", err)
	}
	defer func() { _ = windows.CloseServiceHandle(scm) }()
	name, err := windows.UTF16PtrFromString(protocol.ServiceName)
	if err != nil {
		return 0, err
	}
	service, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return 0, fmt.Errorf("open the service %s: %w", protocol.ServiceName, err)
	}
	defer func() { _ = windows.CloseServiceHandle(service) }()
	var status windows.SERVICE_STATUS_PROCESS
	var needed uint32
	err = windows.QueryServiceStatusEx(service, windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&status)), uint32(unsafe.Sizeof(status)), &needed)
	if err != nil {
		return 0, fmt.Errorf("query the service %s: %w", protocol.ServiceName, err)
	}
	return status.ProcessId, nil
}

// Do sends req to the service and returns its response: it waits
// protocol.ConnectWait to connect, then Wait(req.Op) for the answer.
func (t Target) Do(req protocol.Request) (protocol.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), protocol.ConnectWait)
	defer cancel()
	conn, err := t.Dial(ctx)
	if err != nil {
		return protocol.Response{}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(Wait(req.Op)))
	resp, err := RoundTrip(conn, req)
	if err != nil {
		return protocol.Response{}, protocol.Errorf("", absentFix,
			"the service does not answer on %s: %v", t.Pipe, err)
	}
	return resp, nil
}
