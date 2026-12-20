//go:build measure

package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nlink-jp/mcp/client"
)

// TestEndToEnd runs the built binary's mcp command against real Slack and uses
// every Phase 2a tool in the first private channel the bot is in (development
// plan, Phase 2a completion). It prints outcomes only, no IDs or text, and
// deletes what it posts.
func TestEndToEnd(t *testing.T) {
	bin, _ := filepath.Abs("../../dist/slack-bot-mcp")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "mcp", "--profile", *profile)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	conn, err := client.NewLineConn(out, in, func() { cmd.Process.Kill() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Open(ctx, conn, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	fmt.Println("tools:", names)

	call := func(name string, args any) (map[string]any, string) {
		b, _ := json.Marshal(args)
		r, err := c.CallTool(ctx, name, json.RawMessage(b), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var block struct{ Text string }
		json.Unmarshal(r.Content[0], &block)
		var v map[string]any
		json.Unmarshal([]byte(block.Text), &v)
		if r.IsError {
			return v, fmt.Sprint(v["code"])
		}
		return v, ""
	}
	say := func(what string, ok bool) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			t.Fail()
		}
		fmt.Println(mark, what)
	}

	list, _ := call("list_channels", map[string]any{})
	var ch string
	for _, x := range list["channels"].([]any) {
		m := x.(map[string]any)
		if m["is_private"] == true {
			ch = m["id"].(string)
			break
		}
	}
	say("list_channels finds a private channel", ch != "")
	if ch == "" {
		return
	}

	var made []string
	defer func() {
		for _, ts := range made {
			if _, e := call("delete_message", map[string]any{"channel": ch, "ts": ts}); e != "" {
				fmt.Println("FAIL delete_message:", e)
			}
		}
	}()
	p, e := call("post_message", map[string]any{"channel": ch, "text": "slack-bot-mcp end-to-end check: parent"})
	parent, _ := p["ts"].(string)
	say("post_message posts", e == "" && parent != "")
	if parent == "" {
		return
	}
	made = append(made, parent)
	r, e := call("post_message", map[string]any{"channel": ch, "text": "slack-bot-mcp end-to-end check: reply", "thread_ts": parent})
	reply, _ := r["ts"].(string)
	say("post_message replies in the thread", e == "" && r["thread_ts"] == parent && r["in_thread"] == nil)
	made = append([]string{reply}, made...)
	_, e = call("post_message", map[string]any{"channel": ch, "text": "slack-bot-mcp end-to-end check: must not appear", "thread_ts": "1000000000.000001"})
	say("post_message refuses a thread_ts naming no message", e == "invalid_arguments")

	a, e := call("add_reaction", map[string]any{"channel": ch, "ts": parent, "name": ":eyes:"})
	say("add_reaction adds", e == "" && a["added"] == true)
	a, e = call("add_reaction", map[string]any{"channel": ch, "ts": parent, "name": "eyes"})
	say("add_reaction again is not an error", e == "" && a["already"] == true)

	u, e := call("update_message", map[string]any{"channel": ch, "ts": parent, "text": "slack-bot-mcp end-to-end check: parent, edited"})
	say("update_message edits", e == "" && u["ts"] == parent)

	time.Sleep(2 * time.Second)
	h, e := call("read_channel", map[string]any{"channel": ch, "limit": 5})
	var bot string
	found := false
	if e == "" {
		for _, x := range h["messages"].([]any) {
			m := x.(map[string]any)
			if m["ts"] == parent {
				found = m["text"] == "slack-bot-mcp end-to-end check: parent, edited" && m["reply_count"] == float64(1) && len(m["reactions"].([]any)) == 1
				bot, _ = m["user"].(string)
			}
		}
	}
	say("read_channel shows the edited parent with its reply and reaction", found)
	th, e := call("read_thread", map[string]any{"channel": ch, "thread_ts": parent})
	say("read_thread gives parent and reply", e == "" && len(th["messages"].([]any)) == 2)
	one, e := call("read_thread", map[string]any{"channel": ch, "thread_ts": parent, "message_ts": reply})
	say("read_thread message_ts reads one text", e == "" && one["text"] == "slack-bot-mcp end-to-end check: reply" && one["next_offset"] == nil)
	_, e = call("read_channel", map[string]any{"channel": "C0000000000"})
	say("read_channel on a missing channel is not_in_channel", e == "not_in_channel")

	g, e := call("get_user", map[string]any{"user": bot})
	say("get_user finds the bot", e == "" && g["is_bot"] == true)
	_, e = call("get_usage", map[string]any{})
	say("get_usage answers", e == "")
	say("all nine tools listed", len(names) == 9 && slices.Contains(names, "get_usage"))
}

// TestToolList prints the tools the running server shows and what calling
// add_reaction answers: after reactions:write is taken from the token, the
// tool is gone (RFP success criterion 2).
func TestToolList(t *testing.T) {
	bin, _ := filepath.Abs("../../dist/slack-bot-mcp")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "mcp", "--profile", *profile)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	conn, err := client.NewLineConn(out, in, func() { cmd.Process.Kill() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Open(ctx, conn, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	fmt.Println("tools:", names)
	_, err = c.CallTool(ctx, "add_reaction", json.RawMessage(`{"channel":"C0000000000","ts":"1000000000.000001","name":"eyes"}`), nil)
	fmt.Println("calling add_reaction:", err)
}
