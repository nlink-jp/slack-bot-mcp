# RFP: slack-bot-mcp

> Generated: 2026-12-20
> Status: Approved (2026-12-20)

slack-bot-mcp is a product with which an agent uses Slack under its own bot identity. It has an MCP server and a connector that watches for replies and reactions.

## 1. Problem Statement

Let an agent use Slack under its own bot identity, not under a person's account. The tools it uses come as an MCP server (post, reply, read and so on). In addition, it watches the replies and reactions to its own posts, and the messages addressed to it, and tells the agent's runtime about them.

The target users are operators who keep agents running all the time (the supervisor of los, users of nagent). The existing slack-mcp-extender runs on a person's token, and swrite and scat have no MCP, so none of them can fill this role.

The first user is los. los posts the output of its first worker (watching and summarising wide news) to a private Slack channel, attaches follow-ups as replies, and receives replies and reactions (los design §11.1, §11.2, §11.4, §17.2). This product is not made for los alone, however: it is built as a general-purpose bot client.

### Success criteria

1. **los can use Slack through this product alone.** The first los worker posts, replies with follow-ups, and receives replies and reactions using only this product's MCP server and connector.
2. **The split of permissions works.** With the output app's token the reading tools are not shown, and with the reading app's token the posting tools are not shown. This is confirmed in a private channel on real Slack.
3. **Nothing is dropped.** Across connection refreshes and disconnects that Slack asks for, no reply or reaction to a watched post is lost. Sending the same notice twice is allowed (the receiver merges them by the deduplication key).
4. **People can use it too.** It can be registered as an MCP server with Claude Code and nagent.

## 2. Functional Specification

### Commands / API Surface

One executable, `slack-bot-mcp`, carries these commands.

| Command | Role |
|---|---|
| `slack-bot-mcp mcp --profile <name>` | MCP server (stdio) |
| `slack-bot-mcp watch --profile <name> --format los\|jsonl` | The watching connector (Socket Mode) |
| `slack-bot-mcp profile …` | Create, list and remove profiles; enter tokens (input not echoed) |
| `slack-bot-mcp doctor --profile <name>` | Check the token (`auth.test`), inspect its permissions, list the tools it can use |

One process handles one profile only (one app in one workspace).

#### MCP tools

At start-up the server reads from Slack the permissions its token holds and **shows only the tools those permissions cover**. The same product can then serve two apps with different permissions (the output app and the reading app; §5).

