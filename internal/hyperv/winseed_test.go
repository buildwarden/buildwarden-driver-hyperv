package hyperv

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/winguest"
)

func assertWellFormedXML(t *testing.T, s string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(s))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("XML is not well-formed: %v", err)
		}
	}
}

func TestStageSeedDir(t *testing.T) {
	seedDir, err := stageSeedDir(t.TempDir(), []byte("executor"), buildlink.Default(),
		hostIn(0))
	if err != nil {
		t.Fatalf("stageSeedDir: %v", err)
	}
	entries, err := os.ReadDir(seedDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	// The prepared image already went through OOBE: a build seed carries only
	// the agent and the bootstrap the warden-run task runs.
	if got := strings.Join(names, ","); got != "warden-io.exe,warden-run.ps1" {
		t.Errorf("build seed = %s, want warden-io.exe,warden-run.ps1", got)
	}
	// The shared bootstrap, whole, still runs; the clock's line comes before it,
	// since the bootstrap opens the build's first connection.
	ps, _ := os.ReadFile(filepath.Join(seedDir, "warden-run.ps1"))
	if string(ps) != guestClockPS1(hostIn(0))+winguest.WardenRunPS1(buildlink.Default()) {
		t.Error("staged warden-run.ps1 is not the clock's line and the shared bootstrap")
	}
}

// hostIn is a time on a host this many seconds east of UTC.
func hostIn(east int) time.Time {
	return time.Date(2026, 12, 16, 12, 0, 0, 0, time.FixedZone("host", east))
}

// The guest's clock starts as the host's local time read in the guest's own
// zone, so what is added is the guest's offset less the host's: for a guest in
// UTC, the host's offset with its sign turned, whatever side of UTC the host is
// on. The guest reads its own offset; only the host's is written.
func TestGuestClockLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		east int
		want string
	}{
		{"at UTC", 0, "(0)"},
		{"east of UTC", 9 * 3600, "(32400)"},
		{"west of UTC", -8 * 3600, "(-28800)"},
		{"half an hour off", 5*3600 + 1800, "(19800)"},
	} {
		want := "Set-Date -Date (Get-Date).AddSeconds([TimeZoneInfo]::Local.GetUtcOffset(" +
			"(Get-Date)).TotalSeconds - " + tc.want + ") | Out-Null\n"
		if got := guestClockPS1(hostIn(tc.east)); got != want {
			t.Errorf("%s: %q, want %q", tc.name, got, want)
		}
	}
}

// TestStageSeedDirConfiguredLink checks the seed carries the shared launcher
// for the build's own link, which passes initialize no --ip.
func TestStageSeedDirConfiguredLink(t *testing.T) {
	link, err := buildlink.Parse("100.126.255.252/30")
	if err != nil {
		t.Fatal(err)
	}
	seedDir, err := stageSeedDir(t.TempDir(), []byte("executor"), link, hostIn(3600))
	if err != nil {
		t.Fatalf("stageSeedDir: %v", err)
	}
	ps, err := os.ReadFile(filepath.Join(seedDir, "warden-run.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	// After the clock's line, which TestGuestClockLine holds.
	if string(ps) != guestClockPS1(hostIn(3600))+winguest.WardenRunPS1(link) {
		t.Error("staged warden-run.ps1 is not the shared bootstrap for the build's link")
	}
	if !strings.Contains(string(ps), "initialize --gateway=100.126.255.253 ") ||
		strings.Contains(string(ps), "--ip") {
		t.Errorf("staged warden-run.ps1 does not run initialize --gateway alone:\n%s", ps)
	}
}

func TestStagePrepareSeedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prepare-seed")
	if err := winguest.StagePrepareSeed(dir, "amd64"); err != nil {
		t.Fatalf("StagePrepareSeed: %v", err)
	}
	for _, name := range []string{"unattend.xml", "Autounattend.xml"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
		assertWellFormedXML(t, string(b))
		if !strings.Contains(string(b), "FirstLogonCommands") {
			t.Errorf("%s has no FirstLogonCommands", name)
		}
	}
	ps, err := os.ReadFile(filepath.Join(dir, winguest.PrepareScriptName))
	if err != nil {
		t.Fatal(err)
	}
	if string(ps) != winguest.PrepareScript() {
		t.Error("staged prepare script is not winguest.PrepareScript")
	}
}

func TestWithISOLock(t *testing.T) {
	var events []string
	lock := func(name string) (func(), error) {
		events = append(events, "lock "+name)
		return func() { events = append(events, "unlock") }, nil
	}
	err := withISOLock(lock, func() error {
		events = append(events, "image")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(events, ", "); got != "lock hyperv-iso, image, unlock" {
		t.Errorf("events = %s, want the image made under hyperv-iso", got)
	}

	// An image that fails still releases the lock, and returns its error.
	events = nil
	err = withISOLock(lock, func() error { return errors.New("c0aab138") })
	if err == nil || err.Error() != "c0aab138" ||
		strings.Join(events, ", ") != "lock hyperv-iso, unlock" {
		t.Errorf("failed image: err = %v, events = %v", err, events)
	}

	// No lock, no image.
	made := false
	err = withISOLock(func(string) (func(), error) {
		return nil, errors.New("lock dir unwritable")
	}, func() error { made = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "ISO lock: lock dir unwritable") ||
		made {
		t.Errorf("lock error: err = %v, image made = %v", err, made)
	}
}
