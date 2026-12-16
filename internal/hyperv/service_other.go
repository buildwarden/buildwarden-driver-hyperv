//go:build !windows

package hyperv

import (
	"context"
	"net"
)

// hostLink has no service to reach off Windows.
type hostLink struct{}

func newLink() serviceLink { return hostLink{} }

func (hostLink) Dial(context.Context) (net.Conn, error) { return nil, errNotWindows() }
func (hostLink) PID() (uint32, error)                   { return 0, errNotWindows() }
func (hostLink) Earlier() (string, bool)                { return "", false }