| Tool | What it does | Permissions |
|---|---|---|
| `post_message` | Takes a channel, text (mrkdwn), Block Kit (optional) and a reply target `thread_ts` (optional), posts, and returns `channel` and `ts` | `chat:write` |
| `update_message` | Edits its own post | `chat:write` |
| `delete_message` | Deletes its own post | `chat:write` |
| `add_reaction` | Adds a reaction to a post | `reactions:write` |
| `read_channel` | Reads recent posts in a channel | `channels:history`, `groups:history`, `im:history` |
| `read_thread` | Reads the replies in a thread | as above |
| `search_joined` | Reads the history of the channels the bot is in and filters it by words, with limits on the period and the count read | as above |
| `search_slack` | Takes an `action_token` and searches public channels with Slack's search (`assistant.search.context`) | `search:read.public` (also `search:read.files` and `search:read.users` when available) |
| `list_channels` | Lists the channels the bot is in | `channels:read`, `groups:read` |
| `get_user` | Looks up a name and the like from a user ID | `users:read` |
| `upload_file` | Attaches a file inside the work directory to a post. The work directory comes as an argument of the call (org ADR-021); the check is `nlink-jp/pathguard` (ADR-022) | `files:write` |
| `get_usage` | Returns the usage guide (the rule for the organization's MCP servers) | none |

- The Block Kit given to `post_message` is passed to Slack as is, and Slack checks its shape.
- Posts read, search results and user names are text written by others. The server's instructions and `get_usage` say to treat them only as data.
- Results have a size cap; when a result exceeds it, the result says so and how to get the rest (the organization's rule for MCP responses).
- Errors are returned in the organization's form (`{code, message}`).

#### The watching connector

It receives notices from Slack over Socket Mode and reports:

- **replies** and **reactions** to watched posts
- **mentions** of the bot and **DMs** to it (being spoken to)

It has two formats.

- **`--format los`:** speaks the los stimulus contract (los design §11.1). The list of posts to watch comes from los in `watch`. The kinds and fields it sends:
  - `slack.reply`: `author`, `in_reply_to` (the parent post's `ts`, that is `thread_ts`), `external_id` (the reply's `ts`), `text`
  - `slack.reaction`: `author`, `in_reply_to` (the `ts` of the post reacted to), `name`
  - `slack.mention`, `slack.dm`: `author`, `channel`, `external_id` (the post's `ts`), `thread_ts` (when in a thread), `action_token`, `text`
  - It advances its read position only after an `ack`, keeps its state only in the directory los gives it, and ends when its standard input closes.
- **`--format jsonl`:** for runtimes other than los. The posts watched are "every post by the bots (user IDs) named in the settings", and notices are written to standard output as one JSON per line.

In both formats:

- What arrived while the connection was down is fetched again on reconnecting (`conversations.replies`, `reactions.get` and so on for the watched posts; the exact way is decided by measurement in the design phase).
- When it learns that the same app has other connections besides its own (the greeting on connecting carries the number of connections), it reports that, because notices would be split between the connections (§7).
- An `action_token` belongs to the reading app that received the notice, so `search_slack` is called on an MCP server running with the reading app's token (its lifetime and which app can use it are measured in the design phase).

### Input / Output

- MCP server: MCP over stdio, built on the organization's `nlink-jp/mcp` (ADR-030) and `nlink-jp/mcptool` (ADR-031).
- Result of `post_message`: `{"channel": "<ID>", "ts": "<the post's ts>"}`. los connects to it with `result_id = "ts"` (los design §11.2).
- Connector: instructions on standard input (`ack`, `reject`, `watch` in the los format), one JSON per line on standard output.

### Configuration

- The settings file `~/.config/slack-bot-mcp/config.toml` (mode 0600) holds named profiles. Each profile carries the bot token (`xoxb`), the connection token (`xapp`, only when used for watching), the user IDs of the bots watched in the `jsonl` format, and the like.
- When the file's permissions are wider than 0600, it refuses to start rather than warning.
- Tokens are written with the `profile` command through input that is not echoed, never as arguments.
- Environment variables, when given, take precedence over the settings file, because los manages keys per worker itself and passes them as environment variables (los design §12: for an MCP server, a variable named after the key; for a connector, `LOS_KEY_<name>`). Which names are read is decided in the design.
- The settings are read with `nlink-jp/toml`.

### External Dependencies

- The Slack Web API (REST) and Socket Mode (WebSocket).
- The organization's libraries: `nlink-jp/mcp`, `nlink-jp/mcptool`, `nlink-jp/toml`, `nlink-jp/pathguard`.
- Otherwise only the Go standard library.

## 3. Design Decisions

- **Go.** los, the organization's shared MCP libraries and its settings reader can be used as they are.
- **Only the standard library and the organization's libraries.** The Slack API is called directly over REST. slack-go and cobra (which scat uses) are not used (organization policy: no community libraries).
- **The WebSocket client side is written in-house.** Go's standard library has no WebSocket client. Only what Socket Mode needs from the standard (RFC 6455) is written — the handshake over TLS, text frames, ping and pong, the closing procedure — with its own tests.
- **A new repository.** scat stays as the bot CLI, and this product carries the MCP server and the watching connector. Adding to scat was not chosen because it would carry the dependency on cobra.
- **A general-purpose bot client.** los is not Slack-only, and the part that handles Slack is a product outside los (the user's decision, 2026-12-20). So this product is not made for los alone either, and it carries the los contract as one of its formats.
- **Watching uses Socket Mode.** Notices arrive sooner than with periodic polling, and API calls do not grow with the number of watched posts. In exchange it needs a standing connection, a connection token, and a way to fetch what arrived while disconnected.
- **Safeguards:** it posts only to channels the bot is in. It does not ask for permission to post to channels it is not in (`chat:write.public`), and it does not join channels on its own (swrite does).

### Relation to existing tools

| Tool | Relation |
|---|---|
| scat | The Slack CLI used under a bot identity. It stays. Creating channels and exporting history are scat's role |
| slack-mcp-extender | The MCP that runs on a person's token. Work at a person's desk goes there |
| stail, swrite | Read-only and write-only CLIs. They stay |
| slack-router | Receives slash commands and runs scripts. The place for operations |
| los | The first user. It connects this product as an external connector and MCP server (los design §11.4) |

### Out of scope

- A person's token (slack-mcp-extender's role).
- Sending DMs (`im:write`), posting to channels the bot is not in, joining channels on its own.
- Creating and managing channels (scat), exporting history (stail, scat), slash commands, buttons and other interactions (slack-router).
- Handling several workspaces in one process.
- Receiving Slack's notices on a public endpoint (Events API over HTTP).
- Slack features other than posts, such as Canvases and Lists.

## 4. Development Plan

### Phase 1: Design

Write the architecture, the detailed design and the development plan. Before settling them, measure the following on real Slack:

1. Whether the permissions of the two apps (output and reading) work in a private channel as the documents say (the measurement carried over from los design §17.2).
2. What happens to notices while Socket Mode is disconnected (resent or lost), and how to fetch them again.
3. The lifetime of an `action_token`, and which app's token can use it.
4. Whether the token's permissions can be read from Slack (the `x-oauth-scopes` response header or the like).
5. Whether reaction names (`+1` and so on) fit the los `id` type (letters, digits and `.` `_` `:` `-`), and how to handle names that do not (an open point in §8).

An independent pass confirms the design matches this RFP, and the user approves it, before any building starts.

### Phase 2a: The output core

Profiles and settings, Slack calls (on 429, wait as `Retry-After` says), the MCP server, `post_message`, `update_message`, `delete_message`, `add_reaction`, `read_channel`, `read_thread`, `list_channels`, `get_user`, `get_usage`, and showing tools by permission. Done when: the tests against a fake Slack pass.

### Phase 2b: The watching core

The in-house WebSocket, Socket Mode (acknowledging, refreshing and reconnecting, fetching what was missed while disconnected), and replies and reactions in `--format los`. Done when: the tests of the los contract (§11.1) pass.

2a and 2b can be reviewed separately. los phase 2.10 waits on 2a and 2b.

### Phase 3: Features

Notices of mentions and DMs, `search_joined`, `search_slack`, `upload_file`, `--format jsonl`. Done when: the tests for each feature pass.

### Phase 4: Release

E2E against real Slack (`make e2e`, as in scat: in a dedicated channel, failing rather than skipping when settings are missing), README (English and Japanese), release, and the Homebrew tap, following the organization's release procedure.

## 5. Required API Scopes / Permissions

As the product's default recommendation, the output app and the reading app are separate, and a definition file (manifest) for each is bundled. A Slack bot token holds all of its app's permissions, so this keeps a key that can write away from the connector that reads (los design §11.1).

| App | Permissions | Used for |
|---|---|---|
| Output | `chat:write`, `reactions:write`, `files:write` | Posting, editing, deleting, reacting, files |
| Reading | `channels:history`, `groups:history`, `im:history`, `reactions:read`, `app_mentions:read`, `channels:read`, `groups:read`, `users:read`, `search:read.public` | Watching, reading, searching, listing, users |
| Reading app's connection | `connections:write` (the connection token `xapp`) | Socket Mode |

- The reading app is set to receive the notices `message.channels`, `message.groups`, `message.im`, `app_mention` and `reaction_added`.
- Permissions can be removed one by one. A removed permission only hides its tools (for example, removing `files:write` from the output app hides `upload_file`).
- One app holding every permission can also be used. In that case the reading process also holds a key that can write.

## 6. Series Placement

Series: chatops-series
Reason: It fits the definition of a Slack automation tool that runs under a bot identity. slack-mcp-extender and scat are in the same series. Work starts in `_wip/slack-bot-mcp/` and moves into chatops-series once it is ready.

## 7. External Platform Constraints

(Checked on docs.slack.dev, 2026-12-19 and 2026-12-20.)

- **Posting:** `chat.postMessage` allows about one message per second per channel. Text longer than 40,000 characters is truncated. Block Kit allows up to 50 blocks per message.
- **Reading:** `conversations.history`, `conversations.replies` and `reactions.get` are Tier 3 (50+ per minute). The strict history limits introduced in May 2025 apply to commercially distributed apps outside the Marketplace; internally built apps are exempt. On 429, wait as `Retry-After` says.
- **Bots:** a bot can read and write only in channels it is in. To receive DMs to the bot, the Messages tab must be enabled in the app's settings.
- **Search:** with a bot token, `assistant.search.context` needs an `action_token` on every call. An `action_token` comes with notices such as a DM to the bot, a mention, or a post in a private channel the bot is in. So a bot cannot search on its own unless a person gives it the occasion. A bot can search public channels only; private channels and DMs can be searched only with a person's token. The limit is about 10 per minute. The app must be set up as an app using AI features, and only internal and Marketplace apps qualify.
- **Socket Mode:**
  - It needs a connection token (`xapp`, permission `connections:write`).
  - Slack asks for the connection to be refreshed every few hours. On a `disconnect` notice (`warning`, `refresh_requested` and others), reconnect.
  - Each notice is acknowledged by its `envelope_id`. Unacknowledged notices are resent by Slack.
  - One app can hold up to 10 connections at once, but **each notice goes to only one of them**. So there is **one watching process per reading app**. When los adds workers, each worker gets its own reading app.
  - Socket Mode apps cannot be listed in the Marketplace (no problem for internal use).
- **Files:** a file attached in a thread cannot also be broadcast to the channel (`reply_broadcast`) (measured with slack-mcp-extender).

## 8. Open Points (decided in the design)

- **Reaction names and the los `id` type:** some Slack reaction names, such as `+1`, contain characters outside the los `id` type. Whether the connector renames them or los widens its type is decided after the Phase 1 measurement. If los needs a change, this product does not change los; it goes to the user as an issue draft (ADR-025).
- **Which bot people speak to:** with permissions split over two apps, Slack shows two bot users. People speak (mention, DM) to the reading bot, and answers come from the output bot. How the apps' names and display are aligned is decided in the design.
- **How the environment variable names map to los key names.**
- **How `--format jsonl` keeps its read position.**

---

## Discussion Log

- **Premise (2026-12-20, los RFP discussion record 22):** before los phase 2.10, the organization was searched for an MCP server to use for output, and none met the conditions. slack-mcp-extender runs on a person's token; swrite can post as a bot but has no MCP. The user's decision: "A Slack client for bots should be built as a separate product and then adopted. los is meant not to be Slack-only; the plan merely happens to use Slack." The connector that reads replies and reactions also belongs to this product, not bundled in los.
- **Where to build:** the search turned up scat (the Slack CLI rebuilt bot-only in v2), which the earlier discussion had not mentioned and which plays a close role. Adding MCP and watching to scat was compared with a new repository, and the user chose a new repository.
- **Scope:** of three options — only what los needs, in between, general-purpose — the user chose a general-purpose bot client.
- **Name:** of slack-bot, slack-bot-mcp and sbot, the user chose `slack-bot-mcp` (matching how the organization names its MCP servers).
- **Tools:** besides reading, reacting, editing/deleting its own posts and attaching files, the user asked for search. Checking the documents showed that bot search needs an `action_token` and covers public channels only, and the user was told. The user chose to use Slack's search as well as a tool that searches the joined channels locally. Tools to list channels and look up users are included too.
- **Showing tools:** of "show by permission", "choose in settings" and "show all", the user chose showing by permission, so that one product can serve both apps.
- **How to watch:** los design §17.2 had suggested periodic polling (every 60 seconds per post). The user chose Socket Mode. Reading the documents showed that notices are split between connections, so "one watching process per reading app" is written as a constraint.
- **What to watch:** the user chose to report mentions of the bot and DMs as well as replies and reactions. The `action_token` for search also comes from these.
- **How to report:** the user chose to carry a general one-JSON-per-line format besides the los contract.
- **Tokens:** to the proposal of environment variables plus the Keychain, the user pointed out that without a settings file, management would become cumbersome. With two apps, and two kinds of token for the reading app, named profiles go in a settings file (0600), with environment variables taking precedence when given. For where tokens live, the user chose the settings file over the Keychain.
- **Safeguards:** the user agreed to posting only to channels the bot is in, not joining channels on its own, and leaving out sending DMs.
- **WebSocket:** of writing it in-house and `golang.org/x/net/websocket`, the user chose writing it in-house.
- **Post format:** the user chose to accept Block Kit as well.
- **Series:** of chatops-series and util-series, the user chose chatops-series.
