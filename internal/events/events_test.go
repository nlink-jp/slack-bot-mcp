package events

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// The IDs are made up; the shapes follow measurement M2a.
const (
	chanID = "G0TESTCHAN"
	botU   = "U0TESTBOT"
	botB   = "B0TESTBOT"
	human  = "U0TESTHUMAN"
	parent = "1797742515.905879"
)

var bot = Bot{User: botU, ID: botB}

func watchedParent(p Post) bool { return p == Post{chanID, parent} }

func payload(id string, event string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"team_id":"T0TEST","api_app_id":"A0TEST","event":%s,"type":"event_callback","event_id":%q,"event_time":1797744425}`, event, id))
}

func TestSort(t *testing.T) {
	reply := `{"type":"message","channel":"` + chanID + `","user":"` + human + `","text":"hello","ts":"1797744425.241149","thread_ts":"` + parent + `","channel_type":"group","client_msg_id":"x"}`
	for name, c := range map[string]struct {
		event     string
		ok        bool
		kind      Kind
		candidate bool
	}{
		"reply":                           {reply, true, Reply, false},
		"reply mentioning the bot":        {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","text":"<@` + botU + `> hi","ts":"1797744426.000001","thread_ts":"` + parent + `"}`, true, Reply, false},
		"file share reply":                {`{"type":"message","subtype":"file_share","channel":"` + chanID + `","user":"` + human + `","ts":"1797744427.000001","thread_ts":"` + parent + `"}`, true, Reply, false},
		"broadcast reply":                 {`{"type":"message","subtype":"thread_broadcast","channel":"` + chanID + `","user":"` + human + `","ts":"1797744427.000002","thread_ts":"` + parent + `"}`, true, Reply, false},
		"the bot's own reply, no subtype": {`{"type":"message","channel":"` + chanID + `","user":"` + botU + `","bot_id":"` + botB + `","ts":"1797744428.000001","thread_ts":"` + parent + `"}`, false, "", false},
		"the bot's post by bot_id only":   {`{"type":"message","subtype":"bot_message","channel":"` + chanID + `","bot_id":"` + botB + `","ts":"1797744428.000002","thread_ts":"` + parent + `"}`, false, "", false},
		"an edit":                         {`{"type":"message","subtype":"message_changed","channel":"` + chanID + `","ts":"1797744429.000001","message":{}}`, false, "", false},
		"the parent itself":               {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","ts":"` + parent + `","thread_ts":"` + parent + `"}`, false, "", false},
		"another thread":                  {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","ts":"1797744430.000001","thread_ts":"1797700000.000001"}`, false, "", true},
		"not in a thread":                 {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","ts":"1797744431.000001"}`, false, "", false},
		"reaction":                        {`{"type":"reaction_added","user":"` + human + `","reaction":"+1","item":{"type":"message","channel":"` + chanID + `","ts":"` + parent + `"},"item_user":"` + botU + `","event_ts":"1797744432.000100"}`, true, Reaction, false},
		"the bot's reaction":              {`{"type":"reaction_added","user":"` + botU + `","reaction":"eyes","item":{"type":"message","channel":"` + chanID + `","ts":"` + parent + `"},"event_ts":"1797744432.000200"}`, false, "", false},
		"reaction elsewhere":              {`{"type":"reaction_added","user":"` + human + `","reaction":"eyes","item":{"type":"message","channel":"` + chanID + `","ts":"1797700000.000001"},"event_ts":"1797744432.000300"}`, false, "", true},
		"reaction on a file":              {`{"type":"reaction_added","user":"` + human + `","reaction":"eyes","item":{"type":"file","file":"F0TEST"},"event_ts":"1797744432.000400"}`, false, "", false},
		"removed reaction":                {`{"type":"reaction_removed","user":"` + human + `","reaction":"eyes","item":{"type":"message","channel":"` + chanID + `","ts":"` + parent + `"}}`, false, "", false},
		"bad channel":                     {`{"type":"message","channel":"../x","user":"` + human + `","ts":"1797744433.000001","thread_ts":"` + parent + `"}`, false, "", false},
		"wrong types":                     {`{"type":"message","channel":5,"user":true}`, false, "", false},
	} {
		s := NewSorter(bot, watchedParent)
		r := s.Sort(payload("Ev1", c.event), time.Now())
		if r.Ok != c.ok || (r.Ok && r.Notice.Kind != c.kind) || r.Candidate != c.candidate || (r.Candidate && r.Notice.Kind == "") {
			t.Errorf("%s: %+v", name, r)
		}
		if r.At != time.Unix(1797744425, 0).UTC() {
			t.Errorf("%s: at %v", name, r.At)
		}
	}
}

func TestSortKeepsReplyFields(t *testing.T) {
	s := NewSorter(bot, watchedParent)
	r := s.Sort(payload("Ev1", `{"type":"message","channel":"`+chanID+`","user":"`+human+`","text":"a & b","ts":"1797744425.241149","thread_ts":"`+parent+`"}`), time.Now())
	want := Notice{Kind: Reply, Channel: chanID, TS: "1797744425.241149", ThreadTS: parent, User: human, Text: "a & b"}
	if r.Notice != want {
		t.Errorf("%+v", r.Notice)
	}
	if k := r.Notice.Key(); k != "msg:"+chanID+":1797744425.241149" {
		t.Errorf("key %s", k)
	}
	r = s.Sort(payload("Ev2", `{"type":"reaction_added","user":"`+human+`","reaction":"+1::skin-tone-3","item":{"type":"message","channel":"`+chanID+`","ts":"`+parent+`"},"event_ts":"1797744432.000100"}`), time.Now())
	if k := r.Notice.Key(); k != "reaction:"+chanID+":"+parent+":"+human+":+1::skin-tone-3" || r.Notice.EventTS != "1797744432.000100" {
		t.Errorf("reaction %+v key %s", r.Notice, k)
	}
}

func TestDuplicateEventIDs(t *testing.T) {
	s := NewSorter(bot, watchedParent)
	ev := `{"type":"reaction_added","user":"` + human + `","reaction":"eyes","item":{"type":"message","channel":"` + chanID + `","ts":"` + parent + `"}}`
	if r := s.Sort(payload("Ev1", ev), time.Now()); !r.Ok {
		t.Fatal(r)
	}
	// Not kept: Slack's resend is sorted again.
	if r := s.Sort(payload("Ev1", ev), time.Now()); !r.Ok || r.Duplicate {
		t.Fatalf("before Seen: %+v", r)
	}
	s.Seen("Ev1")
	if r := s.Sort(payload("Ev1", ev), time.Now()); !r.Duplicate || r.Ok {
		t.Fatalf("after Seen: %+v", r)
	}
}

func TestRecent(t *testing.T) {
	r := NewRecent(3)
	for _, k := range []string{"a", "b", "c", "a", "d"} {
		r.Add(k)
	}
	if r.Has("a") || !r.Has("b") || !r.Has("c") || !r.Has("d") {
		t.Errorf("%v", r.set)
	}
}

func TestTS(t *testing.T) {
	at, ok := TSTime("1797742515.905879")
	if !ok || at.Unix() != 1797742515 || at.Nanosecond() != 905879000 {
		t.Errorf("%v", at)
	}
	if TSOf(at) != "1797742515.905879" {
		t.Errorf("TSOf %s", TSOf(at))
	}
	for _, bad := range []string{"", "1797742515", "179774251.905879", "1797742515.90587x"} {
		if _, ok := TSTime(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
