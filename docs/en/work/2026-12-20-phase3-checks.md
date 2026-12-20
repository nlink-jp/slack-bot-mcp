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

## 3. Mentions and DMs arrive

The fake supervisor `work/fakesup` (build tag `measure`) ran `dist/slack-bot-mcp watch --format los`. It prints the stimuli that arrive, with the length of the `action_token` instead of its value (the value is kept only in a mode-600 file in the work directory, for step 4). The user wrote one mention of the bot as a parent post in the private channel, and one DM to the bot.

```
18:40:22 stimulus {"type":"stimulus","seq":1,"kind":"slack.mention",...,"fields":{"action_token":"<60 characters>","author":"<id>","channel":"<id>","external_id":"<ts>"},"text":"<@<id>> 呼びだし"}
18:40:36 stimulus {"type":"stimulus","seq":2,"kind":"slack.dm",...,"fields":{"action_token":"<60 characters>","author":"<id>","channel":"<id>","external_id":"<ts>"},"text":"テストDM２"}
```

- Slack sends a mention as two events, `message` and `app_mention`, but there was one stimulus (they merge on the dedup key `msg:<channel>:<ts>`).
- Both carried an `action_token`.

## 4. Calling the new tools on real Slack

`work/fakesup -tools` starts `dist/slack-bot-mcp mcp`, calls the tools as an MCP client and prints shapes and counts only.

| Tool | Result |
|---|---|
| `search_slack` (the DM's `action_token` from 3, query `slack-bot-mcp`) | no error, 0 results (no match in public channels) |
| `search_slack` (the same `action_token`, query `slack`, `limit` 5) | 5 results, all with an `https://` `permalink`, the longest text 594 characters |
| `search_joined` (query `slack-bot-mcp`, 7 days) | 2 results, 12 messages read in 3 conversations, no `incomplete` |
| `upload_file` (a small text file from the work directory, into the parent post's thread) | a `file_id`, the parent's `channel`, a `ts` |

- The upload URL was `https` on `files.slack.com` (anything else the tool refuses).
- That naming a protected place (the settings file) is refused is not checked here: naming the real settings file would send its tokens to Slack if the protection failed. A unit test checks it with temporary directories.

## 5. A DM and a mention made while the watch was stopped are read back (completion criterion)

The watch was stopped at 18:41:44 (its stdin closed). Meanwhile the user wrote one DM and one mention as a parent post in the private channel. The watch restarted at 18:42:48.

```
18:42:49 stderr: socketmode: connected; Slack counts 1 connections for the app, 1 of them this watch's
18:42:54 stimulus {"seq":3,"kind":"slack.mention","occurred_at":"2026-12-20T09:42:35Z",...,"text":"<@<id>> 呼びだし２"}
18:42:54 stimulus {"seq":4,"kind":"slack.mention","occurred_at":"2026-12-20T09:40:21Z",...,"text":"<@<id>> 呼びだし"}
18:42:56 stderr: catchup: <id> cannot be read (not_in_channel: ... (channel_not_found)); skipped
18:42:57 stimulus {"seq":5,"kind":"slack.dm","occurred_at":"2026-12-20T09:42:43Z",...,"text":"テストDM３"}
18:42:57 stimulus {"seq":6,"kind":"slack.dm","occurred_at":"2026-12-20T09:40:36Z",...,"text":"テストDM２"}
```

- The mention (seq 3) and the DM (seq 5) made while the watch was stopped arrived through the read-back.
- Stimuli from the read-back carry no `action_token` (Slack's history does not include it).
- The two delivered in 3 (seq 4 and 6) came again. The read-back range starts 120 seconds before the last time alive (design §4.5), so this is as designed. Their dedup keys are the same as in 3, so los merges them.

## 6. An unreadable conversation: the DM with Slackbot

In the read-back of 5, one of the bot's conversations was skipped with `channel_not_found`. `work/measure/convs_test.go` listed the bot's conversations the way the read-back does and read one message of each (no IDs printed).

| Conversation | `conversations.history` |
|---|---|
| The private channel | readable |
| A DM with a person | readable |
| The DM with Slackbot (`USLACKBOT`) | `channel_not_found` |

The DM with Slackbot is listed by `users.conversations` but cannot be read with a bot token. It cost a call and the same stderr line at every read-back, so the read-back and `search_joined` now leave it out of their lists (added to design §3.4 and §4.5).
