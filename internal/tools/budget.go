package tools

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"sort"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/toolerr"
)

// The response bounds (design §3.3).
const (
	MaxText     = 4000      // tier 1: one message's text, in characters
	MaxOther    = 300       // tier 2: other strings written by others
	MaxResult   = 256 << 10 // tier 3: the serialized result
	ReadChunk   = 16000     // read_thread's message_ts reads this much at a time
	MaxCursor   = 4096
	MaxPostText = 40000
	MaxBlocks   = 50
)

// truncations collects the names of fields cut to MaxOther (tier 2).
type truncations map[string]bool

// clip cuts *s to MaxOther characters and records field when it did.
func (t truncations) clip(s *string, field string) {
	if utf8.RuneCountInString(*s) <= MaxOther {
		return
	}
	*s = cutRunes(*s, MaxOther)
	t[field] = true
}

func (t truncations) list() []string {
	if len(t) == 0 {
		return nil
	}
	out := make([]string, 0, len(t))
	for f := range t {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func cutRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// tooLarge reports whether result's encoding is past MaxResult. Omitted, a
// number, takes at most a few bytes more once set; fitList leaves that room.
func tooLarge(result any) bool {
	b, err := json.Marshal(result)
	return err != nil || len(b) > MaxResult
}

// fitList drops entries from the end of a list until the result's encoding
// fits MaxResult (tier 3). It returns how many it dropped, or an error when
// not even an empty list fits.
func fitList[T any](result any, list *[]T) (int, error) {
	dropped := 0
	for {
		b, err := json.Marshal(result)
		if err != nil {
			return 0, err
		}
		if len(b)+len(`,"omitted":`)+10 <= MaxResult {
			return dropped, nil
		}
		if len(*list) == 0 {
			return 0, mcptool.NewError(toolerr.CodeResponseTooLarge, "the result does not fit even without its list")
		}
		// Drop about the excess at once, at least one.
		over := len(b) - MaxResult
		per := len(b) / (len(*list) + 1)
		n := 1
		if per > 0 && over/per > 1 {
			n = over / per
		}
		if n > len(*list) {
			n = len(*list)
		}
		*list = (*list)[:len(*list)-n]
		dropped += n
	}
}

// A cursor is bound to its tool and query (design §3.4): Slack's cursor is
// never handed out as it is.
type cursorBody struct {
	Tool  string            `json:"t"`
	Query map[string]string `json:"q"`
	Slack string            `json:"c"`
}

func encodeCursor(tool string, query map[string]string, slack string) string {
	if slack == "" {
		return ""
	}
	b, _ := json.Marshal(cursorBody{Tool: tool, Query: query, Slack: slack})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(tool string, query map[string]string, cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	bad := invalid("cursor", "this cursor was not returned by this server for this query; start again without it")
	if len(cursor) > MaxCursor {
		return "", bad
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", bad
	}
	var c cursorBody
	if err := json.Unmarshal(b, &c); err != nil || c.Slack == "" {
		return "", bad
	}
	if c.Tool != tool || !sameQuery(c.Query, query) {
		return "", invalid("cursor", "this cursor belongs to another query; pass the same arguments as the call that returned it")
	}
	return c.Slack, nil
}

func sameQuery(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// The shapes of Slack's identifiers (design §3.4).
var (
	channelID = regexp.MustCompile(`^[CGD][A-Z0-9]{2,20}$`)
	userID    = regexp.MustCompile(`^[UW][A-Z0-9]{2,20}$`)
	tsShape   = regexp.MustCompile(`^\d{10}\.\d{6}$`)
	emojiName = regexp.MustCompile(`^[a-z0-9_+'\-]{1,100}(::skin-tone-[2-6])?$`)
)

func invalid(argument, format string, args ...any) *mcptool.Error {
	return mcptool.Errorf(toolerr.CodeInvalidArguments, format, args...).With("argument", argument)
}

func checkChannel(name, v string) error {
	if !channelID.MatchString(v) {
		return invalid(name, "%s is a channel ID such as C0123ABCD (G… for an old private channel, D… for a DM); find it with list_channels", name)
	}
	return nil
}

func checkTS(name, v string) error {
	if !tsShape.MatchString(v) {
		return invalid(name, "%s is a message timestamp such as 1712345678.123456", name)
	}
	return nil
}

func checkOptionalTS(name string, v *string) error {
	if v == nil {
		return nil
	}
	return checkTS(name, *v)
}

func checkUser(name, v string) error {
	if !userID.MatchString(v) {
		return invalid(name, "%s is a user ID such as U0123ABCD", name)
	}
	return nil
}

func checkRange(name string, v *int, lo, hi, def int) (int, error) {
	if v == nil {
		return def, nil
	}
	if *v < lo || *v > hi {
		return 0, invalid(name, "%s is %d to %d", name, lo, hi)
	}
	return *v, nil
}

func checkText(name, v string, max int) error {
	n := utf8.RuneCountInString(v)
	if n == 0 {
		return invalid(name, "%s is empty", name)
	}
	if n > max {
		return invalid(name, "%s is %d characters; at most %d (Slack would silently cut the rest)", name, n, max)
	}
	return nil
}

func checkBlocks(blocks json.RawMessage) (json.RawMessage, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(blocks, &list); err != nil {
		return nil, invalid("blocks", "blocks is a JSON array of Block Kit blocks")
	}
	if len(list) == 0 {
		return nil, nil
	}
	if len(list) > MaxBlocks {
		return nil, invalid("blocks", "blocks has %d blocks; at most %d", len(list), MaxBlocks)
	}
	return blocks, nil
}
