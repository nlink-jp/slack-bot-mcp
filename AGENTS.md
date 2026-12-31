# AGENTS.md — slack-bot-mcp

## Project summary

Slack for an AI agent as its own bot (Go, single binary, module
`github.com/nlink-jp/slack-bot-mcp`, chatops-series). `mcp` is an MCP server
over stdio that posts, reads, searches, sends files and looks up as the bot;
`watch` is a Socket Mode connector that reports replies and reactions to
watched posts, mentions and DMs, in the los connector contract or as JSON
Lines. One Slack app per agent; the connector holds both tokens and never
writes.

Requirements `docs/ja/slack-bot-mcp-rfp.ja.md`, design
`docs/ja/architecture.ja.md` and `docs/ja/design.ja.md`, plan
`docs/ja/development-plan.ja.md` (Japanese is the source; `docs/en` mirrors
it). Slack's behaviour as measured: `docs/ja/work/`. The current phase is in
the plan.

## Build & test

```bash
make build    # → dist/slack-bot-mcp (signed on macOS); never `go build`
make test     # fake Slack over httptest; no tokens
make check    # vet + test + build
make vuln     # govulncheck per release platform
make e2e      # real Slack, ~12 min (8-min gap test); needs SLACK_BOT_MCP_E2E_* (e2e/e2e_test.go), fails without them
go test -tags measure -count=1 -v ./work/measure -args -profile <name>   # real Slack; posts and deletes in the bot's first private channel
go run -tags measure ./work/fakesup -profile <name> -work <abs dir> -post # real Slack; a fake los supervisor running dist/slack-bot-mcp watch
```

## Structure

```
main.go                 cmd.Execute()
cmd/                    the command line (stdlib flag; flags read anywhere), --version, profile, doctor [--socket], mcp, watch
internal/config/        settings file: search order, mode 600, strict TOML, profiles; token decision and shape
internal/term/          reading a token with the terminal's echo off (darwin, linux)
internal/manifest/      the bundled Slack app manifest (go:embed) and its bot scopes
internal/slackapi/      Web API: the Reader and its read methods; internal/core makes the calls (Options.Gate before each, retries included)
internal/ratewin/       the server's call windows (§2.2): history+replies 40/min with 30 for search_joined, users.info 80/min
internal/slackapi/writer/ the Writer and the write methods (only cmd and tools may import it); which of them may be maybe_done
internal/toolerr/       the tools' error codes and their table; Slack errors to codes
internal/tools/         the MCP tools, registered by the token's permissions; bounds and cursors;
                        search_joined's two stages (joined.go); list_members (members.go);
                        upload_file's file checks (pathguard, then again on the opened file: fileopen_*.go)
internal/wsclient/      RFC 6455 client side (handshake, frames, close, ping); wstest is a test server
internal/socketmode/    Socket Mode: open, hello, ack, disconnect switching, backoff, split detection (§5.6); Probe for doctor
internal/events/        sorting events into replies, reactions, mentions and DMs; dedup keys; Slack ID and ts shapes
internal/state/         the state directory: whole-file writes at 0600, broken files set aside, lock, los queue
internal/sink/los/      the los contract: stimulus/health out, ack/reject/watch in, queue until answered
internal/sink/jsonl/    the JSON Lines form: a line a notice, delivered once written
internal/catchup/       reading back after a gap, 40 calls a minute: watched posts, reported reaction pairs,
                        mentions and DMs in the bot's conversations (conversations.go)
internal/watch/         ties them together: the range that may have been missed and when it closes
work/probe/             the design phase's measurement probe (not part of the product)
work/measure/           measurements and the end-to-end check (build tag measure; real Slack)
work/fakesup/           a fake los supervisor for checking the watch on real Slack (build tag measure)
```

## Gotchas

- No Windows build (PLATFORMS has darwin/arm64 and linux only): `state`'s
  flock and `upload_file`'s realPath re-check are no-ops there (`*_other.go`).
  The `_other.go` files keep other systems compiling; do not add windows back
  without those two.
- Token values never reach an error or a log. `config` writes TOML errors by
  line and key only, because the decoder's messages can quote the file.
- Environment variables are read only when named (`--bot-token-env`,
  `--app-token-env`). The organization's slack-router uses `SLACK_BOT_TOKEN`
  for another bot.
- `profile` rewrites the whole file through a temporary file and a rename;
  the mode is set on the temporary file, since a rename keeps its mode.
- A string flag with an empty value is refused; a flag and its value in one
  `args` element is reported as such (no shell splits a registration's args).
- The tools are registered from auth.test's `X-Oauth-Scopes`: a permission
  removed from the app hides its tools. `get_usage` is always there.
- Slack posts a reply whose `thread_ts` names no message into the channel
  itself, so `post_message` checks the parent with `conversations.replies`
  first (measured 2026-12-20).
- A write that failed after a connection was had is `maybe_done`, never
  `unreachable`: the caller would post twice (design §2.3). `core` tells by
  httptrace's `GotConn`, not `WroteHeaders`, which can come after `Do` has
  returned a cancellation. A `Writer` method counts as a write unless it is
  marked `preparesOnly`. los names the code in `unsure_codes`: do not rename it.
- A tool that writes returns `toolerr.MaybeDone`, not `bad_response`, when
  Slack said ok but the answer lacks its values.
- Slack ignores unknown arguments and lowers a too-large `limit` silently;
  the tools refuse both before calling (`additionalProperties: false`).
- A test (`internal/slackapi/writer/imports_test.go`) fails if any package
  other than `cmd` and `internal/tools` imports the writer.
- The watch packages take only `slackapi.Reader`; the writer-import test
  covers them too, since it lists every package of the module.
- The last time alive moves only when a frame arrives (wall clock), never by a
  timer; the range to read back (`coverage.json`) is kept apart from it and
  cleared only by a catchup that ran with the connection alive throughout and
  nothing new missed (design §4.5).
- Nothing is sent on a connection after this side's Close; an event arriving
  then cannot be acknowledged and opens the range instead.
- The Mac it runs on is not put to sleep: gaps are restarts and network drops.
- A mention inside a thread that began before a gap cannot be read back
  (architecture §5.4); only thread parents newer than the gap's start and
  threads with a `latest_reply` after it are read.
- `upload_file` checks the path with pathguard, then asks the system where
  the opened file really is (F_GETPATH on macOS, /proc/self/fd on Linux) and
  checks that again: a folder swapped for a link in between is caught. A
  test swaps one through `betweenCheckAndOpen`.
- The upload URL gets the file only when it is https on `files.slack.com`,
  without the token and without following a redirect (`writer.Upload`).
- The `action_token` is a credential of the person who wrote the message: it
  is passed through to `search_slack` and never logged.
- The window lives in the `mcp` process only (`cmd/mcp.go` sets
  `Options.Gate`); the watch is another process with its own 40 a minute.
  A wait past a call's deadline is not made: the error is `rate_limited`
  with `Deadline` set, which `search_joined` turns into `time_cap`.
- `search_joined` decides "the caller gave up" from its caller's ctx
  (`gone()`), checked before any bound, never from the kind of error.
- `conversations.members` answers for a public channel the bot is not in
  (measurement M10), so `list_members` checks membership in
  `users.conversations` first; `conversations.info`'s `is_member` is absent
  for DMs.
- `conversations.replies` with `oldest` pages oldest first; without it,
  newest first. `search_joined` gives no `oldest` so that a thread cut in
  the middle keeps its newest replies.
