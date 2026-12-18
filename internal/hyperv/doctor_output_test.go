package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/hyperv/executor"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// TestDoctorOutput holds doctor's whole output, and whether it reports the
// driver blocked, to a tracked file per state of the host
// (testdata/doctor/<state>.txt; -update rewrites them). The directories of
// a test run are written <relay> and <cache>, and every path with forward
// slashes. Doctor creates nothing in any state.
func TestDoctorOutput(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dial := errors.New("the pipe did not open")
	clientErr := protocol.Errorf(protocol.CodeHostFailed, "the client's fix",
		"the client's words")
	type host struct {
		d     *Driver
		cache string
	}
	states := []struct {
		name   string
		break_ func(t *testing.T, h *host)
	}{
		{"ready", func(*testing.T, *host) {}},
		{"earlier-service-registered", func(_ *testing.T, h *host) {
			serviceOf(h.d).earlier = "stopped"
		}},
		{"service-not-registered", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{dialErr: dial, pidErr: errNotRegistered}
		}},
		{"service-not-running", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{dialErr: dial}
		}},
		{"service-no-answer", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{dialErr: dial, pid: 9}
		}},
		{"service-state-unreadable", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{dialErr: clientErr, pidErr: errors.New("denied")}
		}},
		{"service-not-the-service", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{dialErr: tagged{error: clientErr,
				tag: errNotTheService}}
		}},
		{"service-another-protocol", func(_ *testing.T, h *host) {
			h.d.link = &fakeService{answer: func(protocol.Request) protocol.Response {
				return protocol.Response{Version: 4, OK: true}
			}}
		}},
		{"relay-disk-missing", func(_ *testing.T, h *host) { h.d.relay = noRelay{} }},
		{"relay-disk-no-stamp", func(t *testing.T, h *host) {
			h.d.relay = diskSource{stampedDisk(t, ""), "bundled"}
		}},
		{"relay-disk-other-channel", func(t *testing.T, h *host) {
			h.d.relay = diskSource{stampedDisk(t, "1"), "bundled"}
		}},
		{"executor-stub", func(t *testing.T, h *host) {
			if _, err := executor.Bytes(); err == nil {
				t.Skip("this test binary embeds the executor")
			}
			h.d.executor = executor.Bytes
		}},
		{"cache-not-created", func(t *testing.T, h *host) {
			h.cache = filepath.Join(t.TempDir(), "none")
		}},
		{"manifest-unreadable", func(t *testing.T, h *host) {
			s := store{dir: h.cache}
			if err := os.WriteFile(s.manifestPath(), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
			d := testDriver(t)
			d.now = func() time.Time { return now }
			withPS(d).on("HYPERVISOR=", healthyHost)
			disk := stampedDisk(t, "2")
			d.relay = diskSource{disk, "bundled"}
			h := &host{d: d, cache: t.TempDir()}
			s := store{dir: h.cache}
			base := filepath.Join(h.cache, "base.vhdx")
			layer := filepath.Join(h.cache, "layer.vhdx")
			for _, p := range []string{base, layer} {
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			m, _ := s.loadManifest()
			m.Images["w"] = evalManifestEntry{Name: "w", Path: base, Generation: 2}
			m.Active = "w"
			m.Prepared = []PreparedBase{{Path: layer, Base: "w", Generation: 2,
				PreparedAt: "2026-12-16T10:00:00Z", GraceEnd: "2026-12-26T10:00:00Z"}}
			m.ActivePrepared = layer
			if err := s.saveManifest(m); err != nil {
				t.Fatal(err)
			}
			state.break_(t, h)
			relayDir := filepath.Dir(disk)
			if src, ok := h.d.relay.(diskSource); ok {
				relayDir = filepath.Dir(src.path)
			}
			before := tree(t, h.cache)

			var out bytes.Buffer
			req := &drivercmd.DoctorRequest{Settings: settings{m: map[string]string{
				"cache-dir": h.cache}}}
			req.Stdout = &out
			blocked, err := h.d.Doctor(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if after := tree(t, h.cache); after != before {
				t.Errorf("doctor changed the cache directory:\n%s\nwas:\n%s", after, before)
			}
			got := strings.ReplaceAll(out.String(), h.cache, "<cache>")
			got = strings.ReplaceAll(got, relayDir, "<relay>")
			got = strings.ReplaceAll(got, `\`, "/")
			got += fmt.Sprintf("blocked: %v\n", blocked)
			path := filepath.Join("testdata", "doctor", state.name+".txt")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
				t.Errorf("doctor's output changed; run go test -run TestDoctorOutput "+
					"-update and read the diff:\n%s", got)
			}
		})
	}
}

// tree lists what is under dir, "" for a directory that is not there.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		names = append(names, p)
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Join(names, "\n")
}
