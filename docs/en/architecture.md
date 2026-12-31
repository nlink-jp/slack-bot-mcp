# Architecture: slack-bot-mcp

> Status: Approved (2026-12-20, including the same day's revisions for los's `split_delivery` and, in Phase 2b, taking sleep out of the premises)
> Requirements: [RFP](slack-bot-mcp-rfp.md) (approved 2026-12-20, approved again after revision)
> Measurements relied on: [measurement record](work/2026-12-20-slack-measurements.md)

This document gives the components and the flow, the component that carries each RFP item, each component's contract, what is out of scope, and the reasons for the decisions. The procedures, bounds and tests are in the [detailed design](design.md); the order of work is in the [development plan](development-plan.md).

## 1. Overall shape

One executable, `slack-bot-mcp`, has four commands. The commands combine the same components.

```
                 ┌──────────── slack-bot-mcp ─────────────────────────────┐
 MCP client      │  mcp ──► tools ──► slackapi ──────────────┐            │
 (stdio)  ◄─────►│                                            │            │
                 │  watch ─► socketmode ─► wsclient ──(wss)───┼──► Slack   │
 los / another◄──┤     │         │                            │            │
 runtime         │     └► events ─► catchup ─► slackapi ──────┘            │
 (stdio)         │            │                                            │
                 │            └► sink (los / jsonl) ─► state               │
                 │  profile, doctor ─► config ─────────────────────────────│
                 └────────────────────────────────────────────────────────┘
```

| Component | Role |
|---|---|
| `config` | Decides the tokens from the settings file (profiles) and environment variables |
| `slackapi` | Calls the Slack Web API. Waits on rate limits. Sorts errors into a closed list. Reads the token's permissions |
| `tools` | The MCP tools. Registered according to the permissions; keeps responses within bounds |
| `wsclient` | The WebSocket client side (the part of RFC 6455 that is needed) |
| `socketmode` | The Socket Mode contract (greeting, acknowledgement, refresh, reconnection) |
| `events` | Sorts Slack notices into replies, reactions, mentions and DMs. Merges duplicates |
| `catchup` | Reads again with the bot token on reconnecting and when watched posts are added |
| `sink` | Hands notices out: the los format (delivery queue and `ack`) and the jsonl format |
| `state` | What is kept in the state directory (last time alive, the range not yet covered, the watched list, the delivery queue, reactions already reported) |

## 2. RFP items and components

