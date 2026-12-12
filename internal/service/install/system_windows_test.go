//go:build windows

package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// install's check of a directory: one that a non-administrator can write
// and one that is a link are refused; one that only administrators can
// write passes.
func TestExposure(t *testing.T) {
	t.Parallel()
	sys := Windows{}
	if !sys.Elevated() {
		t.Skip("setting a directory's owner and DACL needs an elevated process")
	}
	base, err := os.MkdirTemp("", "bwhvs-exposure-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	everyone, err := windows.SecurityDescriptorFromString(
		"O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	setDescriptor(t, open, everyone)
	if got, err := sys.Exposure(open); err != nil ||
		!strings.HasPrefix(got, "can be written by ") {
		t.Errorf("a directory everyone can write: %q %v", got, err)
	}

	closed := filepath.Join(base, "closed")
	if err := os.Mkdir(closed, 0o755); err != nil {
		t.Fatal(err)
	}
	admins, err := windows.SecurityDescriptorFromString(
		"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICIIO;GA;;;CO)")
	if err != nil {
		t.Fatal(err)
	}
	setDescriptor(t, closed, admins)
	if got, err := sys.Exposure(closed); err != nil || got != "" {
		t.Errorf("a directory only administrators can write: %q %v", got, err)
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(closed, link); err != nil {
		t.Fatal(err)
	}
	if got, err := sys.Exposure(link); err != nil || got != "is a link" {
		t.Errorf("a link: %q %v", got, err)
	}
}

func setDescriptor(t *testing.T, path string, sd *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|
			windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
	if err != nil {
		t.Fatal(err)
	}
}
