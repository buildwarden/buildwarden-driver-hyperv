package hyperv

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// TestVMScriptHostChannels: no VM is given a COM port wired to the host; a
// build VM's creation disables every integration service, and a prepare
// VM's, which reports its progress over Key-Value Pair Exchange, does not.
func TestVMScriptHostChannels(t *testing.T) {
	for _, off := range []bool{true, false} {
		script, _, err := vmScript(VMSpec{Name: "v", VHDXPath: `C:\d.vhdx`,
			SeedISO: `C:\s.iso`, NoIntegrationServices: off})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(script, "Set-VMComPort") {
			t.Errorf("a VM's creation wires a COM port:\n%s", script)
		}
		disabled := strings.Contains(script,
			"Get-VMIntegrationService -VMName $name | Disable-VMIntegrationService")
		if disabled != off {
			t.Errorf("NoIntegrationServices %v: disabled %v:\n%s", off, disabled, script)
		}
	}
}

// TestParseHostChannels: the read-back names each service that is on and
// each COM port with a host path, and nothing else.
func TestParseHostChannels(t *testing.T) {
	out := "SERVICE=Guest Service Interface|False\nSERVICE=Heartbeat|True\n" +
		"SERVICE=Key-Value Pair Exchange|False\nCOM=COM 1|\nCOM=COM 2|\\\\.\\pipe\\x\nDONE\n"
	h := parseHostChannels(out)
	if strings.Join(h.Services, ",") != "Heartbeat" ||
		strings.Join(h.COMPorts, ",") != `COM 2 -> \\.\pipe\x` {
		t.Errorf("read %+v", h)
	}
	if h := parseHostChannels("SERVICE=Heartbeat|False\nCOM=COM 1|\nDONE\n"); len(h.Services) != 0 ||
		len(h.COMPorts) != 0 {
		t.Errorf("a VM with nothing on reads %+v", h)
	}
}

// quietStderr points os.Stderr at a file for the test and returns what was
// written there once fn returns.
func quietStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = f
	fn()
	os.Stderr = saved
	_, _ = f.Seek(0, io.SeekStart)
	b, _ := io.ReadAll(f)
	_ = f.Close()
	return string(b)
}

// TestRunBuildVMChannels: the build VM is created with no COM port and no
// integration service, run prints no COM1 line, and a read-back with a
// service on refuses the start.
func TestRunBuildVMChannels(t *testing.T) {
	ctx := context.Background()
	t.Run("off", func(t *testing.T) {
		d, _, prov, start := runDriver(t)
		var err error
		stderr := quietStderr(t, func() { _, err = d.Run(ctx, start, &fakeHost{}) })
		if err != nil {
			t.Fatal(err)
		}
		if len(prov.vms) != 1 || !prov.vms[0].NoIntegrationServices {
			t.Errorf("the build VM was created as %+v", prov.vms)
		}
		if strings.Contains(stderr, "COM1") {
			t.Errorf("run printed a COM1 line: %s", stderr)
		}
	})
	t.Run("a service on", func(t *testing.T) {
		d, _, prov, start := runDriver(t)
		prov.channels = HostChannels{Services: []string{"Key-Value Pair Exchange"}}
		_, err := d.Run(ctx, start, &fakeHost{})
		msg, fix := fixable(t, err)
		if !strings.Contains(msg, "the build VM warden-build-"+testID+" reads back with "+
			"the integration services Key-Value Pair Exchange on and the COM ports "+
			"none wired to the host; it was not started") ||
			!strings.Contains(fix, "defect") {
			t.Errorf("%s / %s", msg, fix)
		}
		if prov.start.Load() != 0 {
			t.Error("the build VM was started")
		}
	})
}

