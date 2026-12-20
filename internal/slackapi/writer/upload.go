package writer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// FilesHost is the only host a file's body is sent to (design §3.4).
const FilesHost = "files.slack.com"

// UploadTimeout bounds sending one file's body.
const UploadTimeout = 5 * time.Minute

// UploadURL reports whether Slack's upload URL may be sent a file: https on
// files.slack.com, with no user information.
func UploadURL(u *url.URL) bool {
	return u.Scheme == "https" && u.Host == FilesHost && u.User == nil
}

// ErrUploadURL: Slack's upload URL was not one a file may be sent to.
var ErrUploadURL = errors.New("Slack's upload URL is not https on " + FilesHost)

// Upload sends a file's body to the URL files.getUploadURLExternal returned
// (design §3.4): no token goes with it, and a redirect is not followed. allow
// decides whether the URL may be used; nil means UploadURL. Errors never
// quote the URL, which names the upload.
func (w *Writer) Upload(ctx context.Context, raw string, body []byte, allow func(*url.URL) bool) error {
	if allow == nil {
		allow = UploadURL
	}
	u, err := url.Parse(raw)
	if err != nil || !allow(u) {
		return ErrUploadURL
	}
	ctx, cancel := context.WithTimeout(ctx, UploadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return ErrUploadURL
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error quotes the URL
		}
		return fmt.Errorf("sending the file to %s: %w", FilesHost, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sending the file to %s: HTTP %d", FilesHost, resp.StatusCode)
	}
	return nil
}
