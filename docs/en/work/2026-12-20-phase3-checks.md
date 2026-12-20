# Phase 3: measurements and checks on real Slack (2026-12-20)

The record of Phase 3's measurements and checks against real Slack (development plan). Workspace, channel and user IDs, `ts` values and `action_token` values are not written (the tools printed lengths and counts only).

## Environment and tools

- The same test app and profile (`dev`) as Phases 2a and 2b.
- `work/measure/search_test.go` (build tag `measure`): it connects over Socket Mode and waits for the `action_token` that comes with a mention of the bot or a DM to it. Then, without printing the token, it calls `assistant.search.context` at least 7 seconds apart and prints only the count, whether there is a `next_cursor`, `page_limit_reached`, the longest content's length and `warnings`.
- The user wrote the mention by hand in the test private channel.

## 1. Measurement M6: `limit` and `cursor` of `assistant.search.context`

One mention brought an `action_token` on both `message` and `app_mention` (60 characters each, as in M3).

| Call | Results | `next_cursor` | Note |
|---|---|---|---|
| First query, no `limit` | 0 | no | a word with no match |
| Second query, no `limit` | 20 | yes | the documented default, 20 |
| `limit=2` | 2 | yes | |
| `limit=2` with page 1's `cursor` | 2 | yes | no post in common with page 1 |
| Another query with page 1's `cursor` | 0 | no | **no error: silently 0 results** |
| `limit=1` | 1 | yes | |
| `limit=20` | 20 | yes | |
| `limit=21` | 20 | yes | **silently lowered to 20** |
| `limit=0` | 1 | yes | silently taken as 1 |
| `limit=x` | — | — | `invalid_arguments` |
| A garbage `cursor` | — | — | `invalid_cursor` |
| An unknown argument | 20 | yes | **silently ignored** |

- `page_limit_reached` never appeared; `warnings` were empty. The longest content was 610 characters.
- The `action_token` still worked 1 min 17 s after it arrived (consistent with M3's 20–30 minutes).

## 2. Input to the design

- `limit` takes effect. Declare 1–20 (as documented) and refuse anything else before calling (Slack silently turns 21 into 20 and 0 into 1). Left out, Slack's default of 20 applies.
- `cursor` takes effect and the pages do not overlap. Given to another query it silently returns 0 results, so, as with the other tools, only a `cursor` wrapped and tied to its query is accepted (§3.3).
- Unknown arguments are silently ignored, so the tool refuses them (`additionalProperties: false`, the same reason `channel_types` is not accepted).
- `page_limit_reached` was not observed. As documented, when it comes there is no `next_cursor` and the result says so.
