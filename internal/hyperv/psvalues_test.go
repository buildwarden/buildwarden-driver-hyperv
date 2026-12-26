package hyperv

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// valueRunes are quote characters the test values carry, ASCII and
// non-ASCII, one per round of the test.
var valueRunes = []rune{'\'', '\u2018', '\u2019', '\u201A', '\u201B'}

// valueScripts builds every script that reads a value, each value made by
// mark from the name of its place.
func valueScripts(t *testing.T, mark func(string) string) map[string]struct {
	text   string
	values psValues
} {
	t.Helper()
	out := map[string]struct {
		text   string
		values psValues
	}{}
	add := func(name, text string, values psValues) {
		out[name] = struct {
			text   string
			values psValues
		}{text, values}
	}
	relay, relayValues, err := relayVMScript(RelayVMSpec{Name: mark("name"), MemoryMiB: 512, CPUs: 2,
		BootVHDX: mark("boot"), OverlayVHDX: mark("overlay"),
		BuildSwitchID: testBuildSwitchID, NATSwitchID: testNATSwitchID,
		COMPipePath: mark("pipe"), SeedISO: mark("seed"), Notes: mark("notes")})
	if err != nil {
		t.Fatal(err)
	}
	add("relayVMScript", relay, relayValues)
	for _, gen := range []int{1, 2} {
		vm, vmValues, err := vmScript(VMSpec{Name: mark("name"), Generation: gen,
			VHDXPath: mark("disk"), SeedISO: mark("iso"), SeedVHDX: mark("seedvhdx")})
		if err != nil {
			t.Fatal(err)
		}
		add("vmScript, generation "+string(rune('0'+gen)), vm, vmValues)
	}
	segment, segmentValues, err := segmentScript(mark("build"), mark("relay"),
		testBuildSwitchID)
	if err != nil {
		t.Fatal(err)
	}
	add("segmentScript", segment, segmentValues)
	two := map[string]func() (string, psValues){
		"startVMScript":  func() (string, psValues) { return startVMScript(mark("name")) },
		"removeVMScript": func() (string, psValues) { return removeVMScript(mark("name")) },
		"stopVMScript":   func() (string, psValues) { return stopVMScript(mark("name")) },
		"vmStateScript":  func() (string, psValues) { return vmStateScript(mark("name")) },
		"guestKVPScript": func() (string, psValues) { return guestKVPScript(mark("name")) },
		"listVMsScript":  func() (string, psValues) { return listVMsScript(mark("prefix")) },
		"hostChannelsScript": func() (string, psValues) {
			return hostChannelsScript(mark("name"))
		},
		"diskChainScript": func() (string, psValues) { return diskChainScript(mark("disk")) },
		"diffDiskScript": func() (string, psValues) {
			return diffDiskScript(mark("overlay"), mark("base"))
		},
		"isoScript": func() (string, psValues) {
			return isoScript(mark("dir"), mark("iso"), mark("label"))
		},
	}
	for name, build := range two {
		text, values := build()
		add(name, text, values)
	}
	return out
}

// TestScriptsHoldNoValue: no path, VM name, label or Notes is written into
// a script's text. For values with quotes, punctuation and non-ASCII text
// the script's text is the same as for plain ones, and each value is among
// those the start hands over.
func TestScriptsHoldNoValue(t *testing.T) {
	plain := valueScripts(t, func(place string) string { return `C:\plain\` + place })
	for _, q := range valueRunes {
		marked := func(place string) string {
			return `C:\a` + string(q) + `; throw 'MARK-` + place + `' #` + string(q)
		}
		for name, s := range valueScripts(t, marked) {
			if s.text != plain[name].text {
				t.Errorf("%s with U+%04X in its values: the script's text changed:\n%s",
					name, q, s.text)
			}
			if strings.Contains(s.text, "MARK-") || len(s.values) == 0 ||
				len(s.values) != len(plain[name].values) {
				t.Errorf("%s with U+%04X: %d values, text:\n%s", name, q, len(s.values),
					s.text)
			}
			for i, v := range s.values {
				if !strings.ContainsRune(v, q) || !strings.Contains(v, "MARK-") {
					t.Errorf("%s: value %d is %q, not what it was given", name, i, v)
				}
				if !strings.Contains(s.text, "$wardenValues["+string(rune('0'+i))+"]") {
					t.Errorf("%s does not read its value %d", name, i)
				}
			}
		}
	}
}

// TestPSValuesStart: the values reach a start on its standard input, one
// line of base64 each, and the script begins by reading exactly that many;
// a script with no value is run as it is, with no input.
func TestPSValuesStart(t *testing.T) {
	if text, stdin := psValues(nil).start("'DONE'"); text != "'DONE'" || stdin != "" {
		t.Errorf("no values: %q, %q", text, stdin)
	}
	values := psValues{`C:\it's`, "", "a\u2019; throw 'x'", "two\nlines", "ünï"}
	text, stdin := values.start("'DONE'")
	if !strings.HasSuffix(text, "\n'DONE'") ||
		!strings.Contains(text, "if ($wardenValues.Count -ne 5) {") ||
		!strings.HasPrefix(text, "$wardenValues = @($input | ") {
		t.Errorf("the script does not read and count its values:\n%s", text)
	}
	lines := strings.Split(strings.TrimSuffix(stdin, "\n"), "\n")
	if len(lines) != len(values) {
		t.Fatalf("%d lines for %d values: %q", len(lines), len(values), stdin)
	}
	for i, line := range lines {
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "v"))
		if err != nil || string(b) != values[i] || !strings.HasPrefix(line, "v") {
			t.Errorf("line %d is %q: %q, %v", i, line, b, err)
		}
	}
	for _, v := range values {
		if v != "" && strings.Contains(text, v) {
			t.Errorf("the value %q is in the script's text", v)
		}
	}
}

