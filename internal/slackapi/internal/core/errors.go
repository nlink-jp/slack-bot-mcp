package core

import (
	"fmt"
	"regexp"
)

// The kinds of failure (design §2.3).
const (
	KindAuth               = "auth"
	KindMissingScope       = "missing_scope"
	KindNotInChannel       = "not_in_channel"
	KindRateLimited        = "rate_limited"
	KindInvalidActionToken = "invalid_action_token"
	KindSlackError         = "slack_error"
	KindBadResponse        = "bad_response"
	KindUnreachable        = "unreachable"
	// KindMaybeDone: a method that writes failed, and Slack may have done
	// it. Only a Method with Writes gives it.
	KindMaybeDone = "maybe_done"
)

// Error is a failed call. Its message is ours; Slack's error name is kept in
// Slack.
type Error struct {
	Kind       string
	Slack      string // Slack's error name, when Slack answered ok:false
	Needed     string // the permission missing_scope names
	RetryAfter int    // seconds, for rate_limited
	Status     int    // the HTTP status, when it matters
	// Deadline marks a rate_limited whose wait was not made because it
	// would pass the call's deadline (design §2.2), not because the
	// retries were used up.
	Deadline bool
	msg      string
}

func (e *Error) Error() string { return e.Kind + ": " + e.msg }

// Message is the message without the kind.
func (e *Error) Message() string { return e.msg }

var slackName = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func classify(name, needed string) *Error {
	if !slackName.MatchString(name) {
		name = "unknown"
	}
	e := &Error{Slack: name}
	switch name {
	case "invalid_auth", "not_authed", "account_inactive", "token_revoked", "token_expired":
		e.Kind, e.msg = KindAuth, fmt.Sprintf("Slack refused the token (%s)", name)
	case "not_allowed_token_type":
		e.Kind, e.msg = KindAuth, "this method does not take this kind of token (not_allowed_token_type)"
	case "missing_scope":
		e.Kind = KindMissingScope
		if slackScope.MatchString(needed) {
			e.Needed = needed
			e.msg = fmt.Sprintf("the app lacks the permission %s", needed)
		} else {
			e.msg = "the app lacks a permission this needs"
		}
	case "channel_not_found", "not_in_channel":
		e.Kind, e.msg = KindNotInChannel, fmt.Sprintf("the bot is not in that channel, or the channel does not exist (%s)", name)
	case "ratelimited":
		e.Kind, e.msg = KindRateLimited, "Slack is limiting requests"
	case "invalid_action_token":
		e.Kind, e.msg = KindInvalidActionToken, "the action_token is no longer valid"
	default:
		e.Kind, e.msg = KindSlackError, fmt.Sprintf("Slack refused the call (%s)", name)
	}
	return e
}

// mayBeDone reports whether Slack's ok:false leaves open that a write was
// done (design §2.3). For internal_error and fatal_error Slack's
// documentation says some of the operation may have succeeded; for the others
// here it does not say that nothing was done. request_timeout is not one: it
// means that the request's body did not arrive whole.
func mayBeDone(e *Error, status int) bool {
	switch e.Slack {
	case "internal_error", "fatal_error", "service_unavailable", "file_update_failed", "unknown":
		return true
	}
	return e.Kind == KindSlackError && status >= 500
}

var slackScope = regexp.MustCompile(`^[a-z_]+:[a-z_.]+(,[a-z_]+:[a-z_.]+)*$`)
