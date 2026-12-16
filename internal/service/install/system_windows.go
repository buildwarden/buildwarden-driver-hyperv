//go:build windows

package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// Windows is the System of this machine.
type Windows struct{}

const (
	servicesKey    = `SYSTEM\CurrentControlSet\Services\`
	eventSourceKey = servicesKey + `EventLog\Application\` + protocol.ServiceName

	// trustedInstaller is the SID of the Windows Modules Installer service,
	// which owns Program Files.
	trustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

	// changeMask is every right that lets its holder write, delete or
	// change a file or a directory, or its access.
	changeMask = 0x2 | // write data, or add a file
		0x4 | // append data, or add a directory
		0x10 | // write extended attributes
		0x40 | // delete a child
		0x100 | // write attributes
		windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL

	aceAllowed         = 0
	aceAllowedCallback = 9
	aceInheritOnly     = 0x8
)

// Elevated implements System.
func (Windows) Elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// open opens the service with the service control manager.
func open() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the service control manager: %w", err)
	}
	s, err := m.OpenService(protocol.ServiceName)
	if err != nil {
		_ = m.Disconnect()
		return nil, nil, err
	}
	return m, s, nil
}

// Registration implements System. A registration Windows has marked for
// deletion still opens; its DeleteFlag says so.
func (Windows) Registration() (State, string, error) {
	m, s, err := open()
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return Absent, "", nil
	}
	if err != nil {
		return Absent, "", err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	image := ""
	if config, err := s.Config(); err == nil {
		image = config.BinaryPathName
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, servicesKey+protocol.ServiceName,
		registry.QUERY_VALUE)
	if err == nil {
		defer func() { _ = key.Close() }()
		if flag, _, err := key.GetIntegerValue("DeleteFlag"); err == nil && flag != 0 {
			return MarkedForDeletion, image, nil
		}
	}
	return Registered, image, nil
}

// ProgramFiles implements System: the known folder, never the environment.
func (Windows) ProgramFiles() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
}

// Join implements System.
func (Windows) Join(dir, name string) string { return filepath.Join(dir, name) }

// MakeDir implements System.
func (Windows) MakeDir(dir string) (bool, error) {
	err := os.Mkdir(dir, 0o755)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return false, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", dir)
	}
	return false, nil
}

func sum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// noLink opens what is at a path itself, never what a link there points
// to.
const noLink = windows.FILE_FLAG_OPEN_REPARSE_POINT

// openFile opens path sharing reading only, with flags: noLink, or 0 to
// open what a link at path points to.
func openFile(path string, access, disposition, flags uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ, nil,
		disposition, windows.FILE_ATTRIBUTE_NORMAL|flags, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// readFile reads path through a handle that shares reading only, so no
// writer can change it meanwhile.
func readFile(path string, flags uint32) ([]byte, error) {
	file, err := openFile(path, windows.GENERIC_READ, windows.OPEN_EXISTING, flags)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}

// CopySelf implements System.
func (Windows) CopySelf(path string) (string, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	return copyImage(exe, path)
}

// copyImage copies the image at exe to path. The image is read where exe
// leads: the service may have been started through a link to its file,
// and the link itself holds no bytes. The copy is created and read back
// through no link.
func copyImage(exe, path string) (source, copied string, err error) {
	data, err := readFile(exe, 0)
	if err != nil {
		return "", "", err
	}
	if err := writeNew(path, data); err != nil {
		return "", "", err
	}
	back, err := readFile(path, noLink)
	if err != nil {
		return "", "", err
	}
	return sum(data), sum(back), nil
}

// writeNew removes what is at path, a link itself and not what it points
// to, and writes data to a file it creates there: the creation fails when
// anything is at path again, so nothing that was already there, and
// nothing a link there names, is written to.
func writeNew(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := openFile(path, windows.GENERIC_WRITE, windows.CREATE_NEW, noLink)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// trusted reports whether sid is LocalSystem, the built-in Administrators
// or TrustedInstaller.
func trusted(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinLocalSystemSid) ||
		sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		sid.String() == trustedInstaller
}

// account names sid for a message.
func account(sid *windows.SID) string {
	name, domain, _, err := sid.LookupAccount("")
	if err != nil {
		return sid.String()
	}
	if domain == "" {
		return name
	}
	return domain + `\` + name
}

// Exposure implements System: path must be no reparse point, its owner
// must be trusted, and every entry of its DACL that applies to it and
// grants a right of changeMask must name a trusted principal.
func (Windows) Exposure(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return "", err
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "is a link", nil
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return "", err
	}
	if !trusted(owner) {
		return "can be written by " + account(owner) + ", its owner", nil
	}
	return daclExposure(sd)
}

// daclExposure is Exposure's reading of the DACL.
func daclExposure(sd *windows.SECURITY_DESCRIPTOR) (string, error) {
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		return "can be written by everyone: it has no access list", nil
	}
	if err != nil {
		return "", err
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return "", err
		}
		kind := ace.Header.AceType
		if (kind != aceAllowed && kind != aceAllowedCallback) ||
			ace.Header.AceFlags&aceInheritOnly != 0 || ace.Mask&changeMask == 0 {
			continue
		}
		if sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)); !trusted(sid) {
			return "can be written by " + account(sid), nil
		}
	}
	return "", nil
}

// Digests implements System. The running image is read where its path
// leads, as CopySelf reads it; the file at path through no link.
func (Windows) Digests(path string) (string, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	self, err := readFile(exe, 0)
	if err != nil {
		return "", "", err
	}
	there, err := readFile(path, noLink)
	if err != nil {
		return "", "", err
	}
	return sum(self), sum(there), nil
}

// Exists implements System.
func (Windows) Exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// RemoveFile implements System.
func (Windows) RemoveFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveDirIfEmpty implements System.
func (Windows) RemoveDirIfEmpty(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	if len(entries) > 0 {
		return false, nil
	}
	return true, os.Remove(dir)
}

// AddEventSource implements System. The source's message file is
// EventCreate.exe under the system directory, whose messages are one
// insertion string each; a source left by an earlier install is replaced.
func (Windows) AddEventSource() error {
	_ = eventlog.Remove(protocol.ServiceName) // absent on a first install
	return eventlog.InstallAsEventCreate(protocol.ServiceName,
		eventlog.Error|eventlog.Warning|eventlog.Info)
}

// RemoveEventSource implements System.
func (Windows) RemoveEventSource() error { return eventlog.Remove(protocol.ServiceName) }

// EventSource implements System.
func (Windows) EventSource() (bool, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, eventSourceKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, key.Close()
}

// Register implements System. No account is named, which is LocalSystem,
// and no recovery action is configured.
func (Windows) Register(image string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service control manager: %w", err)
	}
	defer func() { _ = m.Disconnect() }()
	name, err := windows.UTF16PtrFromString(protocol.ServiceName)
	if err != nil {
		return err
	}
	display, err := windows.UTF16PtrFromString(DisplayName)
	if err != nil {
		return err
	}
	command, err := windows.UTF16PtrFromString(Command(image))
	if err != nil {
		return err
	}
	handle, err := windows.CreateService(m.Handle, name, display, windows.SERVICE_ALL_ACCESS,
		windows.SERVICE_WIN32_OWN_PROCESS, windows.SERVICE_AUTO_START,
		windows.SERVICE_ERROR_NORMAL, command, nil, nil, nil, nil, nil)
	if err != nil {
		return err
	}
	return windows.CloseServiceHandle(handle)
}

// Stopped implements System.
func (Windows) Stopped() (bool, error) {
	m, s, err := open()
	if err != nil {
		return false, err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	status, err := s.Query()
	if err != nil {
		return false, err
	}
	return status.State == svc.Stopped, nil
}

// Start implements System.
func (Windows) Start() error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	return s.Start()
}

// Await implements System.
func (Windows) Await() error {
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	if err := awaitRunning(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrNotRunning, err)
	}
	target := client.Service()
	conn, err := target.Dial(ctx)
	if errors.Is(err, client.ErrNotTheService) {
		return fmt.Errorf("%w: %w", ErrPipeHeld, err)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	resp, err := client.RoundTrip(conn,
		protocol.Request{Version: protocol.Version, Op: protocol.OpPing})
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrNoAnswer, err)
	case resp.Version != protocol.Version:
		return fmt.Errorf("%w: it speaks protocol %d", ErrNoAnswer, resp.Version)
	case !resp.OK:
		return fmt.Errorf("%w: %w", ErrNoAnswer, resp.Error)
	}
	return nil
}

// awaitRunning polls the service's state until it is Running or ctx ends.
func awaitRunning(ctx context.Context) error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	for {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Running {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("after %g s its state is %d",
				Wait.Seconds(), status.State)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Stop implements System: it waits for the process, since the copy cannot
// be removed while its image is still mapped.
func (Windows) Stop() (bool, error) {
	m, s, err := open()
	if err != nil {
		return false, err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	status, err := s.Query()
	if err != nil {
		return false, err
	}
	if status.ProcessId == 0 {
		return true, nil
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, status.ProcessId)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return true, nil // the process exited since the query
	}
	if err != nil {
		return false, fmt.Errorf("open the service's process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	_, _ = s.Control(svc.Stop) //nolint:errcheck // the wait below is what is believed
	event, err := windows.WaitForSingleObject(process, uint32(Wait.Milliseconds()))
	if err != nil {
		return false, err
	}
	return event == windows.WAIT_OBJECT_0, nil
}

// Unregister implements System.
func (Windows) Unregister() error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	defer func() { _ = s.Close() }()
	return s.Delete()
}
