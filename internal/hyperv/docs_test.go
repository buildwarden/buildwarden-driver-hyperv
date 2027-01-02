package hyperv

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// leadingText is the text a format begins with, up to its first verb: the
// string literals joined by + at its start. A format that begins with
// anything else has none.
func leadingText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return ""
		}
		s, _ := strconv.Unquote(x.Value)
		if i := strings.IndexByte(s, '%'); i >= 0 {
			return s[:i] + "\x00"
		}
		return s
	case *ast.BinaryExpr:
		left := leadingText(x.X)
		if left == "" || strings.HasSuffix(left, "\x00") {
			return left
		}
		if right := leadingText(x.Y); right != "" {
			return left + right
		}
		return left + "\x00"
	}
	return ""
}

// TestMessagesAreInTheReference: the fixable messages the driver prints are
// in docs/driver.md. For each driver.Fixable call of the driver's source,
// the text its message begins with, up to the first value, must be in the
// reference as it is written in the code. A message that begins with a
// value, or is built elsewhere and passed whole, is not seen by this test.
func TestMessagesAreInTheReference(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "driver.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(string(b)), " ")
	fset := token.NewFileSet()
	checked := 0
	for name, src := range driverSources(t) {
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Fixable" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "driver" {
				return true
			}
			text := strings.TrimSuffix(leadingText(call.Args[1]), "\x00")
			text = strings.Join(strings.Fields(text), " ")
			// A message that is all value has no text of its own to look for.
			if len(text) < 12 {
				return true
			}
			checked++
			if !strings.Contains(doc, text) {
				t.Errorf("%s: docs/driver.md lacks the message %q",
					fset.Position(call.Pos()), text)
			}
			return true
		})
	}
	if checked < 50 {
		t.Errorf("only %d messages were looked for", checked)
	}
}
