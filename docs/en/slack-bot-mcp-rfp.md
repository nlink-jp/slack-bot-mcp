# RFP: slack-bot-mcp

> Generated: 2026-12-20
> Status: Approved (2026-12-20, revised) (first approved 2026-12-20; revised after the design-phase measurements and approved again the same day; the Phase 2b revision taking sleep out of the gap examples approved the same day)
> Revision (v0.2.0, approved 2026-12-20): `search_joined` also searches thread replies, can narrow by who posted, and has higher bounds cut by time. `list_members` is added to return a channel's members, and `get_user` reads names from `profile` (2026-12-20, at the user's request; measurements M8 and M9).

slack-bot-mcp is a product with which an agent uses Slack under its own bot identity. It has an MCP server and a connector that watches for replies and reactions.

## 1. Problem Statement

Let an agent use Slack under its own bot identity, not under a person's account. The tools it uses come as an MCP server (post, reply, read and so on). In addition, it watches the replies and reactions to its own posts, and the messages addressed to it, and tells the agent's runtime about them.

The target users are operators who keep agents running all the time (the supervisor of los, users of nagent). The existing slack-mcp-extender runs on a person's token, and swrite and scat have no MCP, so none of them can fill this role.

The first user is los. los posts the output of its first worker (watching and summarising wide news) to a private Slack channel, attaches follow-ups as replies, and receives replies and reactions (los design §11.1, §11.2, §11.4, §17.2). This product is not made for los alone, however: it is built as a general-purpose bot client.

### Success criteria

1. **los can use Slack through this product alone.** The first los worker posts, replies with follow-ups, and receives replies and reactions using only this product's MCP server and connector.
2. **Tools follow the token's permissions.** A tool whose permission the token lacks is not shown. This is confirmed with an app whose permissions are reduced, in a private channel on real Slack.
3. **Nothing is dropped.** Across connection refreshes Slack asks for and gaps longer than 6 minutes (a restart, the network going down), no reply or reaction to a watched post, and nothing addressed to the bot, is lost. Sending the same notice twice is allowed (the receiver merges them by the deduplication key).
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

At start-up the server reads from Slack the permissions its token holds (the `X-Oauth-Scopes` response header; measurement M4) and **shows only the tools those permissions cover**. This keeps out of sight tools that would always be refused; it is not a mechanism for restricting use. What can be done is decided by the permissions given to the app (§5).

| Tool | What it does | Permissions |
|---|---|---|
| `post_message` | Takes a channel, text (mrkdwn), Block Kit (optional) and a reply target `thread_ts` (optional), posts, and returns `channel` and `ts` | `chat:write` |
| `update_message` | Edits its own post | `chat:write` |
| `delete_message` | Deletes its own post | `chat:write` |
| `add_reaction` | Adds a reaction to a post | `reactions:write` |
| `read_channel` | Reads recent posts in a channel | `channels:history`, `groups:history`, `im:history` |
| `read_thread` | Reads the replies in a thread | as above |
| `search_joined` | Reads the history and the thread replies of the channels the bot is in (private channels and DMs included) and filters them by words or by who posted, with bounds on the period, the calls, the count read and the time | any of the above, and any of `channels:read`, `groups:read`, `im:read` |
| `search_slack` | Takes an `action_token` and searches public channels with Slack's search (`assistant.search.context`). It does not accept the kinds of channel to search (`channel_types`): given private channels, Slack silently returns public-channel results (measurement M3) | `search:read.public` |
| `list_channels` | Lists the channels the bot is in | `channels:read`, `groups:read`, `im:read` |
| `get_user` | Looks up a name and the like from a user ID | `users:read` |
| `list_members` | Returns a channel's or DM's members with their names (or IDs only), so that when asked "reply to Tanaka's post" the agent can learn that person's ID | any of `channels:read`, `groups:read`, `im:read`, and `users:read` |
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
- **`--format jsonl`:** for runtimes other than los. The posts watched are "every post by this bot itself", and notices are written to standard output as one JSON per line.

In both formats:

