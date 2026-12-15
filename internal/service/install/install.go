// Package install is the service's install and uninstall commands: the
// flow, over the System a Windows machine implements, so that the order,
// what a refusal removes and the lines printed are tested on any system.
package install

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

const (
	// DirName is the directory under Program Files the service is copied to.
	DirName = "BuildWarden"
	// FileName is the copy's name there.
	FileName = "warden-hyperv-service.exe"
	// DisplayName is the service's name in the Services console.
	DisplayName = "BuildWarden Hyper-V network service"
	// Wait is how long install waits for the service to answer, and
	// uninstall for its process to exit.
	Wait = 30 * time.Second
)

// The fixes of install's and uninstall's failures.
const (
	elevateFix   = "open a terminal with Run as administrator and run it again"
	reinstallFix = "run warden-hyperv-service.exe uninstall, then install"
	markedFix    = "close the Services console and any tool that has the service open, " +
		"then install again; a restart clears it"
	writableFix = "give write access to that directory to administrators only, or " +
		"remove it, then install again"
	startFix = "see the Application event log, source " + protocol.ServiceName +
		"; then uninstall and install"
	stopFix = "end the process " + FileName + " from an elevated shell, then " +
		"uninstall again"
)

// natNote is uninstall's last line: it touches no switch and no NAT.
const natNote = "Networks are left as they are. To remove the service's NAT: " +
	"Remove-NetNat -Name " + protocol.ServiceNAT + "; then Remove-VMSwitch -Name " +
	protocol.ServiceNAT

// State is what the service control manager holds for the service's name.
type State int

// The states of a registration.
const (
	Absent State = iota
	Registered
	MarkedForDeletion
)

// The answers of Await, in the order install checks them.
var (
	// ErrNotRunning: the service control manager does not say Running.
	ErrNotRunning = errors.New("the service did not reach Running")
	// ErrPipeHeld: the pipe's server is not the service's process.
	ErrPipeHeld = errors.New("the pipe name is held by another process")
	// ErrNoAnswer: a ping was not answered at protocol 3.
	ErrNoAnswer = errors.New("the service does not answer at protocol 3")
)

// System is what install and uninstall do to a machine.
type System interface {
	// Elevated reports whether the process holds an elevated token.
	Elevated() bool
	// Registration reads the service's registration and its image path.
	Registration() (State, string, error)
	// ProgramFiles is the Program Files directory, asked of Windows.
	ProgramFiles() (string, error)
	// Join joins a directory and a name as the system does.
	Join(dir, name string) string
	// MakeDir creates dir when it is absent and says whether it did.
	MakeDir(dir string) (created bool, err error)
	// CopySelf copies the running image, read through a handle that
	// denies writers, to path, and returns the SHA-256 of what it read and
	// of the copy read back. It removes what is at path and creates the
	// copy as a new file: it writes through no link and into no file that
	// was already there.
	CopySelf(path string) (source, copied string, err error)
	// Exposure reads back path's owner and DACL and returns what is wrong
	// with it, "" when only LocalSystem, Administrators and
	// TrustedInstaller can write, delete or change it and it is no link.
	Exposure(path string) (string, error)
	// Digests returns the SHA-256 of the running image and of the file at
	// path, each read through a handle that denies writers, path's through
	// no link.
	Digests(path string) (self, there string, err error)
	// Exists reports whether path is there.
	Exists(path string) (bool, error)
	// RemoveFile removes a file; an absent one is no error.
	RemoveFile(path string) error
	// RemoveDirIfEmpty removes dir and reports whether it was empty; a
	// directory that holds anything is left, and that is no error.
	RemoveDirIfEmpty(dir string) (empty bool, err error)
	// AddEventSource and RemoveEventSource register and remove the
	// service's source in the Application event log; EventSource reads it.
	AddEventSource() error
	RemoveEventSource() error
	EventSource() (bool, error)
	// Register registers image as the service: LocalSystem, automatic
	// start, and Command(image) as its command.
	Register(image string) error
	// Stopped reports whether the service control manager says the
	// registered service is Stopped.
	Stopped() (bool, error)
	// Start starts the registered service.
	Start() error
	// Await waits up to Wait for the service to say Running, for the
	// pipe's server to be its process, and for a ping to answer at
	// protocol 3. Its error wraps the one of the three that failed.
	Await() error
	// Stop stops the service and waits up to Wait for its process to
	// exit, not only for the stopped state.
	Stop() (exited bool, err error)
	// Unregister deletes the service's registration.
	Unregister() error
}

