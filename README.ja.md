# slack-bot-mcp

[English](README.md)

AI エージェントが、自分のボットの身元で Slack を使うための道具です。

- **MCP サーバ**（`slack-bot-mcp mcp`）：投稿・返信・直す・消す・反応を付ける・読む・チャンネルと人を調べる。
- **見張り**（`slack-bot-mcp watch`）：ボットの投稿への返事と反応を、los のコネクタとして受け取る。ボットへのメンションと DM、JSON Lines の形は開発中。

> 開発中です（段 2b まで済み：見張りの核）。要件は [RFP](docs/ja/slack-bot-mcp-rfp.ja.md)、設計は [アーキテクチャ](docs/ja/architecture.ja.md)・[詳細設計](docs/ja/design.ja.md)・[開発計画](docs/ja/development-plan.ja.md) にあります。

## Slack アプリを用意する

エージェント 1 人につき、Slack アプリを 1 つ作ります。

1. https://api.slack.com/apps を開き、**Create New App** → **From a manifest** を選び、ワークスペースを選びます。
2. [`internal/manifest/slack-app-manifest.json`](internal/manifest/slack-app-manifest.json) の中身を貼り付けます。名前（`display_information.name` と `bot_user.display_name`）は好きに変えてかまいません。
3. **Install to Workspace** で入れます。
4. トークンを 2 つ控えます。
   - **ボットのトークン**（`xoxb-…`）：**OAuth & Permissions** の **Bot User OAuth Token**。
   - **接続用のトークン**（`xapp-…`、見張りに使う）：**Basic Information** → **App-Level Tokens** → **Generate Token and Scopes** で、権限 `connections:write` を付けて作ります。
5. ボットを使うチャンネルに招きます（チャンネルで `/invite @ボットの名前`）。

させたくない操作があれば、その権限をアプリから外してください。外した権限の道具は、エージェントから見えなくなります。ただし Slack は、今のトークンに権限を足すだけで減らさないので、外した後に次のことが要ります。

1. ボットのトークンを取り消します。**OAuth & Permissions** でトークンを取り消すか、ワークスペースからアプリを外します（Slack の「アプリを管理する」）。**Delete App** は、アプリそのものを消すので使いません。
2. もう一度 **Install to Workspace** で入れます。取り消すとボットはチャンネルから外れるので、招き直します。
3. 新しいボットのトークンを `slack-bot-mcp profile add <名前>` で保存し直します。
4. `slack-bot-mcp doctor` で、外した権限が欠けとして、その道具が見えないものとして示されることを確かめます。

## トークンを保存する

```bash
slack-bot-mcp profile add <名前>
```

ボットのトークンと接続用のトークンを順に尋ねます（入力は画面に出ません。接続用のトークンは空にすれば省けます）。`~/.config/slack-bot-mcp/config.toml` にモード 600 で書きます。`profile list` で一覧、`profile remove <名前>` で削除します。`profile` はファイルを書き直すので、手で書いたコメントは残りません。

既定のプロファイルを決めるときは、ファイルに `default_profile = "<名前>"` を書きます。決めない場合は、コマンドに `--profile <名前>` を付けます。

トークンを環境変数で渡すときは、`--bot-token-env <変数名>`・`--app-token-env <変数名>` で名指します。`SLACK_BOT_TOKEN` のような決まった名前は、名指さない限り読みません。

## 設定を確かめる

```bash
slack-bot-mcp doctor --profile <名前>
```

設定ファイルと各トークンをどこから読んだか、Slack がボットのトークンを受け付けるか（ワークスペースとボットの名前）、同梱のマニフェストの権限のうちトークンに無いものと、そのために見えなくなる道具、エージェントに見える道具を示します。トークンは表示しません。確かめに失敗すると終了コード 1 で終わります。

## MCP サーバとして使う

MCP クライアントに、コマンド `slack-bot-mcp mcp --profile <名前>`（stdio）を登録します。Claude Code では次のとおりです。

