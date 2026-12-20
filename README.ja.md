# slack-bot-mcp

[English](README.md)

AI エージェントが、自分のボットの身元で Slack を使うための道具です。

- **MCP サーバ**（`slack-bot-mcp mcp`）：投稿・返信・直す・消す・反応を付ける・読む・探す・ファイルを送る・チャンネルと人を調べる。
- **見張り**（`slack-bot-mcp watch`）：ボットの投稿への返事と反応、ボットへの話しかけ（メンション）と DM を、los のコネクタとして、または JSON Lines で受け取る。

要件は [RFP](docs/ja/slack-bot-mcp-rfp.ja.md)、設計は [アーキテクチャ](docs/ja/architecture.ja.md)・[詳細設計](docs/ja/design.ja.md)・[開発計画](docs/ja/development-plan.ja.md) にあります。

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

道具は `mcp` が起動したときに決まります。権限を足したら（アプリを入れ直した後で）、MCP サーバか、それを起動する MCP クライアントを起動し直すと、その道具が見えるようになります。動いている間に外された権限の道具は、`missing_scope` で失敗します（Slack が要る権限を名指したときは、それも示します）。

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

`doctor --socket` は、接続用のトークンで Socket Mode の接続を 1 本開き、Slack がアプリの接続をいくつと数えているかを示します。2 以上なら、見張りが動いているか、閉じて間もない接続があります。既定で行わないのは、開いている間、アプリの知らせの一部がこの接続に届きうるからです（受け取りの返事をしないので、Slack はほかの接続へ送り直します）。

## MCP サーバとして使う

MCP クライアントに、コマンド `slack-bot-mcp mcp --profile <名前>`（stdio）を登録します。Claude Code では次のとおりです。

```bash
claude mcp add slack-bot -- /path/to/slack-bot-mcp mcp --profile <名前>
```

nagent など、Claude Code の `.mcp.json` の形を読むクライアントでは、次のように書きます（nagent は `~/.config/nagent/mcp.json` かプロジェクトの `.mcp.json`）。

```json
{
  "mcpServers": {
    "slack-bot": {
      "command": "/path/to/slack-bot-mcp",
      "args": ["mcp", "--profile", "<名前>"]
    }
  }
}
```

ボットのトークンを環境変数で渡すときは、`"args": ["mcp", "--bot-token-env", "SLACK_BOT_TOKEN"]` と `"env": {"SLACK_BOT_TOKEN": "${SLACK_BOT_TOKEN}"}` にします。`mcp` に要るのはボットのトークンだけです。

`mcp` は、始める前にボットのトークンを Slack で確かめます。断られたら、`doctor` を実行するよう標準エラーに書いて終わります。

| 道具 | 権限 | すること |
|---|---|---|
| `post_message` | `chat:write` | ボットのいるチャンネルか DM に投稿する。`thread_ts` でスレッドに返信する。チャンネルに無い投稿を指す `thread_ts` は、投稿する前に断る（Slack はチャンネルにふつうの投稿として出してしまうため）。 |
| `update_message` | `chat:write` | ボット自身の投稿の文を書き換える。 |
| `delete_message` | `chat:write` | ボット自身の投稿を消す。 |
| `add_reaction` | `reactions:write` | 絵文字の名前で反応を付ける。付け済みでも誤りにしない。 |
| `read_channel` | `channels:history`・`groups:history`・`im:history` のどれか | チャンネルの投稿を新しい順に読む。スレッドの返事は含まない。 |
| `read_thread` | 同じ | スレッドを古い順に読む。`message_ts` で長い 1 件を 16,000 文字ずつ読む。 |
| `search_joined` | `…:history` と `…:read` の権限を 1 つずつ | ボットのいるチャンネルと DM から、文字（大文字小文字は区別しない）か、投稿した人（`user`）か、その両方で投稿を探す。過去 1〜30 日（既定 7 日）、新しい順。親が範囲の中にあるスレッドの返事も探す。Slack の呼び出し 200 回・投稿 20,000 件・`max_seconds`（10〜600、既定 50）で止め、読み終えていないチャンネルとスレッドを示す（`incomplete`）。1 分に 30 回までなので、既定の 50 秒で読めるのは 30 回まで。 |
| `search_slack` | `search:read.public` | 話しかけや DM に付いてきた `action_token`（見張りが渡す）で、Slack 自身の検索をワークスペースにかける。そのメッセージから 20〜30 分ほど使え、その人が見られる公開チャンネルの中を探す。 |
| `list_channels` | `channels:read`・`groups:read`・`im:read` のどれか | ボットのいるチャンネルと DM の一覧。 |
| `get_user` | `users:read` | 利用者 ID で人かボットを調べる。ユーザー名・氏名・表示名・ボットか・削除されたか・時間帯。 |
| `list_members` | `channels:read`・`groups:read`・`im:read` のどれかと `users:read` | ボットのいるチャンネルか DM の参加者を、名前付きで 1 ページ 30 人まで返す。削除された人とボット（`include_bots` のときを除く）は除き、その数を示す。`ids_only` なら ID だけ。ボットのいない会話は断る。 |
| `upload_file` | `files:write` | エージェントの作業ディレクトリのファイル（50 MiB まで）を、チャンネルかスレッドに送る。資格情報の置き場所・このサーバの設定と状態のディレクトリの中のファイルと、リンクは断る。 |
| `get_usage` | 不要 | 全体の説明と誤りの表。 |

