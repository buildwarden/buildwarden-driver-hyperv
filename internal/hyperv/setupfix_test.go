package hyperv

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// setupCommand is the text every setup command the driver names begins
// with.
const setupCommand = "warden setup --driver hyperv"

// joinedText is the text of a string expression: its literals joined, with
// "<value>" where anything else stands.
func joinedText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, _ := strconv.Unquote(x.Value)
			return s
		}
	case *ast.ParenExpr:
		return joinedText(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return joinedText(x.X) + joinedText(x.Y)
		}
	}
	return "<value>"
}

// setupFlags reads the flags of the setup commands in text: for each place
// text names the command, the flags that follow it and their values. A
// value is a word, or a placeholder in angle brackets.
func setupFlags(text string) []map[string]string {
	var out []map[string]string
	for {
		i := strings.Index(text, setupCommand)
		if i < 0 {
			return out
		}
		text = text[i+len(setupCommand):]
		flags := map[string]string{}
		rest := text
		for strings.HasPrefix(rest, " --") {
			name, after, _ := strings.Cut(rest[3:], " ")
			value := after
			if end := strings.IndexByte(after, '>'); strings.HasPrefix(after, "<") && end > 0 {
				value = after[:end+1]
			} else if end := strings.IndexAny(after, " `,;)"); end >= 0 {
				value = after[:end]
			}
			flags[name] = value
			rest = after[len(value):]
		}
		out = append(out, flags)
	}
}

// refusedBySetup runs setup's checks of its arguments on the flags of a
// command a text names, each placeholder filled as it reads, and returns
// setup's refusal, or "" when the arguments pass. The shell is not
// elevated: that refusal comes after every check of the arguments and
// before any read of the host.
func refusedBySetup(t *testing.T, flags map[string]string) string {
	t.Helper()
	m := map[string]string{}
	for name, value := range flags {
		i := slices.IndexFunc(Settings, func(s drivercmd.Setting) bool {
			return s.Flag == name && slices.Contains(s.Commands, drivercmd.CmdSetup)
		})
		if i < 0 {
			return "setup has no flag --" + name
		}
		switch name {
		case "network":
			value = "dev"
		case "nat-prefix":
			value = "10.9.0.0/16"
		case "host-ip":
			value = "10.9.0.1"
		}
		m[Settings[i].Name] = value
	}
	_, err := setupOn(testDriver(t), nil, m)
	if msg, _ := fixable(t, err); msg != setupCommand+" needs an elevated shell" {
		return msg
	}
	return ""
}

// TestSetupFlags: what the reading of a command's flags takes from a text.
func TestSetupFlags(t *testing.T) {
	got := setupFlags("run `" + setupCommand + " --network <name> --nat-prefix <a larger " +
		"prefix> --host-ip 10.0.0.1` there, or " + setupCommand + " --network dev, or " +
		setupCommand + " needs")
	want := []map[string]string{
		{"network": "<name>", "nat-prefix": "<a larger prefix>", "host-ip": "10.0.0.1"},
		{"network": "dev"}, {}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Errorf("command %d: %v, want %v", i, got[i], want[i])
		}
		for k, v := range want[i] {
			if got[i][k] != v {
				t.Errorf("command %d: --%s %q, want %q", i, k, got[i][k], v)
			}
		}
	}
	d := map[string]string{"network": "<name>", "nat-prefix": "<prefix>"}
	if got := refusedBySetup(t, d); got != "--nat-prefix 10.9.0.0/16 was given without "+
		"--host-ip" {
		t.Errorf("a prefix alone: %q", got)
	}
	if got := refusedBySetup(t, map[string]string{"nat-prefix": "<prefix>",
		"host-ip": "<an address>"}); got != "setup makes a durable network, and none "+
		"was named" {
		t.Errorf("no network: %q", got)
	}
	if got := refusedBySetup(t, map[string]string{"network": "dev", "slots": "2"}); got !=
		"setup has no flag --slots" {
		t.Errorf("a flag setup does not have: %q", got)
	}
}

// TestSetupCommandsAreAccepted: every setup command the driver names, in a
// fix or any other text of its source and in docs/driver.md, is one setup's
// own checks of its arguments accept. The one text that names the command
// with no flag is setup's own refusal of a shell that is not elevated.
func TestSetupCommandsAreAccepted(t *testing.T) {
	texts := map[string]string{}
	fset := token.NewFileSet()
	for name, src := range driverSources(t) {
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			switch x := e.(type) {
			case *ast.BasicLit:
			case *ast.BinaryExpr:
				if x.Op != token.ADD {
					return true
				}
			default:
				return true
			}
			texts[fset.Position(e.Pos()).String()] = joinedText(e)
			return false
		})
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "driver.md"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(doc), "\n") {
		texts["docs/driver.md:"+strconv.Itoa(i+1)] = line
	}
	// The texts built at run time, as they are printed.
	link := buildlink.Default()
	for name, err := range map[string]error{
		"overlap, a NAT on the host": checkNATOverlap("dev-nat", link.Net, link),
		"overlap, no NAT yet":        checkNATOverlap("", link.Net, link),
		"no free address": func() error {
			_, err := allocRelayIP(protocol.ServiceNAT,
				netip.MustParsePrefix("10.200.0.0/31"),
				netip.MustParseAddr("10.200.0.1"), nil)
			return err
		}(),
		"a network name": checkNetworkName("Bad_Name"),
		"a network with no NAT": func() error {
			_, err := predictNAT(hostFacts{}, "dev")
			return err
		}(),
	} {
		var fe *driver.FixableError
		if !errors.As(err, &fe) {
			t.Fatalf("%s: %v", name, err)
		}
		texts[name] = fe.Fix
	}
	commands := 0
	for where, text := range texts {
		for _, flags := range setupFlags(text) {
			if len(flags) == 0 && strings.Contains(text, setupCommand+" needs an elevated") {
				continue
			}
			commands++
			if refusal := refusedBySetup(t, flags); refusal != "" {
				t.Errorf("%s names a setup command that setup refuses (%s):\n%s",
					where, refusal, text)
			}
		}
	}
	if commands < 10 {
		t.Errorf("only %d setup commands were found", commands)
	}
}

// TestFixesAreInTheReference: the fixes whose text this test builds are in
// docs/driver.md as the driver prints them, the names of a host aside.
func TestFixesAreInTheReference(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "driver.md"))
	if err != nil {
		t.Fatal(err)
	}
	plain := func(s string) string {
		return strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "")), " ")
	}
	doc := plain(string(b))
	link := buildlink.Default()
	_, timeout := switchOutcome("aaaaaaaa", protocol.Response{Version: protocol.Version,
		Error: &protocol.Error{Code: protocol.CodeTimeout, Message: "m"}})
	_, full := allocRelayIP("<the NAT>", netip.MustParsePrefix("10.200.0.0/31"),
		netip.MustParseAddr("10.200.0.1"), nil)
	for name, err := range map[string]error{
		"overlap, a NAT on the host": checkNATOverlap("<the NAT>", link.Net, link),
		"no free address":            full,
		"teardown_network timed out": timeout,
	} {
		_, fix := fixable(t, err)
		fix = strings.ReplaceAll(fix, "aaaaaaaa", "<id>")
		fix = strings.ReplaceAll(fix, "outside "+link.Net.String(), "outside the NAT's prefix")
		if !strings.Contains(doc, plain(fix)) {
			t.Errorf("%s: docs/driver.md lacks the fix %q", name, plain(fix))
		}
	}
}
