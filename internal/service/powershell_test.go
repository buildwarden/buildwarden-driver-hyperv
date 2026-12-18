package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// recorder is a PowerShell whose start records the command and prints out.
type recorder struct {
	commands []psCommand
	out      string
	err      error
}

func (r *recorder) host() *PowerShell {
	return &PowerShell{root: `C:\Windows`, system: `C:\Windows\System32`, computer: "HOST-1",
		start: func(_ context.Context, c psCommand) (string, error) {
			r.commands = append(r.commands, c)
			return r.out, r.err
		}}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// hostCalls is every call of Host, made with the values of one build and
// one network, and the variables each hands its script.
func hostCalls(id, name, nat string) []struct {
	name   string
	script string
	vars   []string
	call   func(context.Context, *PowerShell) error
} {
	return []struct {
		name   string
		script string
		vars   []string
		call   func(context.Context, *PowerShell) error
	}{
		{"ReadNetwork", scriptReadNetwork, []string{"BUILD=" + name, "NAT=" + nat},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.ReadNetwork(ctx, name, nat)
				return err
			}},
		{"SwitchesNamed", scriptSwitchesNamed, []string{"NAME=" + name},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.SwitchesNamed(ctx, name)
				return err
			}},
		{"NATs", scriptNATs, nil,
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.NATs(ctx)
				return err
			}},
		{"CreateSwitch", scriptCreateSwitch, []string{"NAME=" + name, "TYPE=Private"},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.CreateSwitch(ctx, name, TypePrivate)
				return err
			}},
		{"AddHostAddress", scriptAddHostAddress,
			[]string{"ADDRESS=192.168.240.1", "ID=" + id, "PREFIXLEN=20"},
			func(ctx context.Context, p *PowerShell) error {
				return p.AddHostAddress(ctx, id, protocol.HostIP, 20)
			}},
		{"CreateNAT", scriptCreateNAT, []string{"NAME=" + nat, "PREFIX=192.168.240.0/20"},
			func(ctx context.Context, p *PowerShell) error {
				return p.CreateNAT(ctx, nat, protocol.NATPrefix)
			}},
		{"RemoveNAT", scriptRemoveNAT, []string{"NAME=" + nat},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.RemoveNAT(ctx, nat)
				return err
			}},
		{"RemoveSwitch", scriptRemoveSwitch, []string{"ID=" + id},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.RemoveSwitch(ctx, id)
				return err
			}},
		{"RemoveSwitchIfFree", scriptRemoveSwitchIfFree, []string{"ID=" + id},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.RemoveSwitchIfFree(ctx, id)
				return err
			}},
	}
}

var (
	envRead = regexp.MustCompile(`\$env:([A-Za-z_]+)`)
	// A command is Verb-Noun; a qualified one follows its module and "\".
	command = regexp.MustCompile(`(.)\b([A-Z][a-z]+-[A-Z][A-Za-z]+)\b`)
)

