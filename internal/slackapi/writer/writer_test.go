package writer

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

// Every method of the Writer, and what a cut connection makes of it: only the
// one that prepares an upload may be repeated blindly (design §2.4). The list
// is held to the package's declarations, so a method added later must be
// placed here.
func TestWhichMethodsMayBeDone(t *testing.T) {
	want := map[string]struct {
		m    Method
		kind string
	}{
		"ChatPostMessage":             {ChatPostMessage, slackapi.KindMaybeDone},
		"ChatUpdate":                  {ChatUpdate, slackapi.KindMaybeDone},
		"ChatDelete":                  {ChatDelete, slackapi.KindMaybeDone},
		"ReactionsAdd":                {ReactionsAdd, slackapi.KindMaybeDone},
		"FilesCompleteUploadExternal": {FilesCompleteUploadExternal, slackapi.KindMaybeDone},
		"FilesGetUploadURLExternal":   {FilesGetUploadURLExternal, slackapi.KindUnreachable},
	}
	file, err := parser.ParseFile(token.NewFileSet(), "writer.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	for _, d := range file.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, spec := range g.Specs {
			for _, n := range spec.(*ast.ValueSpec).Names {
				declared++
				if _, ok := want[n.Name]; !ok {
					t.Errorf("%s is not in this test", n.Name)
				}
			}
		}
	}
	if declared != len(want) {
		t.Errorf("%d methods declared, %d here", declared, len(want))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	w := New("xoxb-test-token-0000", slackapi.Options{BaseURL: srv.URL})
	for name, c := range want {
		_, err := w.Call(context.Background(), c.m, nil)
		var se *slackapi.Error
		if !errors.As(err, &se) || se.Kind != c.kind {
			t.Errorf("%s: %v, want %s", name, err, c.kind)
		}
	}
}
