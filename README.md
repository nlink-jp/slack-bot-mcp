# slack-bot-mcp

[日本語](README.ja.md)

Slack for an AI agent, as its own bot.

- **MCP server** (`slack-bot-mcp mcp`): post, reply, edit, delete, react, read, search, send files, and look up channels and people.
- **Watch** (`slack-bot-mcp watch`): receives replies and reactions to the bot's posts, mentions of the bot and DMs to it, as a los connector or as JSON Lines.

Requirements: [RFP](docs/en/slack-bot-mcp-rfp.md); design: [architecture](docs/en/architecture.md), [detailed design](docs/en/design.md), [development plan](docs/en/development-plan.md).

## Set up a Slack app

Make one Slack app per agent.

1. Open https://api.slack.com/apps, choose **Create New App** → **From a manifest**, and pick the workspace.
2. Paste [`internal/manifest/slack-app-manifest.json`](internal/manifest/slack-app-manifest.json). You may change the name (`display_information.name` and `bot_user.display_name`).
3. **Install to Workspace**.
4. Note the two tokens:
   - **Bot token** (`xoxb-…`): **OAuth & Permissions** → **Bot User OAuth Token**.
   - **Connection token** (`xapp-…`, for the watch): **Basic Information** → **App-Level Tokens** → **Generate Token and Scopes**, with the scope `connections:write`.
5. Invite the bot to the channels it works in (`/invite @bot-name` in the channel).

To keep the agent from an operation, remove its permission from the app. The tools of a removed permission are no longer shown to the agent. Slack only ever adds permissions to an existing token, so after removing one:

