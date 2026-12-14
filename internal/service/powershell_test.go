package service

import (
	"context"
	"encoding/base64"
	"errors"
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
		{"SwitchesNamed", scriptSwitchesNamed, []string{"NAME=" + name},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.SwitchesNamed(ctx, name)
				return err
			}},
		{"SwitchByID", scriptSwitchByID, []string{"ID=" + id},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.SwitchByID(ctx, id)
				return err
			}},
		{"CountBuildSwitches", scriptCountBuildSwitches, nil,
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.CountBuildSwitches(ctx)
				return err
			}},
		{"NATs", scriptNATs, nil,
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.NATs(ctx)
				return err
			}},
		{"HostAddresses", scriptHostAddresses, []string{"ID=" + id},
			func(ctx context.Context, p *PowerShell) error {
				_, err := p.HostAddresses(ctx, id)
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
			func(ctx context.Context, p *PowerShell) error { return p.RemoveNAT(ctx, nat) }},
		{"RemoveSwitch", scriptRemoveSwitch, []string{"ID=" + id},
			func(ctx context.Context, p *PowerShell) error { return p.RemoveSwitch(ctx, id) }},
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
// the same script, byte for byte, and differs only in its variables; the
// environment is exactly the fixed one; every variable a script reads is
// one the layer sets; every command is module-qualified.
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
		})
	}
	if !strings.Contains(scriptCountBuildSwitches, "'"+protocol.BuildSwitchPattern+"'") {
		t.Error("the count does not use the build switch's pattern")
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
	if addrs, err := p.HostAddresses(ctx, id); err != nil ||
		!reflect.DeepEqual(addrs, []string{"10.0.0.1", "169.254.1.1"}) {
		t.Errorf("addresses: %v %v", addrs, err)
	}
	if n, err := p.CountBuildSwitches(ctx); err != nil || n != 7 {
		t.Errorf("count: %d %v", n, err)
	}
	if n, err := p.RemoveSwitchIfFree(ctx, id); err != nil || n != 2 {
		t.Errorf("attached: %d %v", n, err)
	}
}

func TestScriptFailures(t *testing.T) {
	t.Parallel()
	// The error a script printed is the call's error, as data.
	rec := &recorder{out: "ERROR=" + b64("Access is denied.") + "\r\n",
		err: errors.New("exit status 1")}
	if err := rec.host().RemoveNAT(t.Context(), protocol.ServiceNAT); err == nil ||
		err.Error() != "Access is denied." {
		t.Errorf("got %v", err)
	}
	// A script that did not print its completion line stopped early.
	rec = &recorder{out: "COUNT=3\r\n"}
	if _, err := rec.host().CountBuildSwitches(t.Context()); err == nil ||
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
	rec = &recorder{out: "DONE\r\n"}
	if _, err := rec.host().NATs(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	// A switch that is gone has nothing attached.
	rec = &recorder{out: "DONE\r\n"}
	if n, err := rec.host().RemoveSwitchIfFree(t.Context(),
		"5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90"); err != nil || n != 0 {
		t.Errorf("got %d %v", n, err)
	}
}