func fail(fix, format string, args ...any) error {
	return protocol.Errorf("", fix, format, args...)
}

// Command is the command a service registered to run image is started
// with: the image path quoted, followed by run.
func Command(image string) string { return `"` + image + `" run` }

// Install copies the running image under Program Files, checks the
// directory before it writes there and the directory and the copy by
// reading them back, registers the copy and
// starts it, stopping at the first failure. It reports success only when
// the service runs, serves its pipe and answers a ping. A service already
// registered is never replaced: see already.
func Install(sys System, out io.Writer) error {
	state, image, err := installable(sys)
	if err != nil {
		return err
	}
	if state == Registered {
		return already(sys, image, out)
	}
	file, digest, err := place(sys)
	if err != nil {
		return err
	}
	if err := sys.AddEventSource(); err != nil {
		return fail(reinstallFix, "register the event source: %v", err)
	}
	if err := sys.Register(file); err != nil {
		return fail(reinstallFix, "register %s: %v", protocol.ServiceName, err)
	}
	if err := sys.Start(); err != nil {
		return fail(startFix, "%s did not reach Running: %v; registered: %s",
			protocol.ServiceName, err, file)
	}
	if err := sys.Await(); err != nil {
		return awaitFailure(err, file)
	}
	fmt.Fprintf(out, "Installed %s (LocalSystem, automatic start).\n", protocol.ServiceName)
	fmt.Fprintf(out, "  file: %s\n  sha256: %s\n", file, digest)
	fmt.Fprintf(out, "  pipe: %s (protocol %d)\n", protocol.PipeName, protocol.Version)
	return nil
}

// installable refuses an install that cannot start, a shell that is not
// elevated and a service marked for deletion, and returns the
// registration it read.
func installable(sys System) (State, string, error) {
	if !sys.Elevated() {
		return Absent, "", fail(elevateFix, "install needs an elevated shell")
	}
	state, image, err := sys.Registration()
	switch {
	case err != nil:
		return Absent, "", fail("", "read the registration of %s: %v",
			protocol.ServiceName, err)
	case state == MarkedForDeletion:
		return Absent, "", fail(markedFix, "%s is marked for deletion",
			protocol.ServiceName)
	}
	return state, image, nil
}

// already is install over a registered service. It succeeds when the
// service is registered to run install's copy, the copy's contents equal
// the running file's, the directory and the copy pass the checks a new
// copy passes, and the service answers as after an install, which it is
// started for when it is stopped. Anything else is refused, and nothing is
// changed but that start.
func already(sys System, image string, out io.Writer) error {
	dir, file, err := paths(sys)
	if err != nil {
		return err
	}
	if !strings.EqualFold(image, Command(file)) {
		return fail(reinstallFix, "%s is already installed (%s)",
			protocol.ServiceName, image)
	}
	self, there, err := sys.Digests(file)
	if err != nil {
		return fail(reinstallFix, "%s is already installed (%s), "+
			"and its file cannot be read: %v", protocol.ServiceName, image, err)
	}
	if self != there {
		return fail(reinstallFix, "%s is already installed (%s), with another file: "+
			"its sha256 is %s, this file's %s",
			protocol.ServiceName, image, there, self)
	}
	for _, path := range []string{dir, file} {
		if err := closed(sys, path); err != nil {
			return err
		}
	}
	stopped, err := sys.Stopped()
	if err != nil {
		return fail(startFix, "read the state of %s: %v", protocol.ServiceName, err)
	}
	if stopped {
		if err := sys.Start(); err != nil {
			return fail(startFix, "%s did not reach Running: %v; registered: %s",
				protocol.ServiceName, err, file)
		}
	}
	if err := sys.Await(); err != nil {
		return awaitFailure(err, file)
	}
	how := "it runs"
	if stopped {
		how = "it was stopped and is started"
	}
	fmt.Fprintf(out, "%s is already installed from this file; %s.\n",
		protocol.ServiceName, how)
	fmt.Fprintf(out, "  file: %s\n  sha256: %s\n", file, there)
	fmt.Fprintf(out, "  pipe: %s (protocol %d)\n", protocol.PipeName, protocol.Version)
	return nil
}

