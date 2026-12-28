package hyperv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// TestCacheDirectory is the table of where the cache directory comes from.
func TestCacheDirectory(t *testing.T) {
	abs := t.TempDir()
	user := t.TempDir()
	noUser := func() (string, error) { return "", errors.New("LocalAppData is not defined") }
	cases := []struct {
		name     string
		set      driver.Settings
		userDir  func() (string, error)
		dir, src string
		msg, fix string
	}{
		{"default", noSettings{}, nil, filepath.Join(user, "buildwarden", "hyperv"),
			"default", "", ""},
		{"the key", settings{m: map[string]string{"cache-dir": abs}}, nil, abs,
			"[driver.hyperv] cache_dir", "", ""},
		{"the key, no user cache directory", settings{m: map[string]string{
			"cache-dir": abs}}, noUser, abs, "[driver.hyperv] cache_dir", "", ""},
		{"an empty value", settings{m: map[string]string{"cache-dir": ""}}, nil,
			filepath.Join(user, "buildwarden", "hyperv"), "default", "", ""},
		{"a relative value", settings{m: map[string]string{"cache-dir": "rel/dir"}}, nil,
			"", "", `[driver.hyperv] cache_dir = "rel/dir" is not an absolute path`,
			"set [driver.hyperv] cache_dir to an absolute path"},
		{"no user cache directory", noSettings{}, noUser, "", "",
			"cannot find the user's cache directory (LocalAppData is not defined)",
			"set [driver.hyperv] cache_dir"},
		{"an empty value, no user cache directory", settings{m: map[string]string{
			"cache-dir": ""}}, noUser, "", "",
			"cannot find the user's cache directory (LocalAppData is not defined)",
			"set [driver.hyperv] cache_dir"},
	}
	for _, c := range cases {
		d := testDriver(t)
		d.userCacheDir = func() (string, error) { return user, nil }
		if c.userDir != nil {
			d.userCacheDir = c.userDir
		}
		s, err := d.storeOf(c.set)
		if c.msg != "" {
			if msg, fix := fixable(t, err); msg != c.msg || fix != c.fix {
				t.Errorf("%s: %s / %s", c.name, msg, fix)
			}
			continue
		}
		if err != nil || s.dir != c.dir || s.source != c.src {
			t.Errorf("%s: %+v, %v", c.name, s, err)
		}
	}
	if entries, _ := os.ReadDir(user); len(entries) != 0 {
		t.Errorf("resolving the cache directory created %v", entries)
	}
}

// TestImageList: the lines and the count for an empty store, a base only,
// an active layer, and an older layer beside it. The count is the number
// of lines printed.
func TestImageList(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	now := time.Date(2026, 12, 16, 12, 15, 0, 0, time.UTC)
	layer := PreparedBase{Path: filepath.Join("p", "windows-server-2025-20261216T101500Z.vhdx"),
		PreparedAt: "2026-12-16T10:10:00Z", GraceEnd: "2026-12-26T10:15:00Z"}
	older := PreparedBase{Path: filepath.Join("p", "older.vhdx")}
	base := evalManifestEntry{Name: "w", Path: filepath.Join("c", "w.vhdx")}
	cases := []struct {
		name  string
		fill  func(m *evalManifest)
		lines []string
	}{
		{"an empty store", nil, nil},
		{"a manifest with no base", func(*evalManifest) {}, nil},
		{"a base only", func(m *evalManifest) {
			m.Images["w"], m.Active = base, "w"
		}, []string{"hyperv  windows  base     " + base.Path + " (UNPINNED)",
			"hyperv  windows  prepared not prepared (warden image prepare --driver hyperv)"}},
		{"a pinned base and an active layer", func(m *evalManifest) {
			pinned := base
			pinned.Pinned = true
			m.Images["w"], m.Active = pinned, "w"
			m.Prepared, m.ActivePrepared = []PreparedBase{layer}, layer.Path
		}, []string{"hyperv  windows  base     " + base.Path + " (pinned)",
			"hyperv  windows  prepared windows-server-2025-20261216T101500Z.vhdx, 2h5m " +
				"old, evaluation grace ends 2026-12-26 10:15Z (9.9d left)"}},
		{"an older layer", func(m *evalManifest) {
			m.Images["w"], m.Active = base, "w"
			m.Prepared, m.ActivePrepared = []PreparedBase{older, layer}, layer.Path
		}, []string{"hyperv  windows  base     " + base.Path + " (UNPINNED)",
			"hyperv  windows  prepared windows-server-2025-20261216T101500Z.vhdx, 2h5m " +
				"old, evaluation grace ends 2026-12-26 10:15Z (9.9d left)",
			"hyperv  windows  older    " + older.Path + " (deleted by the next prepare)"}},
	}
	for _, c := range cases {
		d := testDriver(t)
		d.now = func() time.Time { return now }
		dir := t.TempDir()
		s := store{dir: dir}
		if c.fill != nil {
			m, _ := s.loadManifest()
			c.fill(m)
			if err := s.saveManifest(m); err != nil {
				t.Fatal(err)
			}
		}
		before := tree(t, dir)
		var out bytes.Buffer
		req := &drivercmd.ListRequest{Settings: settings{m: map[string]string{
			"cache-dir": dir}}}
		req.Stdout = &out
		n, err := d.List(req)
		want := ""
		for _, l := range c.lines {
			want += l + "\n"
		}
		if err != nil || out.String() != want || n != len(c.lines) ||
			n != strings.Count(out.String(), "\n") {
			t.Errorf("%s: count %d, %v\n%s\nwant\n%s", c.name, n, err, out.String(), want)
		}
		if tree(t, dir) != before {
			t.Errorf("%s: image-list changed the store", c.name)
		}
	}
}

