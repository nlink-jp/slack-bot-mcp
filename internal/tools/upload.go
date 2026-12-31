package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/workdir"
	"github.com/nlink-jp/pathguard"
	pgwd "github.com/nlink-jp/pathguard/workdir"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// upload_file's bounds (design §3.4).
const (
	MaxUpload         = 50 << 20
	MaxTitle          = 255
	MaxInitialComment = 4000
)

const uploadHint = "upload_file takes the file to send from it."

// resolver is the work directory's judgement: pathguard's, with this
// server's settings and state directories protected (design §3.4).
func resolver(protected []string) workdir.Resolver {
	places := make([]pathguard.Place, 0, len(protected))
	for _, d := range protected {
		places = append(places, pathguard.ServerDir(d, "which holds its settings, with every profile's tokens, or the watch's state"))
	}
	return workdir.New(pgwd.Options{Protected: places, RequiredHint: uploadHint})
}

type uploadArgs struct {
	WorkDir        string  `json:"work_dir"`
	Path           string  `json:"path"`
	Channel        string  `json:"channel"`
	ThreadTS       *string `json:"thread_ts"`
	Title          *string `json:"title"`
	InitialComment *string `json:"initial_comment"`
}

type uploaded struct {
	FileID  string `json:"file_id"`
	Channel string `json:"channel"`
	TS      string `json:"ts,omitempty"`
	Note    string `json:"note,omitempty"`
}

func denied(path, reason, why string) error {
	return mcptool.NewError(toolerr.CodeWorkDirDenied, "path is refused: "+why).With("argument", "path").With("reason", reason)
}

// readUpload reads the file a call names: a relative path inside the work
// directory, with no link on the way, a regular file the Outbound policy
// lets leave the machine, at most 50 MiB.
func (h *handlers) readUpload(ctx context.Context, a uploadArgs) (string, []byte, error) {
	if len(h.slack.Protected) == 0 {
		// A resolver without this server's directories would let the
		// settings file, with every profile's tokens, leave the machine.
		return "", nil, mcptool.NewError(toolerr.CodeInternalError, "the server does not know where its settings are, so it sends no file")
	}
	r := resolver(h.slack.Protected)
	dir, err := r.Resolve(ctx, a.WorkDir)
	if err != nil {
		return "", nil, err
	}
	if a.Path == "" || !filepath.IsLocal(a.Path) {
		return "", nil, invalid("path", "path is a file's path relative to work_dir, inside it")
	}
	full := filepath.Join(dir, a.Path)
	where := workdir.Where(full)
	if reason, why := r.OutboundPath(full, where); why != "" {
		return "", nil, denied(a.Path, reason, why)
	}
	if where != full {
		return "", nil, invalid("path", "path goes through a symbolic link; name the file itself")
	}
	betweenCheckAndOpen()
	before, err := os.Lstat(full)
	if err != nil {
		return "", nil, invalid("path", "there is no file %s in work_dir", a.Path)
	}
	if !before.Mode().IsRegular() {
		return "", nil, invalid("path", "%s is not a regular file", a.Path)
	}
	if before.Size() > MaxUpload {
		return "", nil, mcptool.Errorf(toolerr.CodeFileTooLarge, "the file is %d bytes; at most %d (50 MiB) can be sent", before.Size(), MaxUpload)
	}
	f, err := openNoFollow(full)
	if err != nil {
		return "", nil, invalid("path", "%s cannot be opened", a.Path)
	}
	defer f.Close()
	changed := invalid("path", "%s changed while it was being checked, or goes through a link; try again", a.Path)
	now, err := f.Stat()
	if err != nil || !os.SameFile(before, now) || !now.Mode().IsRegular() {
		return "", nil, changed
	}
	// A folder on the way may have been swapped for a link after the
	// checks: judge again where the opened file actually is.
	if real, ok := whereOpen(f); !ok && canRealPath {
		// The system can say, and did not: refuse rather than skip.
		return "", nil, changed
	} else if ok {
		if !inside(dir, real) {
			return "", nil, changed
		}
		if reason, why := r.OutboundPath(full, real); why != "" {
			return "", nil, denied(a.Path, reason, why)
		}
	}
	body, err := io.ReadAll(io.LimitReader(f, MaxUpload+1))
	if err != nil {
		return "", nil, invalid("path", "%s cannot be read", a.Path)
	}
	if len(body) > MaxUpload {
		return "", nil, mcptool.Errorf(toolerr.CodeFileTooLarge, "the file is larger than %d bytes (50 MiB)", MaxUpload)
	}
	return filepath.Base(full), body, nil
}