投稿の文は 4,000 文字で切り（`text_truncated`）、他人が書いたそれ以外の文字列は 300 文字で切り（`truncated_fields`）、結果は 256 KiB までにします（`omitted`）。道具が読む文は他人が書いたものなので、データとして扱うようエージェントに伝えています。表示名は各人が付けるもので、同じ名前の人がいたり、ほかの人が名乗ったりできます。人は利用者 ID で決めるよう、道具がエージェントに伝えます。

Slack の呼び出しは、サーバ全体で間を空けます。履歴とスレッドを読むのはすべての道具を合わせて 1 分に 40 回までで、そのうち `search_joined` が使うのは 30 回までです（探している間も、ほかの道具で返事を書けるように）。人を調べるのは 1 分に 80 回までです。待ちが呼び出しの期限を越えるときは、待たずに `rate_limited` を返します（`search_joined` は `time_cap` で止め、見つけた分を返します）。

この回数は、マニフェストから自分のワークスペースに作ったアプリのものです。2025 年 5 月 29 日から、自分の組織の外に入れられ Slack Marketplace に載っていないアプリは、履歴とスレッドを読むのが 1 分に 1 回・1 回に 15 件までに絞られています。slack-bot-mcp はその使い方を想定していません。

`upload_file` は、エージェントの作業ディレクトリの絶対パス `work_dir`（ランタイムが名指すこともできます）と、その中の `path` を受けます。ファイルはトークンを付けずに Slack の受け口（`files.slack.com`）へ送り、リダイレクトはたどりません。

## los で使う

los は両方を使います。MCP サーバは、労働者が投稿に使う手（los 設計 §11.2・§12）として、見張りは、返事・反応・話しかけ・DM を持ち帰る入力のコネクタ（§11.1）として使います。どちらも los の外のものなので、コマンドの絶対パスと SHA-256 で登録します。

```bash
shasum -a 256 /path/to/slack-bot-mcp
```

**SHA-256 は版が変わるたびに変わります**（`brew upgrade` の後も）。los はハッシュの違うコマンドを起動しないので、更新したら新しいハッシュを登録し直してください。

鍵は `keys/<労働者>/` に置きます。ここでは `slack-bot` にボットのトークン、`slack-app` に接続用のトークンを置きます。los は鍵を、MCP サーバには名前を大文字にして `-` を `_` にした環境変数（`slack-bot` → `SLACK_BOT`）で、コネクタにはその前に `LOS_KEY_` を付けた環境変数（`LOS_KEY_SLACK_BOT`）で渡します。

MCP サーバと手は `config.toml` に書きます。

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

手から使えるのは、書いた道具だけです。`update_message`・`delete_message`・`upload_file` は、労働者に持たせたいときだけ書きます。書くなら、どれも `role = "write"` と `target_arg = "channel"` です。

手段と見張りは `workers/<労働者>.toml` に書きます。

