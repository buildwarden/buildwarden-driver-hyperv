package hyperv

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/relaysource"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// settingsOf are command's settings from a config file with body, read
// through the kit as a build reads them, and the file.
func settingsOf(t *testing.T, command, body string) (driver.Settings, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "warden.toml")
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := drivercmd.ResolveRelay("hyperv", Settings,
		drivercmd.RelayKeys{Compatible: []string{relayEntry}}, command, nil, file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return set, file
}

// With nothing set the relay is the pinned release's Hyper-V disk, of which
// nothing is checked (GLOBAL-12) and whose VM's size is the kit's to decide.
// Each key is read from [driver.hyperv] before [driver], for run and doctor
// alike, and replaces no default but its own.
func TestRelaySettings(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	byDefaults := relayChoice{source: defaultRelaySource, where: byDefault,
		shapes: relaysource.Preference{Entries: []string{"hyperv-vm/v1"}, Where: byDefault}}
	if got, err := relaySettings(noSettings{}); err != nil ||
		!reflect.DeepEqual(got, byDefaults) || got.checkText() != "none" {
		t.Errorf("no settings: %+v, %v", got, err)
	}
	for _, command := range []string{drivercmd.CmdRun, drivercmd.CmdDoctor} {
		set, _ := settingsOf(t, command, "")
		if got, err := relaySettings(set); err != nil || !reflect.DeepEqual(got, byDefaults) {
			t.Errorf("%s, nothing set: %+v, %v", command, got, err)
		}

		set, file := settingsOf(t, command, "[driver]\nrelay_source = \"/other\"\n"+
			"relay_verify = \"manifest\"\nrelay_cpus = 3\nrelay_memory_mb = 700\n"+
			"[driver.hyperv]\nrelay_source = \"/srv/relay\"\n"+
			"relay_shapes = [\"hyperv-vm/v1\"]\nrelay_verify = \"sha256:"+digest+"\"\n"+
			"relay_memory_mb = 900\n")
		got, err := relaySettings(set)
		want := relayChoice{source: "/srv/relay", where: "in " + file,
			shapes: relaysource.Preference{Entries: []string{"hyperv-vm/v1"},
				Where: "in " + file},
			check: relaysource.Check{Kind: relaysource.CheckSHA256, Digest: digest,
				Asked: "relay_verify = sha256:" + digest + " in " + file},
			memory: relaysource.VMSetting{Set: true, Value: 900,
				Where: file + " [driver.hyperv] relay_memory_mb"},
			cpus: relaysource.VMSetting{Set: true, Value: 3,
				Where: file + " [driver] relay_cpus"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s, the keys set:\n%+v, %v\nwant\n%+v", command, got, err, want)
		}
		if got.checkText() != "sha256:"+digest {
			t.Errorf("the check is written %q", got.checkText())
		}
	}
}

// describe lists the relay's five keys for run and doctor, with no flag, and
// each key's help states its default and its range.
func TestDescribeRelayKeys(t *testing.T) {
	desc, err := Command().Description()
	if err != nil {
		t.Fatal(err)
	}
	help := map[string]string{"driver.relay_source": defaultRelaySource,
		"driver.relay_shapes": `["hyperv-vm/v1"]`, "driver.relay_verify": "none (default)",
		"driver.relay_memory_mb": "an even number up to this host's (default and least: " +
			"what the relay's release states)",
		"driver.relay_cpus": "from 1 to this host's (default 4, or half this host's, " +
			"rounded up, whichever is lower)"}
	for _, k := range desc.Keys {
		want, ok := help[k.Key]
		if !ok {
			continue
		}
		delete(help, k.Key)
		if !strings.Contains(k.Usage, want) ||
			!slices.Equal(k.Commands, []string{"run", "doctor"}) {
			t.Errorf("%s for %v: %q does not say %q", k.Key, k.Commands, k.Usage, want)
		}
	}
	if len(help) != 0 {
		t.Errorf("describe lists no %v", help)
	}
	for _, f := range desc.Flags {
		if strings.HasPrefix(f.Name, "relay") {
			t.Errorf("the flag --%s", f.Name)
		}
	}
}

// The relay is asked of the kit into the build's directory, as the one entry
// the driver runs, for the architecture it is built for; its disk then has the
// extension Hyper-V knows it by, and there is no second copy.
func TestFetchRelay(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	d, dir := testDriver(t), t.TempDir()
	c, _ := relaySettings(noSettings{})
	c.check = relaysource.Check{Kind: relaysource.CheckManifest}
	var got relaysource.Request
	d.getRelay = func(ctx context.Context, q relaysource.Request) (*relaysource.Relay, error) {
		q.Log("Downloading relay 9 from /r")
		got = q
		return theRelease(512)(ctx, q)
	}
	var stderr bytes.Buffer
	disk, size, err := d.fetchRelay(context.Background(), c, dir, &stderr)
	if err != nil || disk != filepath.Join(dir, "relay-disk.vhdx") || size.MemoryMiB != 512 {
		t.Fatalf("%q, %+v, %v", disk, size, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != "relay-disk.vhdx" {
		t.Errorf("the build's directory holds %v", entries)
	}
	got.Log = nil
	want := relaysource.Request{Source: defaultRelaySource, Where: byDefault,
		Shapes: c.shapes, Compatible: []string{"hyperv-vm/v1"}, Arch: "amd64",
		Check: c.check, Dir: dir, CacheDir: driver.CacheDir()}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("asked %+v, want %+v", got, want)
	}
	if stderr.String() != "[warden] Downloading relay 9 from /r\n" {
		t.Errorf("standard error: %q", stderr.String())
	}
}

// The VM's size is what the kit decides from the two keys, the release's
// figure and this host's two limits; without a relay, a memory nobody set is
// left open, and what is set is judged already. An odd memory is refused, a
// release's own too, and none is rounded. No fix names a value that is itself
// refused: this host's memory is odd, as Windows' figure often is.
func TestRelaySize(t *testing.T) {
	d := testDriver(t)
	d.limits = func() (hostLimits, error) { return hostLimits{cpus: 8, memoryMiB: 2049}, nil }
	rel := func(memory int) *relaysource.Relay {
		return &relaysource.Relay{Entry: relayEntry, MemoryMiB: memory, Version: "9",
			Origin: "/r"}
	}
	set := func(n int, where string) relaysource.VMSetting {
		return relaysource.VMSetting{Set: true, Value: n, Where: where}
	}
	halfUp := min(4, (runtime.NumCPU()+1)/2)
	const mem, cpu = "f [driver] relay_memory_mb", "f [driver] relay_cpus"
	for _, tc := range []struct {
		name     string
		c        relayChoice
		relay    *relaysource.Relay
		want     relaysource.VMSize
		msg, fix string
	}{
		{name: "unset", relay: rel(512), want: relaysource.VMSize{MemoryMiB: 512, CPUs: halfUp}},
		{name: "unset, before the relay", want: relaysource.VMSize{CPUs: halfUp}},
		{name: "set, at the limits", c: relayChoice{memory: set(2048, mem), cpus: set(8, cpu)},
			relay: rel(512), want: relaysource.VMSize{MemoryMiB: 2048, CPUs: 8}},
		{name: "too many CPUs", c: relayChoice{cpus: set(9, cpu)},
			msg: cpu + ": 9 is more than the 8 CPUs that this host has",
			fix: "set it to 8 or less"},
		{name: "more memory than the host's", c: relayChoice{memory: set(4096, mem)},
			msg: mem + ": 4096 is more than the 2048 MiB that this host has",
			fix: "set it to 2048 or less"},
		{name: "below the release's figure", c: relayChoice{memory: set(256, mem)},
			relay: rel(512), msg: mem + ": 256 MiB is below the floor of 512 MiB, which the " +
				"relay release 9 from /r states for hyperv-vm/v1",
			fix: "set it to 512 or more, or remove it to use 512"},
		{name: "odd", c: relayChoice{memory: set(513, mem)},
			msg: mem + ": 513 MiB is not a multiple of 2, which Hyper-V needs of a VM's memory",
			fix: "set it to 512 or 514"},
		{name: "odd, just under the host's", c: relayChoice{memory: set(2047, mem)},
			relay: rel(512), msg: mem + ": 2047 MiB is not a multiple of 2, which Hyper-V " +
				"needs of a VM's memory", fix: "set it to 2046 or 2048"},
		{name: "the host's own odd figure", c: relayChoice{memory: set(2049, mem)},
			msg: mem + ": 2049 is more than the 2048 MiB that this host has",
			fix: "set it to 2048 or less"},
		{name: "a release's odd figure, set", c: relayChoice{memory: set(641, mem)},
			relay: rel(641), msg: mem + ": 641 MiB is not a multiple of 2, which Hyper-V " +
				"needs of a VM's memory", fix: "set it to 642"},
		{name: "the least odd", c: relayChoice{memory: set(1, mem)},
			msg: mem + ": 1 MiB is not a multiple of 2, which Hyper-V needs of a VM's memory",
			fix: "set it to 2"},
		{name: "a release that states an odd figure", c: relayChoice{source: "/r"},
			relay: rel(641), msg: "the relay release /r states 641 MiB for hyperv-vm/v1, " +
				"which is not a multiple of 2, which Hyper-V needs of a VM's memory",
			fix: "set relay_memory_mb to 642"},
		{name: "a set value over a release's odd figure",
			c: relayChoice{memory: set(642, mem), cpus: set(1, cpu)}, relay: rel(641),
			want: relaysource.VMSize{MemoryMiB: 642, CPUs: 1}},
	} {
		got, err := d.relaySize(tc.c, tc.relay)
		msg, fix := "", ""
		if err != nil {
			msg, fix = fixable(t, err)
		}
		if got != tc.want || msg != tc.msg || fix != tc.fix {
			t.Errorf("%s: %+v, %q (%s)", tc.name, got, msg, fix)
		}
	}
	d.limits = func() (hostLimits, error) { return hostLimits{}, errors.New("no answer") }
	if _, err := d.relaySize(relayChoice{}, nil); err == nil ||
		!strings.Contains(err.Error(), "no answer") {
		t.Errorf("a host whose size cannot be read: %v", err)
	}
}

// A relay that cannot be had, and a size its release rules out, end the build
// before the network service is asked and before any VM, with nothing left.
func TestRelayRefusedBeforeAnyVM(t *testing.T) {
	for name, tc := range map[string]struct {
		break_ func(d *Driver, set settings)
		want   string
	}{
		"no release": {func(d *Driver, _ settings) {
			d.getRelay = func(context.Context, relaysource.Request) (*relaysource.Relay, error) {
				return nil, errors.New("the relay release cannot be read")
			}
		}, "the relay release cannot be read"},
		"below the release's memory": {func(_ *Driver, set settings) {
			set.m["relay-memory"] = "256"
		}, "256 MiB is below the floor of 512 MiB"},
		"an odd release": {func(d *Driver, _ settings) { d.getRelay = theRelease(641) },
			"states 641 MiB for hyperv-vm/v1, which is not a multiple of 2"},
	} {
		d, _, prov, start := runDriver(t)
		set, _ := start.Settings.(settings)
		tc.break_(d, set)
		if err := d.Preflight(context.Background(), start); err != nil {
			t.Errorf("%s: the probe, which gets no release, refused: %v", name, err)
		}
		_, err := d.Run(context.Background(), start, &fakeHost{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if prov.createRelay.Load() != 0 ||
			slices.Contains(serviceOf(d).ops(), protocol.OpEnsureNetwork) {
			t.Errorf("%s: relay VMs %d, asked %v", name, prov.createRelay.Load(),
				serviceOf(d).ops())
		}
		if entries, _ := os.ReadDir(start.TempDir); len(entries) != 0 {
			t.Errorf("%s: the build left %v", name, entries)
		}
	}
}

// The relay VM boots off the release's disk in the build's directory, with the
// size decided for it, and a relay too old for the claim is told of
// relay_source.
func TestRunStartsTheRelease(t *testing.T) {
	d, _, prov, start := runDriver(t)
	set, _ := start.Settings.(settings)
	set.m["relay-memory"], set.m["relay-cpus"] = "1024", "3"
	op := &orderProv{fakeProv: prov, log: &eventLog{}}
	d.prov = op
	host := &fakeHost{}
	if _, err := d.Run(context.Background(), start, host); err != nil {
		t.Fatal(err)
	}
	if op.relay.MemoryMiB != 1024 || op.relay.CPUs != 3 ||
		filepath.Base(op.relay.BootVHDX) != "relay-disk.vhdx" ||
		filepath.Dir(op.relay.BootVHDX) != filepath.Dir(op.relay.OverlayVHDX) ||
		filepath.Dir(filepath.Dir(op.relay.BootVHDX)) != start.TempDir {
		t.Errorf("the relay VM: %+v", op.relay)
	}
	if host.started.OldRelayFix != "set relay_source to a newer relay release, or remove "+
		"it to use this driver's default" {
		t.Errorf("the fix of an old relay: %q", host.started.OldRelayFix)
	}
}
