package tools

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool/tooltest"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// fileHost stands for files.slack.com: it records what it was sent.
type fileHost struct {
	mu   sync.Mutex
	body []byte
	auth string
	srv  *httptest.Server
}

func newFileHost(t *testing.T) *fileHost {
	h := &fileHost{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/upload", http.StatusFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.body, h.auth = b, r.Header.Get("Authorization")
		h.mu.Unlock()
	}))
	t.Cleanup(h.srv.Close)
	return h
}

type uploadSetup struct {
	f         *fakeSlack
	host      *fileHost
	work      string
	protected string
	uploadURL string
}

func newUpload(t *testing.T) *uploadSetup {
	u := &uploadSetup{host: newFileHost(t), work: t.TempDir(), protected: t.TempDir()}
	u.uploadURL = u.host.srv.URL + "/upload"
	u.f = &fakeSlack{answers: map[string]func(map[string]any) string{
		"conversations.replies": func(a map[string]any) string {
			if a["ts"] == "1000000000.000001" {
				return `{"ok":false,"error":"thread_not_found"}`
			}
			return `{"ok":true,"messages":[]}`
		},
		"files.getUploadURLExternal": func(map[string]any) string {
			return fmt.Sprintf(`{"ok":true,"upload_url":%q,"file_id":"F0TEST01"}`, u.uploadURL)
		},
		"files.completeUploadExternal": func(a map[string]any) string {
			return fmt.Sprintf(`{"ok":true,"files":[{"id":"F0TEST01","shares":{"private":{%q:[{"ts":"1712345678.000300"}]}}}]}`, a["channel_id"])
		},
	}}
	return u
}

func (u *uploadSetup) open(t *testing.T, allowTestHost bool) *client.Client {
	host, _ := url.Parse(u.host.srv.URL)
	return openWith(t, u.f, all, func(s *Slack) {
		s.Protected = []string{u.protected}
		if allowTestHost {
			s.AllowUpload = func(x *url.URL) bool { return x.Host == host.Host }
		}
	})
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// upload_file sends the file to the upload URL without the token, then
// completes it in the channel or thread (design §3.4).
func TestUploadFile(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "report.txt"), "the report")
	c := u.open(t, true)
	var out uploaded
	result(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"report.txt","channel":"C0TEST01","thread_ts":"1712345678.000100","title":"Report","initial_comment":"here"}`, u.work)), &out)
	if out.FileID != "F0TEST01" || out.Channel != "C0TEST01" || out.TS != "1712345678.000300" {
		t.Errorf("result %+v", out)
	}
	if string(u.host.body) != "the report" || u.host.auth != "" {
		t.Errorf("sent %q with authorization %q", u.host.body, u.host.auth)
	}
	if a := u.f.last(t, "files.getUploadURLExternal"); a["filename"] != "report.txt" || a["length"] != "10" {
		t.Errorf("asked %v", a)
	}
	a := u.f.last(t, "files.completeUploadExternal")
	if a["channel_id"] != "C0TEST01" || a["thread_ts"] != "1712345678.000100" || a["initial_comment"] != "here" || !strings.Contains(a["files"].(string), `"title":"Report"`) {
		t.Errorf("completed %v", a)
	}
	// A thread_ts naming no message is refused before anything is sent.
	before := u.f.count("files.getUploadURLExternal")
	e := toolError(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"report.txt","channel":"C0TEST01","thread_ts":"1000000000.000001"}`, u.work)), toolerr.CodeInvalidArguments)
	if e.Details["argument"] != "thread_ts" || u.f.count("files.getUploadURLExternal") != before {
		t.Errorf("%+v, %d uploads begun", e, u.f.count("files.getUploadURLExternal")-before)
	}
}

