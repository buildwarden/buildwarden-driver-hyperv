//go:build !windows

package hyperv

import (
	"context"
	"io"
)

func readHostLimits() (hostLimits, error) { return hostLimits{}, errNotWindows() }

func openPipe(context.Context, string) (io.ReadCloser, error) {
	return nil, errNotWindows()
}