// TestHostReadsFail: a read of the host's VMs or switches that fails ends
// its script, or prints that the object is not known; no read answers a
// failure with an empty host or an absent object. A VM is looked for by
// listing and filtering, since Get-VM -Name fails for a VM that is not
// there as it does for a host that cannot be read.
func TestHostReadsFail(t *testing.T) {
	list, _ := listVMsScript("warden-")
	state, _ := vmStateScript("v")
	remove, _ := removeVMScript("v")
	stop, _ := stopVMScript("v")
	stopping := map[string]string{"listVMsScript": list, "vmStateScript": state,
		"removeVMScript": remove, "stopVMScript": stop,
		"relayNotesScript": relayNotesScript(), "diskUsersScript": diskUsersScript,
		"readBackScript": readBackScript([]string{testID})}
	for name, script := range stopping {
		if !strings.HasPrefix(script, "$ErrorActionPreference = 'Stop'\n") {
			t.Errorf("%s does not stop at an error:\n%s", name, script)
		}
		if !strings.HasSuffix(strings.TrimSpace(script), "'"+psDone+"'") {
			t.Errorf("%s does not end on the done marker", name)
		}
	}
	stopping["removalScript"] = removalScript([]string{testID})
	for name, script := range stopping {
		for _, line := range strings.Split(script, "\n") {
			reads := strings.Contains(line, "Get-VM ") &&
				!strings.Contains(line, "Get-Command Get-VM") || strings.Contains(line, "Get-VM)") ||
				strings.Contains(line, "Get-VMSwitch") ||
				strings.Contains(line, "Get-VMHardDiskDrive")
			if reads && strings.Contains(line, "SilentlyContinue") {
				t.Errorf("%s has a read that cannot fail: %s", name, line)
			}
			if strings.Contains(line, "Get-VM -Name") {
				t.Errorf("%s looks for a VM by -Name: %s", name, line)
			}
		}
	}
	removal := stopping["removalScript"]
	for _, want := range []string{`catch { "VM=$name|unknown|$(Text $_)"; return }`,
		`catch { "NATSWITCH=$name|unknown|$(Text $_)"; return }`,
		"Get-VM -ErrorAction Stop", "Get-VMSwitch -ErrorAction Stop"} {
		if !strings.Contains(removal, want) {
			t.Errorf("the removal script lacks %q:\n%s", want, removal)
		}
	}
	if strings.Count(removal, "Get-VM -ErrorAction Stop") != 2 {
		t.Errorf("the removal does not read the VMs before and after:\n%s", removal)
	}
}

// TestVMState: the state is read from the script's STATE line; a line with
// nothing after it is a VM that is not there, and output without the line,
// or a start that failed, is an error and never a VM that is gone.
func TestVMState(t *testing.T) {
	ctx := context.Background()
	answer := func(out string, err error) psProvisioner {
		return psProvisioner{ps: func(context.Context, string, time.Duration, string,
			psValues) (string, error) {
			return out, err
		}}
	}
	for out, want := range map[string]string{"STATE=Running\r\nDONE\r\n": "Running",
		"STATE=Off\nDONE\n": "Off", "STATE=\r\nDONE\r\n": ""} {
		if got, err := answer(out, nil).VMState(ctx, "v"); err != nil || got != want {
			t.Errorf("%q: %q, %v", out, got, err)
		}
	}
	for name, p := range map[string]psProvisioner{
		"no state line":     answer("DONE\n", nil),
		"stopped early":     answer("STATE=Running\n", nil),
		"the start failed":  answer("", errors.New("powershell: access denied")),
		"nothing was print": answer("", nil),
	} {
		if got, err := p.VMState(ctx, "v"); err == nil {
			t.Errorf("%s: read as the state %q", name, got)
		}
	}
	// The removal of a VM and the two listings fail with their start.
	failing := answer("", errors.New("powershell: access denied"))
	if err := failing.RemoveVM(ctx, "v"); err == nil {
		t.Error("a removal whose read failed reports the VM removed")
	}
	if vms, err := failing.ListVMs(ctx, "warden-"); err == nil {
		t.Errorf("a failed listing reads as %v", vms)
	}
	if notes, err := failing.RelayNotes(ctx); err == nil {
		t.Errorf("failed Notes read as %v", notes)
	}
	if disks, err := failing.DisksInUse(ctx); err == nil {
		t.Errorf("failed disks read as %v", disks)
	}
	disks, err := answer("DISK=a|C:\\x.vhdx\r\nDISK=a|C:\\base.vhdx\r\nDONE\r\n",
		nil).DisksInUse(ctx)
	if err != nil || !slices.Equal(disks, []string{`C:\x.vhdx`, `C:\base.vhdx`}) {
		t.Errorf("disks in use: %v, %v", disks, err)
	}
}