// What upload_file refuses before anything reaches Slack (design §3.4,
// §8.1).
func TestUploadFileRefusals(t *testing.T) {
	u := newUpload(t)
	c := u.open(t, true)
	other := t.TempDir()
	write(t, filepath.Join(u.protected, "config.toml"), "bot_token = \"xoxb-...\"")
	write(t, filepath.Join(u.work, ".env"), "SECRET=1")
	write(t, filepath.Join(other, "plain.txt"), "plain")
	os.Symlink(filepath.Join(u.protected, "config.toml"), filepath.Join(u.work, "settings"))
	os.Symlink(filepath.Join(other, "plain.txt"), filepath.Join(u.work, "link.txt"))
	os.Mkdir(filepath.Join(u.work, "dir"), 0o700)
	big, _ := os.Create(filepath.Join(u.work, "big.bin"))
	big.Truncate(MaxUpload + 1)
	big.Close()

	call := func(work, path string) *client.ToolResult {
		return tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":%q,"channel":"C0TEST01"}`, work, path))
	}
	for _, x := range []struct{ work, path, code string }{
		{u.protected, "config.toml", toolerr.CodeWorkDirDenied},              // the settings directory
		{u.work, "settings", toolerr.CodeWorkDirDenied},                      // a link into it
		{u.work, ".env", toolerr.CodeWorkDirDenied},                          // a credential file
		{u.work, "link.txt", toolerr.CodeInvalidArguments},                   // any link
		{u.work, "dir", toolerr.CodeInvalidArguments},                        // not a regular file
		{u.work, "missing.txt", toolerr.CodeInvalidArguments},                // nothing there
		{u.work, "../" + filepath.Base(other), toolerr.CodeInvalidArguments}, // outside work_dir
		{u.work, filepath.Join(other, "plain.txt"), toolerr.CodeInvalidArguments},
		{u.work, "big.bin", toolerr.CodeFileTooLarge},
		{"relative", "x", toolerr.CodeWorkDirInvalid},
		{filepath.Join(u.work, "nowhere"), "x", toolerr.CodeWorkDirNotFound},
	} {
		e, ok := tooltest.ToolError(call(x.work, x.path))
		if !ok || e.Code != x.code {
			t.Errorf("%s in %s: %+v, want %s", x.path, x.work, e, x.code)
		}
	}
	toolError(t, tooltest.Call(t, c, "upload_file", `{"path":"x","channel":"C0TEST01"}`), toolerr.CodeWorkDirRequired)
	write(t, filepath.Join(u.work, "ok.txt"), "ok")
	for _, args := range []string{
		`"channel":"nope"`,
		`"channel":"C0TEST01","thread_ts":"1"`,
		`"channel":"C0TEST01","title":"` + strings.Repeat("t", MaxTitle+1) + `"`,
		`"channel":"C0TEST01","initial_comment":""`,
	} {
		toolError(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt",%s}`, u.work, args)), toolerr.CodeInvalidArguments)
	}
	if n := u.f.count("files.getUploadURLExternal"); n != 0 {
		t.Errorf("Slack was asked %d times", n)
	}

	// Without its own directories the server sends nothing.
	c = openWith(t, u.f, all, nil)
	toolError(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt","channel":"C0TEST01"}`, u.work)), toolerr.CodeInternalError)
}

// An upload URL off files.slack.com, or one that redirects, gets no file.
func TestUploadFileURL(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "ok.txt"), "ok")
	args := fmt.Sprintf(`{"work_dir":%q,"path":"ok.txt","channel":"C0TEST01"}`, u.work)
	toolError(t, tooltest.Call(t, u.open(t, false), "upload_file", args), toolerr.CodeBadResponse)
	u.uploadURL = u.host.srv.URL + "/redirect"
	toolError(t, tooltest.Call(t, u.open(t, true), "upload_file", args), toolerr.CodeUnreachable)
	if u.host.body != nil || u.f.count("files.completeUploadExternal") != 0 {
		t.Errorf("the file went somewhere: %q", u.host.body)
	}
}