// betweenCheckAndOpen lets a test change the files between the checks on the
// path and the opening.
var betweenCheckAndOpen = func() {}

// whereOpen is realPath; a test makes it fail.
var whereOpen = realPath

// inside reports whether the file real lies under the work directory dir,
// both as the system names them (the case of a name may differ from how it
// was typed on a file system that ignores case).
func inside(dir, real string) bool {
	if d, err := os.Open(dir); err == nil {
		if r, ok := realPath(d); ok {
			dir = r
		}
		d.Close()
	}
	rel, err := filepath.Rel(dir, real)
	return err == nil && filepath.IsLocal(rel)
}

// uploadFile sends a file to a channel or a thread (design §3.4):
// files.getUploadURLExternal, the body to files.slack.com without the token,
// then files.completeUploadExternal.
func (h *handlers) uploadFile(ctx context.Context, a uploadArgs) (any, error) {
	if err := checkChannel("channel", a.Channel); err != nil {
		return nil, err
	}
	if err := checkOptionalTS("thread_ts", a.ThreadTS); err != nil {
		return nil, err
	}
	if a.Title != nil && (*a.Title == "" || utf8.RuneCountInString(*a.Title) > MaxTitle) {
		return nil, invalid("title", "title is 1 to %d characters", MaxTitle)
	}
	if a.InitialComment != nil && (*a.InitialComment == "" || utf8.RuneCountInString(*a.InitialComment) > MaxInitialComment) {
		return nil, invalid("initial_comment", "initial_comment is 1 to %d characters", MaxInitialComment)
	}
	name, body, err := h.readUpload(ctx, a)
	if err != nil {
		return nil, err
	}
	// As post_message: a thread_ts naming no message is refused before
	// anything is sent (design §3.4).
	checked := true
	if a.ThreadTS != nil {
		if checked, err = h.threadExists(ctx, a.Channel, *a.ThreadTS); err != nil {
			return nil, err
		}
	}
	resp, err := h.slack.Write.Call(ctx, writer.FilesGetUploadURLExternal, slackapi.Args{"filename": name, "length": len(body)})
	if err != nil {
		return nil, toolerr.FromSlack(err)
	}
	var ticket struct {
		UploadURL string `json:"upload_url"`
		FileID    string `json:"file_id"`
	}
	if err := resp.Decode(&ticket); err != nil || ticket.UploadURL == "" || ticket.FileID == "" {
		return nil, mcptool.NewError(toolerr.CodeBadResponse, "Slack's answer has no upload URL")
	}
	if err := h.slack.Write.Upload(ctx, ticket.UploadURL, body, h.slack.AllowUpload); err != nil {
		if errors.Is(err, writer.ErrUploadURL) {
			return nil, mcptool.NewError(toolerr.CodeBadResponse, err.Error())
		}
		// Nothing shows in Slack before the upload is completed, so sending
		// the file again is harmless however far this got (design §2.4).
		return nil, mcptool.NewError(toolerr.CodeUnreachable, err.Error()).AsRetryable()
	}
	entry := map[string]string{"id": ticket.FileID}
	if a.Title != nil {
		entry["title"] = *a.Title
	}
	files, _ := json.Marshal([]map[string]string{entry})
	args := slackapi.Args{"files": string(files), "channel_id": a.Channel}
	if a.ThreadTS != nil {
		args["thread_ts"] = *a.ThreadTS
	}
	if a.InitialComment != nil {
		args["initial_comment"] = *a.InitialComment
	}
	resp, err = h.slack.Write.Call(ctx, writer.FilesCompleteUploadExternal, args)
	if err != nil {
		return nil, toolerr.FromSlack(err)
	}
	var done struct {
		Files []struct {
			ID     string `json:"id"`
			Shares map[string]map[string][]struct {
				TS string `json:"ts"`
			} `json:"shares"`
		} `json:"files"`
	}
	if err := resp.Decode(&done); err != nil || len(done.Files) == 0 || done.Files[0].ID == "" {
		return nil, toolerr.MaybeDone("Slack said ok, but its answer names no file")
	}
	out := uploaded{FileID: done.Files[0].ID, Channel: a.Channel}
	if !checked {
		// No history permission: whether the thread exists is not known,
		// and Slack's answer does not say where the file went.
		out.Note = "thread_ts could not be checked (the bot has no permission to read history): if no message " + *a.ThreadTS + " is in the channel, the file may be in the channel itself"
	}
	for _, kind := range done.Files[0].Shares {
		if s := kind[a.Channel]; len(s) > 0 && tsShape.MatchString(s[0].TS) {
			out.TS = s[0].TS
		}
	}
	return out, nil
}
