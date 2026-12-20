// Package toolerr holds the codes of the tools' errors and their documented
// list (design §3.5). get_usage prints Codes; a test holds the list to the
// constants declared here.
package toolerr

import (
	"errors"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
)

const (
	CodeInvalidArguments = mcptool.CodeInvalidArguments
	CodeMissingArgument  = mcptool.CodeMissingArgument
	CodeInternalError    = mcptool.CodeInternal
	CodeAuth             = "auth"
	CodeMissingScope     = "missing_scope"
	CodeNotInChannel     = "not_in_channel"
	CodeRateLimited      = "rate_limited"
	CodeSlackError       = "slack_error"
	CodeUnreachable      = "unreachable"
	CodeBadResponse      = "bad_response"
	CodeResponseTooLarge = "response_too_large"
)

// CodeDoc documents one code.
type CodeDoc struct {
	Code, Cause, Recovery, Retryable string
}

const checkSetup = "The operator can check the token with `slack-bot-mcp doctor`, with the same --profile or --bot-token-env as the registration"

// Codes is the documented list, in the order get_usage prints it.
var Codes = []CodeDoc{
	{CodeInvalidArguments, "an unknown argument, a wrong type or a value of the wrong shape; details.argument names it", "fix the call", "no"},
	{CodeMissingArgument, "a required argument was left out or null; details.argument names it", "give it", "no"},
	{CodeAuth, "Slack refused the bot token (revoked, expired, or the app was removed); details.slack_error says which", "tell the operator. " + checkSetup, "no"},
	{CodeMissingScope, "the app lacks a permission; details.needed names it when Slack says", "tell the operator, who can add the permission to the app and reinstall it", "no"},
	{CodeNotInChannel, "the bot is not in that channel, or the channel does not exist (Slack does not tell them apart)", "check the channel with list_channels; a person can invite the bot", "no"},
	{CodeRateLimited, "Slack is limiting requests and the server already waited; details.retry_after is in seconds", "wait that long, then try again", "yes"},
	{CodeSlackError, "Slack refused the call for another reason; details.slack_error is Slack's own name for it (for example cant_update_message for another's post)", "read the name, fix the call if it is the call's fault, otherwise report it", "no"},
	{CodeUnreachable, "Slack could not be reached, or did not answer in time", "try again later", "yes"},
	{CodeBadResponse, "Slack's answer was not a Web API result (an outage page, a cut-off body)", "try again later; report it if it goes on", "no"},
	{CodeResponseTooLarge, "even one message does not fit in a result", "read that message with read_thread's message_ts and text_offset", "no"},
	{CodeInternalError, "the server failed in a way nothing classified", "report it", "no"},
}

// FromSlack turns a slackapi error into the tool's error (design §3.5).
func FromSlack(err error) error {
	var se *slackapi.Error
	if !errors.As(err, &se) {
		return err
	}
	var e *mcptool.Error
	switch se.Kind {
	case slackapi.KindAuth:
		e = mcptool.NewError(CodeAuth, se.Message())
	case slackapi.KindMissingScope:
		e = mcptool.NewError(CodeMissingScope, se.Message())
		if se.Needed != "" {
			e = e.With("needed", se.Needed)
		}
	case slackapi.KindNotInChannel:
		e = mcptool.NewError(CodeNotInChannel, se.Message())
	case slackapi.KindRateLimited:
		e = mcptool.NewError(CodeRateLimited, se.Message()).AsRetryable()
		if se.RetryAfter > 0 {
			e = e.With("retry_after", se.RetryAfter)
		}
	case slackapi.KindUnreachable:
		e = mcptool.NewError(CodeUnreachable, se.Message()).AsRetryable()
	case slackapi.KindBadResponse:
		e = mcptool.NewError(CodeBadResponse, se.Message())
	default:
		e = mcptool.NewError(CodeSlackError, se.Message())
	}
	if se.Slack != "" {
		e = e.With("slack_error", se.Slack)
	}
	return e
}
