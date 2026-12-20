# Development plan: slack-bot-mcp

> Status: Approved (2026-12-20, including the same day's revisions for los's `split_delivery` and, in Phase 2b, taking out the sleep check)
> Revision (v0.2.0, approved 2026-12-20): Phase 5 added (2026-12-20, at the user's request).
> Requirements: [RFP](slack-bot-mcp-rfp.md)  Design: [architecture](architecture.md), [detailed design](design.md)

Each phase gives what is built and its completion criteria. Implementation follows the detailed design. A finding that asks for behaviour outside the design goes to the user as a design change, and the code does not change until it is approved (ADR-029). This plan has no phase for work outside this product's repository (what los must decide was handed to the user as issue drafts).

## Phase 0: measurement (done)

Made on real Slack on 2026-12-20 ([record](work/2026-12-20-slack-measurements.md)): permissions; Socket Mode notices, resends, gaps and two connections; `action_token`; reading a token's permissions; reaction names.

## Phase 1: design

The architecture, the detailed design and this development plan (Japanese and English).

**Completion criteria:**
- One independent verification pass (see "Verification rules" below). Findings are triaged, and the diff of the fixes is verified once more.
- The user's approval.

## Phase 2a: the output core

Scaffolding (Phase 2 of the organization's CONVENTIONS: Makefile, `make build` to `dist/`, skeletons of the README, AGENTS.md and CHANGELOG, the bundled manifest); `config`, `profile`, `doctor` (without `--socket`), `slackapi`; from `tools`: `post_message`, `update_message`, `delete_message`, `add_reaction`, `read_channel`, `read_thread`, `list_channels`, `get_user`, `get_usage`; registering tools by permissions; the three-tier response bound.

First, try "an invalid value, an unknown argument, a missing channel" against the methods used (knowledge "Before a new endpoint, measure the three"). The results go into `docs/{ja,en}/work/`. If they differ from the design, take them to the user before building.

**Completion criteria:**
- The config, profile, slackapi and tools tests of detailed design §8.1 pass (`go test ./...`, `make check`).
- With the measurement app's setup, registered as an MCP server in Claude Code and nagent, it can post, reply, react and read in the private channel (success criterion 4). With a profile whose permissions are reduced, the tools disappear (success criterion 2).

## Phase 2b: the watch core

`wsclient`, `socketmode`, `events` (replies and reactions), `catchup` (watched posts), the los format of `sink` (delivery queue, `health`), `state`, reaction name rewriting.

**Completion criteria:**
- The wsclient, socketmode, events, catchup, sink (los) and state tests of detailed design §8.1 pass.
- On real Slack, under a fake supervisor (a test tool speaking the los contract §11.1), replies and reactions arrive.
- Both forms of success criterion 3 are checked on real Slack:
  - The process stops: stop the watch, wait 8 minutes; replies and reactions added meanwhile arrive after it starts again.
  - The connection dies while the process lives (the network silently drops): checked by detailed design §8.1's fake-Slack test (the connection silently dropped, the wall clock moved 10 minutes). The Mac it runs on is not put to sleep, so no check puts the real Mac to sleep.
- Pause the watch's process for 10 minutes (`SIGSTOP`), so Slack sees a connection that stopped answering without being closed, and record `num_connections` in the `hello` after it resumes, to measure how long Slack keeps counting a dead connection (measurement M7); this sets T of detailed design §5.6. Run two watches and check that `split_delivery` is confirmed and sent, and that `ok: true` is sent when one stops.

After this phase, los's Phase 2.10 can use it (output and return path).

## Phase 3: additional features

Mentions and DMs (live and read again), `search_joined`, `search_slack`, `upload_file`, the jsonl format, `doctor --socket`.

First, measure whether `assistant.search.context`'s `limit` and `cursor` work (measurement M6). An argument that does not work is not declared (knowledge "An upstream that silently ignores arguments"). The result is added to the record.

**Completion criteria:**
- The remaining tests of detailed design §8.1 pass.
- On real Slack, mentions and DMs arrive, and `search_slack` answers with their `action_token`. A DM during a gap, and a mention in a channel's parent post, arrive by reading again.

## Phase 4: release

`make e2e` (detailed design §8.2); README (Japanese and English; registration examples: the MCP `args` for Claude Code and nagent, los's `[servers]`, `[hands]`, `[[connectors]]` and the declaration of stimulus kinds; how to reduce tools by removing permissions; the limit of reading again); AGENTS.md; CHANGELOG; the independent verification before release (whether the implementation follows the detailed design, once, and once over the diff of the fixes); release; the Homebrew tap; joining chatops-series. Follows the organization's release procedure.

**Completion criteria:**
- `make e2e` passes.
- Every step of the organization's release procedure (`make vuln`, signing and notarization, `make verify-release`, the tap, the umbrella update, `check-org.sh`) is done.

## Phase 5: wider search and telling people apart (v0.2.0)

Detailed design §2.2's window and deadline rules, §3.4's `search_joined` (thread replies, the `user` filter, higher bounds cut by time), `list_members`, and how `get_user` reads names. The tool descriptions and the `get_usage` text (correcting "thread replies are not searched" and "40 calls"). Measurements M8 (`users.list`, record `work/2026-12-20-users-list.md`) and M9 and M10 (`conversations.members`, record `work/2026-12-20-conversations-members.md`) are done. `make e2e` gains searching a thread reply, the `user` filter and `list_members` (in the test channel and the DM). README (English and Japanese), AGENTS.md, CHANGELOG. The independent verification before release (whether the implementation follows the detailed design: once, and once more on the fixed diff). Release by the organization's procedure.

**Done when:**
- The tests of detailed design §8.1's tools (search_joined, list_members, get_user) pass.
- `make e2e` passes.
- Every step of the organization's release procedure is done.

## How the phases relate

- Phases 2a and 2b share `config` and `slackapi`. 2a is built first; 2b starts once 2a's `slackapi` exists.
- Phase 3 builds on 2b.
- Each phase can be checked on its own by its completion criteria.

## Verification rules

**The independent verification of Phase 1 (design):**
- Checked against: the RFP (revised), the measurement record, nlink-jp/knowledge and the workspace memory, los design §11.1, §2.1 and §12 (the contract for connecting to los), Slack's documentation (Socket Mode, each Web API method, rate limits), RFC 6455.
- Questions: does every RFP item map to a component, and every component to an RFP item? Are each component's inputs, outputs, bounds, error and hostile-input handling, and test oracles decided? Which knowledge entry does it violate? Where does it contradict Slack's documentation, the RFC or the los contract?
- Count: one pass. Findings are triaged (design gap → fix; out of scope → record), then one more pass over the diff of the fixes only. A third pass needs the user's decision.
- When to stop: if the second pass's findings are only errors in the fix diff, fix them and finish.

**The independent verification of Phase 4 (implementation):** conformance to the detailed design. One pass, and one over the diff of the fixes.
