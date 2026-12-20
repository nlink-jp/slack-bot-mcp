package toolerr_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

var fromMCPTool = map[string]string{
	"CodeInvalidArguments": mcptool.CodeInvalidArguments,
	"CodeMissingArgument":  mcptool.CodeMissingArgument,
	"CodeInternal":         mcptool.CodeInternal,
}

// declaredCodes reads every Code* constant of toolerr.go, so a code added
// later is held to the list too (knowledge "Hold the manual's error table to
// the code's constants with a test that reads the source").
func declaredCodes(t *testing.T) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "toolerr.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, d := range file.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if len(n.Name) <= 4 || n.Name[:4] != "Code" {
					continue
				}
				var value string
				switch v := vs.Values[i].(type) {
				case *ast.BasicLit:
					value, _ = strconv.Unquote(v.Value)
				case *ast.SelectorExpr:
					s, ok := fromMCPTool[v.Sel.Name]
					if !ok {
						t.Fatalf("%s takes a value this test cannot read", n.Name)
					}
					value = s
				default:
					t.Fatalf("%s: a value this test cannot read", n.Name)
				}
				if out[value] {
					t.Errorf("%s repeats %q", n.Name, value)
				}
				out[value] = true
			}
		}
	}
	return out
}

func TestEveryCodeIsDocumentedOnce(t *testing.T) {
	declared := declaredCodes(t)
	if len(declared) < 10 {
		t.Fatalf("read %d codes; the test is watching too little", len(declared))
	}
	rows := map[string]int{}
	for _, c := range toolerr.Codes {
		rows[c.Code]++
		if c.Code == "" || c.Cause == "" || c.Recovery == "" || c.Retryable == "" {
			t.Errorf("a row has an empty column: %+v", c)
		}
		if !declared[c.Code] {
			t.Errorf("Codes documents %q, which no constant declares", c.Code)
		}
	}
	for code := range declared {
		if rows[code] != 1 {
			t.Errorf("%s has %d rows, want 1", code, rows[code])
		}
	}
}