// goneOnceRemoved is a prepare host whose VM is gone once it is removed.
type goneOnceRemoved struct{ *prepFake }

func (g goneOnceRemoved) VMState(ctx context.Context, vm string) (string, error) {
	if g.removed {
		return "", nil
	}
	return g.prepFake.VMState(ctx, vm)
}

// TestPrepareOwnVMStays: a prepare whose own VM is still on the host after
// its removal prints the warning naming it and the fix, and the layer is
// recorded all the same; a VM that is gone prints none.
func TestPrepareOwnVMStays(t *testing.T) {
	// Each case has a store of its own: two prepares in one second would
	// write one layer name.
	t.Run("stays", func(t *testing.T) {
		s := testStore(t)
		withBase(t)
		var progress bytes.Buffer
		opts := fastPrepare
		opts.Progress = &progress
		// prepFake reads the VM as Off for ever: it stays after its removal.
		f := &prepFake{steps: doneSteps("2026-10-20T18:00:00.0000000Z")}
		pb, err := s.prepareBase(context.Background(), f, fakeSeed, opts)
		if err != nil || !f.removed {
			t.Fatalf("prepareBase: %v (removed %v)", err, f.removed)
		}
		i := strings.Index(progress.String(), "warning: the prepare VM warden-prepare-")
		if i < 0 || !strings.Contains(progress.String()[i:], " is still on the host; "+
			"the next image prepare removes it, or from an elevated shell: Remove-VM "+
			"-Name warden-prepare-") {
			t.Errorf("no warning in:\n%s", progress.String())
		}
		if got, _, ok := s.activePrepared(); !ok || got.Path != pb.Path {
			t.Errorf("the layer was not recorded: %+v, %v", got, ok)
		}
	})
	t.Run("gone", func(t *testing.T) {
		s := testStore(t)
		withBase(t)
		var progress bytes.Buffer
		opts := fastPrepare
		opts.Progress = &progress
		g := goneOnceRemoved{&prepFake{steps: doneSteps("2026-10-21T18:00:00.0000000Z")}}
		if _, err := s.prepareBase(context.Background(), g, fakeSeed, opts); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(progress.String(), "is still on the host") {
			t.Errorf("a removed prepare VM was reported as staying:\n%s",
				progress.String())
		}
	})
}

// TestRefreshChild: the background refresh's child is the driver's own
// executable with the one argument image-prepare; its environment names the
// result file and no request file, so it reads its request on standard
// input. The request decodes as the kit's.
func TestRefreshChild(t *testing.T) {
	argv, env := refreshChild(`C:\w\warden-driver-hyperv.exe`, `C:\c\prepare-result.json`,
		[]string{"PATH=C:\\Windows", "WARDEN_DRIVER_REQUEST=C:\\run\\request.json",
			"warden_driver_result=C:\\run\\result.json", "TEMP=C:\\t"})
	if !slices.Equal(argv, []string{`C:\w\warden-driver-hyperv.exe`, "image-prepare"}) {
		t.Errorf("argv = %q", argv)
	}
	if !slices.Equal(env, []string{`WARDEN_DRIVER_RESULT=C:\c\prepare-result.json`,
		"PATH=C:\\Windows", "TEMP=C:\\t"}) {
		t.Errorf("env = %q", env)
	}

	s := testStore(t)
	withAgedPrepared(t)
	var gotReq, gotLog, gotResult string
	orig := startRefreshProcess
	t.Cleanup(func() { startRefreshProcess = orig })
	startRefreshProcess = func(req, log, result string) error {
		gotReq, gotLog, gotResult = req, log, result
		return nil
	}
	testDriver(t).refreshBase(duePlan(s), `C:\w\warden.toml`, &bytes.Buffer{})
	if gotReq != filepath.Join(s.dir, "prepare-request.json") ||
		gotLog != filepath.Join(s.dir, "prepare.log") ||
		gotResult != filepath.Join(s.dir, "prepare-result.json") {
		t.Errorf("the start got %q, %q, %q", gotReq, gotLog, gotResult)
	}
	data, err := os.ReadFile(gotReq)
	if err != nil {
		t.Fatal(err)
	}
	var req drivercmd.Request
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Contract != 1 || req.OS != "windows" ||
		req.Source != "" || req.ConfigFile != `C:\w\warden.toml` || len(req.Args) != 0 ||
		req.Verbose {
		t.Errorf("the request %s decodes as %+v, %v", data, req, err)
	}
}

