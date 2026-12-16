//go:build windows

package hyperv

import (
	"context"
	"errors"
	"net"

	"golang.org/x/sys/windows"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
)

// earlierServiceName is the service an earlier driver registered. This
// driver does not use it; doctor says whether it is there.
const earlierServiceName = "WardenHyperV"

// hostLink is the serviceLink of a Windows host: the client's dial of the
// service's own pipe, unchanged, and the service control manager.
type hostLink struct{}

func newLink() serviceLink { return hostLink{} }

func (hostLink) Dial(ctx context.Context) (net.Conn, error) {
	conn, err := client.Service().Dial(ctx)
	if errors.Is(err, client.ErrNotTheService) {
		return nil, tagged{err, errNotTheService}
	}
	return conn, err
}

func (hostLink) PID() (uint32, error) {
	pid, err := client.ServicePID()
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return 0, tagged{err, errNotRegistered}
	}
	return pid, err
}

// Earlier makes one status query, with the rights to connect and to query
// a status only.
func (hostLink) Earlier() (string, bool) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return "", false
	}
	defer func() { _ = windows.CloseServiceHandle(scm) }()
	name, err := windows.UTF16PtrFromString(earlierServiceName)
	if err != nil {
		return "", false
	}
	service, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return "", false
	}
	if err != nil {
		return "state not readable", true
	}
	defer func() { _ = windows.CloseServiceHandle(service) }()
	var status windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(service, &status); err != nil {
		return "state not readable", true
	}
	switch status.CurrentState {
	case windows.SERVICE_RUNNING:
		return "running", true
	case windows.SERVICE_STOPPED:
		return "stopped", true
	}
	return "changing state", true
}
