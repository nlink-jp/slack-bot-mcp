# Detailed design: slack-bot-mcp

> Status: Approved (2026-12-20, including the same day's revision for los's `split_delivery`, the check of `post_message`'s `thread_ts` that followed Phase 2a's measurement, and the Phase 2b revisions taking sleep out of the premises and requiring TLS 1.3 for the connection; of the revisions after the independent verification before release, also the rule that `health` waits a minute before recovering from `link_disabled`, and shipping no Windows build)
> Revision (v0.2.0, approved 2026-12-20, with the fixes from two independent design reviews and measurement M10; the additions after the two independent implementation reviews, approved the same day: repeated `channels`, channels that cannot be read, a stop while listing channels, `list_members`' 50 seconds covering the whole call, the caller's deadline, and how errors are worded): `search_joined` also searches thread replies, can narrow by who posted, and has higher bounds cut by time. `list_members` is added to return a channel's members, and `get_user` reads names from `profile` (2026-12-20, at the user's request; measurements M8 and M9).
> Revision (2026-12-31, at the user's request, who approved the proposal): a write that failed but may have reached Slack becomes `maybe_done`, apart from `unreachable` and `bad_response` (§2.3). In v0.2.0 a connection lost after the post had arrived still returned `unreachable` (`retryable: true`), and the caller sent the same post three times (seen with los on real Slack).
> Components and the reasons for decisions: [architecture](architecture.md)

Per component: inputs, outputs, procedure, bounds, handling of errors and hostile input, and tests. What decides a test's expected result is never taken from the implementation, but from the RFCs, Slack's documentation, the measurement record and the los contract.

The supported systems are macOS (arm64) and Linux (amd64, arm64). No Windows build is shipped (2026-12-20, the user's decision): on Windows, the lock that refuses a second watch on the same state directory (§4.1) and `upload_file`'s check after opening (§3.4) do not work (finding of the independent verification before release).

## 1. Commands and configuration (config)

### 1.1 Commands

```
slack-bot-mcp mcp     [--profile <name>] [--bot-token-env <name>]
slack-bot-mcp watch   [--profile <name>] [--bot-token-env <name>] [--app-token-env <name>]
                      --format los|jsonl [--means <name>] [--state-dir <path>]
slack-bot-mcp profile add <name> | list | remove <name>
slack-bot-mcp doctor  [--profile <name>] [--bot-token-env <name>] [--app-token-env <name>] [--socket]
slack-bot-mcp --version
```

- `--version` prints the version and exits. The organization's CONVENTIONS require it of a CLI, and `make verify-release` and `brew test` use it (outside the RFP's commands, but an organization rule). `doctor` also prints the version on its first line.
- `--means` is the kind prefix of the los format's stimuli (default `slack`; §6.1). It follows los's rule for means names, `^[a-z0-9][a-z0-9_-]{0,63}$` (los `internal/data/ids.go`); otherwise start-up is refused.
- Arguments are read with the standard library's `flag`. Flags after the first non-flag are read again too (knowledge "Go's `flag` stops at the first non-flag").
- A string flag given an empty value is refused, whatever the flag (checked once at the command's entry; knowledge "A named settings file that is absent is an error").
- If an unknown flag's name contains a space, say "put the flag and its value in separate elements" (knowledge "A registration's `args` does not pass through a shell").

### 1.2 Settings file

```toml
default_profile = "news"          # optional

[profiles.news]
bot_token = "xoxb-…"
app_token = "xapp-…"              # only when used for watch
```

- Search order: `$XDG_CONFIG_HOME/slack-bot-mcp/config.toml` (when `XDG_CONFIG_HOME` is set) → `~/.config/slack-bot-mcp/config.toml` → `~/Library/Application Support/slack-bot-mcp/config.toml`. Only the first that exists is read.
- `Lstat` before reading; refuse anything that is not a regular file. Refuse if any of `0077` is in the mode, and suggest `chmod 600`.
- Read strictly with `nlink-jp/toml` (an unknown key is an error that names it). Profile names are `[A-Za-z0-9_-]{1,64}`.
- Refuse a file over 1 MiB.

### 1.3 Deciding the tokens

For each token (bot and connection), in this order:

1. The environment variable named by `--bot-token-env` (`--app-token-env`). If named but absent or empty, an error that gives the name.
2. Without such a name, the profile from `--profile` (or `default_profile`). A named profile that is absent is an error. With no settings file and nothing named: "no token".

Environment variables with fixed names (`SLACK_BOT_TOKEN` and the like) are not read unless named. If another bot's tool (the organization's slack-router, for example) uses the same name, an explicit `--profile` would silently be replaced by another bot's token (independent verification finding 5).

- Shape check: the bot token starts with `xoxb-` and the connection token with `xapp-`, printable ASCII, 8–512 characters. If not, say only where it was read; never the value.
- `mcp` needs only the bot token; `watch` needs both. `watch` does not start if either is missing.

### 1.4 profile

- `add <name>`: reads the bot token and the connection token without echo (terminal echo turned off through `syscall` ioctls on darwin and linux; if not a terminal, one line from standard input). The connection token can be skipped with an empty line. Shapes are checked before writing. An existing name asks whether to overwrite (refused when not a terminal).
- `list`: only the names, which tokens each has, and which is the default.
- `remove <name>`.
- Writing: create `~/.config/slack-bot-mcp/` with 0700, write a temporary file in the same directory with 0600, `fsync`, then rename. The mode is set explicitly (knowledge "Safe replacement by rename drops the mode"). If reading currently uses a settings file elsewhere, refuse and say that writing would change which file is read.

### 1.5 doctor

Checks in order and prints for each "good / bad, and what to do next". No token value is printed. The first line is the version.

1. The settings file path read (or the list of paths searched) and its mode. Where each token was read.
2. `auth.test` (bot): workspace, the bot's user ID, the bot ID.
3. The token's permissions: the difference from the bundled manifest's permissions; missing permissions and the tools they hide.
4. The tools that would be shown (the same decision as `tools`).
5. Only with `--socket` (the connection-token part of RFP §2's "token check"): call `apps.connections.open` with the connection token, connect, wait for the greeting, print `num_connections`, close. If 2 or more, print "other connections are counted (a running watch, or a connection lost a short while ago)" (`doctor` connects only once, so it cannot confirm as §5.6 does). Notices that arrive are not acknowledged (Slack resends them to another connection). It is not done by default because, while connected, notices may be split toward it.
6. One line on the limit of reading again (architecture §5.4).

## 2. slackapi

### 2.1 Calls

- `POST https://slack.com/api/<method>` with `Authorization: Bearer <token>`. Arguments as `application/x-www-form-urlencoded`; only `chat.postMessage` and `chat.update`, which send Block Kit, use `application/json; charset=utf-8`.
- The base URL can be replaced (for tests). Anything other than `https` is accepted only in a test build.
- Each request has a 30-second deadline. Up to 8 MiB of the body is read; beyond that, `bad_response` (`maybe_done` for a method that writes; §2.3).
- Methods come from a closed list (§2.4). There is no path to call a method outside it.

### 2.2 Rate limits

- On 429, wait `Retry-After` (seconds, integer) and resend. At most 3 times per call and 60 seconds of waiting in total; beyond that, `rate_limited` (with `retry_after`). A missing or unreadable `Retry-After` counts as 30 seconds.
- The wait ends with the call's ctx. The state while waiting lives only within that call.
- The watch's reading again limits itself to 40 calls a minute (Tier 3 is 50+ a minute; §4.5).
- When a 429's `Retry-After` wait would end after the call's ctx deadline, do not wait: return `rate_limited` at once (rather than sleep away the time inside the deadline). The error then carries a mark that the wait was not made because of the deadline, not because the retries were used up. A tool decides whether its own deadline or the caller's was reached from the two contexts it holds, not from the kind of error `core` returns.
- `conversations.history` and `conversations.replies`, from whichever tool (`read_channel`, `read_thread`, `search_joined`, and the thread check of `post_message` and `upload_file`), follow one window for the server process: at most 40 in any 60 seconds (a 429 retry counts as a call). A call reserves the next free slot in the order of asking and waits until it (first come, first served). A wait that would pass the call's ctx deadline is not made, and the slot is given back. `search_joined` may hold at most 30 of the 40 in any 60 seconds; the other 10 are kept for the other tools (so that the agent can still reply while a search runs). `users.info` (`get_user`, `list_members`) follows a window of the same form, 80 a minute (Tier 4 is 100+ a minute). A tool other than `search_joined` whose window wait is not made returns `rate_limited`.
- The watch is a separate process and uses the same methods up to 40 a minute when it reads again. Tools and the watch reading at once can pass Slack's limit; the 429 rule above then waits. When the server process is started again (nagent stops and restarts the process of a tool that answers too late), the window starts empty while Slack still counts the earlier calls; the 429 rule waits then too.
- These rates are those of an app installed in its own organization (an internal app). An app installed outside its own organization and not on the Marketplace gets `conversations.history` and `conversations.replies` cut to 1 call a minute and 15 messages a call since 29 May 2025 (Slack's documentation). The product assumes only the use where the operator creates the app from the manifest in their own workspace (said in the README).

### 2.3 Responses and errors

- `ok: true`: return the body. Return the `X-Oauth-Scopes` header as a set, split on commas with spaces removed.
- `ok: false`: sort `error` into kinds:

| Slack `error` | Kind |
|---|---|
| `invalid_auth`, `not_authed`, `account_inactive`, `token_revoked`, `token_expired` | `auth` |
| `missing_scope` (with `needed`) | `missing_scope` |
| `channel_not_found`, `not_in_channel` | `not_in_channel` ("the bot is not in that channel, or the channel does not exist"; measurement M1 cannot tell them apart) |
| `ratelimited` | `rate_limited` |
| `invalid_action_token` | `invalid_action_token` |
| `not_allowed_token_type` | `auth` (the wrong kind of token) |
| anything else | `slack_error` (Slack's name as is in `details.slack_error`) |

- A body that is not JSON, or has no `ok`: `bad_response`. Unreachable or timed out: `unreachable`.
- **A failed write that may have reached Slack: `maybe_done`.** A caller that sends again, as it does for `unreachable`, would post twice. It covers these failures of the methods marked "writes" in §2.4:

| Failure | Kind |
|---|---|
| Before a connection is had (a name that does not resolve, a refused connection, a TLS or proxy failure, a timeout or cancellation meanwhile), or cancelled while waiting for a rate limit | `unreachable` (nothing was sent) |
| After a connection is had (cut before or during the answer, timed out, cancelled) | `maybe_done` |
| An answer that is not a Web API result (an HTTP 5xx page, no `ok`, over 8 MiB, a redirect) | `maybe_done`: the answer does not say how far it got |
| `ok: true` without a value it should have (`channel`, `ts`, the file's ID; checked by the tools) | `maybe_done`: Slack says it was done |
| `ok: false` with `internal_error` or `fatal_error` | `maybe_done`: Slack's documentation says some aspect of the operation may have succeeded before the error |
| `ok: false` with `service_unavailable` or `file_update_failed`, with no `error` or one not shaped like a name, or one that the table above makes `slack_error` arriving with HTTP 5xx | `maybe_done`: nothing in the documentation says it was not done |
| Any other `ok: false` (`request_timeout` included) | As in the table above: Slack refused it. Despite its name, `request_timeout` is a refusal: "the POST data was either missing or truncated" (same documentation) |
| 429 | Still `rate_limited` (not done) |

  - Slack's documentation is the error tables of [chat.postMessage](https://docs.slack.dev/reference/methods/chat.postMessage) and [files.completeUploadExternal](https://docs.slack.dev/reference/methods/files.completeUploadExternal) (read 2026-12-31).
  - Whether sending began is told by `GotConn` (a connection was had) of `net/http/httptrace`: the request's first byte leaves only after it. `WroteHeaders` is not used: another goroutine does the writing, so on a cancellation the error can return before the mark is set and the request leave afterwards. `GotConn` also counts some requests not yet written as `maybe_done`, but never the reverse.
  - `GetConn` (a connection was asked for) clears the mark. Go resends a POST by itself only when not one byte could be written to a reused connection, or when an HTTP/2 peer says it did not process it (`REFUSED_STREAM`, a stream after `GOAWAY`; RFC 9113 §8.7), so the attempt before did not arrive.
  - The methods that read, and `files.getUploadURLExternal`, which does not have the mark, stay as they were.

- When error text includes a URL, the query part (from `?`) is removed. Go's `url.Error` quotes the whole URL, and the URL from `apps.connections.open` carries the connection ticket (`ticket`) (knowledge "Go's `url.Error` quotes the whole URL").

### 2.4 Methods

| Method | Used by | Writes |
|---|---|---|
| `auth.test` | all | |
| `chat.postMessage`, `chat.update`, `chat.delete` | tools | writes |
| `reactions.add` | tools | writes |
| `conversations.history`, `conversations.replies` | tools, catchup | |
| `reactions.get` | catchup | |
| `users.conversations` | tools, catchup | |
| `users.info` | tools | |
| `conversations.members` | tools | |
| `assistant.search.context` | tools | |
| `files.getUploadURLExternal` (and sending the body to the returned URL) | tools | only prepares |
| `files.completeUploadExternal` | tools | writes |
| `apps.connections.open` (connection token) | socketmode, doctor | |

"Only prepares" uses the permission to write, but repeating it shows nothing in Slack (without `files.completeUploadExternal`, the file sent is discarded; Slack's documentation). Its failure is never `maybe_done`. A method of `slackapi.Writer` counts as "writes" unless it is said to only prepare, so one added later without saying so falls on the `maybe_done` side.

The client handed to `watch` is a type that accepts only the methods without the "writes" or "only prepares" mark (`slackapi.Reader`). The writing methods are on another type (`slackapi.Writer`), which the `watch` package does not import. A test checks this (§8.1).

## 3. tools (MCP tools)

### 3.1 Start-up

1. Decide the token (§1.3).
2. Call `auth.test`. On failure, write the reason and "run `slack-bot-mcp doctor`" to standard error and exit (before the MCP handshake).
3. Decide the tools to register from the permission set (§3.2).
4. `mcptool.New` → `mcptool.Add` per tool → `serve.Run`.

### 3.2 Tools and the permissions they need

| Tool | Registered when (permissions) |
|---|---|
| `post_message`, `update_message`, `delete_message` | `chat:write` |
| `add_reaction` | `reactions:write` |
| `read_channel`, `read_thread` | any of `channels:history`, `groups:history`, `im:history` |
| `search_joined` | any of the above, and any of `channels:read`, `groups:read`, `im:read` |
| `search_slack` | `search:read.public` |
| `list_channels` | any of `channels:read`, `groups:read`, `im:read` |
| `get_user` | `users:read` |
| `list_members` | any of `channels:read`, `groups:read`, `im:read`, and `users:read` |
| `upload_file` | `files:write` |
| `get_usage` | always |

If the permission for one kind of channel is missing, a call on that kind is refused by Slack with `missing_scope`, which is returned as is.

### 3.3 Response size (three tiers)

1. **One message's text:** a post's `text` up to 4,000 characters. Beyond that, add `text_truncated: true` and `text_length`. The rest can be read with `read_thread`'s `message_ts` and `text_offset` (§3.4).
2. **Other strings written by others:** names, titles, file names and other strings outside tier 1 are cut to 300 characters after the result is built, and the names of the cut fields are listed in `truncated_fields`.
3. **Ceiling:** if the serialized result exceeds 256 KiB, drop messages from the end of the list until it fits, write the number dropped in `omitted`, and return no `next_cursor` (the position after the dropped part cannot be stated correctly). Instead, say "read the same range again with a lower `limit`". If it still does not fit, `response_too_large`.

### 3.4 Tool details

Every tool's input has `additionalProperties: false`.

**Cursors:** Slack's cursor is never passed through as is. It is returned as `base64url(JSON{"t": tool, "q": query (channel, thread_ts, …), "c": Slack's cursor})`, and on receipt the tool and the query must match. Otherwise `invalid_arguments` ("this cursor belongs to another query"). When Slack returns an empty cursor, no `next_cursor` is returned (knowledge "Bind the cursor to the query").

Channels are checked against `^[CGD][A-Z0-9]{2,20}$`, `ts` against `^\d{10}\.\d{6}$`, users against `^[UW][A-Z0-9]{2,20}$`; a mismatch is `invalid_arguments`.

- **`post_message`** `{channel, text, blocks?, thread_ts?}`
  - `text` is 1–40,000 characters (Slack silently cuts what is beyond, so we refuse). `blocks` is a JSON array of at most 50; its contents are left to Slack. With `blocks`, `text` is the fallback used for notifications and screen readers (said in the description).
  - With `thread_ts`, before posting, `conversations.replies` (`ts` = `thread_ts`, `limit` = 1) checks that the message is in the channel. On `thread_not_found` nothing is posted and the answer is `invalid_arguments` ("no message `thread_ts` in this channel"), because Slack does not refuse a `thread_ts` that does not exist: it posts to the channel as an ordinary message (measurement [2026-12-20 output core](work/2026-12-20-output-core-measurements.md)). A channel error (`not_in_channel` and the like) is returned as it is.
  - When the token has no history permission (`*:history`) at all, or the check answers `missing_scope`, the message is posted without the check and the answer's `message.thread_ts` shows where it went. If it is not in a thread, the result carries `"in_thread": false` and a `note` saying that the `thread_ts` message was not found and the message went to the channel. If it was checked and still is not in a thread (the parent was deleted between the check and the post, say), the `note` says that it went to the channel, not into the thread.
  - Result `{"channel", "ts", "thread_ts"?}`. `thread_ts` is the `ts` of the parent of the thread it went into (naming a reply puts it in the parent's thread, so it can differ from the one given; same measurement). los uses `result_id = "ts"`.
  - The check of `thread_ts` is a read, so its failure is never `maybe_done` (nothing was posted).
  - DM channels (`D…`) can be written to — but only DMs the bot is in (ones a person opened). A new DM cannot be opened (`im:write` is not requested).
- **`update_message`** `{channel, ts, text, blocks?}` → `{"channel", "ts"}`. Slack refuses others' posts (`cant_update_message` → `slack_error`).
- **`delete_message`** `{channel, ts}` → `{"deleted": true}`.
- **`add_reaction`** `{channel, ts, name}`
  - `name` has surrounding `:` removed and is checked against `^[a-z0-9_+'\-]{1,100}(::skin-tone-[2-6])?$`.
  - `already_reacted` is not an error: `{"added": false, "already": true}`.
- **`read_channel`** `{channel, limit?, cursor?, oldest?, latest?}`
  - `limit` 1–100, default 20. `oldest` and `latest` in `ts` form.
  - Result: `messages` (newest first), each with `ts`, `user` or `bot_id`, `text`, `thread_ts`, `reply_count`, `reactions` (`name` and `count`), `files` (`name` only); `next_cursor`.
- **`read_thread`** `{channel, thread_ts, limit?, cursor?, message_ts?, text_offset?}`
  - Default: the thread's parent and replies (oldest first), in `read_channel`'s shape.
  - With `message_ts`, returns that one message's `text` from `text_offset` (default 0), 16,000 characters, with `next_offset` if more remains. A channel post can be read too by passing its `ts` as `thread_ts`. `message_ts` is not taken together with `limit` or `cursor`, and `text_offset` only with `message_ts` (`invalid_arguments`).
- **`search_joined`** `{query?, user?, channels?, days?, limit?, max_seconds?}`
  - `query` 1–200 characters. Case-insensitive substring match (compared after Unicode lowercasing). `user` is the ID of who posted (the shape `get_user` takes) and keeps that person's posts only. At least one of `query` and `user` is required (`invalid_arguments` otherwise); with both, a message must match both. When narrowing by `user`, only messages with no `subtype`, and `thread_broadcast` and `file_share`, are kept (join and leave notices, topic and purpose changes, pins and the like carry `user` but are not posts). A post that carries only `bot_id` (webhooks, workflows) is not found by `user` (said in the description).
  - `channels` up to 20. If omitted, every channel and DM the bot is in, of the kinds it has both the permission to list (`…:read`) and to read (`…:history`) (`users.conversations`; archived ones left out). A kind it may read but not list is not searched, and `note` names it (it can be named in `channels`). Also left out is the DM with Slackbot (`USLACKBOT`), which is listed but cannot be read with a bot token (Phase 3 check). A channel given twice in `channels` is read once.
  - A listed channel that cannot be read for `not_in_channel` or `missing_scope` (the bot removed after the listing, a kind it cannot read) is skipped and the search continued; `note` gives how many. It is not counted in `scanned`. When it stops being readable on a later page, the matches in what was read before are kept. A named channel that cannot be read is returned as an error.
  - When a bound or `rate_limited` is met while listing the channels, no channel is searched: `incomplete` is returned and `note` says so (`channels_unread` is empty, so without the note nothing would show that nothing was searched).
  - `days` 1–30, default 7. `limit` 1–100, default 20. `max_seconds` 10–600, default 50.
  - **Thread replies are searched too**, in two stages, in this order.
    1. **Channel stage:** for each channel, read the history (`conversations.history`) over `days` to its end and match it. Do not stop inside a channel once `limit` matches are found (an older parent read later may have newer replies). This stage may use up to half of each bound below (half the call bound, 10,000 messages, half of `max_seconds`). On reaching it, put the channels not read to their end in `channels_unread` and go on to the next stage (so that one busy channel does not use up what the threads need).
    2. **Thread stage:** of the messages read, take the parents (`thread_ts` equal to `ts`, and `latest_reply` in `ts` form), newest `latest_reply` first (then by `channel`). A message whose `latest_reply` is missing or malformed is not a parent. Read each thread in that order with `conversations.replies` and match only its replies (`ts` different from `thread_ts`). No `oldest` is given: without it the newest replies come first (with it, the oldest; record watch-measurements), so a thread cut in the middle keeps its newest part. The parent is in the range, so every reply is too. The parent, returned first on each page, is not matched and not counted among the messages read.
    3. **Early end:** before reading each thread, and before the bounds are checked, see whether there are `limit` matches and the `limit`-th newest match has a `ts` newer than the next thread's `latest_reply`. If so, end there (no thread left can give a newer match).
  - Each message is counted once. A reply sent also to the channel (`thread_broadcast`) appears in both stages, so duplicates are removed by `(channel, ts)`.
  - Only when a thread cannot be read for `thread_not_found`, `channel_not_found` or `not_in_channel` (the bot removed from the channel meanwhile, and so on) is that thread skipped and the search continued; `note` gives how many were skipped (they cannot be read again, so they are not among the unread). `rate_limited` stops as under "When it stops" below; any other error is returned as an error.
  - Replies in a thread whose parent is before the range are not searched. With a bot token the only way to get a channel's recent replies at once is Slack's search, and the bot's search covers public channels only (measurement M3). Said in the description, with a note that a wider `days` reaches that much further.
  - **Bounds:** per call, Slack calls up to the smaller of 200 and what §2.2's window lets this tool hold before its deadline (`30 × ⌈max_seconds ÷ 60⌉`); at most 20,000 messages read and `max_seconds`. The default of 50 seconds keeps within nagent's default wait for a tool's answer (60 seconds); a caller that can wait longer may give up to 600. A default call of 50 seconds reads at most 30 calls (the channel stage half of that, 15); reading more takes a longer `max_seconds` (said in the description).
  - **When something is left unread:** whenever a channel or thread was not read to its end, add `incomplete: {"reason": "call_cap"|"message_cap"|"time_cap"|"rate_limited", "channels_unread": [...], "channels_unread_total": n, "threads_unread": [{"channel","thread_ts"}, ...], "threads_unread_total": n}`. `reason` is the first bound reached (the channel stage's half bounds included). It is added also when the search ended early. `channels_unread` holds up to 50. `threads_unread` lists the threads not read to their end (one cut in the middle included), newest `latest_reply` first, up to 50. The result is "the matches in what was read", not necessarily the newest `limit` over the whole range (said in the description). The agent can read the threads with `read_thread`, or search again over fewer channels or a shorter period.
  - **When it stops:** `rate_limited` (429 retries used up) ends the call in either stage and returns the matches so far. When the tool's own time deadline is reached (during a Slack call, or a window or 429 wait not made because of it), it stops with `time_cap` and returns its matches. When the call ends during the channel stage, `threads_unread` holds only the parents found so far. When the caller's ctx ends first, it returns an error. When the caller's deadline is before the tool's own and a window or 429 wait is not made because of it, the wait not made is the caller's, so an error (`rate_limited`) is returned too.
  - Result: matching messages (newest first; equal `ts` ordered by `channel`; `read_channel`'s shape plus `channel`). A reply is told by `thread_ts` differing from `ts` (a parent with replies carries `thread_ts` too). `scanned` (channels, threads and messages).
- **`search_slack`** `{action_token, query, limit?, cursor?}`
  - `action_token` is 1–256 characters of `[A-Za-z0-9.]`. `query` is 1–500 characters.
  - `limit` is 1–20 (left out, Slack's default of 20), and `cursor` is wrapped and tied to the query (`query`), as with the other tools. Both were measured to take effect (M6: a `cursor` given to another query silently finds nothing, and 21 is silently lowered to 20). The `action_token` is not part of the tie, so a newer one continues the same search. `channel_types` is not accepted (measurement M3).
  - If the response has `page_limit_reached: true`, return no `next_cursor` and say in the result that Slack returns no further pages (documentation).
  - `invalid_action_token` is returned as `action_token_expired`, saying "an `action_token` stops working about 20–30 minutes after it is received; a new mention or DM is needed".
  - Result: a list of messages (`channel`, `ts`, `user`, `text` (tier-1 bound), `permalink`). A hit whose `channel` or `ts` has the wrong shape is left out.
- **`list_channels`** `{limit?, cursor?}` → `users.conversations` (only the kinds permitted). Each element has `id`, `name`, `is_private`, `is_im`, `user` (the DM's other party). `limit` 1–200, default 100.
- **`get_user`** `{user}` → `id`, `name`, `real_name`, `display_name`, `is_bot`, `deleted`, `tz`. Names are read from `profile` (the top-level `real_name` was empty for deleted people; measurement M8). Slackbot (`USLACKBOT`) is given `is_bot: true` (Slack does not set it; measurement M8).
- **`list_members`** `{channel, limit?, cursor?, ids_only?, include_bots?}`
  - `channel` is a channel or DM ID. It works for private channels and DMs (measurement M9; the official Slack MCP's tool of the same purpose says it does not support DMs). `limit` 1–30, default 30. `cursor` is bound to `channel` and wrapped, as in the other tools.
  - A conversation the bot is not in is refused with `not_in_channel`. Whether it is in is decided from the same `users.conversations` list as `search_joined` (the kinds it may list). With a bot token, `conversations.members` answers even for a public channel the bot is not in (measurement M10), so without this the whole workspace's directory could be read. A kind the bot may not list cannot be checked and is refused. `conversations.info`'s `is_member` is not used, as DMs do not carry it (measurement M10).
  - Reads IDs with `conversations.members` (with `limit`). Each ID is checked against `get_user`'s shape (capital letters and digits starting with `U` or `W`); one that does not match is left out.
  - Unless `ids_only`, each person is made into `get_user`'s shape with `users.info` (window in §2.2). Deleted people are left out, and bots (`is_bot`, and Slackbot; the bot itself is in the list, measurement M9) are listed only with `include_bots`. The numbers left out go in `omitted` (`deleted`, `bots`, and `malformed` for IDs of the wrong shape). With `ids_only`, nothing but malformed IDs is left out and only IDs are returned (as the official Slack MCP does).
  - When one person's `users.info` fails (`user_not_found` and the like), that person is returned as `{"id", "unresolved": true}` and the rest go on. On reaching the time bound (50 seconds) or `rate_limited`, the rest are returned as `unresolved` too, and `note` says so. The 50 seconds count from the start of the call and cover the membership check and the read of members too (to answer inside nagent's 60 seconds); when it is met during the check or the read, an error is returned (naming the 50-second bound; when the caller gave up, saying it was cancelled). When a wait during the lookups is not made because of the caller's deadline, an error is returned, as in `search_joined`. An `unresolved` person is not left out, since it is not known whether they would be (it may be the bot itself).
  - Result: `members`, and `next_cursor` when Slack gave one. A page left empty after the leaving out is not the end while `next_cursor` is there (a page may be empty even before it; measurement M9). Said in the description.
  - The description says: each person chooses their display name; one name may belong to several people, and another person or a bot can take it. Decide who a person is by ID; compare the full name, the user name and whether it is a bot, and ask when unsure.
- **`upload_file`** `{work_dir, path, channel, thread_ts?, title?, initial_comment?}`
  - `work_dir` is decided with `mcptool/workdir`'s `Resolve`; `path` is relative within it. The resolver is built with `workdir.New`, naming as protected places, via `pathguard.ServerDir`, the three directories searched for the settings file (§1.2) and the jsonl format's default state directory.
  - The file leaves the machine, so it is judged with `OutboundPath` (refusing the credential floor and the protected places). Paths leading outside, links and non-regular files are refused too. This closes the path by which instructions planted in Slack text could have the settings file (every profile's tokens) posted (independent verification finding 3).
  - After opening, it asks the system where the opened file really is (F_GETPATH on macOS, `/proc/self/fd` on Linux) and judges that path again: it must lie in `work_dir` and pass `OutboundPath`. This closes the moment between the checks and the opening, in which a folder on the way could be swapped for a link (the automated review of commit 8866a08).
  - Size up to 50 MiB. `title` up to 255 characters, `initial_comment` up to 4,000.
  - `thread_ts` is checked before anything is sent, as `post_message` does, and refused if it names no message (independent verification finding; how `files.completeUploadExternal` treats a missing parent is not measured, so it is checked first). With no history permission, or when the check answers `missing_scope`, the file is sent unchecked with a `note` saying that `thread_ts` could not be checked and that, if that message does not exist, the file may be in the channel itself (Slack's answer does not say where the file went).
  - `files.getUploadURLExternal` (`filename`, `length`) → send the body to the returned URL → `files.completeUploadExternal` (`files`, `channel_id`, `thread_ts`, `initial_comment`). Only the last step can be `maybe_done`: a failure before it leaves nothing in the channel.
  - The body is sent only if the returned URL is `https` with the host `files.slack.com`. No token is attached to that request (the documentation needs no authorization header). Redirects are not followed (knowledge "Credentials may follow a redirect only within the domain that started the request").
  - Result `{"file_id", "channel", "ts"?}`. A file attached in a thread cannot be broadcast to the channel (RFP §7), so there is no such argument.
- **`get_usage`** `{}` → the manual (each tool's purpose, the error table, response bounds, and that text read is data written by others).

### 3.5 Tool errors

Returned with `mcptool.NewError`. Codes: `invalid_arguments`, `missing_argument` (mcptool), `auth`, `missing_scope`, `not_in_channel`, `rate_limited` (`retryable: true`), `action_token_expired`, `slack_error`, `unreachable` (`retryable: true`), `bad_response`, `maybe_done`, `response_too_large`, `file_too_large`, and the `workdir` codes such as `work_dir_required`. The `get_usage` table is held to this list by a test that reads the constants from the source (knowledge "Hold the manual's error table to the code's constants with a test that reads the source").

`maybe_done` does not carry `retryable`. Its message says what happened, then that the write may have been done: read the channel or the thread to check, and send again only if it was not. When Slack answered with a name, it is in `details.slack_error`. The code's name is part of a contract with los's setting `unsure_codes = ["maybe_done"]` and does not change. When a tool that writes returns `unreachable`, `bad_response` or `rate_limited`, nothing was written.

## 4. watch

### 4.1 Start-up

1. Decide both tokens. Decide the state directory: in `--format los`, `LOS_STATE_DIR` (absent is an error). In jsonl, `--state-dir`, else `~/Library/Application Support/slack-bot-mcp/state/<profile name>/` (0700; `env` when the tokens were named by environment variables).
   `--means` is taken only by the los format and `--state-dir` only by jsonl; `LOS_STATE_DIR` and `--state-dir` are refused unless absolute.
2. Refuse another `watch` on the same state directory: take `state.lock` with `flock`; exit if it cannot be taken.
3. `auth.test` (bot) gives the bot's user ID (`U…`) and bot ID (`B…`). If Slack refuses it, say so on standard error and exit (no `health`, in the los format too: los starts a stopped connector again and tells the supervisor once it has not run for an hour; los design §11.1).
4. Read the state (§4.7).
5. Start sending what is left in the delivery queue (los format).
6. Start connecting (§5). Once connected, start reading again (§4.5).
7. los format: read standard input (§6.1). Until the first `watch` arrives, notices that may be replies or reactions (thread posts and reactions by people other than the bot) are held in memory (up to 1,000; beyond, drop the oldest and note it once on standard error). Mentions and DMs outside threads are sent without waiting. Mentions and DMs inside threads are held too (if their thread's post turns out to be watched, they are sent as replies); after the first `watch`, those whose thread's post is not watched are sent as mentions or DMs. Held notices are acknowledged to Slack too, and at that moment `uncovered_since` is set to the earlier of itself and the held notice's time (§4.5). So what is held, what is dropped and what is lost in a crash meanwhile all fall within the range read again. When the first `watch` arrives, the held notices are sorted again and reading again starts. Until the first `watch` arrives, a finished reading-again does not clear `uncovered_since`. los sends no `watch` when the registration has no `means` (los design §11.1); then replies and reactions are not reported, only mentions and DMs outside threads arrive, as they come live, and nothing is read back (said in the README, which asks for `means` in the registration).

### 4.2 Sorting notices (events)

Apply these in order to the `event` inside `events_api`:

1. Compare `event_id` with the last 10,000; drop it if present (still acknowledged).
2. `message`:
   - If `user` is the bot's user ID or `bot_id` is the bot's ID, it is the bot's own post: in the jsonl format add it to the record of watched posts (§4.4); do not report it. This check comes before `subtype` (the bot's own post had no `subtype`; checked in the raw frames of measurement M2a).
   - If `subtype` is present, drop it (`message_changed`, `message_deleted`, `channel_join`, `bot_message` and so on; `file_share` and `thread_broadcast` continue as a person's post).
   - If `thread_ts` is present and `(channel, thread_ts)` is a watched post → **reply**.
   - If `channel_type` is `im` → **DM**.
   - If the text contains `<@bot user ID>` → **mention**.
   - Otherwise drop.
3. `app_mention` → **mention**.
4. `reaction_added`: if `item.type` is `message`, `(item.channel, item.ts)` is a watched post, and `user` is not the bot → **reaction**; otherwise drop.
5. Any other type is dropped.

A mention arrives as two notices, `message` and `app_mention` (measurement M2a). The last 10,000 `(channel, ts)` are remembered; the first to arrive is reported and the second dropped. Both carried an `action_token` (measurement M3), so the first one's value is used.

A reply to a watched post that contains `<@bot>` is reported once, as a **reply**.

### 4.3 Notice contents

| Notice | Contents |
|---|---|
| Reply | `channel`, `ts`, `thread_ts`, `user`, `text` |
| Reaction | `channel`, `item_ts`, `user`, `reaction` (Slack's name) |
| Mention | `channel`, `ts`, `thread_ts` (when in a thread), `user`, `text`, `action_token` (when present) |
| DM | as above |

`text` is Slack's `text` as is (Block Kit contents are not used). Deduplication keys: `msg:<channel>:<ts>` for replies, mentions and DMs; `reaction:<channel>:<item_ts>:<user>:<reaction>` for reactions. The same event gets the same key whether it came live or by reading again.

### 4.4 Watched posts

- los format: the pairs of `target` (channel) and `external_id` (`ts`) in los's `watch` `outputs`. Each `watch` replaces the list. An element whose `target` or `external_id` has the wrong shape is dropped and noted on standard error. At most 2,000 (beyond, the newest 2,000 by `ts` are used and the number left out is noted on standard error). 2,000 comes from the time reading again takes (§4.5 bounds).
- jsonl format: the bot's own posts (§4.2 step 2 and those found in §4.5 step 2) are recorded as `(channel, ts, time seen)`; those older than 7 days, and the oldest beyond 2,000, are removed.
- The list is kept in `watched.json` (§4.7). When `watch` arrives, compare with the kept list and read again once only the posts newly in it (§4.5 step 3). After a restart the comparison is with the kept list, so not everything is read again. Without `watched.json` (first run), everything is new.

### 4.5 Reading again (catchup)

**Evidence of being alive, and the range not yet covered:**

- The last time alive is the wall-clock time at which a **frame was received** from a connection (a notice, pong or greeting). It never advances by a timer. After the network silently drops and until the process notices, it still believes its connection is alive, but no frame arrives from a dead connection, so the time stays before the drop (independent verification finding 1).
- The start of the range not yet covered (`uncovered_since`) is kept apart from the last time alive (`coverage.json`, §4.7).
  - When a connection is found dead, or the process starts: if `uncovered_since` is empty, set it to the last time alive. If not empty (an earlier reading-again did not finish), leave it.
  - When the delivery queue is full and a notice is not acknowledged (§6.1): set `uncovered_since` to the earlier of itself and that notice's time.
  - Clear `uncovered_since` only when a reading-again ran to the end, the connection stayed alive throughout, no notice went unacknowledged during it, §5.6 neither suspects nor has confirmed a split, and (in the los format) the first `watch` has arrived. A refresh by `disconnect` is not counted as a break, since the old connection is closed only after the new one is alive.
  - Notices that reach an old connection after we sent Close cannot be acknowledged (RFC 6455 §5.5.1). They count as unacknowledged, and `uncovered_since` is set to the earlier of itself and their time (Slack resends them to another connection).
- The range read is `[uncovered_since − 120 s, now]`, but nothing older than 7 days. If `uncovered_since` is older than 7 days, report what could not be read (standard error in the los format, a `gap` line in the jsonl format).
- With neither `uncovered_since` nor a last time alive (first run), only the watched posts are read again (step 1 below), with `oldest` set to each post's own `ts`.

**Steps:**

1. Per watched post (newest `ts` first): read `conversations.replies(channel, ts, oldest=start)` to the last page and report replies not by the bot. Read `reactions.get(channel, timestamp=ts, full=true)`; report the `(name, person)` pairs that are not the bot's and not in the set already reported, and add them to it. In the jsonl format, the bot's own posts in the threads read are also added to the watched record.
2. Mentions and DMs: `users.conversations` (the kinds permitted) gives the channels and DMs the bot is in. The DM with Slackbot (`USLACKBOT`) is skipped: it is listed but a bot token cannot read it (`channel_not_found`, Phase 3 check). Read each with `conversations.history(oldest=start)` to the last page. A DM post not by the bot is reported as a DM; a channel post containing `<@bot>` as a mention. If a parent's `latest_reply` is after the start, read that thread with `conversations.replies` and report replies containing `<@bot>` as mentions (threads of watched posts were read in step 1 and are skipped). In the jsonl format, the bot's own posts found here are also added to the watched record and step 1 is run for them (to pick up replies and reactions to posts the MCP server made while the watch was down; independent verification finding 10).
3. Reading one post again (when a watched post is added): only step 1, for that post, with `oldest` set to its `ts`.

**Bounds and time:** reading again limits itself to 40 Slack calls a minute (Tier 3 is 50+ a minute). A reading-again has no count cap and continues to the end of the range (a cap would either leave what lies beyond it out of the next reading-again, or stop at the same place every time). Pages are read to the end too (`conversations.history` returns newest first, so cutting pages would lose the older side of the range). With N watched posts and M channels and DMs it takes about `(2N + M) ÷ 40` minutes when one page suffices, longer by the extra pages: about 100 minutes for N = 2,000, a few minutes for the usual few dozen. Reading again runs alongside live notices and goes through the same duplicate merging of `events`.

**Restarting it:** reading again starts when a connection is made, when the first `watch` arrives, and when a watched post is added (reading one post). Also, while the connection lives, when a reading-again stopped on a failure (`rate_limited`, `unreachable`, `bad_response`), or when `uncovered_since` is not empty and no reading-again is running, it is restarted at an interval doubling from 1 minute up to 10 minutes (but not while §5.6 suspects or has confirmed a split: reading during a split does not stop the other connection taking notices; reading runs once it clears). It does not wait for the next connection (refreshes are hours apart, and the range would stay unread all that time).

**Notices from reading again and the delivery queue:** a notice found by reading again waits until the queue has room, then is appended (it has nothing to do with Slack's acknowledgement, so waiting loses nothing). A reaction pair is added to the set of reported pairs only after being appended.

**Set of reactions reported:** at most 1,000 pairs per post. The set of a post that leaves the watched list is discarded.

### 4.6 No writing

The only client the `watch` package uses is `slackapi.Reader` (§2.4).

### 4.7 State files

Kept in the state directory (all 0600; written to a temporary file, `fsync`ed, then renamed; `queue.jsonl` alone is appended to one entry at a time and `fsync`ed, because rewriting up to 256 MiB for each entry is too heavy, and taking an entry off its front rewrites it as the others are written. An append that fails is cut off again. A last line without its newline was being appended when the watch stopped: it is dropped if it does not read, and either way the file is written again to end in a newline, so the next append does not join it. If that rewrite or a cut-back fails, the next append writes the whole file first. The cut entry's event was not yet acknowledged to Slack, so Slack sends it again or the read-back finds it):

| File | Contents | Bound |
|---|---|---|
| `alive.json` | The time the last frame was received (wall clock, RFC 3339). Written when a frame is received (at most once per 30 seconds) | small |
| `coverage.json` | `uncovered_since`, the start of the range not yet covered (empty means covered). §4.5 | small |
| `watched.json` | The last watched list received (los format). §4.4 | 2,000 |
| `queue.jsonl` | The los format's delivery queue (§6.1), one per line | 10,000 entries, 256 MiB |
| `reactions.json` | Reaction pairs reported, per post | 2,000 posts, 1,000 pairs |
| `own_posts.json` | The bot's own posts in the jsonl format | 2,000, 7 days |
| `seq.json` | The last `seq` given in the los format (§6.1). Written before the queue entry, so no `seq` is given twice | Small |
| `state.lock` | Prevents two watches | |

One queue entry is at most about 240 KiB (`text` of 16 KiB plus the base64 of the whole text, at most 160 KB; §6.1). 256 MiB holds over 1,000 entries of that size. An ordinary notice is about 1 KiB, so the count bound takes effect first (knowledge "A record file's bound comes from what its contents can hold, measured in the form written").

A file that cannot be read or has the wrong shape is set aside with `.broken-<time>` added to its name, noted on standard error, and the state starts empty (at most 3 set-aside files are kept). What is missing is picked up by reading again.

## 5. socketmode and wsclient

### 5.1 Connecting

1. `apps.connections.open` (connection token) gives a `wss://…` URL. Refuse unless it is `wss` and the host is `slack.com` or `*.slack.com` (except in a test build).
2. TCP (15-second deadline) → TLS (`crypto/tls`, server name checked, TLS 1.3 only; Slack's endpoints `wss-primary`, `wss-backup` and `slack.com` all speak 1.3, as checked in Phase 2b) → handshake: `GET <path>?<query>`, `Host`, `Upgrade: websocket`, `Connection: Upgrade`, `Sec-WebSocket-Key` (base64 of 16 random bytes), `Sec-WebSocket-Version: 13`. The response must be `101` with `Upgrade` and `Connection` checked, and `Sec-WebSocket-Accept` equal to `base64(SHA-1(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))`. No extension or subprotocol is offered; one in the response is refused.
3. Wait up to 15 seconds for the `hello` greeting. Pass `num_connections` to the judgement of §5.6.

### 5.2 Frames (RFC 6455 §5)

- Reading: FIN, opcode, mask bit (refuse a masked frame from the server), length (7-bit, 16-bit, 64-bit; refuse a 64-bit length with the top bit set). Refuse if a reserved bit is set.
- Opcodes: text (1), continuation (0), close (8), ping (9), pong (10). Binary (2) is refused. Control frames are at most 125 bytes and never fragmented.
- Fragments: joined from the first text frame through continuation frames. One message is at most 1 MiB (beyond, close with 1009 and reconnect). UTF-8 is checked after joining (otherwise 1007).
- Writing: one writer goroutine writes from a queue of at most 64. Everything is masked (a fresh 4-byte key from `crypto/rand` per frame). A write has a 10-second deadline. If the queue is full, the connection is treated as dead and reconnected (dropping an acknowledgement would make Slack resend anyway, so closing is better than dropping).
- A ping is answered with a pong of the same payload.
- Closing (RFC 6455 §5.5.1, §7.1):
  - On a Close from the server, send back a Close with the same status code if not already sent, and close TCP. That connection is over; reconnect (§5.5).
  - When closing from our side (standard input closed, a signal, the old connection during a refresh), send Close (1000), wait up to 5 seconds for the server's Close, then close TCP. Notices that arrive meanwhile are handled.
  - A Close with a 1-byte payload, a status code the standard does not allow, or a reason that is not UTF-8 is answered by closing with 1002.

### 5.3 Liveness

- Ping every 30 seconds. If neither a pong nor any other frame arrives within 15 seconds, the connection is dead. If nothing at all arrives for 60 seconds, it is dead.
- A dead connection's TCP is closed and a new one opened. When the network silently drops, the connection is found dead 15 seconds after the next ping (architecture §5.3).

### 5.4 The Socket Mode contract

- `events_api`: pass the payload to `events`; once `sink` has taken it, send `{"envelope_id": "<id>"}`.
- `disconnect`: for any `reason`, including ones other than `refresh_requested`, `warning`, `too_many_websockets`, open the new connection before closing the old (handling notices the old one receives meanwhile). `link_disabled` means Socket Mode was turned off: do not reconnect; send `health` (`auth`) and check again every 10 minutes (a failed open waits 10 minutes too, not the backoff of §5.5). The connection counts as lost, so what comes while it is off is read back (§4.5). `health` goes back to `ok: true` only once a new connection has lived 1 minute, so it does not flip back and forth if Slack opens a connection only to disable it again. A connection lost within that minute is opened again after 10 minutes too, as while disabled.
- `slash_commands`, `interactive`: acknowledge and drop (the manifest does not subscribe to them, so they should not come).
- Anything unknown: drop and note.

### 5.5 Reconnecting

- The interval starts at 1 second, doubles up to 5 minutes, with ±20% jitter. After a connection lasting a minute or more, the interval resets.
- Errors from `apps.connections.open`: `auth` → `health` (`auth`); 429 → keep `Retry-After` and `health` (`rate_limited`); unreachable → `health` (`unreachable`).
- Once connected, start reading again (§4.5).

### 5.6 Judging that notices are split (split_delivery)

When another connection of the same app (another watch) exists, each notice reaches only one connection (measurement M2d), and our stimuli go missing. los tells the supervisor at once on `split_delivery`, so it is sent only when the cause can be named with certainty (los design §11.1; the user's judgement that "a notification that does not grasp the error accurately does harm").

- **Own connections:** the connections this process has open (2 during a refresh), plus connections lost without completing the closing procedure less than T minutes ago. Slack may keep counting a dead connection for a while (after the network silently drops, for example). T is 10 minutes: in Phase 2b's measurement M7, Slack no longer counted a connection that had not answered for 10 minutes (record `work/2026-12-20-watch-checks`).
- **Excess:** `hello`'s `num_connections` minus own connections.
- **Suspicion:** if the excess is 1 or more, nothing is sent yet. `uncovered_since` is set to the earlier of itself and the time of the last `hello` whose excess was 0 (notices taken by the other connection are after that). A checking connection is opened 5 minutes later.
- **Checking connection:** like a `disconnect` refresh, open a new connection, receive `hello`, close the old one. It does not count as a break for the clearing condition of reading again.
- **Confirmation:** if the `hello` of the checking connection (or of any connection opened meanwhile) still shows an excess of 1 or more, the notices are judged split. The los format sends `health` (`split_delivery`); the jsonl format sends a `warning` line. While confirmed, a checking connection is opened every 10 minutes.
- **Clearing:** on a `hello` whose excess is 0, suspicion and confirmation are cleared. If it was confirmed, the los format sends `ok: true` by the rule of §6.1, and the jsonl format a `warning_cleared` line. Reading again (§4.5) reads the range of the split.
- **Limits:** for a split shorter than 5 minutes, notices the other connection took are picked up by reading again if a `hello` showed the excess, but no `health` is sent. A short split that falls between `hello`s (for example `doctor --socket`) goes unnoticed.

## 6. sink

### 6.1 The los format

**Sent (standard output, one per line):**

```json
{"type":"stimulus","seq":42,"kind":"slack.reply","dedup_key":"msg:C…:1797…","occurred_at":"2026-12-20T05:27:05Z",
 "fields":{"author":"U…","in_reply_to":"1797742515.905879","external_id":"1797744425.241149"},"text":"…"}
```

| Kind | `fields` | `text` |
|---|---|---|
| `<means>.reply` | `author`, `in_reply_to` (the parent's `ts`), `external_id` (the reply's `ts`) | the text |
| `<means>.reaction` | `author`, `in_reply_to` (the post's `ts`), `name` (the rewritten name) | none |
| `<means>.mention`, `<means>.dm` | `author`, `channel`, `external_id`, `thread_ts` (when present), `action_token` (when present) | the text |

- `<means>` is `--means` (default `slack`). los accepts as return-path notices only replies and reactions whose kind prefix matches the registration's `means` (los design §11.1), so the name the supervisor gave the means is passed with `--means`. This also separates two Slack means of one worker.
- `occurred_at`: from `ts` (UTC) for replies, mentions and DMs. For reactions, from `event_ts` when live, omitted when read again.
- If `text` exceeds 16 KiB, cut it to 16 KiB (at a UTF-8 boundary) and put the whole text in `original` (base64). Slack text is at most 40,000 characters (RFP §7), at most 160 KB in UTF-8, so the whole text always fits (inside los's 1 MiB bound).
- Reaction name rewriting: `+1` → `thumbsup` (keeping `::skin-tone-N`). Then any byte not in `[A-Za-z0-9._:-]` becomes `.` and two hex digits. A name over 128 characters is not sent and is noted on standard error.
- `seq` counts up from 1 and is kept in the state. When `seq.json` is there but cannot be read, it goes on from the current time in milliseconds, past any number given before, and that value is written to `seq.json` at once (so a stop before the next notice does not take it back).

**Delivery queue:** a notice is appended to `queue.jsonl` before Slack is acknowledged. Notices are sent one at a time from the head of the queue, waiting for `ack` or `reject`. On `ack` or `reject` (the reason noted on standard error) it is removed. After a restart, sending resumes from the head (with the same `seq`). When the queue reaches 10,000 entries or 256 MiB, new notices are not appended and Slack is not acknowledged. Slack resends; so that what exhausts the resends is picked up by the next reading-again, `uncovered_since` is moved back to that notice's time (§4.5).

**Received (standard input):** lines up to 8 MiB. A longer line is discarded up to its newline, noted on standard error, and reading continues (ending would bring the same line back on every restart by los; the "keep reading" side of knowledge "Bounded line reading"). One `watch` element is about 100 bytes, so 8 MiB is about 80,000 elements, well beyond §4.4's 2,000. Lines are read strictly; an unknown `type` or a malformed line is noted on standard error and dropped. An `ack` or `reject` whose `seq` is not the head of the queue is dropped. When standard input closes, close the connection with the closing procedure (1000), write the state and exit.

**health:** sent only on change. `{"type":"health","ok":false,"reason":"auth|unreachable|rate_limited|bad_response|split_delivery"}`; on recovery `{"type":"health","ok":true}` (`ok: true` is in the contract of los design §11.1). The faults that currently apply are kept as a set: each time a fault is added, `ok: false` is sent with its reason, and `ok: true` only when the set becomes empty. `split_delivery` is sent only when confirmed by §5.6.

### 6.2 The jsonl format

One per line. `type` is `reply`, `reaction`, `mention`, `dm`, `warning`, `warning_cleared` or `gap`.

```json
{"type":"reply","channel":"C…","ts":"…","thread_ts":"…","user":"U…","text":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reaction","channel":"C…","item_ts":"…","user":"U…","reaction":"+1","dedup_key":"reaction:…"}
{"type":"gap","from":"<time>","to":"<time>","reason":"older_than_7_days"}
{"type":"warning","reason":"split_delivery","num_connections":3,"own_connections":1}
{"type":"warning_cleared","reason":"split_delivery"}
```

Written means delivered. Standard input is not read. On SIGINT or SIGTERM, send the closing procedure, write the state and exit.

## 7. Hostile input

| Input | Handling |
|---|---|
| Slack posts, names, file names | Passed only as data; said in tool descriptions and `get_usage`. Sizes cut per §3.3 and §6.1 |
| Display names | Each person chooses their own; one name may belong to several people, and another person or a bot can take it. `list_members` and `get_user` say in their descriptions: decide who a person is by ID, not by name alone; compare the full name, the user name and whether it is a bot, and ask when unsure |
| WebSocket frames | Length, opcode, reserved bits, mask, UTF-8 and message bound checked (§5.2) |
| Socket Mode JSON | Up to 1 MiB, read non-strictly (Slack adds fields, so unknown fields are ignored). A notice whose needed fields have the wrong type is dropped and noted |
| The URL from `apps.connections.open` | `wss` and Slack's hosts only |
| los's standard input | §6.1 |
| Tool arguments from the model | Checked by the shapes in §3.4; `upload_file`'s path by `pathguard` |
| The settings file | §1.2 |

## 8. Tests

### 8.1 Tests and what decides their expected results

| Component | Test | Decided by |
|---|---|---|
| config | Search order, refusing mode 0644, unknown keys, a named env that is missing, empty values, wrongly shaped tokens, replacing HOME and XDG_CONFIG_HOME | This document §1, knowledge |
| profile | The written file is 0600, confirming an overwrite, non-terminal input | This document §1.4 |
| slackapi | Against a fake Slack (`httptest`): 429 waits and counts, error sorting, body bound, reading the permission header | This document §2, Slack documentation, measurements M1 and M4 |
| slackapi, tools (`maybe_done`) | A fake Slack that cuts after receiving the request, cuts in the middle of the answer, never answers until the deadline, refuses the connection, cuts during TLS, answers 5xx, something not JSON, too much or a redirect, or gives names such as `internal_error`; over HTTP/1.1 and HTTP/2. `unreachable` when a reused connection could not be written to and connecting again is refused. All the methods that write (read from the source) apart from those that read. No tool sets `retryable` or sends the request twice when it may have arrived. A failure of the `thread_ts` check or of preparing a file is not `maybe_done` | This document §2.3 and §2.4, Slack's documentation, the reproduction of 2026-12-31 |
| slackapi | The `watch` package does not import `slackapi.Writer` (checked with `go list -deps`) | Architecture §5.1 |
| tools | The tool list per permission combination, argument shapes, the three-tier response bound, a cursor refused for another query, error codes matching the `get_usage` table, `tooltest.ProbeMatrix`, `SchemaContract` | This document §3, mcptool |
| tools (search_joined, list_members, get_user, window) | `search_joined`: a thread reply is found; a thread whose parent is before the range is not read; replies read without `oldest`, newest first; the `latest_reply` order and the early end (when it ends, no unread thread holds a newer match; the early end comes first even when the call bound is reached at the same moment); no stop at `limit` inside a channel; a `thread_broadcast` counted once; the order of equal `ts`; the `user` filter and its combination with `query`; notices (join, leave, topic change, pin) left out; a post with only `bot_id` not found by `user`; refusing neither `query` nor `user`; the range and default of `max_seconds`; the channel stage moving on at half the bounds, with `incomplete` present even when the thread stage then finishes; `incomplete` present after an early end that left something unread; a bound reached in the thread stage; only the three named errors skipped and counted in `note`; any other error returned as an error; `rate_limited` ending the call in either stage; matches returned with `time_cap`; an error when the caller's ctx ends; the order of `threads_unread` and `channels_unread`, their bound of 50 and their `_total`; the three counts of `scanned`. The window (fake clock): the 41st call waits; first come, first served; `search_joined` waits at its 31st call while the other tools use the remaining 10; `read_channel`, `read_thread` and `post_message`'s thread check use the same window; a window or 429 wait past the deadline is not made (`time_cap` in `search_joined`, `rate_limited` in the other tools); `get_user` and `list_members` share the 80-a-minute window of `users.info`. `list_members`: a conversation the bot is not in refused with `not_in_channel`; a kind the bot may not list refused; who is left out, `include_bots` and `ids_only`; the ID shape check and `malformed`; one person's failure as `unresolved`; the time bound and `rate_limited` turning the rest `unresolved` with a `note`; `unresolved` not left out; an empty page after the leaving out with `next_cursor`. `get_user`: names read from `profile`; `deleted`; Slackbot as `is_bot`. `get_usage` and the tool descriptions state the new rules on thread replies and the window | This document §2.2 and §3.4, measurements M3, M8, M9 and M10, record watch-measurements, Slack's documentation (tiers, internal apps) |
| tools (upload_file) | Refusing files in the settings directories, the state directory and the credential floor; refusing URLs other than `files.slack.com` and redirects; no token on the body upload | This document §3.4, pathguard |
| wsclient | The handshake's `Sec-WebSocket-Accept` (RFC 6455 §1.3 example: `dGhlIHNhbXBsZSBub25jZQ==` → `s3pPLMBiTxaQ9kYGzzhZRbK+xOo=`), the frame examples (§5.7 "Hello": single, masked, fragmented, ping), 64-bit length, reserved bits, bounds, UTF-8 | RFC 6455 |
| wsclient | Goroutines do not grow against a peer that fills the writer's queue (a server that does not read) | Knowledge |
| socketmode | Against a fake Socket Mode server (a WebSocket server inside the test): greeting, when the acknowledgement is sent (after the queue write), `disconnect` refresh (`num_connections: 2` during a refresh is not taken as a split), split notices (§5.6: one excess sends nothing; confirmed by a checking connection, then `split_delivery`; connections lost without closing count as own for T; excess 0 gives `ok: true` and reading again; no `ok: true` while another fault remains), a peer that never pongs, closing (from the server, from our side), reconnection intervals (fake clock) | Slack documentation, RFC 6455 §5.5.1 and §7.1, measurement M2 |
| socketmode, catchup | **The connection dies while the process lives:** the fake server silently drops the connection (no reading, no writing) and the fake wall clock jumps 10 minutes (the time the network was silently down). `alive.json` keeps the time before the drop, the reading-again start is before it, and a reply placed in the fake Slack meanwhile arrives | This document §4.5, RFP success criterion 3 |
| catchup | When a reading-again is cut off, a notice went unacknowledged because the queue was full, or notices were held before the first `watch`, `uncovered_since` is not cleared and the next reading-again includes that range. A reading-again that fails while the connection lives is restarted after an interval. While the queue is full, reading again waits and does not add reaction pairs to the set. A `disconnect` refresh does not break the clearing condition | This document §4.5 |
| events | With the frame shapes of measurement M2a (IDs replaced with fakes) as input: sorting, dropping the bot's own posts, a mention's two notices, duplicate `event_id`, a reply containing a mention | Measurements M2a and M2b |
| catchup | Against a fake Slack: the range start, replies and reactions of watched posts, the difference of reaction pairs, channels and DMs, mentions in threads, the 40-a-minute rate (fake clock), the 7-day boundary, the first run, the bot's own posts made while stopped (jsonl) | This document §4.5 |
| sink (los) | With a fake supervisor: `stimulus` lines as los design §11.1 says, entries stay queued until `ack`, the same `seq` after a restart, `reject`, exit when standard input closes, over-long lines, reaction name rewriting (`+1`, `+1::skin-tone-3`, names containing `.`, long names), the `--means` prefix, discarding a line over 8 MiB and continuing | los design §11.1 and §2.1, measurement M5 |
| sink (jsonl) | Line shapes, `gap`, `warning` | This document §6.2 |
| state | Setting a broken file aside and continuing, bounds, refusing a second watch, mode 0600 | This document §4.7 |

No real workspace, channel or user IDs, and no tokens, go into test inputs.

### 8.2 Tests against real Slack (`make e2e`)

- Run in a dedicated private channel. If the needed environment variables (`SLACK_BOT_MCP_E2E_CHANNEL`; the person's user token `SLACK_BOT_MCP_E2E_USER_TOKEN`; the bot and connection tokens as `SLACK_BOT_MCP_E2E_BOT_TOKEN` and `SLACK_BOT_MCP_E2E_APP_TOKEN`, or the profile holding them as `SLACK_BOT_MCP_E2E_PROFILE`) are missing, fail rather than skip. The person's token (user scopes `chat:write`, `reactions:write`, `im:write`) is used only to reply, react, mention and DM within the e2e, and to delete those. The binaries are `dist/slack-bot-mcp` (`mcp`, `watch --format jsonl`).
- Tools: post, edit, delete, react, read, file, channel list, user. `search_joined` finds a thread reply made with the person's token, and `user` narrows it to the person's posts. `list_members` returns the person, with names, among the members of both the test channel and the DM between the person and the bot.
- Watch: replies, reactions, mentions and DMs arrive.
- **The gap test:** stop the watch, add a reply and a reaction with the person's token, and start the watch 8 minutes after stopping it (past Slack's last resend at about 6 minutes, so only reading again can bring them; M2c-2). The reply and the reaction arrive by reading again (success criterion 3; reproducing measurement M2c).
- Fixed traps: passing `channel_types=private_channel` is not an error and the bot's search finds nothing in private channels; 👍 arrives as `+1`. That replies carry no `action_token` is not pinned: the watch never puts one on a reply, so the product's output cannot show it, and seeing it would need a second Socket Mode connection, which splits the events (the record of measurement M3 only). If one is fixed, log "fixed; update the record" and pass. If one got worse, fail (knowledge "An upstream that silently ignores arguments").
