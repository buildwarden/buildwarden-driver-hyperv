package hyperv

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// TestPrepareFetchesUnderTheLock: image prepare holds the prepare lock from
// before it fetches the base. A second prepare started while the first is
// downloading prepares nothing, prints the two lines and returns no path;
// the first, whose download then fails, leaves no partial file and frees
// the lock.
func TestPrepareFetchesUnderTheLock(t *testing.T) {
	withBase(t)
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		if r.Method != http.MethodGet {
			return
		}
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-release // then the handler returns short of Content-Length
	}))
	t.Cleanup(srv.Close)

	d := testDriver(t)
	prov := &prepFake{}
	d.prov = prov
	cache := testStore(t).dir
	request := func(source string, set map[string]string, out *bytes.Buffer) *drivercmd.PrepareRequest {
		set["cache-dir"] = cache
		return &drivercmd.PrepareRequest{OS: imageOS, Source: source,
			Settings: settings{m: set}, Streams: drivercmd.Streams{Stderr: out}}
	}

	var firstOut bytes.Buffer
	firstErr := make(chan error, 1)
	go func() {
		_, err := d.Prepare(context.Background(),
			request(srv.URL+"/media/new.vhdx", map[string]string{"force": "true"}, &firstOut))
		firstErr <- err
	}()
	select {
	case <-started:
	case err := <-firstErr:
		t.Fatalf("the first prepare ended before its download: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the first prepare did not start its download")
	}

	var out bytes.Buffer
	path, err := d.Prepare(context.Background(),
		request("", map[string]string{"windows-image-update": "reuse"}, &out))
	if err != nil || path != "" {
		t.Errorf("the second prepare = %q, %v; want no path and no error", path, err)
	}
	want := "An image prepare holds this host's hyperv-prepare lock; nothing was " +
		"prepared by this command.\nIf it is this driver's, its layer becomes the " +
		"active base when it ends: warden image list --driver hyperv\n"
	if out.String() != want {
		t.Errorf("the second prepare printed:\n%s\nwant:\n%s", out.String(), want)
	}
	if prov.created.Name != "" {
		t.Errorf("the second prepare created VM %s", prov.created.Name)
	}

	close(release)
	if err := <-firstErr; err == nil || !strings.Contains(err.Error(), "download") {
		t.Errorf("the first prepare: err = %v, want its download's error", err)
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "images", "*.part")); len(left) != 0 {
		t.Errorf("left after the failed download: %v", left)
	}
	unlock, free, err := driver.TryHostLock(prepareLockName)
	if err != nil || !free {
		t.Fatalf("the prepare lock after both ended: free=%v err=%v", free, err)
	}
	unlock()
}

