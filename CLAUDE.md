# slack-bot-mcp — CLAUDE.md

Project-specific instructions for Claude Code.
Org conventions: https://github.com/nlink-jp/.github/blob/main/CONVENTIONS.md
Project summary, structure and gotchas: see `AGENTS.md`.

## Non-negotiable rules

- **Tests are mandatory** — a feature is not complete without tests.
- **Never `go build` directly** — always `make build` (outputs to `dist/`).
- **Docs in sync** — README.md and README.ja.md change in the same commit as
  the behaviour; docs/en and docs/ja stay mirrors (Japanese is the source).
- **Small, typed commits** — `feat:`, `fix:`, `test:`, `chore:`, `docs:`.
- **No workspace, channel or user IDs, and no tokens, in the repo** — not in
  tests, fixtures, docs or measurement records.

## Project-specific rules

- **The design comes first.** Behaviour is decided in `docs/ja/design.ja.md`;
  correct the document and get it approved before code that differs from it.
- **A token value never appears in an error, a log or doctor's output.** Say
  where it was read, never what it holds.
- **Under `mcp`, stdout is the JSON-RPC channel.** Nothing else may write to it.
- **The watch never writes to Slack.** Its code takes only `slackapi.Reader`;
  a test checks that the watch packages do not import the writing client.
- **Measure before relying on Slack's behaviour.** The record is
  `docs/{ja,en}/work/`; what it does not say is measured before it is built on.
