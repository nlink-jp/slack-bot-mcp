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

// Mentions and DMs (design §4.2; shapes from measurements M2a and M3).
func TestSortMentionsAndDMs(t *testing.T) {
	const tok = "1234567890.1234567890.abcdefABCDEF0123456789abcdefABCDEF012345"
	const dmID = "D0TESTDM"
	mention := `{"type":"message","channel":"` + chanID + `","channel_type":"group","user":"` + human + `","text":"<@` + botU + `> hi","ts":"1797744440.000001","action_token":"` + tok + `"}`
	appMention := `{"type":"app_mention","channel":"` + chanID + `","user":"` + human + `","text":"<@` + botU + `> hi","ts":"1797744440.000001","action_token":"` + tok + `"}`
	dm := `{"type":"message","channel":"` + dmID + `","channel_type":"im","user":"` + human + `","text":"hello","ts":"1797744441.000001","action_token":"` + tok + `"}`
	for name, c := range map[string]struct {
		event     string
		ok        bool
		kind      Kind
		candidate bool
		alt       Kind
	}{
		"mention in a channel":             {mention, true, Mention, false, ""},
		"the same mention as app_mention":  {appMention, true, Mention, false, ""},
		"old mention form":                 {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","text":"<@` + botU + `|bot> hi","ts":"1797744440.000002"}`, true, Mention, false, ""},
		"another user mentioned":           {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","text":"<@U0OTHER> hi","ts":"1797744440.000003"}`, false, "", false, ""},
		"dm":                               {dm, true, DM, false, ""},
		"the bot's own dm":                 {`{"type":"message","channel":"` + dmID + `","channel_type":"im","user":"` + botU + `","bot_id":"` + botB + `","text":"x","ts":"1797744441.000002"}`, false, "", false, ""},
		"dm edit":                          {`{"type":"message","subtype":"message_changed","channel":"` + dmID + `","channel_type":"im","ts":"1797744441.000003"}`, false, "", false, ""},
		"watched reply mentioning the bot": {`{"type":"app_mention","channel":"` + chanID + `","user":"` + human + `","text":"<@` + botU + `> hi","ts":"1797744442.000001","thread_ts":"` + parent + `"}`, true, Reply, false, ""},
		"thread mention elsewhere":         {`{"type":"message","channel":"` + chanID + `","user":"` + human + `","text":"<@` + botU + `> hi","ts":"1797744443.000001","thread_ts":"1797700000.000001"}`, false, Reply, true, Mention},
		"thread dm":                        {`{"type":"message","channel":"` + dmID + `","channel_type":"im","user":"` + human + `","text":"x","ts":"1797744443.000002","thread_ts":"1797700000.000001"}`, false, Reply, true, DM},
		"app_mention from the bot":         {`{"type":"app_mention","channel":"` + chanID + `","user":"` + botU + `","text":"<@` + botU + `>","ts":"1797744444.000001"}`, false, "", false, ""},
	} {
		s := NewSorter(bot, watchedParent)
		r := s.Sort(payload("Ev1", c.event), time.Now())
		if r.Ok != c.ok || r.Candidate != c.candidate || (c.kind != "" && r.Notice.Kind != c.kind) || (c.alt != "" && (!r.OkAlt || r.Alt.Kind != c.alt)) || (c.alt == "" && r.OkAlt) {
			t.Errorf("%s: %+v", name, r)
		}
	}
	s := NewSorter(bot, watchedParent)
	r := s.Sort(payload("Ev1", mention), time.Now())
	want := Notice{Kind: Mention, Channel: chanID, TS: "1797744440.000001", User: human, Text: "<@" + botU + "> hi", ActionToken: tok}
	if r.Notice != want || r.Notice.Key() != "msg:"+chanID+":1797744440.000001" {
		t.Errorf("mention %+v", r.Notice)
	}
	// The same post's two events share a key, so the watch sends one.
	if r2 := s.Sort(payload("Ev2", appMention), time.Now()); r2.Notice.Key() != r.Notice.Key() {
		t.Errorf("keys differ: %s %s", r2.Notice.Key(), r.Notice.Key())
	}
	// A token of the wrong shape is left out, not the mention.
	r = s.Sort(payload("Ev3", `{"type":"app_mention","channel":"`+chanID+`","user":"`+human+`","text":"x","ts":"1797744445.000001","action_token":"bad token!"}`), time.Now())
	if !r.Ok || r.Notice.ActionToken != "" {
		t.Errorf("bad token: %+v", r)
	}
	// The bot's own posts are named for the jsonl form.
	r = s.Sort(payload("Ev4", `{"type":"message","channel":"`+chanID+`","user":"`+botU+`","bot_id":"`+botB+`","text":"x","ts":"1797744446.000001"}`), time.Now())
	if r.Ok || r.Own == nil || *r.Own != (Post{chanID, "1797744446.000001"}) {
		t.Errorf("own: %+v", r)
	}
}
