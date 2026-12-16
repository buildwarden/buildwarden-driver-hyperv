package hyperv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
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
	out, err := runPowerShell(ctx, "a test", time.Minute, "'one'; 'DONE'", nil)
	if err != nil || !strings.Contains(out, "one") || psDoneCheck(out) != nil {
		t.Fatalf("a script: %q, %v", out, err)
	}
	_, err = runPowerShell(ctx, "a test", time.Minute,
		"$ErrorActionPreference = 'Stop'; throw 'the reason'", nil)
	if err == nil || !strings.Contains(err.Error(), "the reason") {
		t.Errorf("a script that fails: %v", err)
	}

	began := time.Now()
	_, err = runPowerShell(ctx, "the slow step", 3*time.Second,
		"Start-Sleep -Seconds 120; 'DONE'", nil)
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
	_, err = runPowerShell(cut, "the cut step", 2*time.Minute, "Start-Sleep -Seconds 120", nil)
	if err == nil || !strings.Contains(err.Error(), "the cut step was stopped") ||
		!errors.Is(err, context.Canceled) || errors.Is(err, errPSLimit) {
		t.Errorf("a start whose context ended: %v", err)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("a start whose context ended was waited for %s", took)
	}
}

// TestRunPowerShellValues runs the real runner with values: each reaches
// the script as it was given, whatever it holds, the five characters that
// end a single-quoted literal included, and none is read as script. The
// script prints each value's UTF-16 code units, so the console's code page
// has no part in the comparison.
func TestRunPowerShellValues(t *testing.T) {
	program, err := powerShell()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(program); err != nil {
		t.Skipf("this host has no %s", program)
	}
	given := []string{`C:\plain\path.vhdx`, "", `it's`, "a\u2018b", "a\u2019; throw 'no' #",
		"\u201A\u201B", "$(throw 'no')`\"", "two\r\nlines", "ünï ✓"}
	var values psValues
	var script strings.Builder
	script.WriteString("$ErrorActionPreference = 'Stop'\n")
	for i, v := range given {
		fmt.Fprintf(&script, "'V%d=' + (((%s).ToCharArray() | "+
			"ForEach-Object { [int]$_ }) -join ',')\n", i, values.add(v))
	}
	script.WriteString("'DONE'\n")
	out, err := runPowerShell(context.Background(), "a test", time.Minute,
		script.String(), values)
	if err != nil || psDoneCheck(out) != nil {
		t.Fatalf("the script: %q, %v", out, err)
	}
	got := map[string]string{}
	for _, kv := range keyValues(out) {
		got[kv[0]] = kv[1]
	}
	for i, v := range given {
		var units []string
		for _, u := range utf16.Encode([]rune(v)) {
			units = append(units, strconv.Itoa(int(u)))
		}
		key := "V" + strconv.Itoa(i)
		if want := strings.Join(units, ","); got[key] != want {
			t.Errorf("value %d (%q) arrived as %s, want %s", i, v, got[key], want)
		}
	}
	// A start that does not receive its values stops before its first line.
	_, err = runPowerShell(context.Background(), "a test", time.Minute,
		"$wardenValues = @()\nif ($wardenValues.Count -ne 1) { throw 'none arrived' }\n"+
			"'DONE'", nil)
	if err == nil || !strings.Contains(err.Error(), "none arrived") {
		t.Errorf("a script without its values: %v", err)
	}
}
