//go:build !executor

package executor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
)

// A build without the tag has no executor: Bytes is the fixable refusal and
// Version is empty.
func TestStubRefuses(t *testing.T) {
	_, err := Bytes()
	var fix *driver.FixableError
	if !errors.As(err, &fix) {
		t.Fatalf("Bytes() error = %v, want a fixable error", err)
	}
	if fix.Error() != Missing || fix.Fix != MissingFix {
		t.Errorf("refusal = %q, fix %q", fix.Error(), fix.Fix)
	}
	if v := Version(); v != "" {
		t.Errorf("Version() = %q, want empty", v)
	}
}

// versionOf reads the main module of a Go binary, and answers only for
// core's: a binary of another module, and bytes that are no binary, give "".
func TestVersionOf(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/other\n\ngo 1.26\n")
	write("main.go", "package main\n\nfunc main() {}\n")
	exe := filepath.Join(dir, "other.bin")
	cmd := exec.Command("go", "build", "-o", exe, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if v := versionOf(data); v != "" {
		t.Errorf("versionOf(another module's binary) = %q, want empty", v)
	}
	if v := versionOf([]byte("not a binary")); v != "" {
		t.Errorf("versionOf(text) = %q, want empty", v)
	}
}