// paths is the directory the service is copied to and the copy's path.
func paths(sys System) (dir, file string, err error) {
	root, err := sys.ProgramFiles()
	if err != nil {
		return "", "", fail("", "ask Windows for the Program Files directory: %v", err)
	}
	dir = sys.Join(root, DirName)
	return dir, sys.Join(dir, FileName), nil
}

// place copies the running image into its directory. It reads the
// directory back before it writes anything into it, and the directory and
// the copy once the copy is there. On a refusal it removes its copy, when
// it made one, and the directory if it created it, and changes no ACL.
func place(sys System) (file, digest string, err error) {
	dir, file, err := paths(sys)
	if err != nil {
		return "", "", err
	}
	created, err := sys.MakeDir(dir)
	if err != nil {
		return "", "", fail("", "create %s: %v", dir, err)
	}
	if err = closed(sys, dir); err == nil {
		if digest, err = copyAndCheck(sys, dir, file); err == nil {
			return file, digest, nil
		}
		_ = sys.RemoveFile(file)
	}
	if created {
		_, _ = sys.RemoveDirIfEmpty(dir)
	}
	return "", "", err
}

// closed refuses a path that someone other than LocalSystem,
// Administrators and TrustedInstaller can change, or that is a link.
func closed(sys System, path string) error {
	exposure, err := sys.Exposure(path)
	if err != nil {
		return fail("", "read the owner and access of %s: %v", path, err)
	}
	if exposure != "" {
		return fail(writableFix, "%s %s", path, exposure)
	}
	return nil
}

// copyAndCheck writes the copy into dir, which closed has passed, and
// reads the directory and the copy back.
func copyAndCheck(sys System, dir, file string) (string, error) {
	source, copied, err := sys.CopySelf(file)
	if err != nil {
		return "", fail("", "copy the service to %s: %v", file, err)
	}
	if source != copied {
		return "", fail("run install again", "the copy does not match the running file")
	}
	for _, path := range []string{dir, file} {
		if err := closed(sys, path); err != nil {
			return "", err
		}
	}
	return copied, nil
}

// awaitFailure says which of install's three last checks failed, and what
// is registered.
func awaitFailure(err error, file string) error {
	why := err.Error()
	for _, known := range []error{ErrNotRunning, ErrPipeHeld, ErrNoAnswer} {
		why = strings.TrimPrefix(why, known.Error()+": ")
	}
	switch {
	case errors.Is(err, ErrPipeHeld):
		return fail(startFix, "%v; registered: %s", ErrPipeHeld, file)
	case errors.Is(err, ErrNoAnswer):
		return fail(startFix, "%s does not answer at protocol %d: %s; registered: %s",
			protocol.ServiceName, protocol.Version, why, file)
	}
	return fail(startFix, "%s did not reach Running: %s; registered: %s",
		protocol.ServiceName, why, file)
}

