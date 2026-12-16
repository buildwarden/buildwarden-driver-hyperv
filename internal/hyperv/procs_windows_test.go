package hyperv

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestEndProcess runs the real process code against a child this test
// starts: a process is ended only when its ID, creation time and image all
// match, and one that has exited is gone even while a handle to it is open.
func TestEndProcess(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "ping", "-n", "120", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|
		windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // a process ID
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	p, err := identity(h, pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Created == "" || p.Created == "0" || p.Image == "" {
		t.Fatalf("identity = %+v", p)
	}
	running := func() bool {
		ev, _ := windows.WaitForSingleObject(h, 0)
		return ev != windows.WAIT_OBJECT_0
	}

	other := p
	other.Created = "1"
	if ended, err := endProcess(other, time.Second); ended || err != nil || !running() {
		t.Fatalf("another creation time: ended %v, err %v, running %v", ended, err,
			running())
	}
	other = p
	other.Image += ".other"
	if ended, err := endProcess(other, time.Second); ended || err != nil || !running() {
		t.Fatalf("another image: ended %v, err %v, running %v", ended, err, running())
	}

	if ended, err := endProcess(p, killWait); !ended || err != nil || running() {
		t.Fatalf("a match: ended %v, err %v, running %v", ended, err, running())
	}
	// The handle h is still open, so the system still knows the ID.
	if ended, err := endProcess(p, time.Second); ended || err != nil {
		t.Fatalf("an exited process: ended %v, err %v", ended, err)
	}

	self, err := selfProcess()
	if err != nil || self.PID == 0 || self.Created == "" || self.Image == "" {
		t.Fatalf("self = %+v, %v", self, err)
	}
}
