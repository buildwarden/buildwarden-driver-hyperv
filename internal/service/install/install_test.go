package install

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

const (
	dir  = `C:\Program Files\BuildWarden`
	file = dir + `\warden-hyperv-service.exe`
)

// fakeSystem is a machine in memory. It records each call that changes it.
type fakeSystem struct {
	notElevated bool
	state       State
	image       string
	paths       map[string]bool   // what exists
	extra       bool              // the directory holds another file
	exposure    map[string]string // path -> what is wrong with it
	// later is what is wrong with a path once the copy is there.
	later map[string]string
	// checks is each path read back, in order, and where the copy came.
	checks    []string
	source    bool // the event source is registered
	copySum   string
	thereSum  string // the SHA-256 of the file at install's path
	readErr   error  // reading the file at install's path fails
	running   bool
	awaitErr  error
	startErr  error
	stopHangs bool
	removeErr map[string]error
	calls     []string
}

func newSystem() *fakeSystem {
	return &fakeSystem{paths: map[string]bool{}, exposure: map[string]string{},
		later:   map[string]string{},
		copySum: "abc123", removeErr: map[string]error{}}
}

// installed is a machine after a successful install.
func installed() *fakeSystem {
	s := newSystem()
	s.state, s.image, s.source, s.running = Registered, Command(file), true, true
	s.paths[dir], s.paths[file], s.thereSum = true, true, "abc123"
	return s
}

func (s *fakeSystem) did(call string) { s.calls = append(s.calls, call) }

