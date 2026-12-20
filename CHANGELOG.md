# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [0.1.0] - Unreleased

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
