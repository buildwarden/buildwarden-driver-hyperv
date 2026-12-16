package hyperv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRunPowerShell runs the real runner: PowerShell is started by its full
// path under the system directory; a script's output comes back; a failed
// script is an error with what it wrote; a start that passes its limit is
// stopped and is the fixable error naming the step and the limit; a start
// whose context ends is stopped and says so.
func TestRunPowerShell(t *testing.T) {
	program, err := powerShell()
	if err != nil || !filepath.IsAbs(program) {
		t.Fatalf("powerShell() = %q, %v", program, err)
	}
	if _, err := os.Stat(program); err != nil {
		t.Skipf("this host has no %s", program)
	}
	ctx := context.Background()
	out, err := runPowerShell(ctx, "a test", time.Minute, "'one'; 'DONE'")
	if err != nil || !strings.Contains(out, "one") || psDoneCheck(out) != nil {
		t.Fatalf("a script: %q, %v", out, err)
	}
	_, err = runPowerShell(ctx, "a test", time.Minute,
		"$ErrorActionPreference = 'Stop'; throw 'the reason'")
	if err == nil || !strings.Contains(err.Error(), "the reason") {
		t.Errorf("a script that fails: %v", err)
	}

	began := time.Now()
	_, err = runPowerShell(ctx, "the slow step", 3*time.Second,
		"Start-Sleep -Seconds 120; 'DONE'")
	if !errors.Is(err, errPSLimit) {
		t.Fatalf("a start past its limit: %v", err)
	}
	if msg, fix := fixable(t, err); msg != "PowerShell did not finish the slow step "+
		"within 3s" || fix == "" {
		t.Errorf("%s / %s", msg, fix)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("a start past its limit of 3s was waited for %s", took)
	}

	cut, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(2*time.Second, cancel)
	defer timer.Stop()
	began = time.Now()
	_, err = runPowerShell(cut, "the cut step", 2*time.Minute, "Start-Sleep -Seconds 120")
	if err == nil || !strings.Contains(err.Error(), "the cut step was stopped") ||
		!errors.Is(err, context.Canceled) || errors.Is(err, errPSLimit) {
		t.Errorf("a start whose context ended: %v", err)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("a start whose context ended was waited for %s", took)
	}
}