func (s *fakeSystem) Elevated() bool                       { return !s.notElevated }
func (s *fakeSystem) Registration() (State, string, error) { return s.state, s.image, nil }
func (s *fakeSystem) ProgramFiles() (string, error)        { return `C:\Program Files`, nil }
func (s *fakeSystem) Join(dir, name string) string         { return dir + `\` + name }
func (s *fakeSystem) Exists(path string) (bool, error)     { return s.paths[path], nil }
func (s *fakeSystem) EventSource() (bool, error)           { return s.source, nil }

func (s *fakeSystem) MakeDir(dir string) (bool, error) {
	if s.paths[dir] {
		return false, nil
	}
	s.did("MakeDir")
	s.paths[dir] = true
	return true, nil
}

func (s *fakeSystem) CopySelf(path string) (string, string, error) {
	s.did("CopySelf")
	s.checks = append(s.checks, "copy")
	s.paths[path], s.thereSum = true, s.copySum
	for path, wrong := range s.later {
		s.exposure[path] = wrong
	}
	return "abc123", s.copySum, nil
}

func (s *fakeSystem) Digests(path string) (string, string, error) {
	if path != file || s.readErr != nil {
		return "", "", fmt.Errorf("read %s: %w", path, s.readErr)
	}
	return "abc123", s.thereSum, nil
}

func (s *fakeSystem) Exposure(path string) (string, error) {
	s.checks = append(s.checks, path)
	return s.exposure[path], nil
}

func (s *fakeSystem) RemoveFile(path string) error {
	s.did("RemoveFile")
	if err := s.removeErr[path]; err != nil {
		return err
	}
	delete(s.paths, path)
	return nil
}

func (s *fakeSystem) RemoveDirIfEmpty(dir string) (bool, error) {
	if s.extra || s.paths[dir+`\`+FileName] {
		return false, nil
	}
	s.did("RemoveDir")
	delete(s.paths, dir)
	return true, nil
}

func (s *fakeSystem) AddEventSource() error    { s.did("AddEventSource"); s.source = true; return nil }
func (s *fakeSystem) RemoveEventSource() error { s.source = false; return nil }

func (s *fakeSystem) Register(image string) error {
	s.did("Register")
	s.state, s.image = Registered, Command(image)
	return nil
}

func (s *fakeSystem) Stopped() (bool, error) { return !s.running, nil }

func (s *fakeSystem) Start() error { s.did("Start"); s.running = s.startErr == nil; return s.startErr }
func (s *fakeSystem) Await() error { s.did("Await"); return s.awaitErr }

func (s *fakeSystem) Stop() (bool, error) {
	s.did("Stop")
	if s.stopHangs {
		return false, nil
	}
	s.running = false
	return true, nil
}

func (s *fakeSystem) Unregister() error { s.did("Unregister"); s.state = Absent; return nil }

func (s *fakeSystem) order() string { return strings.Join(s.calls, " ") }

// refusal is err as the commands print it: its message and its fix.
func refusal(t *testing.T, err error) (message, fix string) {
	t.Helper()
	var e *protocol.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want an error with a fix", err)
	}
	return e.Message, e.Fix
}

func TestInstall(t *testing.T) {
	t.Parallel()
	sys := newSystem()
	var out strings.Builder
	if err := Install(sys, &out); err != nil {
		t.Fatal(err)
	}
	want := "Installed BuildWardenHyperVService (LocalSystem, automatic start).\n" +
		"  file: " + file + "\n  sha256: abc123\n" +
		`  pipe: \\.\pipe\buildwarden-hyperv-service (protocol 3)` + "\n"
	if out.String() != want {
		t.Errorf("printed %q", out.String())
	}
	if got := sys.order(); got != "MakeDir CopySelf AddEventSource Register Start Await" {
		t.Errorf("the order was %s", got)
	}
	if sys.image != `"`+file+`" run` {
		t.Errorf("registered %s", sys.image)
	}
	// The directory is read back before anything is written into it, and
	// the directory and the copy once the copy is there.
	if got := strings.Join(sys.checks, " "); got != dir+" copy "+dir+" "+file {
		t.Errorf("read back: %s", got)
	}
}

func TestInstallRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(s *fakeSystem)
		message string
		fix     string
		order   string
		// left is what must still exist afterwards.
		dirLeft, fileLeft bool
	}{
		{"not elevated", func(s *fakeSystem) { s.notElevated = true },
			"install needs an elevated shell", elevateFix, "", false, false},
		{"already installed", func(s *fakeSystem) { s.state, s.image = Registered, "X" },
			"BuildWardenHyperVService is already installed (X)", reinstallFix, "", false,
			false},
		{"marked for deletion", func(s *fakeSystem) { s.state = MarkedForDeletion },
			"BuildWardenHyperVService is marked for deletion", markedFix, "", false, false},
		{"the copy differs", func(s *fakeSystem) { s.copySum = "other" },
			"the copy does not match the running file", "run install again",
			"MakeDir CopySelf RemoveFile RemoveDir", false, false},
		// Nothing is written into a directory that is refused, and a file
		// already there is not install's copy: it is left.
		{"the directory is writable", func(s *fakeSystem) {
			s.paths[dir], s.paths[file] = true, true
			s.exposure[dir] = `can be written by BUILTIN\Users`
		}, dir + ` can be written by BUILTIN\Users`, writableFix, "", true, true},
		{"the directory is a link", func(s *fakeSystem) {
			s.paths[dir], s.extra = true, true
			s.exposure[dir] = "is a link"
		}, dir + " is a link", writableFix, "", true, false},
		{"the directory it made is writable", func(s *fakeSystem) {
			s.exposure[dir] = `can be written by BUILTIN\Users`
		}, dir + ` can be written by BUILTIN\Users`, writableFix, "MakeDir RemoveDir",
			false, false},
		{"the directory is writable once the copy is there", func(s *fakeSystem) {
			s.paths[dir], s.extra = true, true
			s.later[dir] = `can be written by BUILTIN\Users`
		}, dir + ` can be written by BUILTIN\Users`, writableFix,
			"CopySelf RemoveFile", true, false},
		{"the copy is a link", func(s *fakeSystem) { s.exposure[file] = "is a link" },
			file + " is a link", writableFix, "MakeDir CopySelf RemoveFile RemoveDir",
			false, false},
		{"the service does not start", func(s *fakeSystem) {
			s.startErr = errors.New("error 1053")
		}, "BuildWardenHyperVService did not reach Running: error 1053; registered: " + file,
			startFix, "MakeDir CopySelf AddEventSource Register Start", true, true},
		{"not Running in time", func(s *fakeSystem) {
			s.awaitErr = fmt.Errorf("%w: it is Stopped", ErrNotRunning)
		}, "BuildWardenHyperVService did not reach Running: it is Stopped; registered: " + file,
			startFix, "MakeDir CopySelf AddEventSource Register Start Await", true, true},
		{"the pipe is another's", func(s *fakeSystem) { s.awaitErr = ErrPipeHeld },
			"the pipe name is held by another process; registered: " + file, startFix,
			"MakeDir CopySelf AddEventSource Register Start Await", true, true},
		{"no answer", func(s *fakeSystem) {
			s.awaitErr = fmt.Errorf("%w: it speaks protocol 4", ErrNoAnswer)
		}, "BuildWardenHyperVService does not answer at protocol 3: it speaks protocol 4; " +
			"registered: " + file, startFix,
			"MakeDir CopySelf AddEventSource Register Start Await", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sys := newSystem()
			c.setup(sys)
			var out strings.Builder
			message, fix := refusal(t, Install(sys, &out))
			if message != c.message || fix != c.fix {
				t.Errorf("got %q / %q", message, fix)
			}
			if out.Len() != 0 {
				t.Errorf("a refused install printed %q", out.String())
			}
			if got := sys.order(); got != c.order {
				t.Errorf("the order was %q, want %q", got, c.order)
			}
			if sys.paths[dir] != c.dirLeft || sys.paths[file] != c.fileLeft {
				t.Errorf("left on the machine: %v", sys.paths)
			}
		})
	}
}

// An install over the service registered from the same file changes
// nothing but a stopped service's state, and succeeds once it answers.
func TestInstallAlreadyInstalled(t *testing.T) {
	t.Parallel()
	tail := "  file: " + file + "\n  sha256: abc123\n" +
		`  pipe: \\.\pipe\buildwarden-hyperv-service (protocol 3)` + "\n"
	cases := []struct {
		name  string
		setup func(s *fakeSystem)
		first string
		order string
	}{
		{"running", func(*fakeSystem) {},
			"BuildWardenHyperVService is already installed from this file; it runs.", "Await"},
		{"stopped", func(s *fakeSystem) { s.running = false },
			"BuildWardenHyperVService is already installed from this file; it was stopped " +
				"and is started.", "Start Await"},
		// Windows compares paths without case.
		{"its path in another case", func(s *fakeSystem) { s.image = strings.ToUpper(s.image) },
			"BuildWardenHyperVService is already installed from this file; it runs.", "Await"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sys := installed()
			c.setup(sys)
			var out strings.Builder
			if err := Install(sys, &out); err != nil {
				t.Fatal(err)
			}
			if out.String() != c.first+"\n"+tail {
				t.Errorf("printed %q", out.String())
			}
			if got := sys.order(); got != c.order {
				t.Errorf("the order was %q, want %q", got, c.order)
			}
			if got := strings.Join(sys.checks, " "); got != dir+" "+file {
				t.Errorf("read back: %s", got)
			}
		})
	}
}

// An install over a registered service that is not this file, or does not
// answer, is refused, and removes and replaces nothing.
func TestInstallAlreadyInstalledRefusals(t *testing.T) {
	t.Parallel()
	registered := "BuildWardenHyperVService is already installed (" + Command(file) + ")"
	cases := []struct {
		name    string
		setup   func(s *fakeSystem)
		message string
		fix     string
		order   string
	}{
		{"another path", func(s *fakeSystem) { s.image = `"C:\other\` + FileName + `" run` },
			`BuildWardenHyperVService is already installed ("C:\other\` + FileName +
				`" run)`, reinstallFix, ""},
		{"another file at its path", func(s *fakeSystem) { s.thereSum = "def456" },
			registered + ", with another file: its sha256 is def456, this file's abc123",
			reinstallFix, ""},
		{"its file cannot be read", func(s *fakeSystem) { s.readErr = errors.New("gone") },
			registered + ", and its file cannot be read: read " + file + ": gone",
			reinstallFix, ""},
		{"the directory is writable", func(s *fakeSystem) {
			s.exposure[dir] = `can be written by BUILTIN\Users`
		}, dir + ` can be written by BUILTIN\Users`, writableFix, ""},
		{"the copy is a link", func(s *fakeSystem) { s.exposure[file] = "is a link" },
			file + " is a link", writableFix, ""},
		{"stopped, and does not start", func(s *fakeSystem) {
			s.running, s.startErr = false, errors.New("error 1053")
		}, "BuildWardenHyperVService did not reach Running: error 1053; registered: " + file,
			startFix, "Start"},
		{"running, and does not answer", func(s *fakeSystem) {
			s.awaitErr = fmt.Errorf("%w: it speaks protocol 4", ErrNoAnswer)
		}, "BuildWardenHyperVService does not answer at protocol 3: it speaks protocol 4; " +
			"registered: " + file, startFix, "Await"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sys := installed()
			c.setup(sys)
			image := sys.image
			var out strings.Builder
			message, fix := refusal(t, Install(sys, &out))
			if message != c.message || fix != c.fix {
				t.Errorf("got %q / %q", message, fix)
			}
			if out.Len() != 0 {
				t.Errorf("a refused install printed %q", out.String())
			}
			if got := sys.order(); got != c.order {
				t.Errorf("the order was %q, want %q", got, c.order)
			}
			if sys.state != Registered || sys.image != image || !sys.paths[dir] ||
				!sys.paths[file] || !sys.source {
				t.Errorf("changed: state %d, %s, %v", sys.state, sys.image, sys.paths)
			}
		})
	}
}

