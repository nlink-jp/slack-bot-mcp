# Measurement record: how the output core's methods answer (2026-12-20)

The record of the measurements at the start of Phase 2a of the development plan. For each Slack method the output core (the Phase 2a tools) uses, it checks the answer to "a value of the wrong shape", "an unknown argument" and "a channel that does not exist", and how Slack answers the call `read_thread` makes for `message_ts`. Workspace, channel and user IDs are not written here.

## Environment

- The app: one internal app made from the bundled manifest ([`internal/manifest/slack-app-manifest.json`](../../../internal/manifest/slack-app-manifest.json)). `doctor` confirmed the token has every permission of the manifest.
- The measurement tool: [`work/measure/`](../../../work/measure/) (`go test -tags measure`). It prints only Slack's error names, never IDs or text.
- One private channel holding only the bot and the user. Everything the measurement posted was deleted at the end, and none was left in the latest 100 messages.
- The error column is "our classification / Slack's error name". The missing channel was `C0000000000`, the missing `ts` `1000000000.000001`, the missing user `U0000000000`.

## Reading methods

| Method | Given | Answer |
|---|---|---|
| `conversations.history` | `limit` not a number | `slack_error / invalid_arguments` |
| | `limit` of 1000 | success (accepted silently) |
| | `oldest` not shaped as a `ts` | `slack_error / invalid_ts_oldest` |
| | an unknown argument | success (ignored) |
| | a missing channel | `not_in_channel / channel_not_found` |
| | a string not shaped as a channel | `not_in_channel / channel_not_found` |
| `conversations.replies` | `ts` of the wrong shape | `slack_error / thread_not_found` |
| | a well-shaped `ts` that does not exist | `slack_error / thread_not_found` |
| | an unknown argument | success (ignored) |
| | a missing channel | `not_in_channel / channel_not_found` |
| `users.conversations` | an unknown `types` value | `slack_error / invalid_types` |
| | `limit` not a number | `slack_error / invalid_arguments` |
| | an unknown argument | success (ignored) |
| `users.info` | a user of the wrong shape | `slack_error / user_not_found` |
| | a missing user | `slack_error / user_not_found` |
| | an unknown argument (an existing user) | success (ignored) |

## Writing methods

| Method | Given | Answer |
|---|---|---|
| `chat.postMessage` | `thread_ts` of the wrong shape | `slack_error / invalid_thread_ts` |
| | **a well-shaped `thread_ts` that does not exist** | **success: posted to the channel as an ordinary message, not in a thread** (see "Where it differs from the design") |
| | wrong `blocks` contents | `slack_error / invalid_blocks` |
| | an unknown argument (an existing channel) | success (ignored) |
| | a missing channel | `not_in_channel / channel_not_found` |
| `chat.update` | `ts` of the wrong shape, or missing | `slack_error / message_not_found` |
| | a missing channel | `not_in_channel / channel_not_found` |
| `chat.delete` | `ts` of the wrong shape, or missing | `slack_error / message_not_found` |
| | a missing channel | `not_in_channel / channel_not_found` |
| | an unknown argument | success (ignored) |
| | the same message twice | the second is `slack_error / message_not_found` |
| `reactions.add` | a name of the wrong shape, or no such emoji | `slack_error / invalid_name` (not told apart) |
| | `thumbsup` after `+1` | the second is `already_reacted` (another name for the same emoji, as in measurement M5) |
| | `wave::skin-tone-3` | success |
| | a missing `ts` | `slack_error / message_not_found` |
| | a missing channel | `not_in_channel / channel_not_found` |
| | an unknown argument | success (ignored) |

## Reading threads, and where a reply goes

| Call | Answer |
|---|---|
| `conversations.replies`, `ts` = the parent, `oldest` = `latest` = a reply, `inclusive`, `limit` = 2 | the parent and the reply (the parent first) |
| the same with `oldest` = `latest` = the parent | the parent alone |
| `ts` = a message with no replies | that message alone |
| `ts` = a reply inside a thread | that reply alone (without the parent) |
| `chat.postMessage`, `thread_ts` = a message with no replies | it becomes that message's thread (the answer's `message.thread_ts` is that message's `ts`) |
| `chat.postMessage`, `thread_ts` = a reply inside a thread | it goes into the parent's thread (the answer's `message.thread_ts` is the parent's `ts`) |
| `chat.postMessage`, `thread_ts` = a `ts` that does not exist | posted to the channel as an ordinary message (the answer's `message` has no `thread_ts`; `conversations.history` lists it without one too) |

## Removing a permission

After `reactions:write` was removed in the app's settings and the app reinstalled, the bot token still had `reactions:write` (`X-Oauth-Scopes`) and `reactions.add` still succeeded. This is as Slack's documentation ([Installing with OAuth](https://docs.slack.dev/authentication/installing-with-oauth/)) says: each installation only adds permissions, and the only way to take one from a token is to revoke the token.

After the token was revoked, the app installed again and the new token saved, `doctor` listed `reactions:write` as missing and `add_reaction` was gone from the MCP tool list; calling it answered `unknown tool` (RFP success criterion 2). Revoking took the bot out of the private channel, so it has to be invited again after installing.

Putting the permission back (adding `reactions:write` and reinstalling) needed no revoking: the same token gained it, and `add_reaction` came back without saving the token again.

So to hide tools by removing a permission, the token must be revoked after the removal, the app installed again, and the new bot token saved again. The README's steps now say so.

## Where it fits the design

- Slack ignores unknown arguments and silently lowers a `limit` past its maximum. The tools refuse both before sending, with `additionalProperties: false` and the range checks (design §3.3).
- Slack answers a channel or `ts` of the wrong shape as "not found" (`message_not_found`, `thread_not_found`, `channel_not_found`). Checking the shapes first, as the design does (§3.3), lets the tool give the right reason.
- A missing channel is `channel_not_found` from every method, classified as `not_in_channel` as designed (§3.5, measurement M1).
- `already_reacted` comes for another name of the same emoji too; as designed, it is not an error.
- The call `read_thread` makes for `message_ts` (`oldest` = `latest` = `message_ts`, `inclusive`, `limit` = 2) returns the parent first as well, so picking the one message whose `ts` matches is right. A channel message with no replies can be read by giving its `ts` as `thread_ts`, as §3.4 says.

## Where it differs from the design

- **When `post_message`'s `thread_ts` names a message that does not exist, Slack does not refuse: it posts to the channel as an ordinary message.** The design does not cover this case. Text the agent meant only for a thread appears where everyone in the channel sees it. The user chose to check that the parent message exists before posting (design §3.4, `post_message`).
- That `chat.update` on someone else's message gives `cant_update_message` was not measured, since it would mean attempting to write to the user's message (design §3.4 relies on the documentation).