```bash
claude mcp add slack-bot -- /path/to/slack-bot-mcp mcp --profile <名前>
```

`mcp` は、始める前にボットのトークンを Slack で確かめます。断られたら、`doctor` を実行するよう標準エラーに書いて終わります。

| 道具 | 権限 | すること |
|---|---|---|
| `post_message` | `chat:write` | ボットのいるチャンネルか DM に投稿する。`thread_ts` でスレッドに返信する。チャンネルに無い投稿を指す `thread_ts` は、投稿する前に断る（Slack はチャンネルにふつうの投稿として出してしまうため）。 |
| `update_message` | `chat:write` | ボット自身の投稿の文を書き換える。 |
| `delete_message` | `chat:write` | ボット自身の投稿を消す。 |
| `add_reaction` | `reactions:write` | 絵文字の名前で反応を付ける。付け済みでも誤りにしない。 |
| `read_channel` | `channels:history`・`groups:history`・`im:history` のどれか | チャンネルの投稿を新しい順に読む。スレッドの返事は含まない。 |
| `read_thread` | 同じ | スレッドを古い順に読む。`message_ts` で長い 1 件を 16,000 文字ずつ読む。 |
| `list_channels` | `channels:read`・`groups:read`・`im:read` のどれか | ボットのいるチャンネルと DM の一覧。 |
| `get_user` | `users:read` | 利用者 ID で人かボットを調べる。 |
| `get_usage` | 不要 | 全体の説明と誤りの表。 |

投稿の文は 4,000 文字で切り（`text_truncated`）、他人が書いたそれ以外の文字列は 300 文字で切り（`truncated_fields`）、結果は 256 KiB までにします（`omitted`）。道具が読む文は他人が書いたものなので、データとして扱うようエージェントに伝えています。

## los のコネクタとして使う

`watch --format los` は los の入力のコネクタです。los が名指した投稿への返事と反応を、los のコネクタの約束（los 設計 §11.1）で送ります。労働者の設定に、ボットが投稿に使う手段を `means` に書いて登録します。

```toml
[[connectors]]
name = "slack-watch"
command = "/path/to/slack-bot-mcp watch --format los --means <手段> --bot-token-env LOS_KEY_<ボットの鍵> --app-token-env LOS_KEY_<接続用の鍵>"
keys = ["<ボットの鍵>", "<接続用の鍵>"]
means = "<手段>"
```

- `--means` は手段の名前です（小文字・数字・`_`・`-`、64 文字まで。既定は `slack`）。種類は `<手段>.reply` と `<手段>.reaction` で、los は、登録でその手段を名指したコネクタからだけ受けます。**`means` を書かないと、los は見張る投稿を知らせてこないので、返事も反応も届きません。**
- トークンは両方要ります。接続用のトークンで Socket Mode の接続を開き、ボットのトークンで、途切れていた間の分を読み直します。見張りは Slack に書きません。
- 状態は los が渡す `LOS_STATE_DIR` に置きます。錠をかけるので、同じディレクトリで 2 つ目の見張りは起動しません。
- 再起動や回線の断の後は、最後に Slack から受け取った時刻の少し前から、見張る投稿を読み直します（7 日前まで）。同じ返事が 2 度届くことがありますが、los が重複の鍵でまとめます。
- **Slack のアプリ 1 つに、見張りは 1 つにしてください。** Slack は 1 つの知らせを、アプリの接続のどれか 1 本にだけ送るので、2 つ目の見張り（同じアプリを使うほかの Socket Mode の道具も）が一部を取ってしまいます。確かめてそうと分かると、見張りは `health` の `split_delivery` を送り、ほかの接続が無くなれば `ok: true` を送ります。
- 標準入力が閉じたら、WebSocket の閉じる手順で接続を閉じて終わります。

## ビルド

```bash
make build   # dist/slack-bot-mcp
make check   # vet・試験・ビルド
```

## ライセンス

MIT
