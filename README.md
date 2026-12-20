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

To keep the agent from an operation, remove its permission from the app. The tools of a removed permission are no longer shown to the agent.

## Save the tokens

```bash
slack-bot-mcp profile add <name>
```

It asks for the bot token and the connection token in turn (what you type is not shown; leave the connection token empty to skip it) and writes `~/.config/slack-bot-mcp/config.toml` with mode 600. `profile list` lists, `profile remove <name>` removes. `profile` rewrites the file, so comments written by hand are not kept.

To choose a default profile, write `default_profile = "<name>"` in the file; otherwise pass `--profile <name>` to the commands.

To pass tokens through environment variables, name them with `--bot-token-env <variable>` and `--app-token-env <variable>`. Fixed names such as `SLACK_BOT_TOKEN` are not read unless named.

## Build

```bash
make build   # dist/slack-bot-mcp
make check   # vet, tests, build
```

## License

MIT
