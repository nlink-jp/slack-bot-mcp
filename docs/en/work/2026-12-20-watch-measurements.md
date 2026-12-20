# Measurement record: the methods the watch adds (2026-12-20)

The record of the measurements at the start of Phase 2b of the development plan. For the methods the watch uses beyond the Phase 2a tools (`reactions.get`, `apps.connections.open`), it checks the answer to "a value of the wrong shape", "an unknown argument" and "a channel that does not exist", and how `conversations.replies` pages, which catchup (design §4.5) relies on. Workspace, channel and user IDs are not written here. The environment and notation are those of the [Phase 2a record](2026-12-20-output-core-measurements.md).

## `reactions.get`

| Given | Answer |
|---|---|
| `timestamp` of the wrong shape, or missing | `slack_error / message_not_found` |
| a missing channel | `not_in_channel / channel_not_found` |
| an unknown argument | success (ignored) |
| a message with reactions (`full=true`) | `type: "message"`, `message.reactions[]` with `name`, `count` and `users` (an array of user IDs) |
| the same without `full` | the same shape (no difference with few reactions) |
| a message with no reactions | success; `message.reactions` is absent |

A reaction added as `+1` comes back from `reactions.get` named `+1` (as in measurement M5).

## Pages of `conversations.replies`

Three replies (0, 1, 2, oldest first) were added under a parent and read.

| Call | Page 1 | Page 2 |
|---|---|---|
| `oldest` between the parent and the replies | parent, replies 0, 1, 2 (no more) | |
| `oldest` = reply 1 (no `inclusive`) | parent, reply 2 | |
| `limit` = 2, no `oldest` | parent, replies 1, 2 (more) | parent, reply 0 |
| `limit` = 2, `oldest` between the parent and the replies | parent, replies 0, 1 (more) | |

**What was learned:**

- The parent comes **first on every page**, even when it is older than `oldest`. `limit` does not count it.
- Without `oldest`, pages start from the newest replies; with `oldest`, from the oldest. Either way, reading to the last page gives every reply in the range.
- Without `inclusive`, `oldest` excludes the message at that `ts`.

## `apps.connections.open`

| Given | Answer |
|---|---|
| the connection token | success: the URL is `wss`, the host `*.slack.com`, the query holds `ticket` and `app_id`; `X-Oauth-Scopes` is `connections:write` |
| an unknown argument | success (ignored) |
| the bot token | `auth / not_allowed_token_type` (as in measurement M1) |

## Where it fits the design

- Catchup reads to the last page (§4.5), so the range is complete whichever end the pages start from. The parent comes on every page, so a reply is reported only when its `ts` differs from the thread's (the parent is the bot's own post and is also left out as such).
- Limiting the connection URL to `wss` and Slack's hosts, and removing the query (`ticket`) from error messages (§2.3, §5.1), fits the URL's shape.

Nothing differed from the design.
