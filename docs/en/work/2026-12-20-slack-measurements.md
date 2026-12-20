# Measurement record: Slack permissions, Socket Mode and search (2026-12-20)

The record of the measurements of RFP §4 Phase 1. The design rests on this record. Workspace, channel and user IDs are not written here.

## Environment

- The measurement app: [`work/manifests/probe.json`](../../../work/manifests/probe.json) (an internal app, Socket Mode on, no `agent_view`). The measurements started with separate output and reading apps and switched to a single app partway (see "M1" and "How it went" below).
- The measurement tool: [`work/probe/`](../../../work/probe/), which calls the Slack Web API and records Socket Mode notices with timestamps. Its WebSocket client side was written with the standard library, covering only the part of RFC 6455 it needs.
- One private channel holding only the bot and a person (the user). The person's replies, reactions, mentions and DMs were sent, with the user's permission, through the Slack MCP under the user's name.

## How it went: a single app

The RFP had separate output and reading apps. While preparing the measurement, the user pointed out that having to invite two bots looked like a practical obstacle. What the split protected was that the watching connector cannot write. Socket Mode notices can be received with the connection token (`xapp`) alone, so the single-app form in which the connector gets only `xapp` (option C) was measured. If Slack does not resend the notices from while the connection was down, the connector needs a token that can read, and the connector also holds the bot token (option B).

## M1: do permissions work as documented

| What was tried | Result |
|---|---|
| `chat.postMessage` with a bot token holding only reading permissions | `missing_scope` (`needed: chat:write:bot`) |
| `chat.postMessage` and `conversations.info` on a private channel the bot is not in | `channel_not_found` (not being a member and not existing look the same) |
| `chat.postMessage` and `conversations.replies` with the connection token (`xapp`) | `not_allowed_token_type` |
| `conversations.history`, `reactions.get` and `reactions.add` with the connection token | `invalid_auth` |
| The bot token of a deleted app | `account_inactive` |
| The connection token of a deleted app | `invalid_auth` |

**Finding:** the connection token can neither post, read history nor react. So giving the connector only the connection token makes "the connector can neither read nor write" hold on the tokens.

## M4: can a token's permissions be read

Every Web API response, `auth.test` included, carries the token's permissions, comma-separated, in the `X-Oauth-Scopes` header. The permissions the called method needs appear in `X-Accepted-Oauth-Scopes`. For the connection token only `connections:write` appears.

## M2: Socket Mode notices

### M2a: ordinary delivery

The bot posted to the private channel; the person replied in its thread, reacted, mentioned the bot in the channel and sent the bot a DM.

| Event | Notice received | Delay |
|---|---|---|
| The bot's own post | `message` (`channel_type: group`, with `bot_id`) | under 1 s |
| A person's reply to the bot's post | `message` (`thread_ts` is the parent's `ts`) | under 1 s |
| A reaction to the bot's post | `reaction_added` (`item.ts` is the post, `item_user` is the bot) | under 1 s |
| A mention in the channel | two notices, `message` and `app_mention` (same `ts`) | under 1 s |
| A DM to the bot | `message` (`channel_type: im`) | under 1 s |

- The `hello` on connecting carries `num_connections` (the number of connections of the same app) and `debug_info.approximate_connection_time` (18,060 seconds, about 5 hours, in this measurement).
- The bot's own posts also arrive as notices (with no `subtype`, and with `bot_id` and `user`). The product drops them.
- A mention arrives as two notices. The product merges them into one.
- Reconnecting right after the process was stopped (cut without the closing procedure) gave `num_connections: 1`. The stopped connection was not counted.

### M2b: when the notice is not acknowledged

One reply was sent to a connection that did not acknowledge.

| Arrival (after the first) | `retry_attempt` | `retry_reason` |
|---|---|---|
| 0 s | 0 | none |
| about 3.5 s | 1 | `timeout` |
| about 67 s | 2 | `timeout` |
| about 6 min 10 s | 3 | `timeout` |

Nothing more arrived during the about 3 minutes until the connection ended. Each resend had a new `envelope_id` and the same `payload.event_id`. **Duplicates are told apart by `event_id`.**

### M2c: notices while there is no connection

**M2c-1 (2-minute gap):** while no connection was open, the person replied. A connection was opened 2 minutes later. The reply did not arrive on connecting; it arrived about 6 minutes after the reply as `retry_attempt: 3` (`retry_reason: timeout`). With the same resend intervals as M2b, the resends while there was no connection were lost, and the one made while connected arrived.

**M2c-2 (8-minute gap):** the person replied while there was no connection; a connection was opened 8 minutes later and held for 4 minutes. Nothing arrived. Calling `conversations.replies` with the bot token read the reply.

**Finding:** a notice from while there is no connection arrives if a connection is open at one of Slack's resends (after about 3.5 s, 1 min and 6 min), and is lost otherwise. What happens during a gap longer than about 6 minutes cannot be picked up from notices; it can only be read again with the bot token. The connection token cannot read it again (M1).

### M2d: two connections

Two connections of the same app were opened (the second `hello` had `num_connections: 2`). Six replies in a row arrived split three and three between them, and no notice arrived on both. **One watching process per reading app.**

The second reply also arrived before the first. **Notices do not necessarily arrive in posting order.** Order is decided by `ts`.

## M3: Slack search (`assistant.search.context`) and `action_token`

- Notices carrying an `action_token`: a mention in a channel (both `message` and `app_mention`) and a DM to the bot. **A reply in a thread of the bot's post did not carry one** (the documents say `message.groups` carries it, but in this measurement a reply without a mention did not). It sits at `payload.event.action_token`: 60 characters of letters, digits and `.`, which fit the los `id` type.
- An app with no `agent_view` could search when it had an `action_token`.
- No `action_token`, or a made-up value: `invalid_action_token`.
- It worked about 10 and about 19 minutes after it was received, and gave `invalid_action_token` about 32 minutes after. The lifetime is not in the documents; in this measurement it is about 20 to 30 minutes.
- Passing `channel_types=private_channel` raised no error and silently returned public-channel results. A bot cannot search private channels (as RFP §7 says). **This argument is not accepted.**
- One result's `content` ran to several thousand characters. **Results need a size cap.**

## M5: reaction names

| What was added | `reaction` received |
|---|---|
| 👍 (added as `thumbsup`) | `+1` |
| 👍 with a skin tone | `+1::skin-tone-3` |

`+` does not fit the los `id` type (letters, digits and `.` `_` `:` `-`).

## Conclusions (input to the design)

1. **One app.** One bot is invited, and the bot people speak to is the one that answers (the user's decision, 2026-12-20).
2. **The watching connector holds both the connection token and the bot token (option B).** What happens during a gap longer than about 6 minutes can be picked up only by reading again with the bot token (M2c). The user's decision: "option B: also hold the bot token" (2026-12-20). The connector's code has no posting path.
3. Which tools to show can be decided from the `X-Oauth-Scopes` header (M4).
4. Duplicate notices are merged by `event_id`, and a mention's two notices by the post's `ts`. The bot's own posts are dropped (M2a, M2b).
5. One watching process per app. When `hello` reports `num_connections` of 2 or more, it is reported (M2d).
6. Order is decided by `ts`, never by arrival (M2d).
7. Slack search works without `agent_view`. An `action_token` stops working after about 20 to 30 minutes. `channel_types` is not accepted (M3).
8. The reaction name `+1` does not fit the los `id` type. How to handle it is decided in the design; what needs los's own decision becomes an issue draft (M5).
