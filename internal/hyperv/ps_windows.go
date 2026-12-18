//go:build windows

package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// powerShell is the system directory's PowerShell, asked of Windows and
// never searched for on PATH.
func powerShell() (string, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("ask Windows for the system directory: %w", err)
	}
	return filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), nil
}

// runPowerShell is the psRunner of a Windows host.
func runPowerShell(ctx context.Context, step string, limit time.Duration,
	script string, values psValues) (string, error) {
	program, err := powerShell()
	if err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	text, stdin := values.start(script)
	cmd := exec.CommandContext(bounded, program, "-NoProfile", "-NonInteractive",
		"-Command", text)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.WaitDelay = psWaitDelay
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err = cmd.Run()
	switch {
	case err == nil:
		return out.String(), nil
	case ctx.Err() != nil:
		return out.String(), fmt.Errorf("%s was stopped: %w", step, ctx.Err())
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		return out.String(), limitError(step, limit)
	}
	return out.String(), psError(out.String(), errb.String(), err)
}