1. Revoke the bot token: revoke the tokens on **OAuth & Permissions**, or remove the app from the workspace (Slack's **Manage apps**). Do not use **Delete App**, which deletes the app itself.
2. **Install to Workspace** again. Revoking takes the bot out of its channels: invite it again.
3. Save the new bot token with `slack-bot-mcp profile add <name>`.
4. `slack-bot-mcp doctor` lists the permission as missing and its tools as hidden.

The tools are chosen when `mcp` starts. After adding a permission (and installing the app again), restart the MCP server, or the MCP client that starts it, to have its tools shown. A permission removed while it runs makes its tools fail with `missing_scope`, naming the permission when Slack names it.

## Save the tokens

```bash
slack-bot-mcp profile add <name>
```

It asks for the bot token and the connection token in turn (what you type is not shown; leave the connection token empty to skip it) and writes `~/.config/slack-bot-mcp/config.toml` with mode 600. `profile list` lists, `profile remove <name>` removes. `profile` rewrites the file, so comments written by hand are not kept.

To choose a default profile, write `default_profile = "<name>"` in the file; otherwise pass `--profile <name>` to the commands.

To pass tokens through environment variables, name them with `--bot-token-env <variable>` and `--app-token-env <variable>`. Fixed names such as `SLACK_BOT_TOKEN` are not read unless named.

## Check the setup

```bash
slack-bot-mcp doctor --profile <name>
```

It says where the settings file and each token were read from, whether Slack accepts the bot token (the workspace and the bot's name), which permissions of the bundled manifest the token lacks and which tools they hide, and the tools the agent will see. It never prints a token. It exits with 1 when a check fails.

`doctor --socket` also opens one Socket Mode connection with the connection token and prints how many connections Slack counts for the app; more than one means a watch is running, or a connection closed moments ago. It is not done by default because, while it is open, Slack may hand it some of the app's events (it acknowledges none, so Slack sends them again elsewhere).

## Use it as an MCP server

Register the command `slack-bot-mcp mcp --profile <name>` (stdio) with the MCP client. For Claude Code:

```bash
claude mcp add slack-bot -- /path/to/slack-bot-mcp mcp --profile <name>
```

For nagent, and other clients that read Claude Code's `.mcp.json` format (`~/.config/nagent/mcp.json` or the project's `.mcp.json`):

```json
{
  "mcpServers": {
    "slack-bot": {
      "command": "/path/to/slack-bot-mcp",
      "args": ["mcp", "--profile", "<name>"]
    }
  }
}
```

To pass the bot token through the environment instead, use `"args": ["mcp", "--bot-token-env", "SLACK_BOT_TOKEN"]` with `"env": {"SLACK_BOT_TOKEN": "${SLACK_BOT_TOKEN}"}`. `mcp` needs only the bot token.

`mcp` checks the bot token with Slack before it starts; if Slack refuses it, it ends with a message on standard error that says to run `doctor`.

| Tool | Permission | What it does |
|---|---|---|
| `post_message` | `chat:write` | Post to a channel or a DM the bot is in; `thread_ts` replies in a thread. A `thread_ts` that names no message in the channel is refused before anything is posted (Slack would post it to the channel itself). |
| `update_message` | `chat:write` | Replace the text of the bot's own message. |
| `delete_message` | `chat:write` | Delete the bot's own message. |
| `add_reaction` | `reactions:write` | React with an emoji name; one already there is not an error. |
| `read_channel` | `channels:history`, `groups:history` or `im:history` | A channel's messages, newest first, without thread replies. |
| `read_thread` | the same | A thread, oldest first; `message_ts` reads one long text 16,000 characters at a time. |
| `search_joined` | a `…:history` and a `…:read` permission | Find messages by a text (case ignored), by who posted (`user`), or both, in the channels and DMs the bot is in, over the last 1–30 days (7), newest first. Thread replies are searched too, in threads whose parent is within the range. It stops at 200 calls to Slack, 20,000 messages or `max_seconds` (10–600, 50) and lists the channels and threads it did not read to the end (`incomplete`). At 30 calls a minute, the default 50 seconds reads at most 30 calls. |
| `search_slack` | `search:read.public` | Slack's own search of the workspace, with the `action_token` that came with a mention or DM (the watch gives it). It works for about 20–30 minutes after that message, and finds what that person may see in public channels. |
| `list_channels` | `channels:read`, `groups:read` or `im:read` | The channels and DMs the bot is in. |
| `get_user` | `users:read` | A person or bot by user ID: user name, full name, display name, whether it is a bot, whether the account was deleted, time zone. |
| `list_members` | `channels:read`, `groups:read` or `im:read`, and `users:read` | The members of a channel or DM the bot is in, 30 a page, with their names; deleted people and bots (unless `include_bots`) are left out and counted. `ids_only` returns only IDs. A conversation the bot is not in is refused. |
| `upload_file` | `files:write` | Send a file (at most 50 MiB) from the agent's work directory to a channel, or into a thread. Files in credential locations, in this server's settings and state directories, and links are refused. |
| `get_usage` | none | The full reference and the error table. |

A message's text is cut at 4,000 characters (`text_truncated`), other strings written by others at 300 (`truncated_fields`), and a result at 256 KiB (`omitted`). What the tools read was written by other people: the server tells the agent to treat it as data. Display names are chosen by each person and can be shared or taken: the tools tell the agent to decide who someone is by user ID.

Calls to Slack are spaced for the whole server: reading history and threads at most 40 a minute across all tools, of which `search_joined` uses at most 30 so that the others can still reply while it runs, and looking people up at most 80 a minute. A call that would have to wait past its deadline returns `rate_limited` instead (`search_joined` stops with `time_cap` and returns what it found).

These rates are those of an app created from the manifest in your own workspace. Since 29 May 2025 Slack limits an app installed outside its own organization and not in the Slack Marketplace to 1 history or thread read a minute, of at most 15 messages; slack-bot-mcp is not meant to be used that way.

`upload_file` takes `work_dir`, the absolute path of the agent's working directory (a runtime may name it instead), and `path` inside it. The file goes to Slack's upload host (`files.slack.com`) without the token, and a redirect is not followed.

## Use it with los

los uses both halves: the MCP server as the hand the worker posts through (los design §11.2, §12), and the watch as the input connector that brings replies, reactions, mentions and DMs back (§11.1). Both are outside to los, so each is registered with its command's absolute path and SHA-256:

```bash
shasum -a 256 /path/to/slack-bot-mcp
```

**The SHA-256 changes with every new version** (after `brew upgrade` too): los refuses to start a command whose hash differs, so register the new hash after updating.

The keys go in `keys/<worker>/`; here `slack-bot` holds the bot token and `slack-app` the connection token. los passes a key to an MCP server as its name in upper case with `-` as `_` (`slack-bot` → `SLACK_BOT`), and to a connector as `LOS_KEY_` followed by the same (`LOS_KEY_SLACK_BOT`).

The MCP server and the hands, in `config.toml`:

```toml
[servers.slack]
command = "/path/to/slack-bot-mcp"
args = ["mcp", "--bot-token-env", "SLACK_BOT"]
sha256 = "<SHA-256>"
keys = ["slack-bot"]

[hands.slack-out]
server = "slack"
retention = "keep"
[hands.slack-out.tools]
post_message = { role = "output", target_arg = "channel", text_arg = "text", thread_arg = "thread_ts", result_id = "ts" }
add_reaction = { role = "write", target_arg = "channel" }
read_thread = "read"
read_channel = "read"
search_slack = "read"
```

Only the tools written are usable from the hand. Leave out `update_message`, `delete_message` and `upload_file` unless the worker should have them; each, if written, is `role = "write"` with `target_arg = "channel"`.

The means and the watch, in `workers/<worker>.toml`:

```toml
[means.slack]
output_hand = "slack-out"
capabilities = ["reply"]
supervisor_identities = ["<your Slack user ID>"]
self_identities = ["<the bot's user ID>"]

[[connectors]]
name = "slack-watch"
command = "/path/to/slack-bot-mcp watch --format los --means slack --bot-token-env LOS_KEY_SLACK_BOT --app-token-env LOS_KEY_SLACK_APP"
sha256 = "<SHA-256>"
keys = ["slack-bot", "slack-app"]
means = "slack"
[connectors.kinds."slack.mention"]
fields = { author = { type = "id" }, channel = { type = "id" }, external_id = { type = "id" }, thread_ts = { type = "id" }, action_token = { type = "id" } }
[connectors.kinds."slack.dm"]
fields = { author = { type = "id" }, channel = { type = "id" }, external_id = { type = "id" }, thread_ts = { type = "id" }, action_token = { type = "id" } }
```

- los declares `<means>.reply` and `<means>.reaction` itself for a connector that names the means; `<means>.mention` and `<means>.dm` are declared in the registration, as above. Leave them out to have los refuse mentions and DMs.
- The bot's user ID is shown by `slack-bot-mcp doctor`.

### The watch as a los connector

- The watch speaks the los connector contract (los design §11.1).
- `--means` is the means's name (lowercase letters, digits, `_` and `-`, at most 64; default `slack`). The kinds are `<means>.reply`, `<means>.reaction`, `<means>.mention` and `<means>.dm`; los takes them only from a connector whose registration names that means. **Register it with `means`.** Without it, los never says which posts to watch: no reply or reaction is reported, nothing is read back after a gap, and only mentions and DMs outside threads arrive, as they come.
- A mention or DM carries the `action_token` Slack gave with it, when it did, for `search_slack`. One read back after a gap has none: Slack's history does not keep it. A reply inside a thread the bot watches is reported as a reply, not a mention.
- Both tokens are needed: the connection token opens the Socket Mode connection, and the bot token reads back what a gap missed. The watch never writes to Slack.
- The state is kept in `LOS_STATE_DIR`, which los gives; it is locked, so a second watch on the same directory refuses to start.
- After a restart or a dropped network, the watch reads back from shortly before the last time it heard from Slack, up to 7 days: the watched posts, and the mentions and DMs in the channels and DMs the bot is in. The same message may come twice; los merges it by its dedup key. **A mention inside a thread that began before the gap cannot be read back** (Slack offers no way to find it without reading every old thread).
- **Run one watch per Slack app.** Slack hands each event to only one of an app's connections, so a second watch (or another Socket Mode tool on the same app) takes some of them. When a check confirms this, the watch sends `health` `split_delivery`, and `ok: true` once the other connection is gone.
- It ends when its standard input closes, closing the connection with the WebSocket closing handshake.

## Use it as a JSON Lines watch

`watch --format jsonl` writes one JSON line a notice on standard output, for other tools: replies and reactions to the bot's own posts (those the watch saw, for 7 days after it saw them), mentions and DMs.

```bash
slack-bot-mcp watch --format jsonl --profile <name> [--state-dir <path>]
```

```json
{"type":"mention","channel":"C…","ts":"…","user":"U…","text":"…","action_token":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reply","channel":"C…","ts":"…","thread_ts":"…","user":"U…","text":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reaction","channel":"C…","item_ts":"…","user":"U…","reaction":"+1","dedup_key":"reaction:…","occurred_at":"…"}
{"type":"warning","reason":"split_delivery","num_connections":2,"own_connections":1}
{"type":"warning_cleared","reason":"split_delivery"}
{"type":"gap","from":"…","to":"…","reason":"older_than_7_days"}
```

- `type` is `reply`, `reaction`, `mention`, `dm`, `warning`, `warning_cleared` or `gap`. A line written is delivered; standard input is not read.
- The state (the bot's own posts, the time last heard from Slack) is kept in `--state-dir`, by default `~/Library/Application Support/slack-bot-mcp/state/<profile>` (`env` when the tokens come from environment variables).
- `gap` names a range older than 7 days that was not read back.
- It ends on SIGINT or SIGTERM, closing the connection with the closing handshake.

## Supported systems

macOS (arm64) and Linux (amd64, arm64). There is no Windows build: the lock that keeps a second watch off the same state and `upload_file`'s check after opening a file do not work there.

## Build

```bash
make build   # dist/slack-bot-mcp
make check   # vet, tests, build
make e2e     # against real Slack, about 12 minutes; the environment it needs is in e2e/e2e_test.go
```

## License

MIT
