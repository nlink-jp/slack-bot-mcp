# Phase 2b: checking the watch on real Slack (2026-12-20)

The record of the Phase 2b completion criteria that are checked against real Slack. Workspace, channel and user IDs and `ts` values are not written (the tool printed them as `<id>` and `<ts>`).

## Environment and tools

- The same test app and profile (`dev`) as Phase 2a. The bot put one parent post in a private channel it is in.
- A fake supervisor, `work/fakesup` (build tag `measure`): it starts `dist/slack-bot-mcp watch --format los`, names the parent post with `watch`, answers every stimulus with `ack`, and prints stdout and stderr with times. It stops the watch by closing its stdin.
- Replies and reactions were added by the user, by hand, in Slack.

## 1. Replies and reactions arrive

With the watch running, the user added one reply in the thread and a `+1` reaction on the parent.

| Kind | What arrived |
|---|---|
| Reply | `slack.reply`, `seq` 1, `fields` `author`, `external_id`, `in_reply_to`, `text` the reply's text, `occurred_at` from the reply's `ts` |
| Reaction | `slack.reaction`, `seq` 2, `name` `thumbsup` (rewritten from `+1`), `dedup_key` keeping Slack's name `+1`, `occurred_at` from `event_ts` |

Both arrived about a second after they were added and were acknowledged to Slack. Stdout held no line outside the contract.

## 2. Stopping the watch for 8 minutes (success criterion 3)

1. The watch was stopped by closing its stdin (it ended with the closing handshake).
2. While it was stopped, the user added a second reply and another reaction (`raised_hands`).
3. Eight minutes after it stopped, the watch was started again on the same state directory.

| Arrived after the restart | `seq` |
|---|---|
| The reply delivered before the stop (again) | 3 |
| The reply made while stopped | 4 |
| The reaction `raised_hands` made while stopped | 5 |

- The reply and reaction made while stopped arrived within 3 seconds of the restart, through catchup. `seq` went on from before the stop.
- The reply from before the stop was sent again because catchup starts 120 seconds before the last time alive (detailed design §4.5). Its dedup key is the same, so los merges it in its inbox (los design §2, the index of dedup keys). RFP success criterion 3 allows sending twice.
- The `+1` reaction from before the stop was not sent again: the reported reaction pairs are kept in `reactions.json`.

## 3. Measurement M7: how long Slack counts a connection that died unclosed

The watch's process was paused for 10 minutes (`SIGSTOP`). Meanwhile, as Slack sees it, the connection stopped answering without being closed. Then it was resumed (`SIGCONT`).

- Right after resuming, the watch noticed the connection had stopped answering (more than 60 seconds with nothing received) and opened a new connection a second later.
- The new connection's `hello` had `num_connections` **1** (the new connection only). Slack no longer counted the old connection that had not answered for 10 minutes.
- The watch counted the old connection as its own ("lost unclosed less than 10 minutes ago"), giving 2. The surplus was 0 or below, so neither a suspicion nor `split_delivery` followed.

**Decided:** T of detailed design §5.6 only has to be at least as long as Slack keeps counting a dead connection. Slack forgets one within 10 minutes, so the provisional 10 minutes stays. A long T can miss a real split that starts within T of losing a connection; catchup picks up what that period missed.

## 4. Two watches (split_delivery)

With the first watch running, a second watch was started on another state directory (the same app, the same parent post).

| Time (from its start) | The second watch |
|---|---|
| 0 s | Connected. `num_connections` 2, own 1 → suspicion. Nothing sent to los; one line on stderr |
| 5 min | Opened the checking connection. `num_connections` 3, own 2 (during the switch) → confirmed. Sent `{"type":"health","ok":false,"reason":"split_delivery"}` |
| 5 min 50 s | The first watch was stopped (with the closing handshake) |
| 15 min | The checking connection every 10 minutes while confirmed. `num_connections` 2, own 2 (during the switch) → cleared. Sent `{"type":"health","ok":true}` |
| 15 min | Then ran the catchup held during the split and delivered two replies and two reactions |

- `split_delivery` was not sent on one surplus, only when the checking connection still saw one. `ok: true` was sent when no other fault remained and the surplus reached 0.
- The second watch started with no state, so its first catchup reads from the parent post's `ts` (detailed design §4.5). Catchup does not start during a split, so it ran once the split cleared. What it read has the same keys as what the first watch delivered, so los merges them.

The first watch noticed nothing, since the second connected after its `hello` (a `hello` comes only when a connection opens). This is the limit stated in detailed design §5.6.

## 5. Connecting over TLS 1.3 only

Before making the connection TLS 1.3 only, a TLS handshake alone was made with each of Slack's three endpoints, allowing TLS 1.3 only.

| Endpoint | Result |
|---|---|
| `wss-primary.slack.com` | Connected over TLS 1.3 |
| `wss-backup.slack.com` | Connected over TLS 1.3 |
| `slack.com` | Connected over TLS 1.3 |

By the user's decision, detailed design §5.1 now says "TLS 1.3 only". The changed watch connected to real Slack under the fake supervisor and received `hello`.

## 6. Differences from the design

None.
