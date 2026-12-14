//go:build windows

package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

var pipeSeq atomic.Int32

// testPipe is a pipe name of this test process alone, so that a test never
// takes the name of a service installed on the machine.
func testPipe() string {
	return fmt.Sprintf(`%s-test-%d-%d`, protocol.PipeName, os.Getpid(), pipeSeq.Add(1))
}

// self is a target whose service is this test process.
func self(pipe string) client.Target {
	return client.Target{Pipe: pipe, ServicePID: func() (uint32, error) {
		return uint32(os.Getpid()), nil
	}}
}

// testListen listens on pipe with the service's descriptor and one entry
// more, full control for the user the test runs as: the service's
// descriptor lets LocalSystem alone create the instances a listener
// accepts on, and a test is not LocalSystem.
func testListen(t *testing.T, pipe string) net.Listener {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	l, err := listen(pipe, PipeSDDL+"(A;;GA;;;"+user.User.Sid.String()+")")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// serveOn runs a server on a pipe of the test's own.
func serveOn(t *testing.T) (client.Target, *fakeHost) {
	t.Helper()
	pipe := testPipe()
	l := testListen(t, pipe)
	host := newFake(t)
	s, _ := newTestServer(host, testLimits())
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l, pipe) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("the server ended with: %v", err)
		}
	})
	return self(pipe), host
}

func handleOf(t *testing.T, conn net.Conn) windows.Handle {
	t.Helper()
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		t.Fatal("the connection has no handle")
	}
	return windows.Handle(file.Fd())
}

// The listener with the service's descriptor serves a request from the
// client package, which dials with exactly the mask the descriptor gives
// the two groups.
func TestPipeServesTheClient(t *testing.T) {
	t.Parallel()
	target, _ := serveOn(t)
	resp, err := target.Do(protocol.Request{Version: protocol.Version, Op: protocol.OpPing})
	if err != nil || !resp.OK || resp.ServiceVersion != "1.2.3-test" {
		t.Fatalf("got %+v %v", resp, err)
	}
	resp, err = target.Do(protocol.Request{Version: protocol.Version,
		Op: protocol.OpEnsureNetwork, BuildID: buildA, HasBuildID: true})
	if err != nil || !resp.OK || resp.Network.BuildSwitch != "warden-"+buildA {
		t.Fatalf("got %+v %v", resp, err)
	}
}

// The request command cannot send these four, so the native round does not
// show them: one raw request for each, over the real pipe.
func TestPipeRawRefusals(t *testing.T) {
	t.Parallel()
	target, host := serveOn(t)
	for want, raw := range map[string]string{
		protocol.CodeRequestTooLarge: strings.Repeat("a", protocol.MaxRequestBytes+1) + "\n",
		protocol.CodeBadRequest:      `{"version":3,"op":"ping","extra":1}` + "\n",
		protocol.CodeVersionMismatch: `{"version":2,"op":"ping"}` + "\n",
		protocol.CodeUnknownOp:       `{"version":3,"op":"run_script"}` + "\n",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, err := target.Dial(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		go func() { _, _ = conn.Write([]byte(raw)) }()
		line, err := protocol.ReadLine(conn, protocol.MaxResponseBytes)
		if err != nil {
			t.Fatalf("%s: read: %v", want, err)
		}
		resp, err := protocol.DecodeResponse(line)
		if err != nil || code(resp) != want {
			t.Errorf("got %s %v, want the code %s", line, err, want)
		}
		_ = conn.Close()
	}
	if len(host.calls) != 0 {
		t.Errorf("the host was called: %v", host.calls)
	}
}

// pipeLocalInformation is FILE_PIPE_LOCAL_INFORMATION.
type pipeLocalInformation struct {
	NamedPipeType          uint32
	NamedPipeConfiguration uint32
	MaximumInstances       uint32
	CurrentInstances       uint32
	InboundQuota           uint32
	ReadDataAvailable      uint32
	OutboundQuota          uint32
	WriteQuotaAvailable    uint32
	NamedPipeState         uint32
	NamedPipeEnd           uint32
}

// The DACL read back holds exactly the three principals, and for the two
// groups the mask, bit by bit, with none of create instance, write DAC and
// write owner; the pipe rejects remote clients.
func TestPipeDescriptor(t *testing.T) {
	t.Parallel()
	target, _ := serveOn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := target.Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	handle := handleOf(t, conn)

	sd, err := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT,
		windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("the pipe has no DACL: %v", err)
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Errorf("the DACL is not protected: %#x %v", control, err)
	}
	masks := map[string]uint32{}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 {
			t.Errorf("entry %d has type %d and flags %#x", i, ace.Header.AceType,
				ace.Header.AceFlags)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		masks[sid.String()] = uint32(ace.Mask)
	}
	const system, admins, hyperv = "S-1-5-18", "S-1-5-32-544", "S-1-5-32-578"
	// The fourth entry is testListen's, for the test's own user.
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := masks[self.User.Sid.String()]; !ok || len(masks) != 4 || dacl.AceCount != 4 {
		t.Fatalf("the DACL holds %v", masks)
	}
	const allAccess = 0x001F01FF
	if m := masks[system]; m != windows.GENERIC_ALL && m&allAccess != allAccess {
		t.Errorf("LocalSystem holds %#x, want full control", m)
	}
	for _, group := range []string{admins, hyperv} {
		m, ok := masks[group]
		if !ok || m != protocol.PipeAccess {
			t.Errorf("%s holds %#x, want %#x", group, m, protocol.PipeAccess)
		}
		const createInstance = 0x4
		if m&(createInstance|windows.WRITE_DAC|windows.WRITE_OWNER) != 0 {
			t.Errorf("%s may create an instance or change the descriptor: %#x", group, m)
		}
	}

	var info pipeLocalInformation
	var status windows.IO_STATUS_BLOCK
	const filePipeLocalInformation = 24
	if err := windows.NtQueryInformationFile(handle, &status,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
		filePipeLocalInformation); err != nil {
		t.Fatal(err)
	}
	if info.NamedPipeType&windows.FILE_PIPE_REJECT_REMOTE_CLIENTS == 0 {
		t.Errorf("the pipe's type is %#x, without the reject-remote flag",
			info.NamedPipeType)
	}
}

var impersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").
	NewProc("ImpersonateNamedPipeClient")

// The client offers the anonymous impersonation level: a server that
// impersonates it cannot open the token it got.
func TestClientImpersonationIsAnonymous(t *testing.T) {
	t.Parallel()
	pipe := testPipe()
	l := testListen(t, pipe)
	defer func() { _ = l.Close() }()
	result := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			result <- err
			return
		}
		defer func() { _ = conn.Close() }()
		// A pipe's client can be impersonated once data was read from it.
		if _, err := protocol.ReadLine(conn, protocol.MaxRequestBytes); err != nil {
			result <- err
			return
		}
		file, ok := conn.(interface{ Fd() uintptr })
		if !ok {
			result <- errors.New("the connection has no handle")
			return
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if ok, _, err := impersonateNamedPipeClient.Call(file.Fd()); ok == 0 {
			result <- fmt.Errorf("impersonate the client: %w", err)
			return
		}
		var token windows.Token
		openErr := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY,
			true, &token)
		if openErr == nil {
			_ = token.Close()
		}
		if err := windows.RevertToSelf(); err != nil {
			panic("the test thread could not stop impersonating: " + err.Error())
		}
		if !errors.Is(openErr, windows.ERROR_CANT_OPEN_ANONYMOUS) {
			result <- fmt.Errorf("opening the impersonated token gave %v, want %v",
				openErr, windows.ERROR_CANT_OPEN_ANONYMOUS)
			return
		}
		result <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := self(pipe).Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(`{"version":3,"op":"ping"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Error(err)
	}
}

// With the name already held, the service's listen fails with its named
// error, and a client that expects the service's process refuses before it
// sends anything, since the server is another process.
func TestPipeNameHeld(t *testing.T) {
	t.Parallel()
	pipe := testPipe()
	held, err := winio.ListenPipe(pipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if l, err := Listen(pipe); !errors.Is(err, ErrPipeHeld) {
		if err == nil {
			_ = l.Close()
		}
		t.Errorf("Listen on a held name gave %v, want %v", err, ErrPipeHeld)
	}

	received := make(chan int, 1)
	go func() {
		conn, err := held.Accept()
		if err != nil {
			received <- -1
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var buf [64]byte
		n, _ := conn.Read(buf[:])
		received <- n
	}()
	stranger := client.Target{Pipe: pipe, ServicePID: func() (uint32, error) {
		return uint32(os.Getpid()) + 1, nil
	}}
	_, err = stranger.Do(protocol.Request{Version: protocol.Version, Op: protocol.OpPing})
	var refusal *protocol.Error
	if !errors.Is(err, client.ErrNotTheService) || !errors.As(err, &refusal) ||
		!strings.Contains(refusal.Message, "is not served by "+protocol.ServiceName) {
		t.Errorf("got %v", err)
	}
	if n := <-received; n != 0 {
		t.Errorf("the server received %d bytes from a client that refused it", n)
	}
}

// The host layer's way of running a script, with real PowerShell and the
// fixed environment: a constant script that echoes its variables returns
// each value byte for byte, and the computer's name as Windows gives it to
// every process (the Hyper-V module takes its default -ComputerName from
// COMPUTERNAME). This proves values pass as data; it does not run a Hyper-V
// cmdlet.
func TestPowerShellPassesValuesAsData(t *testing.T) {
	t.Parallel()
	const echo = psHead + `foreach ($name in 'A', 'B', 'C', 'D', 'E', 'PATH', 'COMPUTERNAME') {
    $value = [System.Environment]::GetEnvironmentVariable('BWHVS_' + $name)
    if ($name -eq 'PATH') { $value = $env:PATH }
    if ($name -eq 'COMPUTERNAME') { $value = $env:COMPUTERNAME }
    'V=' + $name + $t + [System.Convert]::ToBase64String($u.GetBytes([string]$value))
}
` + psTail
	sent := map[string]string{
		"A": "warden-k3v9x2ab",
		"B": `it's "quoted" and 'quoted'`,
		"C": "$(Get-Date); `whoami` | & < > ^ %PATH% $env:PATH @{a=1}",
		"D": "'; exit 7; '",
		"E": "ünï©ode ☃ 日本",
	}
	p, err := NewPowerShell()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	lines, err := p.run(ctx, echo, sent)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range values(lines, "V") {
		name, encoded, _ := strings.Cut(v, "\t")
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got[name] = string(raw)
	}
	for name, want := range sent {
		if got[name] != want {
			t.Errorf("BWHVS_%s came back as %q, want %q", name, got[name], want)
		}
	}
	if !strings.EqualFold(got["PATH"], p.system) {
		t.Errorf("the script's PATH is %q, want the system directory %q", got["PATH"],
			p.system)
	}
	if want := os.Getenv("COMPUTERNAME"); want == "" || got["COMPUTERNAME"] != want {
		t.Errorf("the script's COMPUTERNAME is %q, want %q, this process's",
			got["COMPUTERNAME"], want)
	}
}