// TestExplicitImage: --image's extension decides the generation, .vhd for
// 1 and .vhdx for 2; any other extension, and a file that cannot be read,
// are refused. The driver takes a Windows guest and no other.
func TestExplicitImage(t *testing.T) {
	dir := t.TempDir()
	for name, gen := range map[string]int{"a.vhd": 1, "b.vhdx": 2, "C.VHDX": 2} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		img, err := explicitImage(p)
		if err != nil || img.Generation != gen || len(img.Chain) != 1 || img.Chain[0] != p ||
			img.Prepared {
			t.Errorf("%s: %+v, %v", name, img, err)
		}
	}
	for name, want := range map[string]string{
		"guest.qcow2":  "is neither a .vhd nor a .vhdx",
		"guest.img":    "is neither a .vhd nor a .vhdx",
		"guest":        "is neither a .vhd nor a .vhdx",
		"missing.vhdx": "cannot be read",
	} {
		_, err := explicitImage(filepath.Join(dir, name))
		if msg, fix := fixable(t, err); !strings.Contains(msg, want) || fix == "" {
			t.Errorf("%s: %s / %s", name, msg, fix)
		}
	}
	caps := Command().Describe.Capabilities
	// The guests are describe's own list, no longer a capability; the check is
	// the same: Windows and no other. That no Containerfile runs here is no
	// longer the driver's to say: the contract dropped the capability, and warden
	// refuses one for every VM guest. The kit would still print it, were it set.
	if !slices.Equal(Command().Describe.Guests, []string{"vm:windows/amd64"}) ||
		!slices.Equal(caps.ImageOS, []string{"windows"}) ||
		caps.DefaultImageOS != "windows" || caps.Containerfile != "" {
		t.Errorf("guests = %q, capabilities = %+v", Command().Describe.Guests, caps)
	}
}

// TestDescribeVersion: describe's version is never empty: dev in a build
// that links none, else the value linked.
func TestDescribeVersion(t *testing.T) {
	if Version == "" || Command().Describe.Version != Version {
		t.Errorf("Version %q, describe %q", Version, Command().Describe.Version)
	}
	orig := Version
	t.Cleanup(func() { Version = orig })
	Version = "v0.1.0-3-gabc1234"
	if got := Command().Describe.Version; got != "v0.1.0-3-gabc1234" {
		t.Errorf("describe's version with a linked value: %q", got)
	}
	// The recipe passes -X only for a value that is not empty.
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mk), `VERSION_FLAG = $(if $(VERSION),-ldflags "-X `+
		`$(MODULE)/internal/hyperv.Version=$(VERSION)")`) {
		t.Error("the Makefile links a version without checking it is not empty")
	}
}

// TestInstructions: a released driver names the service's page at its own tag,
// since a registry's entry, which holds the address, never changes. A version
// git describe gave has no page of its own.
func TestInstructions(t *testing.T) {
	orig := Version
	t.Cleanup(func() { Version = orig })
	for version, ref := range map[string]string{
		"1.0.0-dev.1":          "v1.0.0-dev.1",
		"1.2.3":                "v1.2.3",
		"dev":                  "main",
		"1234567":              "main", // a commit of digits alone
		"f121f1f-dirty":        "main",
		"v1.0.0-dev.1":         "main",
		"v1.0.0-dev.1-3-gabc1": "main",
	} {
		Version = version
		want := "https://github.com/buildwarden/buildwarden-driver-hyperv/blob/" + ref +
			"/docs/service.md"
		if got := Command().Describe.External.Instructions; got != want {
			t.Errorf("version %s: %s, want %s", version, got, want)
		}
	}
}

// TestOldNames: the old names are exactly the five the orchestrator reads, and
// the common keys the image's two and the relay's five, which have no old name.
func TestOldNames(t *testing.T) {
	var old []string
	common := []string{"image_refresh_after", "image_min_grace", "relay_source",
		"relay_shapes", "relay_verify", "relay_memory_mb", "relay_cpus"}
	for _, s := range Settings {
		old = append(old, s.Aliases...)
		if s.Common != "" && !slices.Contains(common, s.Common) {
			t.Errorf("setting %s reads the common key %s", s.Name, s.Common)
		}
	}
	slices.Sort(old)
	if want := []string{"vm.image_min_grace", "vm.image_refresh_after", "vm.network",
		"vm.windows_image", "vm.windows_image_update"}; !slices.Equal(old, want) {
		t.Errorf("old names %v, want %v", old, want)
	}
}