// TestDownloadRenameFailureLeavesNothing: a download that cannot be moved
// into place returns the error, removes its partial file, and leaves the
// sidecar of the base on disk as it was.
func TestDownloadRenameFailureLeavesNothing(t *testing.T) {
	srv, _ := evalServer(t, []byte("new-media"))
	dir := t.TempDir()
	// A non-empty directory where the base goes: the rename onto it fails
	// on every system.
	dest := filepath.Join(dir, "base.vhdx")
	if err := os.MkdirAll(filepath.Join(dest, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	sidecar := dest + ".sha256"
	if err := os.WriteFile(sidecar, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := downloadVerified(context.Background(), srv.URL+"/base.vhdx", dest,
		nil); err == nil {
		t.Fatal("downloadVerified: no error from a rename that cannot succeed")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Errorf("the partial file after the failed rename: %v", err)
	}
	if got, err := os.ReadFile(sidecar); err != nil || string(got) != "old\n" {
		t.Errorf("the sidecar after the failed rename = %q, %v; want it unchanged", got, err)
	}

	// With no base and no sidecar before, a failed rename leaves no sidecar.
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if _, _, err := downloadVerified(context.Background(), srv.URL+"/base.vhdx", dest,
		nil); err == nil {
		t.Fatal("downloadVerified: no error from a rename that cannot succeed")
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Errorf("a sidecar was written for a base that was not: %v", err)
	}
}

// refreshedBase is a store whose active base was downloaded from ms as
// base.vhdx, after which ms serves other bytes under the same file name: an
// image prepare with no source then downloads them over the base.
func refreshedBase(t *testing.T) (s store, ms *mediaServer, before evalManifestEntry) {
	t.Helper()
	s = testStore(t)
	t.Setenv("LocalAppData", t.TempDir()) // prepare lock
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ms = newMediaServer(t, "base.vhdx", []byte("first-media"))
	if _, err := s.FetchEvalImage(context.Background(), FetchOptions{
		Name: DefaultEvalImage, URL: ms.URL + "/media/base.vhdx"}); err != nil {
		t.Fatalf("the first fetch: %v", err)
	}
	ms.setMedia("base.vhdx", []byte("second-media, longer"))
	m, err := s.loadManifest()
	if err != nil {
		t.Fatal(err)
	}
	return s, ms, m.Images[m.Active]
}

// refresh runs image prepare with no source against s and returns what it
// printed and the base its prepare VM step was given ("" when none was).
func refresh(t *testing.T, s store) (printed, prepared string) {
	t.Helper()
	d := testDriver(t)
	ps := &fakePS{}
	ps.on("", psDone) // the seed image's script
	d.ps = ps.run
	prov := &parentFake{}
	d.prov = prov
	var out bytes.Buffer
	_, err := d.Prepare(context.Background(), &drivercmd.PrepareRequest{OS: imageOS,
		Settings: settings{m: map[string]string{"cache-dir": s.dir}},
		Streams:  drivercmd.Streams{Stderr: &out}})
	t.Logf("image prepare: %v", err)
	return out.String(), prov.parent
}

// parentFake records the base a prepare's layer was made from and stops the
// prepare there.
type parentFake struct {
	prepFake
	parent string
}

func (f *parentFake) CreateDiffDisk(_ context.Context, _, parent string) error {
	f.parent = parent
	return errors.New("stop after the base is chosen")
}

// assertBaseRecorded: the active base's file holds the bytes whose hash and
// size the manifest and the layer cache record for it.
func assertBaseRecorded(t *testing.T, s store) evalManifestEntry {
	t.Helper()
	m, err := s.loadManifest()
	if err != nil {
		t.Fatal(err)
	}
	e := m.Images[m.Active]
	b, err := os.ReadFile(e.Path)
	if err != nil {
		t.Fatalf("the active base: %v", err)
	}
	if e.SHA256 != sum256(b) || e.Bytes != int64(len(b)) {
		t.Errorf("the manifest records sha256 %s, %d bytes for a base holding %q "+
			"(sha256 %s)", short(e.SHA256), e.Bytes, b, short(sum256(b)))
	}
	if info, err := s.layerCache().Lookup(e.Path, ""); err != nil || info.SHA256 != sum256(b) {
		t.Errorf("the layer cache for the base = %+v, %v", info, err)
	}
	return e
}

// TestRefreshSidecarFailureKeepsStoreConsistent: new media downloaded under
// the base's file name, with a .sha256 file that cannot be written. The
// manifest records the new file before the sidecar is tried, so the prepare
// that goes on after the warning prepares from a base whose recorded hash is
// its own.
func TestRefreshSidecarFailureKeepsStoreConsistent(t *testing.T) {
	s, _, before := refreshedBase(t)
	// A non-empty directory where the sidecar goes: it can be neither
	// written nor removed, on every system.
	sidecar := before.Path + ".sha256"
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sidecar, "held"), 0o755); err != nil {
		t.Fatal(err)
	}

	printed, prepared := refresh(t, s)

	if !strings.Contains(printed, "is recorded as active, but its .sha256 file "+
		"could not be written") || !strings.Contains(printed, "preparing the current base") {
		t.Errorf("the prepare printed:\n%s", printed)
	}
	e := assertBaseRecorded(t, s)
	if e.SHA256 != sum256([]byte("second-media, longer")) || e.Path != before.Path {
		t.Errorf("the active base = %+v, want the second media at %s", e, before.Path)
	}
	if prepared != e.Path {
		t.Errorf("the prepare took base %q, want %q", prepared, e.Path)
	}
}

// TestFetchSidecarFailure: the error of a sidecar that cannot be written
// reaches the caller, and a sidecar that can be removed is.
func TestFetchSidecarFailure(t *testing.T) {
	s, ms, before := refreshedBase(t)
	ms.setMedia("other.vhdx", []byte("third-media"))
	// An empty directory where the sidecar goes: it cannot be written as
	// a file, and can be removed.
	sidecar := filepath.Join(s.imagesDir(), "other.vhdx.sha256")
	if err := os.Mkdir(sidecar, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := s.FetchEvalImage(context.Background(), FetchOptions{
		Name: DefaultEvalImage, URL: ms.URL + "/media/other.vhdx"})
	if err == nil || !strings.Contains(err.Error(), "could not be written") {
		t.Fatalf("FetchEvalImage: err = %v, want the sidecar's", err)
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Errorf("the sidecar after its failed write: %v", err)
	}
	e := assertBaseRecorded(t, s)
	if e.Path == before.Path {
		t.Errorf("the active base is still %s", e.Path)
	}
}

// TestRefreshActivateFailureRemovesDownload: new media downloaded under the
// base's file name, with a manifest that cannot be saved. The download is
// removed, so the manifest's entry names no file rather than a file with
// other bytes, and the prepare that goes on has no base file to prepare
// from. The next fetch downloads the media again.
func TestRefreshActivateFailureRemovesDownload(t *testing.T) {
	s, ms, before := refreshedBase(t)
	// A non-empty directory where the manifest's temporary file goes.
	held := s.manifestPath() + ".tmp"
	if err := os.MkdirAll(filepath.Join(held, "held"), 0o755); err != nil {
		t.Fatal(err)
	}

	printed, _ := refresh(t, s)

	if !strings.Contains(printed, "recording the downloaded base base.vhdx") ||
		!strings.Contains(printed, "the download was removed") {
		t.Errorf("the prepare printed:\n%s", printed)
	}
	for _, p := range []string{before.Path, before.Path + ".sha256", before.Path + ".part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s after the failed activation: %v", filepath.Base(p), err)
		}
	}
	m, err := s.loadManifest()
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Images[m.Active]; got != before {
		t.Errorf("the manifest's base = %+v, want it unchanged: %+v", got, before)
	}

	if err := os.RemoveAll(held); err != nil {
		t.Fatal(err)
	}
	gets := ms.gets.Load()
	if _, err := s.FetchEvalImage(context.Background(), FetchOptions{
		Name: DefaultEvalImage, URL: before.URL}); err != nil {
		t.Fatalf("the fetch after: %v", err)
	}
	if ms.gets.Load() != gets+1 {
		t.Errorf("the fetch after downloaded %d times, want 1", ms.gets.Load()-gets)
	}
	e := assertBaseRecorded(t, s)
	if got, err := os.ReadFile(e.Path + ".sha256"); err != nil ||
		string(got) != e.SHA256+"\n" {
		t.Errorf("the sidecar after a fetch = %q, %v", got, err)
	}
}
