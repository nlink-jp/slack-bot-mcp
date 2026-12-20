//go:build measure

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nlink-jp/mcp"
	"github.com/nlink-jp/mcp/client"
)

// callTools runs `slack-bot-mcp mcp` and calls the Phase 3 tools (development
// plan, Phase 3): search_slack with the saved action_token, search_joined,
// and upload_file into the parent's thread. It prints shapes and counts
// only, masked.
func callTools(ctx context.Context, p parent) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, *bin, "mcp", "--profile", *profile)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()
	conn, err := client.NewLineConn(out, in, func() { cmd.Process.Kill() }, client.LineOptions{})
	if err != nil {
		return err
	}
	c, err := client.Open(ctx, conn, client.Options{Client: mcp.Implementation{Name: "fakesup", Version: "0"}})
	if err != nil {
		return err
	}
	defer in.Close()

	call := func(name string, args map[string]any) {
		r, err := c.CallTool(ctx, name, args, nil)
		if err != nil {
			say("%s: %v", name, err)
			return
		}
		var b struct{ Text string }
		json.Unmarshal(r.Content[0], &b)
		if r.IsError {
			say("%s: error %s", name, b.Text)
			return
		}
		var v struct {
			Messages []struct {
				Channel, TS, User, Text, Permalink string
			} `json:"messages"`
			Incomplete any    `json:"incomplete"`
			Scanned    any    `json:"scanned"`
			FileID     string `json:"file_id"`
			Channel    string `json:"channel"`
			TS         string `json:"ts"`
		}
		json.Unmarshal([]byte(b.Text), &v)
		switch name {
		case "upload_file":
			say("%s: file_id set %v, channel is the parent's %v, ts set %v", name, v.FileID != "", v.Channel == p.Channel, v.TS != "")
		default:
			longest, links := 0, 0
			for _, m := range v.Messages {
				longest = max(longest, len([]rune(m.Text)))
				if len(m.Permalink) > 8 && m.Permalink[:8] == "https://" {
					links++
				}
			}
			say("%s: %d messages, longest text %d characters, %d permalinks, scanned %v, incomplete %v", name, len(v.Messages), longest, links, v.Scanned, v.Incomplete)
		}
	}

	if tok, err := os.ReadFile(filepath.Join(*work, "action_token")); err == nil {
		say("search_slack with the saved action_token (%d characters)", len(tok))
		call("search_slack", map[string]any{"action_token": string(tok), "query": "slack-bot-mcp"})
	} else {
		say("no saved action_token: mention the bot while the watch runs first")
	}
	call("search_joined", map[string]any{"query": "slack-bot-mcp", "days": 7})
	file := filepath.Join(*work, "upload-check.txt")
	if err := os.WriteFile(file, []byte(fmt.Sprintf("slack-bot-mcp upload_file check, %s\n", time.Now().Format(time.RFC3339))), 0o600); err != nil {
		return err
	}
	call("upload_file", map[string]any{"work_dir": *work, "path": "upload-check.txt", "channel": p.Channel, "thread_ts": p.TS, "title": "upload_file check"})
	// A protected place is refused on the real file system too.
	home, _ := os.UserHomeDir()
	call("upload_file", map[string]any{"work_dir": filepath.Join(home, ".config", "slack-bot-mcp"), "path": "config.toml", "channel": p.Channel})
	return nil
}
