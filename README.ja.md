# slack-bot-mcp

[English](README.md)

AI エージェントが、自分のボットの身元で Slack を使うための道具です。

- **MCP サーバ**（`slack-bot-mcp mcp`）：投稿・返信・直す・消す・反応を付ける・読む・チャンネルと人を調べる。
- **見張り**（`slack-bot-mcp watch`、開発中）：ボットの投稿への返事と反応、ボットへのメンションと DM を受け取る。

> 開発中です（段 2a：出力の核）。要件は [RFP](docs/ja/slack-bot-mcp-rfp.ja.md)、設計は [アーキテクチャ](docs/ja/architecture.ja.md)・[詳細設計](docs/ja/design.ja.md)・[開発計画](docs/ja/development-plan.ja.md) にあります。

## Slack アプリを用意する

エージェント 1 人につき、Slack アプリを 1 つ作ります。

1. https://api.slack.com/apps を開き、**Create New App** → **From a manifest** を選び、ワークスペースを選びます。
2. [`internal/manifest/slack-app-manifest.json`](internal/manifest/slack-app-manifest.json) の中身を貼り付けます。名前（`display_information.name` と `bot_user.display_name`）は好きに変えてかまいません。
3. **Install to Workspace** で入れます。
4. トークンを 2 つ控えます。
   - **ボットのトークン**（`xoxb-…`）：**OAuth & Permissions** の **Bot User OAuth Token**。
   - **接続用のトークン**（`xapp-…`、見張りに使う）：**Basic Information** → **App-Level Tokens** → **Generate Token and Scopes** で、権限 `connections:write` を付けて作ります。
5. ボットを使うチャンネルに招きます（チャンネルで `/invite @ボットの名前`）。

させたくない操作があれば、その権限をアプリから外してください。外した権限の道具は、エージェントから見えなくなります。

## トークンを保存する

```bash
slack-bot-mcp profile add <名前>
```

ボットのトークンと接続用のトークンを順に尋ねます（入力は画面に出ません。接続用のトークンは空にすれば省けます）。`~/.config/slack-bot-mcp/config.toml` にモード 600 で書きます。`profile list` で一覧、`profile remove <名前>` で削除します。`profile` はファイルを書き直すので、手で書いたコメントは残りません。

既定のプロファイルを決めるときは、ファイルに `default_profile = "<名前>"` を書きます。決めない場合は、コマンドに `--profile <名前>` を付けます。

トークンを環境変数で渡すときは、`--bot-token-env <変数名>`・`--app-token-env <変数名>` で名指します。`SLACK_BOT_TOKEN` のような決まった名前は、名指さない限り読みません。

## ビルド

```bash
make build   # dist/slack-bot-mcp
make check   # vet・試験・ビルド
```

## ライセンス

MIT
