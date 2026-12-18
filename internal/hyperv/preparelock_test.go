package hyperv

import (
	"bytes"
	"context"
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
