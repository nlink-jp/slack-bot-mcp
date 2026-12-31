package tools

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// Every tool that writes: when Slack took the request and the connection was
// cut, the answer is maybe_done, not retryable, says to look first, and the
// request was made once (design §3.5; the duplicate posts of 2026-12-31).
func TestCutWritesAreMaybeDone(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "ok.txt"), "ok")
	for _, c := range []struct{ tool, method, args string }{
		{"post_message", "chat.postMessage", `{"channel":"C0TEST01","text":"x"}`},
		{"post_message", "chat.postMessage", `{"channel":"C0TEST01","text":"x","thread_ts":"1712345678.000100"}`},
		{"update_message", "chat.update", `{"channel":"C0TEST01","ts":"1712345678.000100","text":"x"}`},
		{"delete_message", "chat.delete", `{"channel":"C0TEST01","ts":"1712345678.000100"}`},
		{"add_reaction", "reactions.add", `{"channel":"C0TEST01","ts":"1712345678.000100","name":"eyes"}`},
		{"upload_file", "files.completeUploadExternal", fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt","channel":"C0TEST01"}`, u.work)},
	} {
		u.f.cut = map[string]bool{c.method: true}
		before := u.f.count(c.method)
		e := toolError(t, tooltest.Call(t, u.open(t, true), c.tool, c.args), toolerr.CodeMaybeDone)
		if e.Retryable || !strings.Contains(e.Message, "read the channel or the thread to check") {
			t.Errorf("%s: %+v", c.tool, e)
		}
		if n := u.f.count(c.method) - before; n != 1 {
			t.Errorf("%s: %s was called %d times", c.tool, c.method, n)
		}
	}
}

// Slack said ok, but its answer lacks what the tool returns: it was done.
func TestOKWithoutItsValuesIsMaybeDone(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "ok.txt"), "ok")
	bare := func(map[string]any) string { return `{"ok":true}` }
	for _, m := range []string{"chat.postMessage", "chat.update", "files.completeUploadExternal"} {
		u.f.answers[m] = bare
	}
	c := u.open(t, true)
	for tool, args := range map[string]string{
		"post_message":   `{"channel":"C0TEST01","text":"x"}`,
		"update_message": `{"channel":"C0TEST01","ts":"1712345678.000100","text":"x"}`,
		"upload_file":    fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt","channel":"C0TEST01"}`, u.work),
	} {
		if e := toolError(t, tooltest.Call(t, c, tool, args), toolerr.CodeMaybeDone); e.Retryable {
			t.Errorf("%s: %+v", tool, e)
		}
	}
}

// What a writing tool does before it writes: a cut there wrote nothing, so
// trying again is right.
func TestCutBeforeTheWriteIsUnreachable(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "ok.txt"), "ok")
	file := fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt","channel":"C0TEST01","thread_ts":"1712345678.000100"}`, u.work)
	for _, c := range []struct{ tool, method, args, never string }{
		{"post_message", "conversations.replies", `{"channel":"C0TEST01","text":"x","thread_ts":"1712345678.000100"}`, "chat.postMessage"},
		{"upload_file", "conversations.replies", file, "files.getUploadURLExternal"},
		{"upload_file", "files.getUploadURLExternal", file, "files.completeUploadExternal"},
	} {
		u.f.cut = map[string]bool{c.method: true}
		e := toolError(t, tooltest.Call(t, u.open(t, true), c.tool, c.args), toolerr.CodeUnreachable)
		if !e.Retryable || u.f.count(c.never) != 0 {
			t.Errorf("%s cut at %s: %+v, %d calls of %s", c.tool, c.method, e, u.f.count(c.never), c.never)
		}
		u.f.calls = nil
	}
}