// The work directory's codes in get_usage are the ones mcptool/workdir
// returns.
func TestWorkDirCodes(t *testing.T) {
	for _, p := range [][2]string{
		{toolerr.CodeWorkDirRequired, workdir.CodeRequired},
		{toolerr.CodeWorkDirInvalid, workdir.CodeInvalid},
		{toolerr.CodeWorkDirNotFound, workdir.CodeNotFound},
		{toolerr.CodeWorkDirNotWritable, workdir.CodeNotWritable},
		{toolerr.CodeWorkDirDenied, workdir.CodeDenied},
	} {
		if p[0] != p[1] {
			t.Errorf("%s is %s in mcptool/workdir", p[0], p[1])
		}
	}
}

// A folder on the way swapped for a link after the checks: the file actually
// opened is judged again, and nothing is sent (the review of 8866a08).
func TestUploadFileSwappedForALink(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("this system cannot say where an open file is")
	}
	u := newUpload(t)
	c := u.open(t, true)
	sub := filepath.Join(u.work, "sub")
	os.Mkdir(sub, 0o700)
	write(t, filepath.Join(sub, "a.txt"), "ordinary")
	write(t, filepath.Join(u.protected, "a.txt"), "bot_token = \"xoxb-...\"")
	betweenCheckAndOpen = func() {
		os.Rename(sub, sub+".old")
		os.Symlink(u.protected, sub)
	}
	t.Cleanup(func() { betweenCheckAndOpen = func() {} })
	e := toolError(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"sub/a.txt","channel":"C0TEST01"}`, u.work)), toolerr.CodeInvalidArguments)
	if !strings.Contains(e.Message, "changed") {
		t.Errorf("%+v", e)
	}
	if u.f.count("files.getUploadURLExternal") != 0 {
		t.Error("Slack was asked")
	}
}

// realPath names the opened file as the system does.
func TestRealPath(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("this system cannot say where an open file is")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "x"), "x")
	f, err := os.Open(filepath.Join(dir, "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want, _ := filepath.EvalSymlinks(filepath.Join(dir, "x"))
	if got, ok := realPath(f); !ok || got != want {
		t.Errorf("realPath = %q %v, want %q", got, ok, want)
	}
	if !inside(dir, want) || inside(dir, filepath.Dir(dir)) || inside(filepath.Join(dir, "y"), want) {
		t.Error("inside")
	}
}

// Where the system can say where an open file is and does not, the file is
// refused rather than sent unchecked (design §3.4).
func TestUploadFileRealPathFails(t *testing.T) {
	if !canRealPath {
		t.Skip("this system cannot say where an open file is")
	}
	u := newUpload(t)
	c := u.open(t, true)
	write(t, filepath.Join(u.work, "a.txt"), "ordinary")
	whereOpen = func(*os.File) (string, bool) { return "", false }
	defer func() { whereOpen = realPath }()
	toolError(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"a.txt","channel":"C0TEST01"}`, u.work)), toolerr.CodeInvalidArguments)
	if n := u.f.count("files.getUploadURLExternal"); n != 0 {
		t.Errorf("%d uploads begun", n)
	}
}

// Without a history permission thread_ts cannot be checked: the file is
// sent, and the result says so (design §3.4).
func TestUploadFileUncheckedThread(t *testing.T) {
	u := newUpload(t)
	write(t, filepath.Join(u.work, "a.txt"), "ordinary")
	host, _ := url.Parse(u.host.srv.URL)
	c := openWith(t, u.f, []string{"files:write"}, func(s *Slack) {
		s.Protected = []string{u.protected}
		s.AllowUpload = func(x *url.URL) bool { return x.Host == host.Host }
	})
	var out uploaded
	result(t, tooltest.Call(t, c, "upload_file", fmt.Sprintf(`{"work_dir":%q,"path":"a.txt","channel":"C0TEST01","thread_ts":"1000000000.000001"}`, u.work)), &out)
	if !strings.Contains(out.Note, "could not be checked") || u.f.count("conversations.replies") != 0 {
		t.Errorf("note %q, %d checks", out.Note, u.f.count("conversations.replies"))
	}
}