```toml
[means.slack]
output_hand = "slack-out"
capabilities = ["reply"]
supervisor_identities = ["<あなたの Slack の利用者 ID>"]
self_identities = ["<ボットの利用者 ID>"]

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

- `<手段>.reply` と `<手段>.reaction` は、その手段を名指したコネクタについて los が自分で宣言します。`<手段>.mention` と `<手段>.dm` は、上のように登録で宣言します。書かなければ、los は話しかけと DM を断ります。
- ボットの利用者 ID は `slack-bot-mcp doctor` が表示します。

### los のコネクタとしての見張り

- 見張りは los のコネクタの約束（los 設計 §11.1）で話します。
- `--means` は手段の名前です（小文字・数字・`_`・`-`、64 文字まで。既定は `slack`）。種類は `<手段>.reply`・`<手段>.reaction`・`<手段>.mention`・`<手段>.dm` で、los は、登録でその手段を名指したコネクタからだけ受けます。**`means` を付けて登録してください。** 書かないと、los は見張る投稿を知らせてこないので、返事も反応も届かず、途切れた後の読み直しもしません。届くのは、スレッドの外の話しかけと DM を、そのとき受けた分だけです。
- 話しかけと DM には、Slack が付けてきたときは `action_token` を添えます（`search_slack` に使います）。途切れた後に読み直したものには付きません（Slack の履歴に残らないため）。ボットが見張るスレッドの中の話しかけは、話しかけではなく返事として送ります。
- トークンは両方要ります。接続用のトークンで Socket Mode の接続を開き、ボットのトークンで、途切れていた間の分を読み直します。見張りは Slack に書きません。
- 状態は los が渡す `LOS_STATE_DIR` に置きます。錠をかけるので、同じディレクトリで 2 つ目の見張りは起動しません。
- 再起動や回線の断の後は、最後に Slack から受け取った時刻の少し前から、7 日前までを読み直します。見張る投稿と、ボットのいるチャンネルと DM の話しかけと DM です。同じメッセージが 2 度届くことがありますが、los が重複の鍵でまとめます。**途切れる前に始まったスレッドの中の話しかけは、読み直せません**（古いスレッドをすべて読まずに見つける方法を Slack が用意していないため）。
- **Slack のアプリ 1 つに、見張りは 1 つにしてください。** Slack は 1 つの知らせを、アプリの接続のどれか 1 本にだけ送るので、2 つ目の見張り（同じアプリを使うほかの Socket Mode の道具も）が一部を取ってしまいます。確かめてそうと分かると、見張りは `health` の `split_delivery` を送り、ほかの接続が無くなれば `ok: true` を送ります。
- 標準入力が閉じたら、WebSocket の閉じる手順で接続を閉じて終わります。

## JSON Lines の見張りとして使う

`watch --format jsonl` は、知らせを 1 つにつき JSON を 1 行、標準出力に書きます。ほかの道具から使うための形です。ボット自身の投稿（見張りが見たもの。見てから 7 日の間）への返事と反応、話しかけと DM を送ります。

```bash
slack-bot-mcp watch --format jsonl --profile <名前> [--state-dir <パス>]
```

```json
{"type":"mention","channel":"C…","ts":"…","user":"U…","text":"…","action_token":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reply","channel":"C…","ts":"…","thread_ts":"…","user":"U…","text":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reaction","channel":"C…","item_ts":"…","user":"U…","reaction":"+1","dedup_key":"reaction:…","occurred_at":"…"}
{"type":"warning","reason":"split_delivery","num_connections":2,"own_connections":1}
{"type":"warning_cleared","reason":"split_delivery"}
{"type":"gap","from":"…","to":"…","reason":"older_than_7_days"}
```

- `type` は `reply`・`reaction`・`mention`・`dm`・`warning`・`warning_cleared`・`gap` のどれかです。書いた行は届いたものとみなします。標準入力は読みません。
- 状態（ボット自身の投稿、最後に Slack から受け取った時刻）は `--state-dir` に置きます。既定は `~/Library/Application Support/slack-bot-mcp/state/<プロファイル>` です（トークンを環境変数で渡したときは `env`）。
- `gap` は、読み直さなかった 7 日より前の範囲を示します。
- SIGINT・SIGTERM で、閉じる手順で接続を閉じて終わります。

## 対応する OS

macOS（arm64）と Linux（amd64・arm64）です。Windows 版はありません。同じ状態を使う 2 つ目の見張りを断る錠と、`upload_file` のファイルを開いた後の確かめが、Windows では効かないためです。

## ビルド

```bash
make build   # dist/slack-bot-mcp
make check   # vet・試験・ビルド
make e2e     # 本物の Slack を相手にした試験（約 12 分）。要る環境変数は e2e/e2e_test.go に
```

## ライセンス

MIT
