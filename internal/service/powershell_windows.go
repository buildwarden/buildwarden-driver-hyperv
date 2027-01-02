//go:build windows

package service

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// NewPowerShell returns the Host of this machine. The system root, the
// system directory and the computer's name are asked of Windows, never read
// from the environment.
func NewPowerShell() (*PowerShell, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("ask Windows for the system directory: %w", err)
	}
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, fmt.Errorf("ask Windows for the system root: %w", err)
	}
	computer, err := computerName()
	if err != nil {
		return nil, fmt.Errorf("ask Windows for the computer's name: %w", err)
	}
	return &PowerShell{root: root, system: system, computer: computer,
		start: startProcess}, nil
}

// computerName is the computer's NetBIOS name, the value Windows gives
// every process as COMPUTERNAME.
func computerName() (string, error) {
	buf := make([]uint16, windows.MAX_COMPUTERNAME_LENGTH+1)
	n := uint32(len(buf))
	if err := windows.GetComputerName(&buf[0], &n); err != nil {
		return "", err
	}
	if n == 0 {
		return "", fmt.Errorf("the name is empty")
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// startProcess runs c and returns its standard output. When ctx ends, the
// process is stopped. A failure carries what the process wrote to standard
// error.
func startProcess(ctx context.Context, c psCommand) (string, error) {
	cmd := exec.CommandContext(ctx, c.Program, c.Args...)
	cmd.Env = c.Env
	cmd.Dir = c.Dir
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(errb.String()); text != "" {
			return out.String(), fmt.Errorf("powershell: %w: %s", err, text)
		}
		return out.String(), fmt.Errorf("powershell: %w", err)
	}
	return out.String(), nil
}