// Scripts are constants: for two builds and networks each call hands over
// the same script, byte for byte, and differs only in its variables; each
// call is one start; the environment is exactly the fixed one; every
// variable a script reads is one the layer sets; every command is
// module-qualified; the encoded script fits a command line.
func TestScriptsAreConstants(t *testing.T) {
	t.Parallel()
	first := hostCalls("00000001-0000-4000-8000-000000000001", "warden-k3v9x2ab",
		protocol.ServiceNAT)
	second := hostCalls("00000002-0000-4000-8000-000000000002", "warden-zz00yy11",
		"warden-dev-nat")
	fixed := []string{
		`SystemRoot=C:\Windows`,
		`windir=C:\Windows`,
		`PATH=C:\Windows\System32`,
		`PSModulePath=C:\Windows\System32\WindowsPowerShell\v1.0\Modules`,
		`COMPUTERNAME=HOST-1`,
		`BWHVS_MODULES=C:\Windows\System32\WindowsPowerShell\v1.0\Modules`,
	}
	for i, c := range first {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			p := rec.host()
			_ = c.call(t.Context(), p)
			_ = second[i].call(t.Context(), p)
			if len(rec.commands) != 2 {
				t.Fatalf("%d commands were started", len(rec.commands))
			}
			a, b := rec.commands[0], rec.commands[1]
			wantArgs := []string{"-NoProfile", "-NonInteractive", "-OutputFormat", "Text",
				"-EncodedCommand", encodeScript(c.script)}
			if !reflect.DeepEqual(a.Args, wantArgs) || !reflect.DeepEqual(b.Args, wantArgs) {
				t.Errorf("the arguments are not the constant script's: %v", a.Args)
			}
			const program = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
			if a.Program != program || a.Dir != `C:\Windows\System32` {
				t.Errorf("started %s in %s", a.Program, a.Dir)
			}
			var want []string
			want = append(want, fixed...)
			for _, v := range c.vars {
				want = append(want, envPrefix+v)
			}
			if !reflect.DeepEqual(a.Env, want) {
				t.Errorf("the environment is %q, want %q", a.Env, want)
			}
			if len(c.vars) > 0 && reflect.DeepEqual(a.Env, b.Env) {
				t.Error("two builds were handed the same variables")
			}
			set := map[string]bool{"BWHVS_MODULES": true}
			for _, v := range c.vars {
				name, _, _ := strings.Cut(v, "=")
				set[envPrefix+name] = true
			}
			read := map[string]bool{}
			for _, m := range envRead.FindAllStringSubmatch(c.script, -1) {
				if !set[m[1]] {
					t.Errorf("the script reads $env:%s, which the layer does not set", m[1])
				}
				read[m[1]] = true
			}
			for name := range set {
				if !read[name] {
					t.Errorf("the layer sets %s, which the script does not read", name)
				}
			}
			for _, m := range command.FindAllStringSubmatch(c.script, -1) {
				if m[1] != `\` {
					t.Errorf("the command %s is not module-qualified", m[2])
				}
			}
			if !strings.HasPrefix(c.script, psHostHead) || !strings.HasSuffix(c.script, psTail) {
				t.Error("the script does not begin and end as every script does")
			}
			// Windows takes a command line of at most 32767 characters.
			if n := len(encodeScript(c.script)); n > 24000 {
				t.Errorf("the encoded script is %d characters", n)
			}
		})
	}
	if !strings.Contains(scriptReadNetwork, "-match '"+protocol.BuildSwitchPattern+"'") {
		t.Error("the count does not use the build switch's pattern")
	}
}

// changing is a command that changes the host.
var changing = regexp.MustCompile(`\\(New|Remove|Set|Add|Rename|Enable|Disable|Connect)-[A-Za-z]+`)

// What each script may do to the host, read from its text: a reading
// script holds no changing command; each creating script holds exactly one,
// its own; each removing script holds exactly its one removal, and reads
// the host again after it.
func TestScriptsChangeOnlyWhatTheyAreFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, script string
		want         []string
	}{
		{"ReadNetwork", scriptReadNetwork, nil},
		{"SwitchesNamed", scriptSwitchesNamed, nil},
		{"NATs", scriptNATs, nil},
		{"CreateSwitch", scriptCreateSwitch, []string{`\New-VMSwitch`}},
		{"AddHostAddress", scriptAddHostAddress, []string{`\New-NetIPAddress`}},
		{"CreateNAT", scriptCreateNAT, []string{`\New-NetNat`}},
		{"RemoveNAT", scriptRemoveNAT, []string{`\Remove-NetNat`}},
		{"RemoveSwitch", scriptRemoveSwitch, []string{`\Remove-VMSwitch`}},
		{"RemoveSwitchIfFree", scriptRemoveSwitchIfFree, []string{`\Remove-VMSwitch`}},
	}
	if len(cases) != len(hostCalls("", "", "")) {
		t.Errorf("%d scripts are judged, the layer has %d calls",
			len(cases), len(hostCalls("", "", "")))
	}
	for _, c := range cases {
		body := strings.TrimPrefix(c.script, psHostHead) // the head changes no host state
		if got := changing.FindAllString(body, -1); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s holds the changing commands %q, want %q", c.name, got, c.want)
		}
	}
	// The removal comes first, then the read of the host that is believed.
	after := map[string]string{
		scriptRemoveNAT:          `NetNat\Get-NetNat`,
		scriptRemoveSwitch:       `Hyper-V\Get-VMSwitch`,
		scriptRemoveSwitchIfFree: `Hyper-V\Get-VMSwitch`,
	}
	for script, read := range after {
		script = strings.TrimPrefix(script, psHostHead)
		removal := changing.FindStringIndex(script)
		failed := strings.Index(script, "'FAILED='")
		step := strings.Index(script, "$step = '"+StepRead+"'")
		last := strings.LastIndex(script, read)
		if removal == nil || removal[0] >= failed || failed >= step || step >= last {
			t.Errorf("the script does not remove, then read the host again:\n%s", script)
		}
	}
	// The count and the removal are one script, the count first, and the
	// removal is for a count of zero.
	count := strings.Index(scriptRemoveSwitchIfFree, `Hyper-V\Get-VMNetworkAdapter -All`)
	remove := strings.Index(scriptRemoveSwitchIfFree,
		`if ($c -eq 0) { Hyper-V\Remove-VMSwitch -VMSwitch $s -Force }`)
	if count < 0 || remove < count {
		t.Error("the removal does not follow the count of the adapters in one script")
	}
	// For any other count the script removes nothing and does not read the
	// host again: it ends with the count.
	kept := strings.Index(scriptRemoveSwitchIfFree, `else { $free = $false }`)
	guard := strings.Index(scriptRemoveSwitchIfFree, "if ($free) {\n$step = '"+StepRead+"'")
	if !strings.Contains(scriptRemoveSwitchIfFree, "$free = $true\ntry {") ||
		kept < remove || guard < kept ||
		strings.Count(scriptRemoveSwitchIfFree, `Hyper-V\Get-VMSwitch`) != 2 {
		t.Error("the read after the removal is not for a count of zero only")
	}
	// The read names its steps in the order it takes them, and reads each
	// thing once.
	order := []string{"$step = 'switches'", `Hyper-V\Get-VMSwitch`, "'COUNT='",
		"$step = 'nats'", `NetNat\Get-NetNat`, "$step = 'addresses'",
		`Hyper-V\Get-VMNetworkAdapter -ManagementOS`, `NetTCPIP\Get-NetIPAddress`}
	at := -1
	for _, part := range order {
		i := strings.Index(scriptReadNetwork, part)
		if i <= at || strings.Count(scriptReadNetwork, part) != 1 {
			t.Errorf("the read script does not hold %q once, in its place", part)
		}
		at = i
	}
}

func TestScriptOutputIsParsed(t *testing.T) {
	t.Parallel()
	const id = "5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"
	rec := &recorder{out: "SWITCH=" + id + "\tPrivate\t" + b64("warden-k3v9x2ab") + "\r\n" +
		"NAT=" + b64("a nat\twith a tab") + "\t" + b64("10.0.0.0/8") + "\r\n" +
		"ADDR=10.0.0.1\r\nADDR=169.254.1.1\r\nCOUNT=7\r\nATTACHED=2\r\nDONE\r\n"}
	p := rec.host()
	ctx := t.Context()
	sws, err := p.SwitchesNamed(ctx, "warden-k3v9x2ab")
	if want := []Switch{{ID: id, Name: "warden-k3v9x2ab", Type: "Private"}}; err != nil ||
		!reflect.DeepEqual(sws, want) {
		t.Errorf("switches: %v %v", sws, err)
	}
	if sw, err := p.CreateSwitch(ctx, "warden-k3v9x2ab", TypePrivate); err != nil ||
		sw.ID != id {
		t.Errorf("created: %v %v", sw, err)
	}
	nats, err := p.NATs(ctx)
	if want := []NAT{{Name: "a nat\twith a tab", Prefix: "10.0.0.0/8"}}; err != nil ||
		!reflect.DeepEqual(nats, want) {
		t.Errorf("NATs: %v %v", nats, err)
	}

	sw := "SWITCH=" + id + "\tPrivate\t" + b64("warden-k3v9x2ab") + "\r\n"
	rec = &recorder{out: "ATTACHED=2\r\nDONE\r\n"}
	removal, err := rec.host().RemoveSwitchIfFree(ctx, id)
	if err != nil || removal.Attached != 2 || removal.Failed != nil || len(removal.After) != 0 {
		t.Errorf("attached: %+v %v", removal, err)
	}
	rec = &recorder{out: "ATTACHED=0\r\nFAILED=" + b64("Access is denied.") + "\r\n" + sw +
		"DONE\r\n"}
	removal, err = rec.host().RemoveSwitchIfFree(ctx, id)
	if err != nil || removal.Failed == nil || removal.Failed.Error() != "Access is denied." ||
		len(removal.After) != 1 || removal.After[0].ID != id {
		t.Errorf("a failed removal: %+v %v", removal, err)
	}
	rec = &recorder{out: "ATTACHED=0\r\nDONE\r\n"}
	if removal, err = rec.host().RemoveSwitchIfFree(ctx, id); err != nil ||
		len(removal.After) != 0 || removal.Failed != nil {
		t.Errorf("a removal: %+v %v", removal, err)
	}
	rec = &recorder{out: "FAILED=" + b64("no") + "\r\n" + sw + "DONE\r\n"}
	if after, err := rec.host().RemoveSwitch(ctx, id); err != nil || len(after) != 1 {
		t.Errorf("a failed rollback removal: %v %v", after, err)
	}
	rec = &recorder{out: "DONE\r\n"}
	if after, err := rec.host().RemoveSwitch(ctx, id); err != nil || len(after) != 0 {
		t.Errorf("a rollback removal: %v %v", after, err)
	}
	rec = &recorder{out: "NAT=" + b64("other") + "\t" + b64("10.0.0.0/8") + "\r\nDONE\r\n"}
	if after, err := rec.host().RemoveNAT(ctx, protocol.ServiceNAT); err != nil ||
		!reflect.DeepEqual(after, []NAT{{Name: "other", Prefix: "10.0.0.0/8"}}) {
		t.Errorf("a NAT's removal: %v %v", after, err)
	}
}

// What a removing script printed is used only when every line of it is
// one the script prints, and a switch read after a removal only when it
// is the one that was asked.
func TestRemovalOutputIsChecked(t *testing.T) {
	t.Parallel()
	const id = "5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"
	const other = "0d9e8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
	name := b64("warden-k3v9x2ab")
	bad := map[string]string{
		"a line of another script":    "COUNT=1\n",
		"a line with no key":          "hello\n",
		"another switch":              "SWITCH=" + other + "\tPrivate\t" + name + "\n",
		"an Id that is not a GUID":    "SWITCH=1\tPrivate\t" + name + "\n",
		"an Id in capitals":           "SWITCH=" + strings.ToUpper(id) + "\tPrivate\t" + name + "\n",
		"a name that is not base64":   "SWITCH=" + id + "\tPrivate\t$(calc)\n",
		"a type that is not one word": "SWITCH=" + id + "\tPri vate\t" + name + "\n",
		"a switch with a fourth part": "SWITCH=" + id + "\tPrivate\t" + name + "\tnone\n",
		"two failures":                "FAILED=" + b64("a") + "\nFAILED=" + b64("b") + "\n",
		"a failure that is not text":  "FAILED=!!\n",
	}
	for what, out := range bad {
		rec := &recorder{out: out + "DONE\n"}
		if _, err := rec.host().RemoveSwitch(t.Context(), id); err == nil {
			t.Errorf("RemoveSwitch took %s", what)
		}
		if _, err := rec.host().RemoveSwitchIfFree(t.Context(), id); err == nil {
			t.Errorf("RemoveSwitchIfFree took %s", what)
		}
	}
	for what, out := range map[string]string{
		"two counts":               "ATTACHED=0\nATTACHED=1\n",
		"a count with a sign":      "ATTACHED=-1\n",
		"a count that is no count": "ATTACHED=0x10\n",
		"a count with a space":     "ATTACHED= 1\n",
	} {
		rec := &recorder{out: out + "DONE\n"}
		if _, err := rec.host().RemoveSwitchIfFree(t.Context(), id); err == nil {
			t.Errorf("RemoveSwitchIfFree took %s", what)
		}
	}
	for what, out := range map[string]string{
		"a switch":                "SWITCH=" + id + "\tPrivate\t" + name + "\n",
		"a NAT with one part":     "NAT=" + b64("x") + "\n",
		"a NAT with three parts":  "NAT=" + b64("x") + "\t" + b64("y") + "\t" + b64("z") + "\n",
		"a NAT that is not text":  "NAT=x\ty\n",
		"a NAT that is not UTF-8": "NAT=" + b64("\xff") + "\t" + b64("10.0.0.0/8") + "\n",
	} {
		rec := &recorder{out: out + "DONE\n"}
		if _, err := rec.host().RemoveNAT(t.Context(), protocol.ServiceNAT); err == nil {
			t.Errorf("RemoveNAT took %s", what)
		}
	}
}

func TestScriptFailures(t *testing.T) {
	t.Parallel()
	const id = "5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"
	// The error a script printed is the call's error, as data.
	rec := &recorder{out: "ERROR=" + b64("Access is denied.") + "\r\n",
		err: errors.New("exit status 1")}
	if err := rec.host().CreateNAT(t.Context(), protocol.ServiceNAT,
		protocol.NATPrefix); err == nil || err.Error() != "Access is denied." {
		t.Errorf("got %v", err)
	}
	// A script that did not print its completion line stopped early.
	rec = &recorder{out: "COUNT=3\r\n"}
	if _, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab",
		protocol.ServiceNAT); err == nil ||
		!strings.Contains(err.Error(), "stopped before its end") {
		t.Errorf("got %v", err)
	}
	// A failed start with nothing printed is its own error.
	rec = &recorder{err: errors.New("exit status 5")}
	if _, err := rec.host().NATs(t.Context()); err == nil ||
		err.Error() != "exit status 5" {
		t.Errorf("got %v", err)
	}
	// A call its context ended returns the context's error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range hostCalls(id, "warden-k3v9x2ab", protocol.ServiceNAT) {
		rec = &recorder{out: "DONE\r\n"}
		if err := c.call(ctx, rec.host()); !errors.Is(err, context.Canceled) {
			t.Errorf("%s got %v", c.name, err)
		}
	}
	// A switch that is gone has nothing attached.
	rec = &recorder{out: "DONE\r\n"}
	if removal, err := rec.host().RemoveSwitchIfFree(t.Context(), id); err != nil ||
		removal.Attached != 0 || len(removal.After) != 0 {
		t.Errorf("got %+v %v", removal, err)
	}
	// The step a script named before its error is the error's step, and
	// what the script printed before it is not used.
	rec = &recorder{out: "SWITCH=junk\r\nSTEP=nats\r\nERROR=" + b64("The RPC server is unavailable.") +
		"\r\n", err: errors.New("exit status 1")}
	_, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", protocol.ServiceNAT)
	var step *StepError
	if !errors.As(err, &step) || step.Step != StepNATs ||
		err.Error() != "The RPC server is unavailable." {
		t.Errorf("got %v", err)
	}
	// A step that is not a word is not taken.
	rec = &recorder{out: "STEP=read the\tswitches\r\nERROR=" + b64("no") + "\r\n",
		err: errors.New("exit status 1")}
	if _, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab",
		protocol.ServiceNAT); err == nil || errors.As(err, &step) ||
		!strings.Contains(err.Error(), "a step that is not one") {
		t.Errorf("got %v", err)
	}
	// When the read after a failed removal fails too, the call's error
	// names the read and carries the removal's failure.
	rec = &recorder{out: "ATTACHED=0\r\nFAILED=" + b64("Access is denied.") +
		"\r\nSTEP=read\r\nERROR=" + b64("The RPC server is unavailable.") + "\r\n",
		err: errors.New("exit status 1")}
	removal, err := rec.host().RemoveSwitchIfFree(t.Context(), id)
	if !errors.As(err, &step) || step.Step != StepRead || removal.Failed == nil ||
		removal.Failed.Error() != "Access is denied." {
		t.Errorf("got %+v %v", removal, err)
	}
	// A count the script printed is kept when the script failed after it.
	rec = &recorder{out: "ATTACHED=2\r\nSTEP=read\r\nERROR=" +
		b64("The RPC server is unavailable.") + "\r\n", err: errors.New("exit status 1")}
	removal, err = rec.host().RemoveSwitchIfFree(t.Context(), id)
	if !errors.As(err, &step) || step.Step != StepRead || removal.Attached != 2 ||
		removal.Failed != nil {
		t.Errorf("got %+v %v", removal, err)
	}
}

// readOut is what the read script prints for a host: its lines, then the
// completion line.
func readOut(lines ...string) string {
	return strings.Join(lines, "\r\n") + "\r\nDONE\r\n"
}

func switchLine(id, typ, name, match string) string {
	return "SWITCH=" + id + "\t" + typ + "\t" + b64(name) + "\t" + match
}

// The read script's output becomes one Reading: every switch, those the
// host matched to each name, the count, the NATs, and the addresses under
// the Id of the switch they were read for.
func TestReadOutputIsParsed(t *testing.T) {
	t.Parallel()
	const (
		build = "5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"
		nat   = "0d9e8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
		other = "00000003-0000-4000-8000-000000000003"
	)
	rec := &recorder{out: readOut(
		switchLine(build, "Private", "warden-k3v9x2ab", "build"),
		switchLine(other, "External", "a switch\twith a tab = and more", "none"),
		switchLine(nat, "Internal", "warden-dev-nat", "nat"),
		"COUNT=1",
		"NAT="+b64("warden-dev-nat")+"\t"+b64("10.9.0.0/24"),
		"NAT="+b64("another")+"\t"+b64(""),
		"ADDR="+nat+"\t10.9.0.1",
		"ADDR="+nat+"\t169.254.3.4",
	)}
	got, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
	b := Switch{ID: build, Name: "warden-k3v9x2ab", Type: "Private"}
	n := Switch{ID: nat, Name: "warden-dev-nat", Type: "Internal"}
	want := Reading{
		Switches: []Switch{b,
			{ID: other, Name: "a switch\twith a tab = and more", Type: "External"}, n},
		Build: []Switch{b}, NAT: []Switch{n}, BuildSwitches: 1,
		NATs:      []NAT{{Name: "warden-dev-nat", Prefix: "10.9.0.0/24"}, {Name: "another"}},
		Addresses: map[string][]string{nat: {"10.9.0.1", "169.254.3.4"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v %v\nwant %+v", got, err, want)
	}
	if len(rec.commands) != 1 {
		t.Errorf("the read was %d starts", len(rec.commands))
	}

	// An empty host: no switch, no NAT, a count of zero.
	rec = &recorder{out: readOut("COUNT=0")}
	got, err = rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
	if err != nil || len(got.Switches)+len(got.NATs)+len(got.Addresses) != 0 {
		t.Errorf("an empty host: %+v %v", got, err)
	}

	// Two switches of one name, and one whose name differs only in case,
	// are all handed over as the host matched them: judging them is the
	// operation's.
	rec = &recorder{out: readOut(
		switchLine(build, "Private", "warden-k3v9x2ab", "build"),
		switchLine(other, "Private", "warden-k3v9x2ab", "build"),
		switchLine(nat, "Internal", "WARDEN-K3V9X2AB", "build"),
		"COUNT=3",
	)}
	got, err = rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
	if err != nil || len(got.Build) != 3 || got.Build[2].Name != "WARDEN-K3V9X2AB" ||
		got.BuildSwitches != 3 {
		t.Errorf("switches of one name: %+v %v", got, err)
	}

	// A NAT's switch with no address has an entry all the same; two
	// switches of the NAT's name each keep their own addresses.
	rec = &recorder{out: readOut(
		switchLine(nat, "Internal", "warden-dev-nat", "nat"),
		switchLine(other, "Internal", "warden-dev-nat", "nat"),
		"COUNT=0",
		"ADDR="+other+"\t10.9.0.1",
	)}
	got, err = rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
	if err != nil || len(got.NAT) != 2 || len(got.Addresses) != 2 ||
		len(got.Addresses[nat]) != 0 || !reflect.DeepEqual(got.Addresses[other], []string{"10.9.0.1"}) {
		t.Errorf("two switches of the NAT's name: %+v %v", got, err)
	}

	// Many switches.
	var lines []string
	for i := range 500 {
		lines = append(lines, switchLine(fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i),
			"Private", fmt.Sprintf("warden-%08d", i), "none"))
	}
	lines = append(lines, "COUNT=500")
	rec = &recorder{out: readOut(lines...)}
	got, err = rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
	if err != nil || len(got.Switches) != 500 || got.BuildSwitches != 500 ||
		len(got.Build) != 0 || got.Switches[499].Name != "warden-00000499" {
		t.Errorf("many switches: %d %v", len(got.Switches), err)
	}
}

// A read whose output holds one line that is not what the script prints
// is not used at all.
func TestReadOutputIsChecked(t *testing.T) {
	t.Parallel()
	const (
		build = "5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"
		nat   = "0d9e8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
	)
	good := []string{
		switchLine(build, "Private", "warden-k3v9x2ab", "build"),
		switchLine(nat, "Internal", "warden-dev-nat", "nat"),
		"COUNT=1",
		"NAT=" + b64("warden-dev-nat") + "\t" + b64("10.9.0.0/24"),
		"ADDR=" + nat + "\t10.9.0.1",
	}
	name := b64("warden-k3v9x2ab")
	cases := map[string][]string{
		"a line with no key":                 {"warden-k3v9x2ab"},
		"a line of another script":           {"ATTACHED=0"},
		"a key in another case":              {"switch=" + build + "\tPrivate\t" + name + "\tnone"},
		"a key with a space":                 {" COUNT=1"},
		"a second count":                     {"COUNT=1"},
		"a completion line in the middle":    {"DONE"},
		"an error line that is no error":     {"ERROR"},
		"a switch with three parts":          {"SWITCH=" + nat + "\tPrivate\t" + name},
		"a switch with five parts":           {switchLine(nat, "Private", "x", "none") + "\tnone"},
		"a switch whose Id is not a GUID":    {switchLine("1", "Private", "x", "none")},
		"a switch whose Id is in capitals":   {switchLine(strings.ToUpper(nat), "Private", "x", "none")},
		"a switch whose Id is in braces":     {switchLine("{"+nat+"}", "Private", "x", "none")},
		"a switch whose Id has a space":      {switchLine(nat+" ", "Private", "x", "none")},
		"a switch printed twice":             {switchLine(build, "Private", "warden-k3v9x2ab", "none")},
		"a switch with no type":              {switchLine("00000003-0000-4000-8000-000000000003", "", "x", "none")},
		"a switch whose type is two words":   {switchLine("00000003-0000-4000-8000-000000000003", "Not Private", "x", "none")},
		"a switch whose name is not base64":  {"SWITCH=00000003-0000-4000-8000-000000000003\tPrivate\twarden-k3v9x2ab\tnone"},
		"a switch whose name is not UTF-8":   {switchLine("00000003-0000-4000-8000-000000000003", "Private", "\xff\xfe", "none")},
		"a switch matched to something else": {switchLine("00000003-0000-4000-8000-000000000003", "Private", "x", "all")},
		"a switch matched to both":           {switchLine("00000003-0000-4000-8000-000000000003", "Private", "x", "build,nat")},
		"a switch with no match":             {switchLine("00000003-0000-4000-8000-000000000003", "Private", "x", "")},
		"a NAT with one part":                {"NAT=" + b64("x")},
		"a NAT with three parts":             {"NAT=" + b64("x") + "\t" + b64("y") + "\t" + b64("z")},
		"a NAT whose name is not base64":     {"NAT=warden-dev-nat\t" + b64("10.9.0.0/24")},
		"a NAT whose prefix is not base64":   {"NAT=" + b64("x") + "\t10.9.0.0/24"},
		"an address with no switch":          {"ADDR=10.9.0.1"},
		"an address of the build switch":     {"ADDR=" + build + "\t10.9.0.2"},
		"an address of a switch not printed": {"ADDR=00000003-0000-4000-8000-000000000003\t10.9.0.2"},
		"an address that is not one":         {"ADDR=" + nat + "\t10.9.0.300"},
		"an address that is a command":       {"ADDR=" + nat + "\t$(Remove-VMSwitch *)"},
		"an address with a third part":       {"ADDR=" + nat + "\t10.9.0.2\t10.9.0.3"},
		"an empty address":                   {"ADDR=" + nat + "\t"},
	}
	for what, extra := range cases {
		rec := &recorder{out: readOut(append(append([]string(nil), good...), extra...)...)}
		got, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab", "warden-dev-nat")
		if err == nil || !reflect.DeepEqual(got, Reading{}) {
			t.Errorf("the read took %s: %+v", what, got)
		}
	}
	for what, count := range map[string]string{
		"no count": "", "a negative count": "COUNT=-1", "a count with a sign": "COUNT=+1",
		"a count in hex": "COUNT=0x1", "a count with a space": "COUNT=1 ",
		"an empty count": "COUNT=", "a count too long": "COUNT=1234567890",
	} {
		lines := []string{switchLine(build, "Private", "warden-k3v9x2ab", "build")}
		if count != "" {
			lines = append(lines, count)
		}
		rec := &recorder{out: readOut(lines...)}
		if _, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab",
			"warden-dev-nat"); err == nil {
			t.Errorf("the read took %s", what)
		}
	}
	// The good lines alone are taken.
	rec := &recorder{out: readOut(good...)}
	if _, err := rec.host().ReadNetwork(t.Context(), "warden-k3v9x2ab",
		"warden-dev-nat"); err != nil {
		t.Errorf("the good output is refused: %v", err)
	}
}