func TestUninstall(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(s *fakeSystem)
		start func() *fakeSystem
		lines []string
		order string
	}{
		{"installed", func(*fakeSystem) {}, installed,
			[]string{"service: removed", "event source: removed", "file: removed",
				"directory: removed", natNote},
			"Stop Unregister RemoveFile RemoveDir"},
		{"the directory holds something else", func(s *fakeSystem) { s.extra = true },
			installed,
			[]string{"service: removed", "event source: removed", "file: removed",
				"directory: left: not empty", natNote},
			"Stop Unregister RemoveFile"},
		{"not installed", func(*fakeSystem) {}, newSystem,
			[]string{"BuildWardenHyperVService is not installed.", natNote}, "RemoveFile"},
		{"not installed, with leftovers", func(s *fakeSystem) {
			s.source, s.paths[dir], s.paths[file] = true, true, true
		}, newSystem,
			[]string{"BuildWardenHyperVService is not installed.", "event source: removed",
				"file: removed", "directory: removed", natNote}, "RemoveFile RemoveDir"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sys := c.start()
			c.setup(sys)
			var out strings.Builder
			if err := Uninstall(sys, &out); err != nil {
				t.Fatal(err)
			}
			if got := strings.Split(strings.TrimSpace(out.String()), "\n"); fmt.Sprint(got) !=
				fmt.Sprint(c.lines) {
				t.Errorf("printed %q", got)
			}
			if got := sys.order(); got != c.order {
				t.Errorf("the order was %q", got)
			}
			if sys.state != Absent || sys.source || sys.paths[file] {
				t.Errorf("left: state %d, source %v, %v", sys.state, sys.source, sys.paths)
			}
		})
	}
}

