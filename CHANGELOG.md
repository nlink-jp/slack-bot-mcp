# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [0.2.1] - 2026-12-31

### Added

- The error code `maybe_done`, for a write that failed after the request was
  sent to Slack and may have been carried out. It is not `retryable`, and its
  message says to read the channel or the thread before sending again.

### Fixed

- An agent could post the same message again and again when the connection was
  lost after Slack had received it: the tools that write returned `unreachable` with
  `retryable: true`, as if nothing had been sent. They now return `maybe_done`
  then, and also when Slack's answer to a write is not a Web API result (was
  `bad_response`), lacks the values a success has, or is an error such as
  `internal_error` that leaves open whether it was done (was `slack_error`).
  `unreachable` from a tool that writes now means that nothing was written.
- Release archives no longer contain the absolute paths of the machine that built
  them (`go build -trimpath`), and `make verify-release` refuses an
  archive that does.
- Linux archives record `root:root` as the owner of every file. They named the
  account that built them.

## [0.2.0] - 2026-12-20

### Added

- `list_members`: the members of a channel or DM the bot is in, 30 a page,
  with their names in `get_user`'s shape. Deleted people and bots (unless
  `include_bots`) are left out and counted in `omitted`; `ids_only` returns
  only IDs. A conversation the bot is not in is refused, since Slack answers
  for any public channel.
- `search_joined` searches thread replies too (in threads whose parent is
  within the range), narrows by who posted with `user`, and takes
  `max_seconds` (10–600, 50). `incomplete` lists the threads as well as the
  channels not read to the end, 50 of each with totals, whenever anything
  was left unread.
- `get_user` returns `deleted`.

### Changed

- `search_joined`'s bounds are 200 calls, 20,000 messages and `max_seconds`
  (were 40 calls and 5,000 messages); `query` is no longer required when
  `user` is given.
- The server spaces its Slack calls: reading history and threads at most 40
  a minute across all tools (30 for `search_joined`), looking people up at
  most 80 a minute. A call whose wait would pass its deadline, or whose 429
  wait would, returns `rate_limited` at once.
- `get_user` reads names from the profile (the top-level full name is empty
  for deleted people) and reports Slackbot as a bot.
- `search_joined` reads a channel named twice once, skips a listed channel
  it cannot read with a note (not counted as scanned), and says when a
  bound met while listing channels left nothing searched. A caller that
  gives up gets an error, not a cut result.
- The README no longer shows how to register slack-bot-mcp in los (los's
  settings files, keys and hash): that is los's to describe. It keeps what
  the watch does as a los connector.

## [0.1.0] - 2026-12-20

### Added

- Builds for macOS (arm64) and Linux (amd64, arm64). There is no Windows
  build: the state lock and `upload_file`'s check after opening do not work
  there.
- The settings file of named profiles (`~/.config/slack-bot-mcp/config.toml`,
  mode 600) and `profile add | list | remove`, which read tokens without
  showing them.
- The bundled Slack app manifest.
- `mcp`: the MCP tools `post_message`, `update_message`, `delete_message`,
  `add_reaction`, `read_channel`, `read_thread`, `search_joined`,
  `search_slack`, `list_channels`, `get_user`, `upload_file` and
  `get_usage`, each shown only when the bot token has its permission.
  Results are bounded (4,000 characters a message text, 300 other strings,
  256 KiB a result). `post_message` and `upload_file` refuse a `thread_ts`
  that names no message in the channel. `search_joined` stops at 40 calls or
  5,000 messages and names what it did not read, and the kinds of
  conversation it may read but not list; `search_slack` takes the
  `action_token` of a mention or DM; `upload_file` refuses credential files,
  this server's settings and state, and links, and sends the file to
  `files.slack.com` without the token.
- `watch --format los [--means <name>]`: a los input connector over Socket
  Mode (TLS 1.3 only) that reports replies and reactions to the posts los
  names, mentions of the bot and DMs to it (with their `action_token`), holds each
  stimulus in a queue on disk until los answers it, reads watched posts back
  after a restart or a dropped network (up to 7 days) along with the
  mentions and DMs in the bot's conversations, and sends `health`
  (`auth`, `unreachable`, `rate_limited`, `bad_response`, `split_delivery`).
  When Socket Mode is turned off for the app (`link_disabled`), it checks
  again every 10 minutes and reads back the time it was off.
- `watch --format jsonl [--state-dir <path>]`: the same notices as JSON
  Lines on standard output, for the bot's own posts it saw in the last 7
  days, with
  `warning` lines for a split delivery and `gap` for a range not read back.
- `doctor`: where the settings and tokens were read from, whether Slack
  accepts the bot token, the permissions missing from the manifest and the
  tools they hide.
- `make e2e`: the test against real Slack (the tools, the jsonl watch, and
  an 8-minute stop read back), with a user token for the person's side.
- `doctor --socket`: opens one Socket Mode connection with the connection
  token and prints how many connections Slack counts for the app.
