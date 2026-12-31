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
	// CodeMaybeDone is what los names in its setting unsure_codes; it does
	// not change.
	CodeMaybeDone        = "maybe_done"
	CodeResponseTooLarge = "response_too_large"
	CodeActionTokenGone  = "action_token_expired"
	CodeFileTooLarge     = "file_too_large"
	// The work directory's codes, as mcptool/workdir gives them (a test in
	// tools holds them equal).
	CodeWorkDirRequired    = "work_dir_required"
	CodeWorkDirInvalid     = "work_dir_invalid"
	CodeWorkDirNotFound    = "work_dir_not_found"
	CodeWorkDirNotWritable = "work_dir_not_writable"
	CodeWorkDirDenied      = "work_dir_denied"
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
	{CodeUnreachable, "Slack could not be reached, or did not answer in time. A tool that writes returns it only when nothing was written", "try again later", "yes"},
	{CodeBadResponse, "Slack's answer was not a Web API result (an outage page, a cut-off body)", "try again later; report it if it goes on", "no"},
	{CodeMaybeDone, "post_message, update_message, delete_message, add_reaction or upload_file was sent to Slack, but no answer came back, or none that says whether it was done: it may have been", "do not send it again yet: read the channel or the thread to check, and send it again only if it was not done", "no"},
	{CodeResponseTooLarge, "even one message does not fit in a result", "read that message with read_thread's message_ts and text_offset", "no"},
	{CodeActionTokenGone, "search_slack's action_token is not valid: it stops working about 20 to 30 minutes after the mention or DM that carried it, and works only for this app", "search with the action_token of a newer mention or DM; there is no other way to get one", "no"},
	{CodeFileTooLarge, "upload_file's file is larger than 50 MiB", "send a smaller file", "no"},
	{CodeWorkDirRequired, "upload_file was given no work_dir and the runtime named none", "give work_dir, the absolute path of the directory the file is in", "no"},
	{CodeWorkDirInvalid, "work_dir is not an absolute path to a directory", "give an absolute path", "no"},
	{CodeWorkDirNotFound, "work_dir does not exist", "give a directory that exists", "no"},
	{CodeWorkDirNotWritable, "work_dir is not a directory this server may use", "give your session or working directory", "no"},
	{CodeWorkDirDenied, "work_dir, or the file named by path, is a place whose files may not leave this machine (credentials, this server's settings and state, agent control files); details.reason names the rule", "send a file from your own work directory; do not move protected files there", "no"},
	{CodeInternalError, "the server failed in a way nothing classified", "report it", "no"},
}

// MaybeDone is the error of a write that failed but may have been done
// (design §2.3, §3.5); what says what happened. It is never retryable: a
// caller that sends again without looking would post twice.
func MaybeDone(what string) *mcptool.Error {
	return mcptool.NewError(CodeMaybeDone, what+". It may have been done: read the channel or the thread to check, and send it again only if it was not")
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
	case slackapi.KindMaybeDone:
		e = MaybeDone(se.Message())
	default:
		e = mcptool.NewError(CodeSlackError, se.Message())
	}
	if se.Slack != "" {
		e = e.With("slack_error", se.Slack)
	}
	return e
}
