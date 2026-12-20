# AGENTS.md — slack-bot-mcp

## Project summary

Slack for an AI agent as its own bot (Go, single binary, module
`github.com/nlink-jp/slack-bot-mcp`, chatops-series). `mcp` is an MCP server
over stdio that posts, reads and looks up as the bot; `watch` (Phase 2b) is a
Socket Mode connector that reports replies, reactions, mentions and DMs, in
the los connector contract or as JSON lines. One Slack app per agent; the
connector holds both tokens and never writes.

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
```

## Structure

```
main.go                 cmd.Execute()
cmd/                    the command line (stdlib flag; flags read anywhere), --version, profile, doctor, mcp
internal/config/        settings file: search order, mode 600, strict TOML, profiles; token decision and shape
internal/term/          reading a token with the terminal's echo off (darwin, linux)
internal/manifest/      the bundled Slack app manifest (go:embed) and its bot scopes
work/                   the design phase's measurement probe (not part of the product)
```

## Gotchas

- Token values never reach an error or a log. `config` writes TOML errors by
  line and key only, because the decoder's messages can quote the file.
- Environment variables are read only when named (`--bot-token-env`,
  `--app-token-env`). The organization's slack-router uses `SLACK_BOT_TOKEN`
  for another bot.
- `profile` rewrites the whole file through a temporary file and a rename;
  the mode is set on the temporary file, since a rename keeps its mode.
- A string flag with an empty value is refused; a flag and its value in one
  `args` element is reported as such (no shell splits a registration's args).
