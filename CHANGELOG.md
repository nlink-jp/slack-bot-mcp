# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [0.1.0] - Unreleased

### Added

- The settings file of named profiles (`~/.config/slack-bot-mcp/config.toml`,
  mode 600) and `profile add | list | remove`, which read tokens without
  showing them.
- The bundled Slack app manifest.
- `mcp`: the MCP tools `post_message`, `update_message`, `delete_message`,
  `add_reaction`, `read_channel`, `read_thread`, `list_channels`, `get_user`
  and `get_usage`, each shown only when the bot token has its permission.
  Results are bounded (4,000 characters a message text, 300 other strings,
  256 KiB a result). `post_message` refuses a `thread_ts` that names no
  message in the channel.
- `watch --format los [--means <name>]`: a los input connector over Socket
  Mode (TLS 1.3 only) that reports replies and reactions to the posts los names, holds each
  stimulus in a queue on disk until los answers it, reads watched posts back
  after a restart or a dropped network (up to 7 days), and sends `health`
  (`auth`, `unreachable`, `rate_limited`, `bad_response`, `split_delivery`).
- `doctor`: where the settings and tokens were read from, whether Slack
  accepts the bot token, the permissions missing from the manifest and the
  tools they hide.