func TestUninstallFailures(t *testing.T) {
	t.Parallel()
	sys := installed()
	sys.notElevated = true
	if message, fix := refusal(t, Uninstall(sys, &strings.Builder{})); fix != elevateFix ||
		message != "uninstall needs an elevated shell" {
		t.Errorf("got %q / %q", message, fix)
	}

	// The process did not exit: nothing more is removed.
	sys = installed()
	sys.stopHangs = true
	var out strings.Builder
	message, fix := refusal(t, Uninstall(sys, &out))
	if message != "BuildWardenHyperVService did not stop in 30 s; nothing was removed" ||
		fix != stopFix {
		t.Errorf("got %q / %q", message, fix)
	}
	if sys.order() != "Stop" || sys.state != Registered || !sys.paths[file] || !sys.source ||
		out.Len() != 0 {
		t.Errorf("something was removed: %s %q", sys.order(), out.String())
	}

	// A file that remains is named with its reason, and fails the command.
	sys = installed()
	sys.removeErr[file] = errors.New("access is denied")
	out.Reset()
	message, fix = refusal(t, Uninstall(sys, &out))
	if message != "uninstall left the file" || !strings.Contains(fix, "delete "+file) {
		t.Errorf("got %q / %q", message, fix)
	}
	if !strings.Contains(out.String(), "file: remains: access is denied\n") ||
		!strings.Contains(out.String(), "directory: left: not empty\n") {
		t.Errorf("printed %q", out.String())
	}
}