- The connector holds both the connection token (`xapp`) and the bot token (`xoxb`). It receives notices with the connection token and uses the bot token to fetch again. The connector's code has no posting path.
- What happened while the connection was down is fetched again on reconnecting. Notices from a gap of up to about 6 minutes arrive through Slack's resends, but those from a longer gap are lost (measurement M2c), so they are read again with the bot token (`conversations.replies` and `reactions.get` for the watched posts, the history of channels and DMs where the bot was spoken to, and so on; the exact way is decided in the design).
- Duplicates of a notice (Slack's resends, overlaps with fetching again) are merged by `event_id` and the post's `ts`. A mention arrives as two notices (`message` and `app_mention`) and is merged into one. The bot's own posts are not reported (measurements M2a, M2b).
- Notices do not necessarily arrive in posting order (measurement M2d). Where order matters, it is decided by `ts`.
- When it learns that the same app has other connections besides its own (`num_connections` in the `hello` greeting on connecting), it reports that, because notices would be split between the connections (§7).
- An `action_token` stops working after about 20 to 30 minutes (measurement M3). It is passed with the notice of being spoken to, and when `search_slack` is refused, the refusal is reported as an expired token.

### Input / Output

- MCP server: MCP over stdio, built on the organization's `nlink-jp/mcp` (ADR-030) and `nlink-jp/mcptool` (ADR-031).
- Result of `post_message`: `{"channel": "<ID>", "ts": "<the post's ts>"}`. los connects to it with `result_id = "ts"` (los design §11.2).
- Connector: instructions on standard input (`ack`, `reject`, `watch` in the los format), one JSON per line on standard output.

### Configuration

- The settings file `~/.config/slack-bot-mcp/config.toml` (mode 0600) holds named profiles. Each profile carries the bot token (`xoxb`), the connection token (`xapp`, only when used for watching), and the like. One profile is one app.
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
- **One app (revised after the design-phase measurements).** The first version split the output and reading apps so that the reading connector would not get a key that can write. But inviting two bots to every channel, having the bot people speak to differ from the bot that answers, and making two apps for every worker are practical burdens (the user's point). "The connector cannot write", which the split protected, is kept by our writing the connector with no posting path. In los, too, a registered connector is inside the trust boundary (los design §11.4).
- **The connector also holds the bot token (option B).** With the connection token alone, the connector could neither read nor write on the keys (measurement M1). But notices from a gap longer than about 6 minutes are lost and can be read again only with the bot token (measurement M2c). Not dropping them was chosen (the user's decision, 2026-12-20).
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

Write the architecture, the detailed design and the development plan. The measurements the design rests on (permissions, Socket Mode notices and gaps, `action_token`, reading a token's permissions, reaction names) were made on real Slack on 2026-12-20 ([measurement record](work/2026-12-20-slack-measurements.md)).

An independent pass confirms the design matches this RFP, and the user approves it, before any building starts.

### Phase 2a: The output core

Profiles and settings, Slack calls (on 429, wait as `Retry-After` says), the MCP server, `post_message`, `update_message`, `delete_message`, `add_reaction`, `read_channel`, `read_thread`, `list_channels`, `get_user`, `get_usage`, and showing tools by permission. Done when: the tests against a fake Slack pass.

### Phase 2b: The watching core

The in-house WebSocket, Socket Mode (acknowledging, refreshing and reconnecting, merging duplicates, reading the watched posts again after a gap), and replies and reactions in `--format los`. Done when: the tests of the los contract (§11.1) pass.

2a and 2b can be reviewed separately. los phase 2.10 waits on 2a and 2b.

### Phase 3: Features

Notices of mentions and DMs (including reading again what a gap missed), `search_joined`, `search_slack`, `upload_file`, `--format jsonl`. Done when: the tests for each feature pass.

### Phase 4: Release

E2E against real Slack (`make e2e`: in a dedicated channel, failing rather than skipping when settings are missing), README (English and Japanese), release, and the Homebrew tap, following the organization's release procedure.

### Phase 5: wider search and telling people apart (v0.2.0)

`search_joined`'s thread replies and narrowing by who posted, `list_members`, and how `get_user` reads names. Done when: the tests and `make e2e` pass and the release procedure is done.

## 5. Required API Scopes / Permissions

There is one app, and its definition file (manifest) is bundled. Each app has a bot token (`xoxb`) and a connection token (`xapp`).

| Token | Permissions | Used for |
|---|---|---|
| Bot (`xoxb`) | `chat:write`, `reactions:write`, `files:write` | Posting, editing, deleting, reacting, files |
| as above | `channels:history`, `groups:history`, `im:history`, `reactions:read`, `app_mentions:read`, `channels:read`, `groups:read`, `im:read`, `users:read`, `search:read.public` | Reading again for the watcher, reading, searching, listing, users |
| Connection (`xapp`) | `connections:write` | Socket Mode |

- The app is set to receive the notices `message.channels`, `message.groups`, `message.im`, `app_mention` and `reaction_added`, and the Messages tab is enabled so that the bot can receive DMs.
- What can be done is decided by the permissions given to the app. To rule out an operation, remove its permission. A removed permission hides its tools (for example, removing `files:write` hides `upload_file`). Which tools may be called is decided by the runtime that uses them (in los, the hands' settings).
- The MCP server gets only the bot token; the watching connector gets both.
- The connection token alone can neither post nor read history (measurement M1).

## 6. Series Placement

Series: chatops-series
Reason: It fits the definition of a Slack automation tool that runs under a bot identity. slack-mcp-extender and scat are in the same series. Work starts in `_wip/slack-bot-mcp/` and moves into chatops-series once it is ready.

## 7. External Platform Constraints

(Checked on docs.slack.dev, 2026-12-19 and 2026-12-20.)

- **Posting:** `chat.postMessage` allows about one message per second per channel. Text longer than 40,000 characters is truncated. Block Kit allows up to 50 blocks per message.
- **Reading:** `conversations.history`, `conversations.replies` and `reactions.get` are Tier 3 (50+ per minute). The strict history limits introduced in May 2025 apply to commercially distributed apps outside the Marketplace; internally built apps are exempt. On 429, wait as `Retry-After` says.
- **Bots:** a bot can read and write only in channels it is in. To receive DMs to the bot, the Messages tab must be enabled in the app's settings.
- **Search:** with a bot token, `assistant.search.context` needs an `action_token` on every call. The documents say an `action_token` comes with notices such as a DM to the bot, a mention, or a post in a private channel the bot is in (measured: it came with mentions and DMs, and not with a reply that did not mention the bot). So a bot cannot search on its own unless a person gives it the occasion. A bot can search public channels only; private channels and DMs can be searched only with a person's token. The limit is about 10 per minute. The documents say the app must be set up as an app using AI features, but it worked without `agent_view` in the measurement. Only internal and Marketplace apps qualify.
- **Socket Mode:** (docs.slack.dev and the measurements of 2026-12-20)
  - It needs a connection token (`xapp`, permission `connections:write`).
  - Slack asks for the connection to be refreshed every few hours (measured: `approximate_connection_time` in the greeting was about 5 hours). On a `disconnect` notice (`warning`, `refresh_requested` and others), reconnect.
  - Each notice is acknowledged by its `envelope_id`. Without an acknowledgement, Slack resends it up to three times, after about 3.5 seconds, 1 minute and 6 minutes, and then stops. A resend keeps the same `event_id` (measurement M2b).
  - A notice from while there is no connection arrives if a connection is open at one of the resends, and is lost otherwise. What happened during a gap longer than about 6 minutes can only be read again with the bot token (measurement M2c).
  - One app can hold up to 10 connections at once, but **each notice goes to only one of them** (measurement M2d). So there is **one watching process per app**. When los adds workers, each worker gets its own app.
  - Notices do not necessarily arrive in posting order (measurement M2d).
  - Socket Mode apps cannot be listed in the Marketplace (no problem for internal use).
- **Search `action_token`:** it came with mentions and DMs, and not with a reply to the bot's post that did not mention the bot. It works for about 20 to 30 minutes after it is received. No `agent_view` was needed (measurement M3).
- **Files:** a file attached in a thread cannot also be broadcast to the channel (`reply_broadcast`) (measured with slack-mcp-extender).

## 8. Open Points (decided in the design)

- **Reaction names and the los `id` type:** some Slack reaction names, such as `+1` and `+1::skin-tone-3`, contain characters outside the los `id` type (measurement M5). How `--format los` passes them is decided in the design. If los needs a change, this product does not change los; it goes to the user as an issue draft (ADR-025).
- **The los rule "separate keys for reading and output":** los design §11.1 says that when the same means also carries output, the connector and the output hand get different keys, and `los doctor` checks that they do not name the same key. With one app, and the connector also holding the bot token, this check is hit. How los handles it is for los to decide, so it goes out as an issue draft, not as a phase of this product's plan (ADR-025).
- **How the environment variable names map to los key names.**
- **How far back to read after a gap:** the watched posts, and the channels and DMs where the bot was spoken to. How `--format jsonl` keeps its read position.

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
- **Revision (2026-12-20, after the design-phase measurements):** while preparing the measurement, the user pointed out that having to invite two bots looked like a practical obstacle. What the split protected was that the reading connector cannot write; two options were laid out: one app with only the connection token for the connector (option C), and one app with the connector also holding the bot token (option B). The user chose one app. The measurements showed that the connection token can neither read nor write, and that notices from a gap longer than about 6 minutes are lost and can be read again only with the bot token. The user chose option B (nothing dropped). Success criteria 2 and 3, the connector and the showing of tools in §2, §3, Phase 1 of §4, §5, §7 and §8 were revised to match ([measurement record](work/2026-12-20-slack-measurements.md)).
- **The search argument:** the measurement showed that naming private channels raises no error and silently returns public-channel results, so `search_slack` does not accept the kinds of channel to search.
- **Revision (2026-12-20, Phase 2b):** "the Mac sleeping" was taken out of the gap examples in success criterion 3. The Mac it runs on is not put to sleep (the premise the user gave in los's RFP phase), yet I had listed it. No check puts the real Mac to sleep.
- **Revision (2026-12-20, v0.2.0):** after the release the user raised two points. (1) "Change the design so thread replies can be searched too": `search_joined` read only channel history and did not search thread replies. Searching replies takes more Slack calls per call, and the user chose to raise the bound (a call may take minutes). nagent waits only 60 seconds for a tool's answer by default, so the bound is set by time as well as by calls (default 50 seconds, up to 600 by argument). (2) "When told 'reply to Tanaka's post', the agent needs to know that person's ID": `get_user` only looked a name up from an ID. `find_user`, which finds an ID from a name, and narrowing `search_joined` by who posted are added (the user chose both).
- **The revision reconsidered (2026-12-20, v0.2.0):** the user pointed out: "Wouldn't a way to get the IDs of a channel's members, and a way to get a profile and display name by ID, be enough?" and "Slack's official MCP mostly works well." The official Slack MCP has a member list (with names, 30 a page, deleted people and bots left out by default) and a tool that looks one person up by ID. Compared with `find_user`, which reads the whole workspace's directory, keeping to the people in channels the bot was invited to passes less personal information to the agent and has none of the hits and misses of matching names. `find_user` is withdrawn, and `list_members` is added after the official tool.
- **The official Slack MCP (2026-12-20):** the user asked whether this product needs building at all, since Slack documents ways to connect external agents as bots. Slack's documentation (Add to Slack, technical considerations) says the official Slack MCP server works only with user tokens (`xoxp-`); an app with only a bot token cannot use it until a person authorizes it. Add to Slack creates and installs a Slack app for each agent; when that app uses the official MCP it writes in the name of the person who authorized it and reads everything that person can read. The official MCP also has nothing that watches for replies, reactions, mentions and DMs and delivers them. Writing in the bot's name, keeping reading to the channels the bot was invited to, and watching for los exist only in this product, so the reason to build it stands. The user's own use of Slack from Claude Code, as themselves, is the official MCP's.
