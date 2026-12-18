package hyperv

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withAgedPrepared makes the active prepared base two hours old, past the
// one-minute refresh age the tests ask for, with no evaluation grace end.
func withAgedPrepared(t *testing.T) {
	t.Helper()
	s := testStore(t)
	base := withBase(t)
	m, err := s.loadManifest()
	if err != nil {
		t.Fatal(err)
	}
	pb := PreparedBase{
		Path: filepath.Join(t.TempDir(), "prepared.vhdx"), Base: base.Name,
		PreparedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}
	m.Prepared = append(m.Prepared, pb)
	m.ActivePrepared = pb.Path
	if err := s.saveManifest(m); err != nil {
		t.Fatal(err)
	}
}

// stubStart replaces the background start with one that records the
// request file it was given and returns err.
func stubStart(t *testing.T, err error) *string {
	t.Helper()
	var got string
	orig := startRefreshProcess
	t.Cleanup(func() { startRefreshProcess = orig })
	startRefreshProcess = func(reqPath, _, _ string) error {
		got = reqPath
		return err
	}
	return &got
}

// duePlan is a build on the store's prepared base with a refresh due.
func duePlan(s store) *buildPlan {
	return &buildPlan{store: s, image: buildImage{Prepared: true},
		refreshAfter: time.Minute}
}

// A due refresh that does not start is reported with the error and the
// command that refreshes by hand, and the build goes on.
func TestRefreshBaseReportsFailedStart(t *testing.T) {
	s := testStore(t)
	withAgedPrepared(t)
	stubStart(t, errors.New("access denied"))

	var out bytes.Buffer
	testDriver(t).refreshBase(duePlan(s), "", &out)
	want := "[warden] prepared base is 2h old, and its background refresh did not " +
		"start: access denied; run `warden image prepare --driver hyperv` to refresh it\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

// A due refresh that starts says so, and gives the child an image-prepare
// request of the contract: the os, no source, the build's config file and
// none of the run's flags.
func TestRefreshBaseStartsRefresh(t *testing.T) {
	s := testStore(t)
	withAgedPrepared(t)
	reqPath := stubStart(t, nil)

	var out bytes.Buffer
	testDriver(t).refreshBase(duePlan(s), `C:\w\warden.toml`, &out)
	data, err := os.ReadFile(*reqPath)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"contract":1,"os":"windows","source":"","config_file":"C:\\w\\warden.toml",` +
		`"args":[],"verbose":false}`
	if string(data) != want || filepath.Dir(*reqPath) != s.dir {
		t.Errorf("request %s = %s, want %s in %s", *reqPath, data, want, s.dir)
	}
	if !strings.HasPrefix(out.String(),
		"[warden] prepared base is 2h old; refreshing it in the background (log: ") {
		t.Errorf("output = %q, want the refreshing line", out.String())
	}
}

// An explicit image, and a base that is not due, start nothing.
func TestRefreshBaseStartsNothing(t *testing.T) {
	s := testStore(t)
	withAgedPrepared(t)
	reqPath := stubStart(t, nil)
	var out bytes.Buffer
	d := testDriver(t)
	p := duePlan(s)
	p.image.Prepared = false
	d.refreshBase(p, "", &out)
	p = duePlan(s)
	p.refreshAfter = 100 * time.Hour
	d.refreshBase(p, "", &out)
	if *reqPath != "" || out.Len() != 0 {
		t.Errorf("started %q, printed %q", *reqPath, out.String())
	}
}
