//go:build measure

// Command fakesup is a stand-in for the los supervisor, for the Phase 2b
// checks against the real Slack (development plan): it runs
// `dist/slack-bot-mcp watch --format los`, names one post of the bot's as
// watched, acknowledges every stimulus, and prints what passes with the IDs
// and timestamps masked.
//
//	go run -tags measure ./work/fakesup -profile dev -work <dir> -post   # post a new parent
//	go run -tags measure ./work/fakesup -profile dev -work <dir>         # watch the same parent again
//	go run -tags measure ./work/fakesup -profile dev -work <dir> -cleanup
//
//	go run -tags measure ./work/fakesup -profile dev -work <dir> -tools  # Phase 3: the new tools through mcp
//
// The parent goes in the first private channel the bot is in. <dir> keeps
// the watch's state (state/) and the parent (parent.json) between runs, and
// the last action_token seen (action_token, mode 600), which is never
// printed: -tools passes it to search_slack.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
)

var (
	profile     = flag.String("profile", "dev", "the profile")
	work        = flag.String("work", "", "the directory kept between runs (absolute)")
	post        = flag.Bool("post", false, "post a new parent")
	cleanup     = flag.Bool("cleanup", false, "delete the parent and stop")
	useTools    = flag.Bool("tools", false, "call search_slack, search_joined and upload_file through mcp, and stop")
	searchQuery = flag.String("query", "slack-bot-mcp", "search_slack's query under -tools")
	searchOnly  = flag.Bool("search-only", false, "under -tools, call search_slack only")
	bin         = flag.String("bin", "dist/slack-bot-mcp", "the watch's binary")
)

type parent struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

var (
	ids    = regexp.MustCompile(`\b[CGDUWBTA][A-Z0-9]{6,}\b`)
	tss    = regexp.MustCompile(`\b\d{10}\.\d{6}\b`)
	tokens = regexp.MustCompile(`"action_token":"([^"]*)"`)
)

func mask(s string) string {
	s = tokens.ReplaceAllStringFunc(s, func(m string) string {
		return fmt.Sprintf(`"action_token":"<%d characters>"`, len(tokens.FindStringSubmatch(m)[1]))
	})
	return tss.ReplaceAllString(ids.ReplaceAllString(s, "<id>"), "<ts>")
}

var outMu sync.Mutex

func say(format string, args ...any) {
	outMu.Lock()
	defer outMu.Unlock()
	fmt.Printf("%s %s\n", time.Now().Format("15:04:05"), mask(fmt.Sprintf(format, args...)))
}

func main() {
	flag.Parse()
	if !filepath.IsAbs(*work) {
		fmt.Fprintln(os.Stderr, "-work must be an absolute path")
		os.Exit(2)
	}
	if err := run(); err != nil {
		say("error: %v", err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile})
	if err != nil {
		return err
	}
	w := writer.New(tok.Bot, slackapi.Options{})
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	ppath := filepath.Join(*work, "parent.json")
	var p parent
	if b, err := os.ReadFile(ppath); err == nil {
		json.Unmarshal(b, &p)
	}

	if *cleanup {
		if p.TS == "" {
			return fmt.Errorf("no parent to delete")
		}
		_, err := w.Call(ctx, writer.ChatDelete, slackapi.Args{"channel": p.Channel, "ts": p.TS})
		say("deleted the parent: %v", err)
		return nil
	}
	if *post {
		resp, err := r.Call(ctx, slackapi.UsersConversations, slackapi.Args{"types": "private_channel", "limit": 20})
		if err != nil {
			return err
		}
		var list struct {
			Channels []struct{ ID string } `json:"channels"`
		}
		resp.Decode(&list)
		if len(list.Channels) == 0 {
			return fmt.Errorf("the bot is in no private channel")
		}
		ch := list.Channels[0].ID
		resp, err = w.Call(ctx, writer.ChatPostMessage, slackapi.Args{"channel": ch,
			"text": "slack-bot-mcp watch check: please reply in this thread and add a reaction"})
		if err != nil {
			return err
		}
		var out parent
		resp.Decode(&out)
		out.Channel = ch
		p = out
		os.MkdirAll(*work, 0o700)
		b, _ := json.Marshal(p)
		if err := os.WriteFile(ppath, b, 0o600); err != nil {
			return err
		}
		say("posted the parent %s", p.TS)
	}
	if p.TS == "" {
		return fmt.Errorf("no parent: run with -post first")
	}
	if *useTools {
		return callTools(ctx, p)
	}

	cmd := exec.Command(*bin, "watch", "--format", "los", "--profile", *profile)
	cmd.Env = append(os.Environ(), "LOS_STATE_DIR="+filepath.Join(*work, "state"))
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	say("watch started")
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			say("stderr: %s", sc.Text())
		}
	}()
	var inMu sync.Mutex
	send := func(line string) {
		inMu.Lock()
		defer inMu.Unlock()
		io.WriteString(stdin, line+"\n")
	}
	send(fmt.Sprintf(`{"type":"watch","outputs":[{"work":"check","target":%q,"external_id":%q}]}`, p.Channel, p.TS))
	say("sent watch for the parent")

	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				say("NOT A CONTRACT LINE: %q", sc.Text())
				continue
			}
			switch m["type"] {
			case "stimulus":
				say("stimulus %s", sc.Text())
				if t := tokens.FindStringSubmatch(sc.Text()); t != nil {
					os.WriteFile(filepath.Join(*work, "action_token"), []byte(t[1]), 0o600)
				}
				send(fmt.Sprintf(`{"type":"ack","seq":%v}`, m["seq"]))
			case "health":
				say("health %s", sc.Text())
			default:
				say("other %s", sc.Text())
			}
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
		say("closing the watch's stdin")
		stdin.Close()
		<-done
	case <-done:
	}
	err = cmd.Wait()
	say("watch ended: %v", err)
	return nil
}
