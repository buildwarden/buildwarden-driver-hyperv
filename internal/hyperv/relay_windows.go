//go:build windows

package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").
	NewProc("GlobalMemoryStatusEx")

// memoryStatusEx is Windows' MEMORYSTATUSEX.
type memoryStatusEx struct {
	length, load                                     uint32
	totalPhys, availPhys                             uint64
	totalPageFile, availPageFile                     uint64
	totalVirtual, availVirtual, availExtendedVirtual uint64
}

// readHostLimits is this host's logical processors, those of every processor
// group, and its physical memory. No PowerShell is started for them.
func readHostLimits() (hostLimits, error) {
	cpus := windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS)
	if cpus == 0 {
		return hostLimits{}, errors.New("no count of its processors from Windows")
	}
	m := memoryStatusEx{length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if ok, _, err := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); ok == 0 {
		return hostLimits{}, fmt.Errorf("asking Windows for its memory: %w", err)
	}
	return hostLimits{cpus: int(cpus), memoryMiB: int(m.totalPhys >> 20)}, nil
}

// openPipe opens a VM's serial port. The pipe's server is the VM's process;
// it is opened at the anonymous impersonation level, so that whatever serves
// it cannot act as this user, and a read of it ends when it is closed.
func openPipe(ctx context.Context, pipe string) (io.ReadCloser, error) {
	conn, err := winio.DialPipeContext(ctx, pipe)
	if err != nil {
		return nil, err
	}
	return consolePipe{conn}, nil
}

// consolePipe is the client's end of a VM's serial port. Hyper-V disconnects
// the pipe when the VM is off, which Windows gives a read as
// ERROR_PIPE_NOT_CONNECTED; go-winio takes only ERROR_BROKEN_PIPE, a server
// that closed its end, for the end of the data. Both are the console's end:
// left an error, the first would say of every build that relay.log is not
// whole.
type consolePipe struct{ io.ReadCloser }

func (p consolePipe) Read(b []byte) (int, error) {
	n, err := p.ReadCloser.Read(b)
	if errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		err = io.EOF
	}
	return n, err
}