| RFP item | Component |
|---|---|
| §1 success criterion 1 (los uses Slack through this product alone) | `tools` (output), the whole `watch` (return path), the los format of `sink` |
| §1 success criterion 2 (tools follow the token's permissions) | `slackapi` (reading permissions), `tools` (registration) |
| §1 success criterion 3 (nothing is dropped) | `socketmode` (acknowledgement and reconnection), `catchup`, the delivery queue of `sink`, the duplicate merging of `events` |
| §1 success criterion 4 (usable from a person's own setup) | the `mcp` command and `tools` |
| The organization's CONVENTIONS (a CLI answers `--version`) | `--version` |
| §2 commands `mcp`, `watch`, `profile`, `doctor` | Each command. `doctor` borrows `config`, `slackapi`, the `tools` decision, and `socketmode` for checking the connection token (`--socket`) |
| §2 MCP tools (12) | `tools` |
| §2 watching connector (two formats, shared behaviour) | `socketmode`, `events`, `catchup`, `sink` |
| §2 configuration (0600, profiles, environment variables win, `nlink-jp/toml`) | `config` |
| §2 external dependencies (standard library and organization libraries only) | All. WebSocket in `wsclient` |
| §3 safeguards (joined channels only, no auto-join) | `tools` (permissions requested and how the tools are built). Slack's refusal is passed on as is |
| §5 permissions (one app, two tokens) | `config` (the token pair), the bundled manifest |
| §7 constraints (rate limits, resends, only one connection gets a notice, order not kept, `action_token` lifetime) | `slackapi`, `socketmode`, `events`, `catchup` |
| §8 open points | Decided in §5 below (reaction names, key names, how far to read again, the jsonl position). What los must decide goes to issue drafts |

Conversely, every component carries some RFP item. The only thing outside the RFP is `--version`, required by the organization's rules (`make verify-release` and `brew test` use it).

## 3. Component contracts

### config

- Returns: one profile's bot token and connection token (or that one is absent), and where each was read (the environment variable's name, or the settings file's path and the profile's name).
- Does not return: token values in error messages, logs or `doctor` output.
- Refuses: a settings file with permissions wider than 0600; unknown keys (strict read); a named environment variable or profile that is absent; a token of the wrong shape (not starting with `xoxb-` / `xapp-`).

### slackapi

- Returns: the body of Slack's response; the token's permissions (`X-Oauth-Scopes`); on error, a kind from a closed list (`auth`, `missing_scope`, `not_in_channel`, `rate_limited`, `invalid_action_token`, `slack_error`, `unreachable`, `bad_response`, and `maybe_done`, for the methods that write only: it may have reached Slack) and Slack's error name.
- Promises: waits as `Retry-After` says on 429 (bounded); bounds how much of a response it reads; never lets a token out.

### tools

- Returns: the shape decided per tool in the detailed design. Errors in the organization's form `{code, message, details}`.
- Promises: registers only the tools the token's permissions at start-up cover. This keeps out of sight tools Slack would always refuse; it is not the decision whether they may be used (the runtime makes that). The descriptions and `get_usage` say that results contain text written by others. Responses are bounded.
- Does not: join channels, ask for permission to write to channels it is not in, or open DMs (`im:write` is not requested).

### wsclient

- Returns: text messages received (fragments joined), and the end of the connection with its reason.
- Promises: every frame sent is masked; ping is answered with pong; it pings on its own and treats a missing answer as a dead connection; one message is bounded in size; no extension (compression) is offered.

### socketmode

- Returns: the payload of `events_api` and its `event_id`; the number of connections in the greeting.
- Promises: acknowledges a notice by `envelope_id` after `sink` has taken it (for the los format, after writing it to the delivery queue). On `disconnect`, opens the new connection before closing the old. When cut off, reconnects with a doubling interval.

### events

- Returns: one notice that is a reply, reaction, mention or DM (anything else is dropped).
- Promises: the bot's own posts and reactions are not reported. The same `event_id`, and the two notices of a mention of the same post (channel and `ts`), become one. The watched posts come from los's `watch` (los format) or from the record of the bot's own posts (jsonl format).

### catchup

- Returns: notices found by reading again (the same shape as `events`).
- Promises: reads with the bot token and never writes. Keeps its call rate under Slack's rate limit. Reports any range it could not read.

### sink

- los format: speaks the contract of los design §11.1 (`stimulus`, `health`; `ack`, `reject`, `watch`). A notice stays in the delivery queue until `ack` or `reject`. Ends when standard input closes.
- jsonl format: writes one JSON per line to standard output. Written means delivered.

### state

- Location: only the directory los gives (`LOS_STATE_DIR`) in the los format; `--state-dir` (by default a directory per profile) in the jsonl format.
- Promises: files are bounded in size and count. A broken file is set aside and recorded; what it held is made up by reading again.

## 4. Out of scope

As RFP §3: user tokens; opening DMs (`im:write`); posting to channels not joined; joining channels automatically; creating and managing channels; exporting history; slash commands and buttons; several workspaces in one process; Events API over HTTP; Canvas and lists.

Also left out by this design:

- A reaction being removed (`reaction_removed`) and a post being edited or deleted (`message_changed`, `message_deleted`) are not reported. They are not among what RFP §2 reports.
- Mentions **inside old threads** during a long gap cannot be read again (§5.4).

## 5. Decisions and their reasons

### 5.1 One app; the connector also holds the bot token

As the RFP §3 revision. The user's decision (2026-12-20).

- Rejected: two apps, one for output and one for reading. Inviting two bots to every channel, the bot people speak to differing from the bot that answers, and two apps per worker are practical burdens.
- Rejected: only the connection token for the connector (option C). The connector could then neither read nor write on the keys, but notices from a gap longer than about 6 minutes are lost (measurement M2c).
- Where the safeguard lives: that the connector cannot write is kept by giving its code no posting path (the calls `watch` passes to `slackapi` are only a closed list of reading methods; detailed design §4.6). As the knowledge entry "Put control in the layer that owns it" says, this is not a safeguard on the keys. In los, a registered connector is inside the trust boundary (los design §11.4).

### 5.2 Slack is acknowledged after the notice is written to the delivery queue

Slack resends when it gets no acknowledgement within about 3 seconds, and gives up after three resends (measurement M2b). los delays `ack` beyond 60 a minute (los design §11.1).

- Rejected: acknowledging Slack after los's `ack`. When los delays, Slack resends, and with more delay it gives up and the notice is lost.
- Rejected: acknowledging Slack at once and passing to los only in memory. If the process falls, the notices not yet sent are lost.
- Chosen: write to the delivery queue (a file in the state directory), then acknowledge Slack. Send to los from the queue in order, and remove on `ack` or `reject`. After a crash, sending resumes from what is left in the queue. The "read position" of los design §11.1 is the head of this queue.

### 5.3 Read again on every reconnection

Slack's resends cover a gap of up to about 6 minutes (measurement M2c).

- Rejected: reading again only when the gap was longer than 6 minutes. The 6-minute boundary comes from one measurement and Slack does not document it. Notices around the boundary would be lost.
- Chosen: on every reconnection, read again from a little before the start of the range not yet covered. Overlaps are merged by the deduplication key (los in its inbox, a jsonl consumer by `dedup_key`). The calls are about two per watched post and one per channel and DM; with a few dozen watched posts it ends within minutes.
- The last time alive advances only on **evidence of a received frame**, never by a timer. When the network silently drops, the process believes its connection is alive until it notices (15 seconds after a ping, at most 60 seconds with nothing received); writing the time by a timer would push that stretch out of the range read again. No frame arrives from a dead connection, so advancing on evidence leaves the time before the drop.
- Times are kept by the wall clock: they are kept across processes and compared with Slack's `ts` after a restart (a monotonic clock means nothing outside its process).
- **The start of the range not yet covered** is kept apart from the last time alive, and cleared only when a reading-again finishes. Otherwise a range where reading again was cut off, or notices Slack could not be acknowledged for, would fall out of the next reading-again.
- Reading again has no call cap; it reads to the end at a rate below the rate limit. With a cap, the next reading-again would stop at the same place every time.

### 5.4 What is read again

- Watched posts: thread replies (`conversations.replies`) and reactions (`reactions.get`). Reactions carry no time, so the pairs (name, person) already reported are kept in the state and only new pairs are reported.
- When a watched post is added (a new post in los's `watch`), that post is read again once. Replies and reactions in the seconds between the post and the arrival of `watch` were not in the watched list and were dropped.
- Mentions and DMs: the posts in the gap (`conversations.history`) of the channels and DMs the bot is in.
- **What cannot be read again:** `conversations.history` does not return replies inside threads (only parents). A mention inside a thread that began before the gap cannot be found with the bot token (bot search needs an `action_token` and covers public channels only). Replies in the threads of watched posts are picked up by the reading above. This limit is written in the README and in `doctor`'s explanation.
- How far back: 7 days, because los's watched list covers outputs of works closed within 7 days. A longer gap is reported as a range that could not be read (standard error in the los format, a `gap` line in the jsonl format).
- Watched posts: at most 2,000 (the newest by `ts`). Reading again takes time in proportion to the number of watched posts; 2,000 take about 100 minutes.
- In the jsonl format, posts the bot made while the watch was down are found by reading again and added to the watched posts.

### 5.5 Reaction names

The los `id` type does not accept `+` (measurement M5).

- Chosen: in `--format los`, `+1` becomes `thumbsup` (keeping a skin-tone suffix `::skin-tone-N`). A reaction added as `thumbsup` arrived as `+1`, so they are the same reaction inside Slack (measurement M5). Any other character outside the `id` type becomes `.` and two hex digits. Slack reaction names contain no `.`, so the result cannot collide with a real name. A name over 128 characters is not reported and is left on standard error.
- Whether to widen the type is los's decision (issue draft). If widened, no rewriting is needed.
- In the jsonl format, Slack's name is passed unchanged.

### 5.6 Tools are registered by the permissions at start-up

- Relation to the knowledge entry "Do not cache an account's live configuration": the permissions are read once at start-up and used for the tool list. If a permission is removed while running, the call is refused by Slack and returned as `missing_scope` naming the needed permission — never a wrong answer. When a permission is added, restarting the MCP server adds the tools (written in the README).
- Rejected: re-reading the permissions on every call to change the list. MCP clients read the list when they connect, so a change would not reach them.

### 5.7 Writing the WebSocket client side ourselves

As RFP §3 (no community libraries). What is needed is the handshake over TLS, text frames and their fragments, ping and pong, and the closing procedure. No compression extension is offered, so none is handled. Test oracles come from the examples in RFC 6455 (the handshake values in §1.3, the frame examples in §5.7).

### 5.8 Where the settings file lives

RFP §2 named `~/.config/slack-bot-mcp/config.toml`. Following the knowledge entry "On macOS, look for the settings file in both Application Support and ~/.config", reading searches `XDG_CONFIG_HOME/slack-bot-mcp`, `~/.config/slack-bot-mcp`, then `~/Library/Application Support/slack-bot-mcp`, and uses the first that exists. `profile` writes to `~/.config/slack-bot-mcp/config.toml` (as the RFP). `doctor` shows the path read, or the list of paths searched.

### 5.9 Connecting to los

- Key names: los passes tokens to a connector as `LOS_KEY_<name>` and to an MCP server as an environment variable made from the key's name (los design §11.1, §12). The supervisor chooses the names in the registration, so this product hard-codes none. `--bot-token-env <name>` and `--app-token-env <name>` name the variables to read. Without them, the profile is read.
- Environment variables with fixed names (`SLACK_BOT_TOKEN` and the like) are not read unless named. The organization's slack-router uses the same names for another bot's tokens; if present, they would silently replace an explicit `--profile` with another bot.
- The kind prefix: los accepts as return-path notices only replies and reactions whose kind prefix matches the registration's `means` (the means name). The supervisor chooses the means name, so it is passed with `--means <name>` (default `slack`).
- Stimulus fields: los accepts only the fields the supervisor declared in the registration. `<means>.reply` and `<means>.reaction` send only los's standard fields. The fields of `<means>.mention` and `<means>.dm` are as RFP §2, and the README gives a registration example.
- `health`: fetching failures, and notices being split (`split_delivery`; detailed design §5.6), are sent as `ok: false` with a reason from the closed list, and recovery as `ok: true` (los design §11.1). `split_delivery` is sent only when the cause can be named with certainty, because los tells the supervisor at once on receiving it.
- Keys: the connector and the output MCP server may name the same bot token (los dropped its rule of separate keys for reading and output).

## 6. Knowledge entries that constrain the design

| Entry (nlink-jp/knowledge, workspace memory) | How this design applies it |
|---|---|
| New Go MCP servers sit on the shared modules | `tools` uses `mcptool.Add`, `NewError`, `serve.Run`, `mcptool/workdir` |
| When returning files, the destination is a per-call argument (a file leaving the machine is judged as a separate question) | `upload_file` judges with `OutboundPath` and names the settings and state directories as protected places |
| Credentials may follow a redirect only within the domain that started the request | The URL the file body goes to must be `files.slack.com`; no token is attached; redirects are not followed |
| Go's `url.Error` quotes the whole URL | The query part, which carries the connection ticket, is removed from error text |
| Bind the cursor to the query | Tool cursors wrap the tool and the query and are checked |
| A record file's bound comes from what its contents can hold | The delivery queue's byte bound comes from the largest single entry |
| Put control in the layer that owns it | Showing tools is honesty; whether they may be used is the runtime's. The connector's safeguard is how its code is built, not the keys, and this is stated (§5.1) |
| The tool list is context paid every session | 12 tools, under 20. Short descriptions; details in `get_usage` |
| A `limit` that narrows a list does not bound the whole response / a response budget does not close by listing fields | Three tiers: a bound per message text, a generic bound for other strings written by others, a ceiling after serialization (detailed design §3.3) |
| An upstream that silently ignores arguments: do not declare the ignored ones | `search_slack` does not take `channel_types`. Other arguments are declared only after measuring that they work (development plan Phase 3) |
| Read hand-written TOML strictly / a named settings file that is absent is an error | `config` |
| On macOS, look in both places for the settings file | §5.8 |
| In long-lived servers, per-call state ends with the call or has an expiry | A 429 wait is held as a time, never as a boolean across calls |
| Do not answer the peer's requests with a goroutine per request | `wsclient` has one writer and a bounded queue |
| Bounded line reading | The los format's standard input discards an over-long line up to its newline and keeps reading (ending would bring the same line back on every restart) |
| Safe replacement by rename drops the mode | `profile` and `state` writes set the mode explicitly |
| Before a new endpoint, measure "an invalid value, an unknown argument, a missing parent" | At the start of development plan Phases 2a and 3 |
| No private APIs | Only the public Web API and Socket Mode are used |
| No community tools | Dependencies are the standard library and the organization's libraries only |