// TestRunFoundSwitch: a switch the service found rather than created is
// refused before any VM, and the teardown asks for the switch as for any
// build.
func TestRunFoundSwitch(t *testing.T) {
	d, _, prov, start := runDriver(t)
	d.link = &fakeService{answer: func(req protocol.Request) protocol.Response {
		resp := answering(req)
		if resp.Network != nil {
			resp.Network.BuildSwitchCreated = false
		}
		return resp
	}}
	_, err := d.Run(context.Background(), start, &fakeHost{})
	msg, fix := fixable(t, err)
	if msg != "the switch warden-"+testID+" was on the host before this build asked "+
		"for its network; a build uses only a switch made for it, and nothing of it "+
		"was started" || fix != "remove that switch once nothing uses it "+
		"(warden-hyperv-service.exe request teardown_network --build-id "+testID+
		"), then build again" {
		t.Errorf("%s / %s", msg, fix)
	}
	if prov.createRelay.Load() != 0 || len(prov.vms) != 0 {
		t.Errorf("relay VMs %d, VMs %d", prov.createRelay.Load(), len(prov.vms))
	}
	if ops := strings.Join(serviceOf(d).ops(), ","); ops !=
		"ping,ensure_network,teardown_network" {
		t.Errorf("asked %s", ops)
	}
}

// TestChainRefusal: the verdicts on recorded chains.
func TestChainRefusal(t *testing.T) {
	local := func(root string) bool { return !strings.EqualFold(root, `Z:\`) }
	const img = `C:\images\guest.vhdx`
	for name, c := range map[string]struct {
		chain []string
		want  string
	}{
		"a clean local chain": {[]string{img, `C:\images\base.vhdx`,
			`D:\cache\warden-hyperv-notes\x.vhdx`}, ""},
		"a UNC parent": {[]string{img, `\\server\share\base.vhdx`},
			`has \\server\share\base.vhdx in its chain, which is not on a local volume`},
		"a long UNC parent": {[]string{img, `\\?\UNC\server\share\base.vhdx`},
			"which is not on a local volume"},
		"a device":       {[]string{img, `\\.\PhysicalDrive1`}, "which is not on a local volume"},
		"a mapped drive": {[]string{img, `Z:\base.vhdx`}, "which is not on a local volume"},
		"a running build's overlay": {[]string{
			`C:\Users\a\AppData\Local\Temp\warden-hyperv-0a1b2c3d-123\build.vhdx`},
			"which is in the work directory of hyperv build 0a1b2c3d"},
		"a kept build's overlay as a parent": {[]string{img,
			`E:\tmp\WARDEN-HYPERV-9z8y7x6w-77\build.vhdx`, `C:\images\base.vhdx`},
			"which is in the work directory of hyperv build 9z8y7x6w"},
	} {
		err := chainRefusal(img, c.chain, c.chain, local)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		msg, fix := fixable(t, err)
		if !strings.Contains(msg, c.want) || fix != imageChainFix {
			t.Errorf("%s: %s / %s", name, msg, fix)
		}
	}
	// The resolved location decides: a link to a work directory is refused.
	err := chainRefusal(img, []string{img}, []string{
		`\\?\C:\Temp\warden-hyperv-0a1b2c3d-1\build.vhdx`}, local)
	if msg, _ := fixable(t, err); !strings.Contains(msg, `has C:\images\guest.vhdx in its chain`) {
		t.Errorf("a link resolved: %s", msg)
	}
}

// TestPreflightImageChain: the probe reads an --image's chain and refuses a
// kept build's overlay in it before anything exists.
func TestPreflightImageChain(t *testing.T) {
	d, _, start := readyDriver(t)
	prov := &fakeProv{}
	d.prov = prov
	start.Image = filepath.Join(t.TempDir(), "guest.vhdx")
	if err := os.WriteFile(start.Image, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Hyper-V names the disks of the chain as a Windows host does.
	prov.chains = map[string][]string{start.Image: {`C:\images\guest.vhdx`}}
	if err := d.Preflight(context.Background(), start); err != nil {
		t.Fatalf("a clean chain: %v", err)
	}
	prov.chains = map[string][]string{start.Image: {`C:\images\guest.vhdx`,
		`C:\Temp\warden-hyperv-9z8y7x6w-5\build.vhdx`}}
	err := d.Preflight(context.Background(), start)
	if msg, _ := fixable(t, err); !strings.Contains(msg,
		"which is in the work directory of hyperv build 9z8y7x6w") {
		t.Errorf("a kept build's overlay: %s", msg)
	}
	if ops := strings.Join(serviceOf(d).ops(), ","); strings.Contains(ops, "ensure") {
		t.Errorf("the probe asked %s", ops)
	}
}
