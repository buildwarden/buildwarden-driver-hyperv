//go:build windows

package install

import (
	"bytes"
	"os"
	"os/exec"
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
	needElevation(t)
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

// needElevation skips a test that makes links or sets owners when the
// process is not elevated. CI runs elevated, so there it fails instead: a
// green run means these tests ran.
func needElevation(t *testing.T) {
	t.Helper()
	if (Windows{}).Elevated() {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatal("CI runs this test elevated, and this process is not")
	}
	t.Skip("making a link and setting an owner need an elevated process")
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

// install's copy is a new file: a file already at its path is replaced,
// and a link there is removed, with what it points to left as it was.
func TestCopySelfWritesThroughNoLink(t *testing.T) {
	t.Parallel()
	needElevation(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	const kept = "what the link points to"
	target := filepath.Join(base, "target")
	if err := os.WriteFile(target, []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}

	check := func(t *testing.T, path string) {
		t.Helper()
		source, copied, err := Windows{}.CopySelf(path)
		if err != nil || source != copied || source != sum(image) {
			t.Fatalf("CopySelf: %q %q %v", source, copied, err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("the copy is not a file of its own: %v %v", info, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, image) {
			t.Errorf("the copy is not the running image: %v", err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != kept {
			t.Errorf("what was beside the copy was changed: %q %v", got, err)
		}
	}

	t.Run("nothing there", func(t *testing.T) {
		check(t, filepath.Join(base, "new.exe"))
	})
	t.Run("a file there", func(t *testing.T) {
		path := filepath.Join(base, "old.exe")
		if err := os.WriteFile(path, []byte("an older copy"), 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, path)
	})
	t.Run("a link there", func(t *testing.T) {
		path := filepath.Join(base, "link.exe")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		check(t, path)
	})
	t.Run("a link to nothing there", func(t *testing.T) {
		path := filepath.Join(base, "dangling.exe")
		missing := filepath.Join(base, "missing")
		if err := os.Symlink(missing, path); err != nil {
			t.Fatal(err)
		}
		check(t, path)
		if _, err := os.Lstat(missing); err == nil {
			t.Error("the copy was written where the link pointed")
		}
	})
}

// The creation of the copy does not follow a link that is at its path: it
// fails, and what the link points to is left as it was.
func TestOpenFileCreatesNoFileThroughALink(t *testing.T) {
	t.Parallel()
	needElevation(t)
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.WriteFile(target, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{
		"link": target, "dangling": filepath.Join(base, "missing"),
	} {
		path := filepath.Join(base, name)
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
		file, err := openFile(path, windows.GENERIC_WRITE, windows.CREATE_NEW, noLink)
		if err == nil {
			_ = file.Close()
			t.Errorf("a file was created through the %s", name)
		}
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "kept" {
		t.Errorf("what the link points to was changed: %q %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(base, "missing")); err == nil {
		t.Error("a file was created where the dangling link pointed")
	}
}

// copyThroughLinkEnv names, for the test binary started again by
// TestCopySelfStartedThroughALink, the path it copies itself to.
const copyThroughLinkEnv = "BWHVS_TEST_COPY_SELF_TO"

// install started through a link to the service's file copies the file's
// bytes, not the link's: the image is read where the link leads. The test
// binary is started again through a link to itself and copies itself.
func TestCopySelfStartedThroughALink(t *testing.T) {
	if to := os.Getenv(copyThroughLinkEnv); to != "" {
		source, copied, err := Windows{}.CopySelf(to)
		if err != nil || source != copied {
			t.Fatalf("CopySelf: %q %q %v", source, copied, err)
		}
		return
	}
	t.Parallel()
	needElevation(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	link := filepath.Join(base, "link.exe")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}

	t.Run("the image read through a link", func(t *testing.T) {
		path := filepath.Join(base, "read.exe")
		source, copied, err := copyImage(link, path)
		if err != nil || source != copied || source != sum(image) {
			t.Fatalf("copyImage: %q %q, the image is %q: %v", source, copied, sum(image), err)
		}
	})
	t.Run("the process started through a link", func(t *testing.T) {
		path := filepath.Join(base, "started.exe")
		again := exec.Command(link, "-test.run=^TestCopySelfStartedThroughALink$")
		again.Env = append(os.Environ(), copyThroughLinkEnv+"="+path)
		if out, err := again.CombinedOutput(); err != nil {
			t.Fatalf("the copy started through the link: %v\n%s", err, out)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, image) {
			t.Fatalf("the copy has %d bytes, the image %d: %v", len(got), len(image), err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			t.Errorf("the copy is not a file of its own: %v %v", info, err)
		}
	})
}

// install over a registered service compares the running image with the
// file at install's path: a copy of the image is equal, another file is
// not, and a link to the image is read as the link, never where it leads.
func TestDigests(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	same := filepath.Join(base, "same.exe")
	other := filepath.Join(base, "other.exe")
	for path, data := range map[string][]byte{same: image, other: []byte("another file")} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if self, there, err := (Windows{}).Digests(same); err != nil || self != there ||
		self != sum(image) {
		t.Errorf("a copy: %q %q %v", self, there, err)
	}
	if self, there, err := (Windows{}).Digests(other); err != nil || self == there {
		t.Errorf("another file: %q %q %v", self, there, err)
	}
	if _, _, err := (Windows{}).Digests(filepath.Join(base, "absent.exe")); err == nil {
		t.Error("an absent file was read")
	}
	link := filepath.Join(base, "link.exe")
	if err := os.Symlink(exe, link); err != nil {
		t.Skipf("no symbolic link: %v", err)
	}
	if self, there, err := (Windows{}).Digests(link); err == nil && self == there {
		t.Error("a link to the image was read where it leads")
	}
}
