# slack-bot-mcp

[日本語](README.ja.md)

Slack for an AI agent, as its own bot.

- **MCP server** (`slack-bot-mcp mcp`): post, reply, edit, delete, react, read, and look up channels and people.
- **Watch** (`slack-bot-mcp watch`, in development): receives replies and reactions to the bot's posts, and mentions of and DMs to the bot.

> In development (Phase 2a: the output core). Requirements: [RFP](docs/en/slack-bot-mcp-rfp.md); design: [architecture](docs/en/architecture.md), [detailed design](docs/en/design.md), [development plan](docs/en/development-plan.md).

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

## Use it as an MCP server

Register the command `slack-bot-mcp mcp --profile <name>` (stdio) with the MCP client. For Claude Code:

```bash
claude mcp add slack-bot -- /path/to/slack-bot-mcp mcp --profile <name>
```

`mcp` checks the bot token with Slack before it starts; if Slack refuses it, it ends with a message on standard error that says to run `doctor`.

| Tool | Permission | What it does |
|---|---|---|
| `post_message` | `chat:write` | Post to a channel or a DM the bot is in; `thread_ts` replies in a thread. A `thread_ts` that names no message in the channel is refused before anything is posted (Slack would post it to the channel itself). |
| `update_message` | `chat:write` | Replace the text of the bot's own message. |
| `delete_message` | `chat:write` | Delete the bot's own message. |
| `add_reaction` | `reactions:write` | React with an emoji name; one already there is not an error. |
| `read_channel` | `channels:history`, `groups:history` or `im:history` | A channel's messages, newest first, without thread replies. |
| `read_thread` | the same | A thread, oldest first; `message_ts` reads one long text 16,000 characters at a time. |
| `list_channels` | `channels:read`, `groups:read` or `im:read` | The channels and DMs the bot is in. |
| `get_user` | `users:read` | A person or bot by user ID. |
| `get_usage` | none | The full reference and the error table. |

A message's text is cut at 4,000 characters (`text_truncated`), other strings written by others at 300 (`truncated_fields`), and a result at 256 KiB (`omitted`). What the tools read was written by other people: the server tells the agent to treat it as data.

## Build

```bash
make build   # dist/slack-bot-mcp
make check   # vet, tests, build
```

## License

MIT