// TestLimitError: a start that passed its limit is a fixable error naming
// the step and the limit, and is told apart without reading it.
func TestLimitError(t *testing.T) {
	err := limitError("the removal of the builds' VMs", 20*time.Second)
	msg, fix := fixable(t, err)
	if msg != "PowerShell did not finish the removal of the builds' VMs within 20s" ||
		fix == "" || !errors.Is(err, errPSLimit) {
		t.Errorf("%s / %s", msg, fix)
	}
	b := &build{}
	if _ = b.creating(context.Background(), err); !b.uncertain {
		t.Error("a creating start that passed its limit is not recorded as cut short")
	}
	b = &build{}
	if _ = b.creating(context.Background(), errors.New("refused")); b.uncertain {
		t.Error("a creating start that failed is recorded as cut short")
	}
}

// TestProvisionerStarts: every start of the provisioner is tied to the
// context it was given and has a limit; each script that must run to its
// end prints the done marker last, so one that stopped early is an error.
func TestProvisionerStarts(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "the command's")
	var starts []psStart
	var scripts []string
	p := psProvisioner{ps: func(c context.Context, step string, limit time.Duration,
		script string, _ psValues) (string, error) {
		if c.Value(key{}) != "the command's" {
			t.Errorf("%s runs outside the command's context", step)
		}
		starts = append(starts, psStart{step: step, limit: limit})
		scripts = append(scripts, script)
		return "DONE\n", nil
	}}
	relay := RelayVMSpec{Name: "warden-relay-" + testID,
		MemoryMiB: 512, CPUs: 2, BootVHDX: "b", OverlayVHDX: "o",
		BuildSwitchID: testBuildSwitchID, NATSwitchID: testNATSwitchID, COMPipePath: "p",
		SeedISO: "s", Notes: "n"}
	calls := map[string]func() error{
		"CreateRelayVM":  func() error { return p.CreateRelayVM(ctx, relay) },
		"CreateVM":       func() error { return p.CreateVM(ctx, VMSpec{Name: "v", VHDXPath: "d"}) },
		"StartVM":        func() error { return p.StartVM(ctx, "v") },
		"RemoveVM":       func() error { return p.RemoveVM(ctx, "v") },
		"StopVM":         func() error { return p.StopVM(ctx, "it's") },
		"CreateDiffDisk": func() error { return p.CreateDiffDisk(ctx, "o", "b") },
		"DisksInUse":     func() error { _, err := p.DisksInUse(ctx); return err },
		"ListVMs":        func() error { _, err := p.ListVMs(ctx, "warden-"); return err },
		"RelayNotes":     func() error { _, err := p.RelayNotes(ctx); return err },
	}
	for name, call := range calls {
		starts, scripts = nil, nil
		if err := call(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(starts) != 1 || starts[0].limit != psLimit || starts[0].step == "" ||
			!strings.HasSuffix(strings.TrimSpace(scripts[0]), "'DONE'") {
			t.Errorf("%s: starts %+v", name, starts)
		}
	}
	// A script that stopped before its end is an error, whatever it printed.
	p.ps = func(context.Context, string, time.Duration, string, psValues) (string,
		error) {
		return "warden-build-" + testID + "\n", nil
	}
	if _, err := p.ListVMs(ctx, "warden-"); err == nil || !strings.Contains(err.Error(),
		"the script stopped before its end") {
		t.Errorf("a listing with no done marker: %v", err)
	}
	// The segment's start is refused unless it reads the build's own segment.
	p.ps = func(context.Context, string, time.Duration, string, psValues) (string,
		error) {
		return "SWITCHES=1\nTYPE=External\nDONE\n", nil
	}
	if err := p.StartOnSegment(ctx, "warden-build-"+testID, "warden-relay-"+testID,
		testBuildSwitchID); err == nil {
		t.Error("a build VM was started on a switch that is not Private")
	}
}

// TestSeedCarriesExecutorBytes: the seed stager writes exactly the bytes it
// is given as the guest executor.
func TestSeedCarriesExecutorBytes(t *testing.T) {
	given := []byte("MZ\x00\x01 the executor, as given \xff")
	seedDir, err := stageSeedDir(t.TempDir(), given, mustLink(t, "100.127.255.252/30"),
		time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(seedDir, "warden-io.exe"))
	if err != nil || !bytes.Equal(got, given) {
		t.Errorf("the seed's warden-io.exe is %q, %v", got, err)
	}
}
