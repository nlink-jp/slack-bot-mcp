# `conversations.members` measured (2026-12-20)

Before designing `list_members`, a tool that returns a channel's members, what `conversations.members` returns to the bot token was measured on real Slack. No ID is written down (the tool printed only kinds, counts, error names and times).

## Setting and tools

- The same test app and profile (`dev`) as in Phases 2a–3, with `groups:read`, `im:read`, `users:read` and the rest of the manifest (no `mpim:read`).
- `work/measure/members_test.go` (build tag `measure`): picks up to two conversations of each kind the bot is in (`users.conversations`), calls `conversations.members` with `limit=2` and `limit=200`, calls `users.info` for each member, and prints how many were deleted or bots and the time taken.

## Results (measurement M9)

- Private channels (two): members were returned. Both had 2 members, **the bot itself among them**. When `limit=2` returned 2 members, `next_cursor` was set although there were no other members. **A next page may be empty even when the continuation mark is there.**
- DMs (two): members were returned (one with 1 member, one with 2; both including the bot). The official Slack MCP's `slack_list_channel_members` says it does not support DMs, but `conversations.members` with the bot token answered for DMs.
- With `mpim` in `users.conversations`'s types, the whole call was refused with `missing_scope` (the app has no `mpim:read`).
- `users.info` took about 0.17 seconds a person (called one after another).
- The bot is in no public channel, so public channels were not measured. By Slack's documentation only the permission changes (`channels:read`); the shape is the same.

## What the design takes from it

- `list_members` works for private channels and DMs. The bot itself is in the result, so leaving bots out by default leaves the bot out too (`include_bots` lists them).
- An empty next page is not an error. `next_cursor` is returned as it is.
- A page of 30 with `users.info` for each member takes about 5 seconds. A page holds at most 30 (as in the official tool).

## Measured after the design review (M10)

The independent review of the design asked whether `list_members` could read the members of a public channel the bot is not in. M9 had not measured public channels, so this was measured with the bot token (`work/measure/nonmember_test.go`; it prints kinds, counts and error names only, no ID).

| What was checked | Result |
|---|---|
| `conversations.list` (public channels) | 19; the bot is in none |
| `conversations.members` on a public channel the bot is not in | Answered (2 people on the page) |
| `conversations.info`'s `is_member`: a public channel the bot is not in | Present, false |
| Same: a private channel the bot is in | Present, true |
| Same: the bot's 2 DMs | One `channel_not_found` (seemingly the DM with Slackbot, known from Phase 3 to be unreadable); one answered without `is_member` |
| `conversations.members` on the bot's 2 DMs | Both answered |

What the design takes from it: `list_members` refuses a conversation the bot is not in, deciding membership from the `users.conversations` list (`is_member` is not used, as DMs do not carry it).
