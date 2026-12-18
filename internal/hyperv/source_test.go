package hyperv

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// driverSources returns the driver's Go files outside its tests, by path.
func driverSources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range []string{".", "executor",
		filepath.Join("..", "..", "cmd", "warden-driver-hyperv")} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(names) == 0 {
			t.Fatalf("no Go files in %s: %v", dir, err)
		}
		for _, n := range names {
			if strings.HasSuffix(n, "_test.go") {
				continue
			}
			b, err := os.ReadFile(n)
			if err != nil {
				t.Fatal(err)
			}
			out[filepath.ToSlash(n)] = string(b)
		}
	}
	return out
}

// TestNoEnvironment: the driver reads no environment variable. The one
// read of the environment is the copy handed to the refresh's child, and
// every process the driver starts is tied to a context.
func TestNoEnvironment(t *testing.T) {
	for name, src := range driverSources(t) {
		for _, banned := range []string{"os.Getenv", "os.LookupEnv", "exec.Command("} {
			if strings.Contains(src, banned) {
				t.Errorf("%s calls %s", name, banned)
			}
		}
		if n := strings.Count(src, "os.Environ"); n != 0 &&
			(name != "freshness.go" || n != 1) {
			t.Errorf("%s reads os.Environ %d times", name, n)
		}
	}
}

// TestDriverImports: the driver is the service's client. It imports the
// client and the protocol, and never the service itself.
func TestDriverImports(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	const module = "github.com/buildwarden/buildwarden-driver-hyperv/"
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps",
		module+"cmd/warden-driver-hyperv")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64")
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var own []string
	for _, p := range strings.Fields(string(b)) {
		if strings.HasPrefix(p, module) {
			own = append(own, strings.TrimPrefix(p, module))
		}
	}
	slices.Sort(own)
	want := []string{"cmd/warden-driver-hyperv", "internal/hyperv",
		"internal/hyperv/executor", "internal/service/client",
		"internal/service/protocol"}
	if !slices.Equal(own, want) {
		t.Errorf("the driver imports %v of this module, want %v", own, want)
	}
}

// TestSettingsNames: no flag is one of the orchestrator's, every key of the
// driver's own is under driver.hyperv., and the old names are five.
func TestSettingsNames(t *testing.T) {
	var old []string
	for _, s := range Settings {
		for c, reserved := range drivercmd.ReservedFlags {
			takes := c == "*" || slices.Contains(s.Commands, c) ||
				slices.Contains(s.Commands, "*")
			if s.Flag != "" && takes && slices.Contains(reserved, s.Flag) {
				t.Errorf("flag --%s is reserved for %s", s.Flag, c)
			}
		}
		if s.Key != "" && !strings.HasPrefix(s.Key, "driver.hyperv.") {
			t.Errorf("key %s is not under driver.hyperv.", s.Key)
		}
		if s.Key != "" && s.Common != "" {
			t.Errorf("setting %s has both a key and a common key", s.Name)
		}
		old = append(old, s.Aliases...)
	}
	if len(old) != 5 {
		t.Errorf("the settings carry %d old names %v, want five", len(old), old)
	}
}
