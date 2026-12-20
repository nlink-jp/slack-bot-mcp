package jsonl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/slack-bot-mcp/internal/events"
)

const ch = "G0TESTCHAN"

// The lines of design §6.2.
func TestLines(t *testing.T) {
	var out bytes.Buffer
	s := New(Options{Out: &out})
	for _, n := range []events.Notice{
		{Kind: events.Reply, Channel: ch, TS: "1797744425.241149", ThreadTS: "1797742515.905879", User: "U0TESTHUMAN", Text: "a & b"},
		{Kind: events.Reaction, Channel: ch, ItemTS: "1797742515.905879", User: "U0TESTHUMAN", Reaction: "+1", EventTS: "1797744432.000100"},
		{Kind: events.Reaction, Channel: ch, ItemTS: "1797742515.905879", User: "U0TESTHUMAN", Reaction: "eyes"},
		{Kind: events.Mention, Channel: ch, TS: "1797744426.000001", User: "U0TESTHUMAN", Text: "<@U0TESTBOT> hi", ActionToken: "1.2.abc"},
		{Kind: events.DM, Channel: "D0TESTDM", TS: "1797744427.000001", ThreadTS: "1797744000.000001", User: "U0TESTHUMAN", Text: ""},
	} {
		if err := s.Offer(n); err != nil {
			t.Fatal(err)
		}
	}
	s.Split(true, 3, 1)
	s.Split(false, 0, 0)
	s.Gap(time.Unix(1797000000, 0), time.Unix(1797100000, 0))
	want := []string{
		`{"type":"reply","channel":"G0TESTCHAN","ts":"1797744425.241149","thread_ts":"1797742515.905879","user":"U0TESTHUMAN","text":"a \u0026 b","dedup_key":"msg:G0TESTCHAN:1797744425.241149","occurred_at":"2026-12-20T05:27:05Z"}`,
		`{"type":"reaction","channel":"G0TESTCHAN","item_ts":"1797742515.905879","user":"U0TESTHUMAN","reaction":"+1","dedup_key":"reaction:G0TESTCHAN:1797742515.905879:U0TESTHUMAN:+1","occurred_at":"2026-12-20T05:27:12Z"}`,
		`{"type":"reaction","channel":"G0TESTCHAN","item_ts":"1797742515.905879","user":"U0TESTHUMAN","reaction":"eyes","dedup_key":"reaction:G0TESTCHAN:1797742515.905879:U0TESTHUMAN:eyes"}`,
		`{"type":"mention","channel":"G0TESTCHAN","ts":"1797744426.000001","user":"U0TESTHUMAN","text":"\u003c@U0TESTBOT\u003e hi","action_token":"1.2.abc","dedup_key":"msg:G0TESTCHAN:1797744426.000001","occurred_at":"2026-12-20T05:27:06Z"}`,
		`{"type":"dm","channel":"D0TESTDM","ts":"1797744427.000001","thread_ts":"1797744000.000001","user":"U0TESTHUMAN","text":"","dedup_key":"msg:D0TESTDM:1797744427.000001","occurred_at":"2026-12-20T05:27:07Z"}`,
		`{"type":"warning","reason":"split_delivery","num_connections":3,"own_connections":1}`,
		`{"type":"warning_cleared","reason":"split_delivery"}`,
		`{"type":"gap","from":"2026-12-11T14:40:00Z","to":"2026-12-12T18:26:40Z","reason":"older_than_7_days"}`,
	}
	got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("%d lines:\n%s", len(got), out.String())
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d\n got %s\nwant %s", i, got[i], want[i])
		}
	}
}

func TestUnknownKindIsDropped(t *testing.T) {
	var out bytes.Buffer
	var logs []string
	s := New(Options{Out: &out, Log: func(l string) { logs = append(logs, l) }})
	if err := s.Offer(events.Notice{Kind: "other"}); !errors.Is(err, events.ErrDropped) || out.Len() != 0 || len(logs) != 1 {
		t.Errorf("err %v out %q logs %v", err, out.String(), logs)
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("closed") }

// A notice that cannot be written is not delivered: the watch does not
// acknowledge it, and Slack sends it again.
func TestWriteFailure(t *testing.T) {
	s := New(Options{Out: failing{}})
	if err := s.Offer(events.Notice{Kind: events.Reply, Channel: ch, TS: "1797744425.241149", ThreadTS: "1797742515.905879"}); err == nil {
		t.Error("no error")
	}
}

func TestRoomAndRun(t *testing.T) {
	s := New(Options{Out: &bytes.Buffer{}})
	select {
	case <-s.Room():
	default:
		t.Error("room is not open")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Run(ctx, nil); err != nil {
		t.Error(err)
	}
}

// A fault is logged when it begins and when it ends, not on every report.
func TestFaultLogsChangesOnly(t *testing.T) {
	var logs []string
	s := New(Options{Out: io.Discard, Log: func(l string) { logs = append(logs, l) }})
	s.Fault("catchup", "auth", false) // never on: nothing
	s.Fault("catchup", "auth", true)
	s.Fault("catchup", "auth", true)
	s.Fault("catchup", "auth", false)
	s.Fault("catchup", "auth", false)
	if want := []string{"catchup: auth", "catchup: auth is over"}; strings.Join(logs, "|") != strings.Join(want, "|") {
		t.Errorf("logged %q", logs)
	}
}
