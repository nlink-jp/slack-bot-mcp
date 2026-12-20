//go:build measure

package measure

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
)

var (
	queries = flag.String("queries", "the,slack,a,の,テスト", "comma-separated queries; the first with more than 2 results is used")
	wait    = flag.Duration("wait", 30*time.Minute, "how long to wait for a mention")
)

// tokenCatcher keeps the first action_token a mention or DM carries. It
// acknowledges every event, so Slack does not send them again.
type tokenCatcher struct{ got chan string }

func (h *tokenCatcher) Frame(time.Time) {}
func (h *tokenCatcher) Event(e socketmode.Event) bool {
	var p struct {
		Event struct {
			Type        string `json:"type"`
			ActionToken string `json:"action_token"`
		} `json:"event"`
	}
	if json.Unmarshal(e.Payload, &p) == nil && p.Event.ActionToken != "" {
		fmt.Printf("action_token arrived on a %q event (length %d)\n", p.Event.Type, len(p.Event.ActionToken))
		select {
		case h.got <- p.Event.ActionToken:
		default:
		}
	}
	return true
}
func (h *tokenCatcher) Connected(bool)                      {}
func (h *tokenCatcher) Lost()                               {}
func (h *tokenCatcher) Fault(string, bool)                  {}
func (h *tokenCatcher) Suspect(time.Time, socketmode.Split) {}
func (h *tokenCatcher) SplitConfirmed(socketmode.Split)     {}
func (h *tokenCatcher) SplitCleared(bool)                   {}

type searchPage struct {
	Results struct {
		Messages []struct {
			Channel string `json:"channel_id"`
			TS      string `json:"message_ts"`
			Content string `json:"content"`
		} `json:"messages"`
	} `json:"results"`
	PageLimitReached bool `json:"page_limit_reached"`
	Meta             struct {
		NextCursor string   `json:"next_cursor"`
		Warnings   []string `json:"warnings"`
	} `json:"response_metadata"`
	Warning string `json:"warning"`
}

// TestSearchArgs is measurement M6 (development plan, Phase 3): whether
// assistant.search.context's limit and cursor take effect, and how it answers
// wrong values. It waits for someone to mention the bot (or DM it) to get an
// action_token, then calls the method about once every 7 seconds (the method
// allows about 10 a minute). It prints counts and Slack's error names only:
// no IDs, no text, no token.
//
//	go test -tags measure -count=1 -v -timeout 40m -run TestSearchArgs ./work/measure -args -profile dev
func TestSearchArgs(t *testing.T) {
	tok, err := config.Resolve(config.OSEnv(), config.Request{Profile: *profile, NeedApp: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := slackapi.NewReader(tok.Bot, slackapi.Options{})
	h := &tokenCatcher{got: make(chan string, 1)}
	sm := socketmode.New(socketmode.Options{App: slackapi.NewReader(tok.App, slackapi.Options{}), Log: func(s string) { fmt.Println(s) }}, h)
	done := make(chan struct{})
	go func() { sm.Run(ctx); close(done) }()
	fmt.Printf("%s waiting for a mention of the bot or a DM to it\n", time.Now().Format("15:04:05"))
	var at string
	select {
	case at = <-h.got:
	case <-time.After(*wait):
		cancel()
		<-done
		t.Fatal("no action_token arrived")
	}
	cancel()
	<-done
	got := time.Now()

	last := time.Time{}
	call := func(args slackapi.Args) (searchPage, string) {
		if d := 7*time.Second - time.Since(last); d > 0 {
			time.Sleep(d)
		}
		last = time.Now()
		args["action_token"] = at
		resp, err := r.Call(context.Background(), slackapi.AssistantSearchContext, args)
		var p searchPage
		if err != nil {
			return p, answer(resp, err).Error
		}
		if err := json.Unmarshal(resp.Body, &p); err != nil {
			return p, "undecodable"
		}
		return p, ""
	}
	show := func(what string, p searchPage, e string) {
		if e != "" {
			fmt.Printf("%-44s error %s\n", what, e)
			return
		}
		maxLen := 0
		for _, m := range p.Results.Messages {
			maxLen = max(maxLen, utf8.RuneCountInString(m.Content))
		}
		fmt.Printf("%-44s results %d, next_cursor %v, page_limit_reached %v, longest content %d chars, warnings %q %q\n",
			what, len(p.Results.Messages), p.Meta.NextCursor != "", p.PageLimitReached, maxLen, p.Warning, p.Meta.Warnings)
	}

	var q string
	var base searchPage
	for i, cand := range strings.Split(*queries, ",") {
		p, e := call(slackapi.Args{"query": cand})
		show(fmt.Sprintf("query #%d, no limit", i+1), p, e)
		if e == "" && (len(p.Results.Messages) > 2 || p.Meta.NextCursor != "") {
			q, base = cand, p
			break
		}
	}
	if q == "" {
		t.Fatal("no query had more than 2 results; pass -queries")
	}
	_ = base

	key := func(p searchPage) map[string]bool {
		m := map[string]bool{}
		for _, x := range p.Results.Messages {
			m[x.Channel+"/"+x.TS] = true
		}
		return m
	}
	p1, e := call(slackapi.Args{"query": q, "limit": 2})
	show("limit=2", p1, e)
	if e == "" && p1.Meta.NextCursor != "" {
		p2, e := call(slackapi.Args{"query": q, "limit": 2, "cursor": p1.Meta.NextCursor})
		show("limit=2, cursor of page 1", p2, e)
		if e == "" {
			k1, overlap := key(p1), 0
			for k := range key(p2) {
				if k1[k] {
					overlap++
				}
			}
			fmt.Printf("%-44s %d\n", "pages 1 and 2 in common", overlap)
		}
		p3, e := call(slackapi.Args{"query": q + " zzz", "limit": 2, "cursor": p1.Meta.NextCursor})
		show("another query with page 1's cursor", p3, e)
	}
	for _, c := range []struct {
		what string
		args slackapi.Args
	}{
		{"limit=1", slackapi.Args{"limit": 1}},
		{"limit=20", slackapi.Args{"limit": 20}},
		{"limit=21", slackapi.Args{"limit": 21}},
		{"limit=0", slackapi.Args{"limit": 0}},
		{"limit=x", slackapi.Args{"limit": "x"}},
		{"cursor=garbage", slackapi.Args{"cursor": "bm90LWEtY3Vyc29y"}},
		{"an unknown argument", slackapi.Args{"no_such_argument": "1"}},
	} {
		c.args["query"] = q
		p, e := call(c.args)
		show(c.what, p, e)
	}
	fmt.Printf("action_token still worked %s after it arrived\n", time.Since(got).Round(time.Second))
}