// Uninstall stops the service, waits for its process to exit, removes the
// registration, the event source, the copy and the directory when that is
// then empty, reads each again and prints one line for each. A service
// that is not registered is no failure: what is still there of it is
// removed. It touches no switch and no NAT.
func Uninstall(sys System, out io.Writer) error {
	if !sys.Elevated() {
		return fail(elevateFix, "uninstall needs an elevated shell")
	}
	state, _, err := sys.Registration()
	if err != nil {
		return fail("", "read the registration of %s: %v", protocol.ServiceName, err)
	}
	dir, file, err := paths(sys)
	if err != nil {
		return err
	}
	u := &uninstall{sys: sys, out: out, registered: state != Absent}
	if !u.registered {
		fmt.Fprintf(out, "%s is not installed.\n", protocol.ServiceName)
	} else if err := stop(sys, state); err != nil {
		return err
	}
	u.service()
	u.eventSource()
	u.file(file)
	u.directory(dir)
	fmt.Fprintln(out, natNote)
	if len(u.left) > 0 {
		return fail(strings.Join(u.fixes, "; "), "uninstall left %s",
			strings.Join(u.left, ", "))
	}
	return nil
}

// stop stops the service, waits for its process and deletes the
// registration. A process that has not exited ends the uninstall with
// nothing more removed.
func stop(sys System, state State) error {
	exited, err := sys.Stop()
	if err != nil {
		return fail(stopFix, "stop %s: %v; nothing was removed",
			protocol.ServiceName, err)
	}
	if !exited {
		return fail(stopFix, "%s did not stop in %g s; nothing was removed",
			protocol.ServiceName, Wait.Seconds())
	}
	if state == Registered {
		_ = sys.Unregister() // the read that follows is what is believed
	}
	return nil
}

// uninstall removes each thing install put there, reads it again and
// prints its line. With no registration it prints a line only for what was
// still there.
type uninstall struct {
	sys        System
	out        io.Writer
	registered bool
	left       []string
	fixes      []string
}

// line prints one thing's line and keeps what remains, with its fix.
func (u *uninstall) line(what, state, fix string) {
	fmt.Fprintf(u.out, "%s: %s\n", what, state)
	if strings.HasPrefix(state, "remains") {
		u.left = append(u.left, "the "+what)
		u.fixes = append(u.fixes, fix)
	}
}

func (u *uninstall) service() {
	if !u.registered {
		return
	}
	state := "removed"
	if now, _, err := u.sys.Registration(); err != nil {
		state = "remains: " + err.Error()
	} else if now != Absent {
		state = "remains: it is marked for deletion"
	}
	u.line("service", state, "close the Services console and any tool that has the "+
		"service open; a restart clears it")
}

func (u *uninstall) eventSource() {
	had, _ := u.sys.EventSource()
	_ = u.sys.RemoveEventSource() // the read that follows is what is believed
	state := gone(u.sys.EventSource())
	if u.registered || had {
		u.line("event source", state, "from an elevated shell, remove the registry key "+
			`HKLM\SYSTEM\CurrentControlSet\Services\EventLog\Application\`+
			protocol.ServiceName)
	}
}

func (u *uninstall) file(file string) {
	had, _ := u.sys.Exists(file)
	state := goneOr(u.sys.RemoveFile(file), u.sys, file)
	if u.registered || had {
		u.line("file", state, "delete "+file+" from an elevated shell")
	}
}

func (u *uninstall) directory(dir string) {
	if had, _ := u.sys.Exists(dir); !had {
		if u.registered {
			u.line("directory", "removed", "")
		}
		return
	}
	empty, err := u.sys.RemoveDirIfEmpty(dir)
	state := goneOr(err, u.sys, dir)
	if err == nil && !empty {
		state = "left: not empty"
	}
	u.line("directory", state, "remove "+dir+" from an elevated shell")
}

// gone is the state of a thing read again after its removal.
func gone(there bool, err error) string {
	switch {
	case err != nil:
		return "remains: " + err.Error()
	case there:
		return "remains: it is still there"
	}
	return "removed"
}

// goneOr is gone for a path, with the removal's own error as the reason.
func goneOr(removeErr error, sys System, path string) string {
	there, err := sys.Exists(path)
	if there && err == nil && removeErr != nil {
		return "remains: " + removeErr.Error()
	}
	return gone(there, err)
}
