# 詳細設計：slack-bot-mcp

> Status: Approved（2026-12-20。同日、los の `split_delivery` を受けた改訂と、段 2a の実測を受けた `post_message` の `thread_ts` の確かめと、段 2b でスリープを前提から外した改訂と、接続の TLS を 1.3 だけにした改訂も承認。リリースの前の独立の検証を受けた改訂のうち、`link_disabled` から戻ったときに `health` を 1 分待って戻す決まりと、Windows 版を配らないことも承認）
> 改訂（v0.2.0、2026-12-20 承認。設計の独立の検証 2 回と実測 M10 を受けた直しを含む。実装の独立の検証 2 回を受けた追記も同日承認：`channels` の重なり・読めないチャンネル・一覧の途中で止まったとき・`list_members` の 50 秒が呼び出し全体にかかること・呼び手の期限・誤りの書き方）：`search_joined` がスレッドの返事も探し、投稿した人で絞れ、上限を上げて時間で区切る。チャンネルの参加者を返す `list_members` を足し、`get_user` の名前を `profile` から読む（2026-12-20、利用者の依頼。実測 M8・M9）。
> 改訂（2026-12-31、利用者の依頼と案の承認）：書き込みが届いたかもしれない失敗を `maybe_done` として、`unreachable`・`bad_response` と分ける（§2.3）。v0.2.0 では、投稿が届いた後に接続が切れても `unreachable`（`retryable: true`）が返り、呼び手が出し直して同じ投稿が 3 件重なった（los と本物の Slack での確かめ）。
> 部品と判断の理由：[アーキテクチャ](architecture.ja.md)

部品ごとに、入力・出力・手順・上限・誤りと悪意のある入力の扱い・試験を書く。試験の「答えを決めるもの」は、実装から取らず、RFC・Slack の文書・実測の記録・los の約束から取る。

対応する OS は macOS（arm64）と Linux（amd64・arm64）である。Windows 版は配らない（2026-12-20、利用者の判断）。Windows では、同じ状態のディレクトリの 2 つ目の見張りを断る錠（§4.1）と、`upload_file` の開いた後の確かめ（§3.4）が効かないため（リリースの前の独立の検証の所見）。

## 1. コマンドと設定（config）

### 1.1 コマンド

```
slack-bot-mcp mcp     [--profile <名前>] [--bot-token-env <名前>]
slack-bot-mcp watch   [--profile <名前>] [--bot-token-env <名前>] [--app-token-env <名前>]
                      --format los|jsonl [--means <名前>] [--state-dir <パス>]
slack-bot-mcp profile add <名前> | list | remove <名前>
slack-bot-mcp doctor  [--profile <名前>] [--bot-token-env <名前>] [--app-token-env <名前>] [--socket]
slack-bot-mcp --version
```

- `--version` は版を出して終わる。組織の CONVENTIONS が CLI に求め、`make verify-release` と `brew test` が使う（RFP のコマンドの外だが、組織の決まり）。`doctor` も最初の行に版を出す。
- `--means` は los の形の刺激の種類の頭（既定 `slack`。§6.1）。los の手段の名前の規則 `^[a-z0-9][a-z0-9_-]{0,63}$` に合わせる（los の `internal/data/ids.go`）。合わなければ起動を断る。
- 引数の読み取りは標準ライブラリの `flag`。最初の非フラグの後のフラグも読み直す（ナレッジ「Go の `flag` は最初の非フラグで止まる」）。
- 与えられた文字列のフラグに空の値があれば、どのフラグでも断る（コマンドの入口で一度に当てる。ナレッジ「名指された設定ファイルが無いのは誤り」）。
- 知らないフラグの名前に空白があれば、「フラグと値は別の要素に」と言う（ナレッジ「登録の `args` はシェルを通らない」）。

### 1.2 設定ファイル

```toml
default_profile = "news"          # 省略できる

[profiles.news]
bot_token = "xoxb-…"
app_token = "xapp-…"              # watch に使うときだけ
```

- 探す順：`$XDG_CONFIG_HOME/slack-bot-mcp/config.toml`（`XDG_CONFIG_HOME` があるとき）→ `~/.config/slack-bot-mcp/config.toml` → `~/Library/Application Support/slack-bot-mcp/config.toml`。最初に在ったものだけを読む。
- 読む前に `Lstat` し、ふつうのファイルでなければ断る。権限に `0077` のどれかがあれば断り、`chmod 600` を勧める。
- `nlink-jp/toml` で厳格に読む（知らないキーは名指して誤り）。プロファイルの名前は `[A-Za-z0-9_-]{1,64}`。
- 1 MiB を超えるファイルは断る。

### 1.3 トークンの決め方

トークンごとに（ボット・接続用）、次の順で決める。

1. `--bot-token-env`（`--app-token-env`）で名指された環境変数。名指されたのに無い・空なら、名前を出して誤り。
2. 名指しが無ければ、`--profile`（無ければ `default_profile`）のプロファイル。名指したプロファイルが無ければ誤り。設定ファイルが無く、名指しも無ければ「トークンが無い」。

決まった名前の環境変数（`SLACK_BOT_TOKEN` など）は、名指されない限り読まない。同じ名前を別のボットの道具（組織の slack-router など）が使っていると、明示した `--profile` が黙って別のボットのトークンに置き換わるからである（独立の検証の所見 5）。

- 形の確かめ：ボットは `xoxb-`、接続用は `xapp-` で始まり、表示できる ASCII で 8〜512 文字。違えば、どこから読んだかだけを言い、値は出さない。
- `mcp` はボットのトークンだけ、`watch` は両方を要る。`watch` で片方が無ければ起動しない。

### 1.4 profile

- `add <名前>`：ボットのトークンと接続用のトークンを、画面に出さずに読む（端末の echo を止める。darwin と linux はそれぞれ `syscall` の ioctl。端末でなければ標準入力から 1 行）。接続用は空で飛ばせる。形を確かめてから書く。既にある名前は、上書きしてよいかを尋ねる（端末でなければ断る）。
- `list`：名前と、どちらのトークンがあるか、既定かどうかだけを出す。
- `remove <名前>`。
- 書き込み：`~/.config/slack-bot-mcp/` を 0700 で作り、同じディレクトリの一時ファイルに 0600 で書いて、`fsync` してから名前を変える。モードは明示する（ナレッジ「rename による安全な置換はモードを落とす」）。読むときに別の場所の設定を使っていたら、書くと読む場所が変わることを伝えて断る。

### 1.5 doctor

順に確かめ、それぞれ「良い／悪い と、次にすること」を出す。トークンの値は出さない。最初の行に版を出す。

1. 読んだ設定ファイルのパス（無ければ探したパスの一覧）と権限。トークンをどこから読んだか。
2. `auth.test`（ボット）：ワークスペース、ボットの利用者 ID、ボットの ID。
3. トークンの権限：同梱のマニフェストの権限との差。足りない権限と、それで見えなくなる道具。
4. 見せる道具の一覧（`tools` と同じ判定）。
5. `--socket` のときだけ（RFP §2 の「トークンの確認」の、接続用のトークンの分）：接続用のトークンで `apps.connections.open` を呼び、つないで挨拶を待ち、`num_connections` を出して閉じる。2 以上なら「ほかの接続が数えられています（動いている見張りか、切れて間もない接続）」と出す（`doctor` は 1 回つなぐだけなので、§5.6 のように確かめられない）。知らせが届いても受け取りの返事はしない（Slack が別の接続へ送り直す）。既定で行わないのは、つないでいる間、知らせがこちらに分かれうるからである。
6. 読み直しの限界（アーキテクチャ §5.4）を 1 行で出す。

## 2. slackapi

### 2.1 呼び方

- `POST https://slack.com/api/<メソッド>`。`Authorization: Bearer <トークン>`。引数は `application/x-www-form-urlencoded`。Block Kit を送る `chat.postMessage`・`chat.update` だけ `application/json; charset=utf-8`。
- 土台の URL は差し替えられる（試験のため）。`https` 以外は、試験の組み立てでしか受けない。
- 1 回の要求の期限は 30 秒。応答の本体は 8 MiB まで読み、超えたら `bad_response`（書くメソッドは `maybe_done`。§2.3）。
- メソッドは閉じた一覧（§2.4）から選ぶ。一覧に無いメソッドを呼ぶ道は無い。

### 2.2 回数制限

- 429 のとき、`Retry-After`（秒、整数）だけ待って送り直す。1 回の呼び出しで 3 回まで、待ちの合計は 60 秒まで。超えたら `rate_limited`（`retry_after` を添える）。`Retry-After` が無いか読めなければ 30 秒とみなす。
- 待ちは呼び出しの ctx で切れる。待っている間の状態は、その呼び出しの中だけに置く。
- 見張りの読み直しは、自分で 1 分に 40 回までに抑える（Tier 3 は毎分 50 回以上。§4.5）。
- 429 の `Retry-After` の待ちが、呼び出しの ctx の期限より後に終わるなら、待たずにすぐ `rate_limited` を返す（期限の中で眠って時間を使わないため）。このとき、送り直しを使い切ったのではなく期限のために待たなかったことを、誤りに印として添える。道具の側は、自分の期限なのか呼び手の期限なのかを、自分が持つ 2 つの ctx から決める（`core` の返す誤りの種類からは決めない）。
- `conversations.history`・`conversations.replies` は、どの道具から呼んでも（`read_channel`・`read_thread`・`search_joined`、`post_message`・`upload_file` のスレッドの確かめ）、サーバのプロセスで 1 つの窓に従う。どの 60 秒をとっても 40 回まで（429 の送り直しも 1 回と数える）。呼び出しは、頼んだ順に次の空きの時刻を予約し、その時刻まで待つ（先着順）。待ちが呼び出しの ctx の期限を越えるなら、待たずに予約を返す。`search_joined` が持てるのは、どの 60 秒をとっても 40 回のうち 30 回までで、残りの 10 回はほかの道具に残す（探している間にも、エージェントが返事を書けるように）。`users.info`（`get_user`・`list_members`）も同じ形の窓で、1 分に 80 回まで（Tier 4 は毎分 100 回以上）。`search_joined` 以外の道具は、窓の待ちをしなかったとき `rate_limited` を返す。
- 見張りは別のプロセスで、読み直しに同じメソッドを 1 分に 40 回まで使う。道具と見張りが同時に読めば Slack の制限を越えうる。そのときは上の 429 の決まりで待つ。サーバのプロセスが立ち上げ直されたとき（nagent は答えの遅い道具のプロセスを止めて立ち上げ直す）も、窓は空から始まるが、Slack が数えている分は同じく 429 の決まりで待つ。
- これらの回数は、自分の組織の中に入れたアプリ（社内のアプリ）のものである。自分の組織の外に入れる、Marketplace に載らないアプリは、2025 年 5 月 29 日から `conversations.history`・`conversations.replies` が 1 分に 1 回・1 回 15 件に絞られる（Slack の文書）。この製品は、利用者がマニフェストから自分のワークスペースにアプリを作る使い方だけを前提にする（README に書く）。

### 2.3 応答と誤り

- `ok: true`：本体を返す。見出し `X-Oauth-Scopes` を、カンマで分けて空白を除いた集合として返す。
- `ok: false`：`error` を次の種類に分ける。

| Slack の `error` | 種類 |
|---|---|
| `invalid_auth`・`not_authed`・`account_inactive`・`token_revoked`・`token_expired` | `auth` |
| `missing_scope`（`needed` を添える） | `missing_scope` |
| `channel_not_found`・`not_in_channel` | `not_in_channel`（「ボットがそのチャンネルにいないか、チャンネルが無い」。実測 M1 で区別できない） |
| `ratelimited` | `rate_limited` |
| `invalid_action_token` | `invalid_action_token` |
| `not_allowed_token_type` | `auth`（トークンの種類の取り違え） |
| そのほか | `slack_error`（Slack の名前をそのまま `details.slack_error` に） |

- 本体が JSON でない、`ok` が無い：`bad_response`。つながらない・期限切れ：`unreachable`。
- **書くメソッドで、届いたかもしれない失敗：`maybe_done`。** 呼び手が `unreachable` と同じように出し直すと、同じ投稿が重なるからである。当たるのは、§2.4 で「書く」の印のあるメソッドの、次の失敗である。

| 失敗 | 種類 |
|---|---|
| 接続を得る前の失敗（名前が引けない、接続を断られた、TLS や中継の失敗、その間の期限切れ・取り消し）、回数制限の待ちの間の取り消し | `unreachable`（何も送っていない） |
| 接続を得た後の失敗（答えの前か途中で切れた、期限切れ、取り消し） | `maybe_done` |
| 答えが Web API の形でない（HTTP 5xx の案内のページ、`ok` が無い、8 MiB を超える、リダイレクト） | `maybe_done`。どこまで進んだかを答えが示さない |
| `ok: true` だが、あるはずの値（`channel`・`ts`・ファイルの ID）が無い（道具の側で見る） | `maybe_done`。Slack は行ったと答えている |
| `ok: false` で `internal_error`・`fatal_error` | `maybe_done`。Slack の文書が「誤りの前に、操作の一部が成功していることがある」と書く |
| `ok: false` で `service_unavailable`・`file_update_failed`、`error` が無いか名前の形でない、または上の表で `slack_error` になるものが HTTP 5xx で来た | `maybe_done`。行わなかったと言い切る記述が文書に無い |
| そのほかの `ok: false`（`request_timeout` を含む） | 上の表のまま。Slack は断っている。`request_timeout` は、名前と違い「POST のデータが無いか途中で切れていた」という断りである（同じ文書） |
| 429 | `rate_limited` のまま（行っていない） |

  - Slack の文書は [chat.postMessage](https://docs.slack.dev/reference/methods/chat.postMessage) と [files.completeUploadExternal](https://docs.slack.dev/reference/methods/files.completeUploadExternal) の誤りの表（2026-12-31 に読んだ）。
  - 送り始めたかは、`net/http/httptrace` の `GotConn`（接続を得た）で見分ける。要求の 1 バイト目は、その後にしか出ない。`WroteHeaders` は使わない。書くのは別の流れなので、取り消しのときに、印が付く前に誤りが返り、その後で要求が出ることがある。`GotConn` は、まだ書いていないものも `maybe_done` に数えるが、その逆は起きない。
  - `GetConn`（接続を求めた）で印を戻す。Go が POST を自分で送り直すのは、使い回した接続に 1 バイトも書けなかったときと、HTTP/2 の相手が処理していないと示したとき（`REFUSED_STREAM`、`GOAWAY` より後のストリーム。RFC 9113 §8.7）だけなので、前の試みは届いていない。
  - 読むメソッドと、印の無い `files.getUploadURLExternal` は、これまでのとおりである。

- 誤りの文に URL を入れるときは、問い合わせの部分（`?` から後）を外す。Go の `url.Error` は URL 全文を引用し、`apps.connections.open` の URL には接続の券（`ticket`）が入るからである（ナレッジ「Go の `url.Error` は URL 全文を引用する」）。

### 2.4 メソッドの一覧

| メソッド | 使う部品 | 書く |
|---|---|---|
| `auth.test` | 全部 | |
| `chat.postMessage`・`chat.update`・`chat.delete` | tools | 書く |
| `reactions.add` | tools | 書く |
| `conversations.history`・`conversations.replies` | tools・catchup | |
| `reactions.get` | catchup | |
| `users.conversations` | tools・catchup | |
| `users.info` | tools | |
| `conversations.members` | tools | |
| `assistant.search.context` | tools | |
| `files.getUploadURLExternal`（と、返された URL への本体の送信） | tools | 準備だけ |
| `files.completeUploadExternal` | tools | 書く |
| `apps.connections.open`（接続用のトークン） | socketmode・doctor | |

「準備だけ」は、書く権限を使うが、繰り返しても Slack に何も現れないものである（`files.completeUploadExternal` を呼ばなければ、送ったファイルは捨てられる。Slack の文書）。失敗しても `maybe_done` にしない。`slackapi.Writer` のメソッドは、「準備だけ」と書かない限り「書く」として扱う。後から足したメソッドで書き忘れても、`maybe_done` の側に倒れる。

`watch` に渡す呼び出し口は、「書く」「準備だけ」の印の無いメソッドだけを受ける型にする（`slackapi.Reader`）。書くメソッドは別の型（`slackapi.Writer`）にあり、`watch` のパッケージはそれを読み込まない。これを試験で確かめる（§8.1）。

## 3. tools（MCP の道具）

### 3.1 起動

1. トークンを決める（§1.3）。
2. `auth.test` を呼ぶ。失敗したら、標準エラーに理由と「`slack-bot-mcp doctor` を」と書いて終わる（MCP の握手の前に終わる）。
3. 権限の集合から、登録する道具を決める（§3.2）。
4. `mcptool.New` → 道具ごとに `mcptool.Add` → `serve.Run`。

### 3.2 道具と要る権限

| 道具 | 登録の条件（権限） |
|---|---|
| `post_message`・`update_message`・`delete_message` | `chat:write` |
| `add_reaction` | `reactions:write` |
| `read_channel`・`read_thread` | `channels:history`・`groups:history`・`im:history` のどれか |
| `search_joined` | 上のどれか、かつ `channels:read`・`groups:read`・`im:read` のどれか |
| `search_slack` | `search:read.public` |
| `list_channels` | `channels:read`・`groups:read`・`im:read` のどれか |
| `get_user` | `users:read` |
| `list_members` | `channels:read`・`groups:read`・`im:read` のどれか、かつ `users:read` |
| `upload_file` | `files:write` |
| `get_usage` | いつも |

チャンネルの種類ごとの権限が欠けていれば、その種類の呼び出しは Slack が `missing_scope` で断り、そのまま返す。

### 3.3 応答の大きさ（3 段）

1. **1 件の本文：** 投稿の `text` は 4,000 文字まで。超えたら `text_truncated: true` と `text_length` を付ける。続きは `read_thread` の `message_ts`・`text_offset` で読める（§3.4）。
2. **他人が書いたそのほかの文字列：** 名前・題・ファイル名など、1 段目の外の文字列は、組み立てた後に一律 300 文字までに縮め、縮めた欄の名前を `truncated_fields` に並べる。
3. **天井：** 直列化した結果が 256 KiB を超えたら、投稿の一覧を末尾から削って収め、`omitted` に削った数を書き、`next_cursor` は返さない（削った分の続きの位置を正しく言えないため）。代わりに「`limit` を下げて同じ範囲を読み直す」と書く。削っても収まらなければ `response_too_large`。

### 3.4 道具の詳細

すべての道具の入力は `additionalProperties: false`。

**カーソル：** Slack のカーソルをそのまま渡さない。`base64url(JSON{"t": 道具, "q": 問い合わせ（チャンネル・thread_ts など）, "c": Slack のカーソル})` にして返し、受けたら道具と問い合わせが一致することを確かめる。違えば `invalid_arguments`（「このカーソルは別の問い合わせのもの」）。Slack が空のカーソルを返したら、`next_cursor` を返さない（ナレッジ「カーソルを問い合わせに結び付ける」）。

チャンネルは `^[CGD][A-Z0-9]{2,20}$`、`ts` は `^\d{10}\.\d{6}$`、利用者は `^[UW][A-Z0-9]{2,20}$` で確かめ、違えば `invalid_arguments`。

- **`post_message`** `{channel, text, blocks?, thread_ts?}`
  - `text` は 1〜40,000 文字（Slack は超えた分を黙って切るので、こちらで断る）。`blocks` は JSON の配列で 50 個まで、中身は Slack に任せる。`blocks` があるときの `text` は、通知と読み上げに使われる代わりの文である（説明に書く）。
  - `thread_ts` があるときは、投稿の前に `conversations.replies`（`ts` = `thread_ts`、`limit` = 1）で、その投稿がチャンネルに在ることを確かめる。`thread_not_found` なら何も投稿せず `invalid_arguments`（「`thread_ts` の投稿がこのチャンネルに無い」）。Slack は在らない `thread_ts` を断らず、チャンネルにふつうの投稿として出すからである（実測 [2026-12-20 出力の中核](work/2026-12-20-output-core-measurements.ja.md)）。チャンネルの誤り（`not_in_channel` など）はそのまま返す。
  - 履歴を読む権限（`*:history`）が 1 つも無いとき、または確かめが `missing_scope` になったときは、確かめずに投稿し、答えの `message.thread_ts` で行き先を見る。スレッドに入らなかったら、結果に `"in_thread": false` と「`thread_ts` の投稿が見つからず、チャンネルに投稿された」という `note` を付ける。確かめた後でもスレッドに入らなかったときは（確かめと投稿の間に親が消されたなど）、「スレッドでなくチャンネルに投稿された」という `note` を付ける。
  - 結果 `{"channel", "ts", "thread_ts"?}`。`thread_ts` は実際に入ったスレッドの親の `ts`（返事を指すと親のスレッドに入るので、渡したものと違うことがある。同じ実測）。los は `result_id = "ts"`。
  - `thread_ts` の確かめは読み取りなので、その失敗は `maybe_done` にならない（何も投稿していない）。
  - DM のチャンネル（`D…`）にも書ける。ただし、ボットが入っている DM（人が始めた DM）だけで、新しく DM を始めることはできない（`im:write` を求めない）。
- **`update_message`** `{channel, ts, text, blocks?}` → `{"channel", "ts"}`。他人の投稿は Slack が断る（`cant_update_message` → `slack_error`）。
- **`delete_message`** `{channel, ts}` → `{"deleted": true}`。
- **`add_reaction`** `{channel, ts, name}`
  - `name` は前後の `:` を外し、`^[a-z0-9_+'\-]{1,100}(::skin-tone-[2-6])?$` で確かめる。
  - `already_reacted` は誤りにせず `{"added": false, "already": true}`。
- **`read_channel`** `{channel, limit?, cursor?, oldest?, latest?}`
  - `limit` は 1〜100、既定 20。`oldest`・`latest` は `ts` の形。
  - 結果：`messages`（新しい順）の各要素は `ts`・`user` か `bot_id`・`text`・`thread_ts`・`reply_count`・`reactions`（`name` と `count`）・`files`（`name` だけ）。`next_cursor`。
- **`read_thread`** `{channel, thread_ts, limit?, cursor?, message_ts?, text_offset?}`
  - 既定：スレッドの親と返事（古い順）。形は `read_channel` と同じ。
  - `message_ts` を渡すと、その 1 件の `text` を `text_offset`（既定 0）から 16,000 文字返し、続きがあれば `next_offset` を付ける。チャンネルの投稿も、`thread_ts` に同じ `ts` を渡せば読める。`message_ts` と `limit`・`cursor` は一緒に渡せず、`text_offset` は `message_ts` と一緒のときだけ受ける（`invalid_arguments`）。
- **`search_joined`** `{query?, user?, channels?, days?, limit?, max_seconds?}`
  - `query` は 1〜200 文字。大文字小文字を区別しない部分一致（Unicode の小文字にそろえて比べる）。`user` は投稿した人の ID（`get_user` と同じ形）で、その人の投稿だけにする。`query` と `user` の少なくとも一方が要り（無ければ `invalid_arguments`）、両方あれば両方に当たるものだけ。`user` で絞るときは、`subtype` の無い投稿と `thread_broadcast`・`file_share` だけを残す（入退室・トピックや目的の変更・ピン留めなどの知らせは、`user` を持っていても投稿ではない）。`bot_id` だけを持つ投稿（Webhook・ワークフロー）は `user` では見つからない（説明に書く）。
  - `channels` は 20 個まで。省けば、ボットが入っているチャンネルと DM のうち、一覧の権限（`…:read`）と読む権限（`…:history`）の両方がある種類のものすべて（`users.conversations`。アーカイブされたものは除く）。読む権限だけがある種類は探さず、`note` でその種類を伝える（`channels` で名指せば読める）。Slackbot（`USLACKBOT`）との DM も除く。一覧には出るが、ボットのトークンでは読めない（段 3 の確かめ）。同じチャンネルが `channels` に 2 度あれば、1 度だけ読む。
  - 一覧に出たチャンネルが `not_in_channel`・`missing_scope` で読めないとき（一覧の後にボットが外された、読めない種類）は、飛ばして続け、その数を `note` に書く。読んだチャンネルの数（`scanned`）には入れない。途中のページで読めなくなったときは、それまでに読んだ分の一致を残す。名指したチャンネルが読めないときは誤りとして返す。
  - チャンネルの一覧を読む途中で上限や `rate_limited` に当たったら、どのチャンネルも探さずに `incomplete` を返し、そのことを `note` に書く（`channels_unread` は空なので、`note` が無いと何も探していないことが分からない）。
  - `days` は 1〜30、既定 7。`limit` は 1〜100、既定 20。`max_seconds` は 10〜600、既定 50。
  - **スレッドの返事も探す。** 次の 2 段を、この順に行う。
    1. **チャンネルの段：** チャンネルごとに、履歴（`conversations.history`）を `days` の範囲で最後まで読み、照らす。一致が `limit` 件そろっても、チャンネルの中で止めない（後に読む古い親に、新しい返事がありうるため）。この段が使えるのは、下の上限のそれぞれ半分まで（呼び出しの上限の半分・投稿 10,000 件・`max_seconds` の半分）。当たったら、読み終えていないチャンネルを `channels_unread` に入れて、次の段へ進む（1 つの忙しいチャンネルが、スレッドの分まで使い切らないように）。
    2. **スレッドの段：** 読んだ投稿のうち、親（`thread_ts` が `ts` と同じで、`latest_reply` が `ts` の形のもの）を、`latest_reply` の新しい順（同じなら `channel` の順）に並べる。`latest_reply` が無いか形の違う投稿は、親として扱わない。並べた順にスレッドを `conversations.replies` で読み、返事（`ts` が `thread_ts` と違うもの）だけを照らす。`oldest` は付けない。付けなければ新しい返事から読まれ（付けると古い方から。実測の記録 watch-measurements）、途中で止まっても新しい方が残る。親が範囲の中にあるので、返事もすべて範囲の中にある。ページごとに先頭に返る親は、照らさず、読んだ投稿の数にも入れない。
    3. **早めの終わり：** スレッドを読む前に毎回、上限より先に、一致が `limit` 件そろっていて、新しい方から `limit` 件目の一致の `ts` が次のスレッドの `latest_reply` より新しいかを見る。そうなら、そこで終える（残りのスレッドからは、それより新しい一致は出ないため）。
  - 同じ投稿は 1 度だけ数える。「チャンネルにも送る」返事（`thread_broadcast`）は両方の段に出るので、`(channel, ts)` で重なりを除く。
  - スレッドが `thread_not_found`・`channel_not_found`・`not_in_channel`（読む間にボットがチャンネルから外されたなど）で読めないときだけ、そのスレッドを飛ばして続け、飛ばした数を `note` に書く（読み直しても読めないので、読み残しには入れない）。`rate_limited` は下の「止まったとき」のとおり止め、そのほかの誤りは誤りとして返す。
  - 親が範囲より前にあるスレッドの返事は探さない。ボットのトークンでチャンネルの最近の返事をまとめて取る方法は Slack の検索しか無く、ボットの検索は公開チャンネルだけである（実測 M3）。説明に書き、`days` を広げればその分だけ拾えると添える。
  - **上限：** 1 回の呼び出しで、Slack の呼び出しは 200 回と、§2.2 の窓でこの道具が期限までに持てる数（`30 × ⌈max_seconds ÷ 60⌉`）の小さい方まで。読む投稿は 20,000 件まで、時間は `max_seconds` まで。既定の 50 秒は、nagent が道具の答えを待つ既定の 60 秒に収めるためで、長く待てる呼び手は 600 秒まで延ばせる。既定の 50 秒で読めるのは 30 回（チャンネルの段はその半分の 15 回）までで、それより多く読むには `max_seconds` を延ばす（説明に書く）。
  - **読み残したとき：** 読み終えていないチャンネルかスレッドがあれば、いつも `incomplete: {"reason": "call_cap"|"message_cap"|"time_cap"|"rate_limited", "channels_unread": [...], "channels_unread_total": n, "threads_unread": [{"channel","thread_ts"}, ...], "threads_unread_total": n}` を付ける。`reason` は最初に当たった上限（チャンネルの段の半分の上限を含む）。早めの終わりで終えても、読み残しがあれば付ける。`channels_unread` は 50 件まで。`threads_unread` は読み終えていないスレッド（途中で止まったものを含む）を、`latest_reply` の新しい順に 50 件まで。結果は「読んだ範囲の中の一致」で、範囲全体の新しい `limit` 件とは限らない（説明に書く）。エージェントは、`read_thread` で読むか、チャンネルか期間を絞って探し直せる。
  - **止まったとき：** `rate_limited`（429 の送り直しを使い切った）は、どちらの段で起きても呼び出しをそこで終え、それまでの一致を返す。道具自身の時間の期限で止まったら（Slack への呼び出しの途中、または期限のためにしなかった窓や 429 の待ち）、`time_cap` で止めて一致を返す。チャンネルの段の途中で終わったときの `threads_unread` は、それまでに見つけた親だけである。呼び手の ctx が先に切れたときは、誤りを返す。呼び手の期限が道具自身の期限より先にあり、その期限のために窓や 429 の待ちをしなかったときも、待たなかったのは呼び手の分なので、誤り（`rate_limited`）を返す。
  - 結果：一致した投稿（新しい順。`ts` が同じなら `channel` の順。`channel` を足した `read_channel` の形）。返事かどうかは、`thread_ts` が `ts` と違うことで分かる（返事のある親も `thread_ts` を持つ）。`scanned`（チャンネル数・スレッド数・投稿数）。
- **`search_slack`** `{action_token, query, limit?, cursor?}`
  - `action_token` は 1〜256 文字の `[A-Za-z0-9.]`。`query` は 1〜500 文字。
  - `limit` は 1〜20（省けば Slack の既定の 20）、`cursor` はほかの道具と同じく問い合わせ（`query`）に結び付けて包む。どちらも効くことを実測した（M6：別の問い合わせに渡した `cursor` は黙って 0 件になり、21 は黙って 20 になる）。`action_token` は結び付けに含めない（新しいもので同じ検索を続けられる）。`channel_types` は受けない（実測 M3）。
  - 応答に `page_limit_reached: true` があれば、`next_cursor` を返さず、「これ以上のページは Slack が返さない」と結果に書く（文書）。
  - `invalid_action_token` は `action_token_expired` として返し、「`action_token` は受け取ってから 20〜30 分ほどで使えなくなる。新しい話しかけが要る」と書く。
  - 結果：投稿の一覧（`channel`・`ts`・`user`・`text`（1 段目の上限）・`permalink`）。`channel` か `ts` の形が合わない一致は、結果に入れない。
- **`list_channels`** `{limit?, cursor?}` → `users.conversations`（権限のある種類だけ）。各要素は `id`・`name`・`is_private`・`is_im`・`user`（DM の相手）。`limit` は 1〜200、既定 100。
- **`get_user`** `{user}` → `id`・`name`・`real_name`・`display_name`・`is_bot`・`deleted`・`tz`。名前は `profile` から読む（最上位の `real_name` は、削除された人では空だった。実測 M8）。Slackbot（`USLACKBOT`）は `is_bot: true` にする（Slack は付けない。実測 M8）。
- **`list_members`** `{channel, limit?, cursor?, ids_only?, include_bots?}`
  - `channel` はチャンネルか DM の ID。私用チャンネルと DM でも使える（実測 M9。公式の Slack MCP の同じ道具は DM に使えないとしている）。`limit` は 1〜30、既定 30。`cursor` は、ほかの道具と同じく `channel` に結び付けて包む。
  - ボットが入っていない会話は `not_in_channel` で断る。入っているかは、`search_joined` と同じ `users.conversations` の一覧（一覧の権限がある種類）で決める。ボットのトークンの `conversations.members` は、ボットが入っていない公開チャンネルにも答える（実測 M10）ので、断らなければワークスペース全体の名簿が読めてしまう。一覧の権限が無い種類は、入っているかを確かめられないので断る。`conversations.info` の `is_member` は DM に付かない（実測 M10）ので使わない。
  - `conversations.members`（`limit` のとおり）で ID を読む。ID は `get_user` の形（`[UW]` で始まる英大文字と数字）と照らし、合わないものは入れない。
  - `ids_only` でなければ、1 人ずつ `users.info` で `get_user` と同じ形にする（窓は §2.2）。削除された人は除き、ボット（`is_bot` と Slackbot。ボット自身も一覧に入る。実測 M9）は `include_bots` のときだけ載せる。除いた数を `omitted`（`deleted`・`bots`・形の合わない ID の `malformed`）に書く。`ids_only` のときは、形の合わない ID のほかは何も除かず、ID だけを返す（公式の Slack MCP と同じ）。
  - 1 人の `users.info` が失敗したら（`user_not_found` など）、その人を `{"id", "unresolved": true}` として返して続ける。時間の上限（50 秒）に当たるか `rate_limited` になったら、残りの人も `unresolved` で返し、`note` に書く。50 秒は呼び出しの初めから数え、入っているかの確かめと参加者の読み出しにもかかる（nagent の 60 秒の中で答えるため）。確かめか読み出しの途中で当たったら、誤りを返す（50 秒の上限に当たったと書く。呼び手が去ったときは取り消しと書く）。人を調べる途中の待ちが呼び手の期限のためにされなかったときも、`search_joined` と同じく誤りを返す。`unresolved` の人は、除く対象かが分からないので除かずに返す（ボット自身のこともある）。
  - 結果：`members`、`next_cursor`（Slack が付けたとき）。除いた後のページが空でも、`next_cursor` があれば続きがある（除く前でも空のことがある。実測 M9）。説明に書く。
  - 説明に書く：表示名は各人が付け、同じ名前が何人もありうるし、ほかの人やボットも名乗れる。人は ID で決め、氏名・ユーザー名・ボットかを見比べ、迷えば尋ねる。
- **`upload_file`** `{work_dir, path, channel, thread_ts?, title?, initial_comment?}`
  - `work_dir` は `mcptool/workdir` の `Resolve` で決め、`path` はその中の相対パス。リゾルバは `workdir.New` に、守る場所として設定ファイルを探す 3 つのディレクトリ（§1.2）と、jsonl の形の既定の状態のディレクトリを `pathguard.ServerDir` で渡して作る。
  - ファイルはマシンの外へ出るので、`OutboundPath` で判定する（資格情報の床と守る場所を断る）。外へ出るもの・リンク・ふつうのファイルでないものも断る。Slack の文に仕込まれた指示で、設定ファイル（すべてのプロファイルのトークン）を投稿させる道を塞ぐためである（独立の検証の所見 3）。
  - 開いた後で、開いたファイルが実際にどこにあるかを OS に問い（macOS は F_GETPATH、Linux は `/proc/self/fd`）、そのパスでもう一度判定する：`work_dir` の中にあり、`OutboundPath` を通ること。確かめてから開くまでの間に、途中のフォルダをリンクにすり替えられる隙を塞ぐためである（コミット 8866a08 の自動の確認）。
  - 大きさは 50 MiB まで。`title` は 255 文字まで、`initial_comment` は 4,000 文字まで。
  - `thread_ts` は、`post_message` と同じく、送る前にそのメッセージがあるかを確かめ、無ければ何も送らずに断る（独立の検証の所見。Slack の `files.completeUploadExternal` が無い親をどう扱うかは実測していないので、確かめてから送る）。履歴を読む権限が無いか、確かめが `missing_scope` になったときは、確かめずに送り、「`thread_ts` を確かめられなかった。その投稿が無ければ、ファイルはチャンネルそのものにあるかもしれない」という `note` を付ける（Slack の答えは、ファイルがどこに入ったかを示さないため）。
  - `files.getUploadURLExternal`（`filename`・`length`）→ 返された URL へ本体を送る → `files.completeUploadExternal`（`files`・`channel_id`・`thread_ts`・`initial_comment`）。`maybe_done` になりうるのは最後の段だけである。その前の失敗では、チャンネルに何も現れない。
  - 返された URL は `https` で、ホストが `files.slack.com` のときだけ送る。その送信にはトークンを付けない（文書では認可の見出しは要らない）。リダイレクトはたどらない（ナレッジ「資格情報がリダイレクトを追ってよいのは、要求を開始したドメインの内側だけ」）。
  - 結果 `{"file_id", "channel", "ts"?}`。スレッドに添えたファイルはチャンネルへの同時投稿にできない（RFP §7）ので、その引数は持たない。
- **`get_usage`** `{}` → 使い方の説明（道具ごとの目的、誤りの表、応答の上限、読んだ文は他人が書いたデータであること）。

### 3.5 道具の誤り

`mcptool.NewError` で返す。コードの一覧：`invalid_arguments`・`missing_argument`（mcptool）・`auth`・`missing_scope`・`not_in_channel`・`rate_limited`（`retryable: true`）・`action_token_expired`・`slack_error`・`unreachable`（`retryable: true`）・`bad_response`・`maybe_done`・`response_too_large`・`file_too_large`・`work_dir_required` などの `workdir` のコード。`get_usage` の表は、この一覧をソースから読む試験で押さえる（ナレッジ「説明書の誤りの表は、コードの定数をソースから読む試験で押さえる」）。

`maybe_done` には `retryable` を付けない。文は、何が起きたかに続けて「行われたかもしれない。チャンネルかスレッドを読んで確かめ、行われていないときだけ出し直す」と書く（英語）。Slack が名前を付けて答えたときは `details.slack_error` に添える。コードの名前は、los の設定 `unsure_codes = ["maybe_done"]` が使う約束なので変えない。書く道具が `unreachable`・`bad_response`・`rate_limited` を返したときは、何も書かれていない。

## 4. watch

### 4.1 起動

1. トークンを決める（両方）。状態のディレクトリを決める：`--format los` では `LOS_STATE_DIR`（無ければ誤り）。jsonl では `--state-dir`、無ければ `~/Library/Application Support/slack-bot-mcp/state/<プロファイルの名前>/`（0700。トークンを環境変数で名指したときは `env`）。
   `--means` は los の形だけ、`--state-dir` は jsonl の形だけが受け、`LOS_STATE_DIR` と `--state-dir` は絶対パスでなければ断る。
2. 同じ状態のディレクトリを使う別の `watch` を断る：`state.lock` を `flock` で取る。取れなければ終わる。
3. `auth.test`（ボット）でボットの利用者 ID（`U…`）とボットの ID（`B…`）を得る。断られたら、標準エラーに書いて終わる（los の形でも `health` は出さない。los は止まったコネクタを起こし直し、1 時間動かなければ監督者に知らせる。los 設計 §11.1）。
4. 状態を読む（§4.7）。
5. 送り届けの列の残りを送り始める（los の形）。
6. 接続を始める（§5）。つながったら読み直しを始める（§4.5）。
7. los の形：標準入力を読む（§6.1）。最初の `watch` が届くまでは、返事と反応になりうる知らせ（ボット以外の人の、スレッドの中の投稿と反応）をメモリに置く（1,000 件まで。超えたら古いものから捨てて、標準エラーに 1 回だけ残す）。スレッドの外のメンションと DM は待たずに送る。スレッドの中のメンションと DM も置く（その親が見張る投稿なら、返事として送るため）。最初の `watch` の後で、親が見張る投稿でなければメンションか DM として送る。置いた知らせにも Slack に受け取りを返すが、そのとき `uncovered_since` を、置いた知らせの時刻との早い方にする（§4.5）。こうすると、置いた分・捨てた分・その間に落ちた分は、どれも読み直しの範囲に入る。最初の `watch` が届いたら、置いたものを分け直し、読み直しを始める。最初の `watch` が届くまでは、読み直しが終わっても `uncovered_since` を空にしない。los は、登録に `means` が無いと `watch` を送らない（los 設計 §11.1）。そのときは返事と反応は知らせず、届くのはスレッドの外のメンションと DM を生で受けた分だけで、読み直しも始まらない（README に書き、`means` を付けて登録するよう求める）。

### 4.2 知らせの分け方（events）

`events_api` の中の `event` を、上から順に当てる。

1. `event_id` を、直近 10,000 件の集合と比べ、在れば捨てる（受け取りの返事はする）。
2. `message`：
   - `user` がボットの利用者 ID、または `bot_id` がボットの ID なら、ボット自身の投稿：jsonl の形では見張る投稿の記録に足し（§4.4）、知らせない。この判定を `subtype` より先に行う（ボット自身の投稿に `subtype` は付いていなかった。実測 M2a の記録の生のフレームで確かめた）。
   - `subtype` が在れば捨てる（`message_changed`・`message_deleted`・`channel_join`・`bot_message` など。ただし `file_share` と `thread_broadcast` は人の投稿として続ける）。
   - `thread_ts` があり、`(channel, thread_ts)` が見張る投稿なら → **返事**。
   - `channel_type` が `im` なら → **DM**。
   - 本文に `<@ボットの利用者 ID>` があれば → **メンション**。
   - それ以外は捨てる。
3. `app_mention`：→ **メンション**。
4. `reaction_added`：`item.type` が `message`、`(item.channel, item.ts)` が見張る投稿、`user` がボットでないなら → **反応**。そうでなければ捨てる。
5. そのほかの種類は捨てる。

メンションは `message` と `app_mention` の 2 つで届く（実測 M2a）。`(channel, ts)` で直近 10,000 件を覚え、先に届いた方を知らせ、2 つ目は捨てる。`action_token` はどちらにも付いていた（実測 M3）ので、先の方の値を使う。

見張る投稿の返事に `<@ボット>` が含まれていても、**返事**として 1 つだけ知らせる。

### 4.3 知らせの中身

| 知らせ | 中身 |
|---|---|
| 返事 | `channel`・`ts`・`thread_ts`・`user`・`text` |
| 反応 | `channel`・`item_ts`・`user`・`reaction`（Slack の名前） |
| メンション | `channel`・`ts`・`thread_ts`（スレッドの中なら）・`user`・`text`・`action_token`（在れば） |
| DM | 同上 |

`text` は Slack の `text` をそのまま使う（Block Kit の中身は使わない）。重複の鍵：返事・メンション・DM は `msg:<channel>:<ts>`、反応は `reaction:<channel>:<item_ts>:<user>:<reaction>`。生の知らせと読み直しで、同じ出来事は同じ鍵になる。

### 4.4 見張る投稿

- los の形：los の `watch` の `outputs` の `target`（チャンネル）と `external_id`（`ts`）の組。`watch` が届くたびに一覧を置き換える。`target` か `external_id` が形に合わなければ、その要素を捨てて標準エラーに残す。一覧は 2,000 件まで（超えたら `ts` の新しい方から 2,000 件を使い、残りの数を標準エラーに残す）。2,000 件は、読み直しの時間から決めた（§4.5 の上限）。
- jsonl の形：ボット自身の投稿（§4.2 の 2 と、§4.5 の 2 で見つけたもの）を `(channel, ts, 見た時刻)` で記録し、7 日を過ぎたものと、2,000 件を超えた古いものを外す。
- 一覧は `watched.json` に残す（§4.7）。`watch` が届いたら、残した一覧と比べ、新しく入った投稿だけを 1 回読み直す（§4.5 の 3）。起き直したときは残した一覧と比べるので、全部を読み直しはしない。`watched.json` が無い（初めて動く）ときは、全部が新しい。

### 4.5 読み直し（catchup）

**生きていた証拠と、拾えていない範囲：**

- 最後に生きていた時刻は、接続から**フレームを受け取った**とき（知らせ・pong・挨拶のどれでも）の壁の時計の時刻である。タイマーでは進めない。回線が黙って切れた後、死に気づくまでの間は、プロセスはまだ接続が生きていると思っているが、死んだ接続からフレームは届かないので、時刻は切れる前のまま残る（独立の検証の所見 1）。
- 拾えていない範囲の始まり（`uncovered_since`）を、最後に生きていた時刻とは別に残す（§4.7 の `coverage.json`）。
  - 接続が死んだと分かったとき、またはプロセスが起きたとき：`uncovered_since` が空なら、最後に生きていた時刻を入れる。空でなければ（前の読み直しが終わっていない）、そのまま。
  - 送り届けの列が一杯で、知らせに受け取りを返さなかったとき（§6.1）：`uncovered_since` を、その知らせの時刻との早い方にする。
  - 読み直しが最後まで終わり、その間ずっと接続が生きていて、その間に受け取りを返さなかった知らせが無く、§5.6 の疑いも確定も無く、（los の形では）最初の `watch` が届いていたときだけ、`uncovered_since` を空にする。`disconnect` による切り替えは、新しい接続が生きてから古いものを閉じるので、途切れとは数えない。
  - こちらから Close を送った後に古い接続に届いた知らせには、受け取りを返せない（RFC 6455 §5.5.1）。それらは受け取りを返さなかった知らせとして数え、`uncovered_since` をその時刻との早い方にする（Slack は別の接続へ送り直す）。
- 読み直しの範囲は `[uncovered_since − 120 秒, 今]`。ただし 7 日より前は読まない。`uncovered_since` が 7 日より前なら、読めなかったことを伝える（los の形は標準エラー、jsonl の形は `gap` の行）。
- `uncovered_since` が無く、最後に生きていた時刻も無い（初めて動く）ときは、見張る投稿の読み直し（下の 1）だけを、投稿ごとに `oldest` をその投稿の `ts` にして行う。

**手順：**

1. 見張る投稿ごと（`ts` の新しい順）：`conversations.replies(channel, ts, oldest=始まり)` を最後のページまで読み、ボット自身でない返事を知らせる。`reactions.get(channel, timestamp=ts, full=true)` を読み、`(名前, 人)` の組のうち、ボットでなく、既に知らせた組の集合に無いものを知らせて集合に足す。jsonl の形では、読んだスレッドの中のボット自身の投稿も見張る投稿の記録に足す。
2. メンションと DM：`users.conversations`（権限のある種類）で、ボットが入っているチャンネルと DM を得る。Slackbot（`USLACKBOT`）との DM は飛ばす。一覧には出るが、ボットのトークンでは読めない（`channel_not_found`。段 3 の確かめ）。それぞれ `conversations.history(oldest=始まり)` を最後のページまで読み、DM の投稿はボット自身でなければ DM として、チャンネルの投稿は `<@ボット>` を含めばメンションとして知らせる。親の投稿の `latest_reply` が始まりより後なら、`conversations.replies` でそのスレッドを読み、`<@ボット>` を含む返事をメンションとして知らせる（見張る投稿のスレッドは 1 で読んだので飛ばす）。jsonl の形では、ここで見つけたボット自身の投稿も見張る投稿の記録に足し、それについて 1 を行う（見張りが止まっている間に MCP サーバが出した投稿への返事と反応を拾うため。独立の検証の所見 10）。
3. 1 件の読み直し（見張る投稿が増えたとき）：その投稿について 1 だけを、`oldest` を投稿の `ts` にして行う。

**上限と時間：** 読み直しの Slack の呼び出しは、1 分に 40 回までに自分で抑える（Tier 3 は毎分 50 回以上）。1 回の読み直しに件数の上限は置かず、範囲を読み終えるまで続ける（上限で止めると、止めた先が次の読み直しにも入らないか、同じ所で止まり続けるため）。ページも最後まで読む（`conversations.history` は新しい順に返すので、ページで切ると範囲の古い側が抜ける）。かかる時間は、見張る投稿が N 件・チャンネルと DM が M 個なら、1 ページで足りるとき `(2N + M) ÷ 40` 分で、ページが増えればその分だけ延びる。N = 2,000 で 100 分ほど、ふつうの数十件なら数分。読み直しは生の知らせと並んで動き、同じ `events` の重複のまとめを通る。

**起こし直し：** 読み直しは、接続がつながったとき、最初の `watch` が届いたとき、見張る投稿が増えたとき（1 件の読み直し）に始める。加えて、接続が生きたままでも、読み直しが失敗で止まったとき（`rate_limited`・`unreachable`・`bad_response`）と、`uncovered_since` が空でないのに読み直しが動いていないときは、1 分から倍にして 10 分までの間隔で起こし直す（ただし §5.6 の疑いか確定の間は起こし直さない。分かれている間に読んでも、ほかの接続が取る分は続くため。解けたら読み直す）。次の接続を待たない（切り替えは数時間ごとなので、その間ずっと範囲が読まれないままになるため）。

**読み直しの知らせと送り届けの列：** 読み直しで見つけた知らせは、列に空きができるまで待ってから列に足す（Slack の受け取りとは関係しないので、待っても失われない）。反応の組は、列に足した後に、知らせた組の集合に足す。

**知らせた反応の集合：** 投稿ごとに 1,000 組まで。見張る一覧から外れた投稿の集合は捨てる。

### 4.6 書かないこと

`watch` のパッケージが使う呼び出し口は `slackapi.Reader` だけである（§2.4）。

### 4.7 状態のファイル

状態のディレクトリに置くもの（どれも 0600。書くときは一時ファイルに書いて `fsync` して名前を変える。ただし `queue.jsonl` だけは、1 件ずつ末尾に足して `fsync` する。256 MiB までを 1 件ごとに書き直すのは重いため。先頭から消すときは、ほかと同じく書き直す。足すのに失敗したら、足した分を切り戻す。最後の行に改行が無ければ、足している途中で止まったものなので、読めなければその行を捨て、読めても捨てなくても、ファイルを改行で終わるよう書き直す（次に足す行がつながらないように）。書き直しか切り戻しに失敗したら、次に足す前にファイル全体を書き直す。その知らせはまだ Slack に受け取りを返していないので、Slack が送り直すか、読み直しで拾う）：

| ファイル | 中身 | 上限 |
|---|---|---|
| `alive.json` | 最後にフレームを受け取った時刻（壁の時計、RFC 3339）。フレームを受け取ったときに書く（30 秒に 1 回まで） | 小 |
| `coverage.json` | 拾えていない範囲の始まり `uncovered_since`（空なら、拾えている）。§4.5 | 小 |
| `watched.json` | 最後に受けた見張る一覧（los の形）。§4.4 | 2,000 件 |
| `queue.jsonl` | los の形の送り届けの列（§6.1）。1 行に 1 件 | 10,000 件・256 MiB |
| `reactions.json` | 投稿ごとの、知らせた反応の組 | 投稿 2,000・組 1,000 |
| `own_posts.json` | jsonl の形のボット自身の投稿 | 2,000 件・7 日 |
| `seq.json` | los の形で最後に付けた `seq`（§6.1）。列に足す前に書くので、同じ `seq` を 2 度付けない | 小 |
| `state.lock` | 二重起動を防ぐ | |

列の 1 件の大きさは、最も大きいとき約 240 KiB である（`text` 16 KiB と、本文の全体 160 KB 以下の base64。§6.1）。256 MiB は、その大きさの知らせを 1,000 件以上置ける。ふつうの知らせは 1 KiB ほどなので、件数の上限が先に効く（ナレッジ「記録ファイルの上限は、中身が持てる量から決め、書く形のまま測る」）。

読めないファイル・形の違うファイルは、名前に `.broken-<時刻>` を足して脇に置き、標準エラーに残して空から始める（脇に置いたものは 3 つまで残す）。足りない分は読み直しで拾う。

## 5. socketmode と wsclient

### 5.1 つなぐ

1. `apps.connections.open`（接続用のトークン）で `wss://…` の URL を得る。URL は `wss` で、ホストが `slack.com` か `*.slack.com` でなければ断る（試験の組み立てを除く）。
2. TCP（期限 15 秒）→ TLS（`crypto/tls`、サーバ名を確かめる、TLS 1.3 だけ。Slack の接続先 `wss-primary`・`wss-backup`・`slack.com` は 3 つとも 1.3 を話す（段 2b で確かめた））→ 握手：`GET <パス>?<問い合わせ>`、`Host`、`Upgrade: websocket`、`Connection: Upgrade`、`Sec-WebSocket-Key`（16 バイトの乱数の base64）、`Sec-WebSocket-Version: 13`。応答は `101` で、`Upgrade`・`Connection` を確かめ、`Sec-WebSocket-Accept` が `base64(SHA-1(鍵 + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))` と一致することを確かめる。拡張・副プロトコルは申し出ず、応答に在れば断る。
3. 挨拶 `hello` を 15 秒待つ。`num_connections` を §5.6 の判定に渡す。

### 5.2 フレーム（RFC 6455 §5）

- 読む：FIN・op コード・マスクの印（サーバからはマスク無しでなければ断る）・長さ（7 ビット・16 ビット・64 ビット。64 ビットの最上位が 1 なら断る）。予約ビットが立っていれば断る。
- op：文字（1）・続き（0）・閉じる（8）・ping（9）・pong（10）。バイナリ（2）は断る。制御フレームは 125 バイトまでで、断片にならない。
- 断片：文字の最初のフレームから続きのフレームでつなぐ。1 つのメッセージは 1 MiB まで（超えたら閉じる手順 1009 で閉じ、つなぎ直す）。つないだ後に UTF-8 を確かめる（違えば 1007）。
- 書く：書き手のゴルーチン 1 本が、上限 64 件の列から書く。すべてマスクする（鍵は送るたびに `crypto/rand` の 4 バイト）。書き込みの期限は 10 秒。列が一杯なら、その接続を死んだとみなしてつなぎ直す（受け取りの返事を捨てると Slack が送り直すので、捨てるより閉じる）。
- ping を受けたら、同じ中身の pong を返す。
- 閉じる手順（RFC 6455 §5.5.1・§7.1）：
  - サーバから Close を受けたら、まだ送っていなければ同じ状態コードの Close を返し、TCP を閉じる。その接続は終わりとして、つなぎ直す（§5.5）。
  - こちらから閉じるとき（標準入力が閉じた・信号・切り替えで古い接続を閉じる）は、Close（1000）を送り、サーバの Close を 5 秒まで待ってから TCP を閉じる。待つ間に届いた知らせも処理する。
  - Close の中身が 1 バイトだけ、状態コードが規格で使えない値、理由が UTF-8 でないときは、1002 で閉じる。

### 5.3 生きているかの確かめ

- 30 秒ごとに ping を送る。15 秒以内に pong も、ほかのフレームも届かなければ死んだとみなす。何も届かないまま 60 秒たっても死んだとみなす。
- 死んだら TCP を閉じてつなぎ直す。回線が黙って切れたときは、次の ping から 15 秒で死んだと分かる（アーキテクチャ §5.3）。

### 5.4 Socket Mode の約束

- `events_api`：中身を `events` に渡し、`sink` が受け取ったら `{"envelope_id": "<id>"}` を返す。
- `disconnect`：`reason` が `refresh_requested`・`warning`・`too_many_websockets` 以外を含めて、新しい接続を開いてから古いものを閉じる（古い接続にその間に届いた知らせも処理する）。`link_disabled` は、Socket Mode が無効にされたので、つなぎ直さずに `health`（`auth`）を出し、10 分ごとに確かめる（開けなかったときも、§5.5 の間隔でなく 10 分待つ）。接続は切れたものとして扱い、無効の間の分は読み直す（§4.5）。`health` が `ok: true` に戻るのは、新しい接続が 1 分生きてからにする（Slack が開かせてすぐまた無効にしたとき、行ったり来たりさせないため）。その 1 分の間に接続が切れたときも、無効のときと同じく 10 分待ってから開き直す。
- `slash_commands`・`interactive`：受け取りの返事だけをして捨てる（マニフェストで受けていないので、本来は来ない）。
- 知らないもの：捨てて記録する。

### 5.5 つなぎ直し

- 間隔は 1 秒から倍にして 5 分まで、±20% のゆらぎ。1 分以上つながっていたら間隔を戻す。
- `apps.connections.open` の誤り：`auth` なら `health`（`auth`）、429 なら `Retry-After` を守り `health`（`rate_limited`）、つながらなければ `health`（`unreachable`）。
- つながったら、読み直しを始める（§4.5）。

### 5.6 知らせが分かれていることの判定（split_delivery）

同じアプリの別の接続（ほかの見張り）があると、知らせはどれか 1 本にだけ届き（実測 M2d）、こちらの刺激が欠ける。los は `split_delivery` を受けるとすぐに監督者に知らせるので、原因を確かに名指せるときだけ送る（los 設計 §11.1。「エラーを正確に把握できない通知は害悪」という利用者の判断）。

- **自分の接続の数：** このプロセスが開いている接続（切り替えの間は 2）に、閉じる手順を終えずに失った接続のうち、失ってから T 分たっていないものを足す。Slack は、死んだ接続をしばらく数え続けうるからである（回線が黙って切れた後など）。T は 10 分とする。段 2b の実測 M7 で、Slack は 10 分答えなかった接続をもう数えていなかった（記録 `work/2026-12-20-watch-checks`）。
- **余り：** `hello` の `num_connections` から自分の接続の数を引いたもの。
- **疑い：** 余りが 1 以上なら、まだ送らない。`uncovered_since` を、前に余りが 0 だった `hello` の時刻との早い方にする（ほかの接続が取った知らせは、その時刻より後のものだから）。5 分後に確かめの接続を開く。
- **確かめの接続：** `disconnect` の切り替えと同じく、新しい接続を開いて `hello` を受け、古い接続を閉じる。読み直しの空にする条件の「途切れ」には数えない。
- **確定：** 確かめの接続（または、その間に開いた接続）の `hello` でも余りが 1 以上なら、知らせが分かれていると決める。los の形は `health`（`split_delivery`）、jsonl の形は `warning` の行を送る。確定の間は 10 分ごとに確かめの接続を開く。
- **解消：** 余りが 0 の `hello` を受けたら、疑いと確定を解く。確定していたら、los の形は §6.1 の規則で `ok: true`、jsonl の形は `warning_cleared` の行を送る。読み直し（§4.5）が、分かれていた間の範囲を読む。
- **限界：** 5 分より短く分かれていた間に、ほかの接続が取った知らせは、余りの見えた `hello` があれば読み直しで拾うが、`health` は送らない。どの `hello` の間にも入らなかった短い分かれ（たとえば `doctor --socket`）は気づけない。

## 6. sink

### 6.1 los の形

**送る（標準出力、1 行に 1 つ）：**

```json
{"type":"stimulus","seq":42,"kind":"slack.reply","dedup_key":"msg:C…:1797…","occurred_at":"2026-12-20T05:27:05Z",
 "fields":{"author":"U…","in_reply_to":"1797742515.905879","external_id":"1797744425.241149"},"text":"…"}
```

| 種類 | `fields` | `text` |
|---|---|---|
| `<手段>.reply` | `author`・`in_reply_to`（親の `ts`）・`external_id`（返事の `ts`） | 本文 |
| `<手段>.reaction` | `author`・`in_reply_to`（投稿の `ts`）・`name`（言い換えた名前） | 無し |
| `<手段>.mention`・`<手段>.dm` | `author`・`channel`・`external_id`・`thread_ts`（在れば）・`action_token`（在れば） | 本文 |

- `<手段>` は `--means`（既定 `slack`）。los は、種類の頭が登録の `means` と一致する返事と反応だけを返り道として受ける（los 設計 §11.1）ので、監督者が手段に付けた名前を `--means` で渡す。1 人の労働者が 2 つの Slack の手段を持つときも、これで分けられる。
- `occurred_at`：返事・メンション・DM は `ts` から（UTC）。反応は、生の知らせなら `event_ts` から、読み直しなら省く。
- `text` が 16 KiB を超えたら、16 KiB に切り（UTF-8 の境で）、全文を `original`（base64）に入れる。Slack の本文は 40,000 文字まで（RFP §7）、UTF-8 で 160 KB 以下なので、全文がいつも入る（los の上限 1 MiB の内側）。
- 反応の名前の言い換え：`+1` → `thumbsup`（`::skin-tone-N` は残す）。そのあと、`[A-Za-z0-9._:-]` に無いバイトを `.` と 16 進 2 桁に置き換える。128 文字を超えたら送らず、標準エラーに残す。
- `seq` は 1 から増やし、状態に残す。`seq.json` があるのに読めないときは、それまでに付けた番号を越えるよう、今の時刻のミリ秒から続け、その値をすぐ `seq.json` に書く（何も送らずに止まっても、次の起動で戻らないように）。

**送り届けの列：** 知らせは `queue.jsonl` に足してから、Slack に受け取りを返す。列の先頭から 1 件ずつ送り、`ack`・`reject` を待つ。`ack` か `reject`（理由を標準エラーに残す）を受けたら列から消す。起き直したら列の先頭から送る（同じ `seq` で）。列が 10,000 件か 256 MiB に達したら、新しい知らせを列に足さず、Slack に受け取りも返さない。Slack が送り直す。それも尽きた分を次の読み直しで拾えるよう、`uncovered_since` をその知らせの時刻まで戻す（§4.5）。

**受ける（標準入力）：** 1 行 8 MiB まで。超えた行は改行まで読み捨て、標準エラーに残して読み続ける（終えると、los が起こし直すたびに同じ行が来て繰り返すため。ナレッジ「上限つきの行の読み取り」の、読み続ける側）。`watch` の一覧の 1 件は 100 バイトほどなので、8 MiB は 8 万件ほどにあたり、§4.4 の 2,000 件に十分届く。厳格に読み、知らない `type` や形の違う行は標準エラーに残して捨てる。`ack`・`reject` の `seq` が列の先頭と違えば捨てる。標準入力が閉じたら、接続を閉じる手順（1000）で閉じ、状態を書いて終わる。

**health：** 状態が変わったときだけ送る。`{"type":"health","ok":false,"reason":"auth|unreachable|rate_limited|bad_response|split_delivery"}`、直ったら `{"type":"health","ok":true}`（`ok: true` は los 設計 §11.1 の約束にある）。いま当てはまる不調を集合で持ち、新しい不調が加わるたびにその理由で `ok: false` を送り、集合が空になったときだけ `ok: true` を送る。`split_delivery` は §5.6 で確定したときだけ送る。

### 6.2 jsonl の形

1 行に 1 つ。`type` は `reply`・`reaction`・`mention`・`dm`・`warning`・`warning_cleared`・`gap`。

```json
{"type":"reply","channel":"C…","ts":"…","thread_ts":"…","user":"U…","text":"…","dedup_key":"msg:C…:…","occurred_at":"…"}
{"type":"reaction","channel":"C…","item_ts":"…","user":"U…","reaction":"+1","dedup_key":"reaction:…"}
{"type":"gap","from":"<時刻>","to":"<時刻>","reason":"older_than_7_days"}
{"type":"warning","reason":"split_delivery","num_connections":3,"own_connections":1}
{"type":"warning_cleared","reason":"split_delivery"}
```

書いたら届けたとみなす。標準入力は読まない。SIGINT・SIGTERM で閉じる手順を送り、状態を書いて終わる。

## 7. 悪意のある入力

| 入ってくるもの | 扱い |
|---|---|
| Slack の投稿・名前・ファイル名 | データとしてだけ渡す。道具の説明と `get_usage` に書く。大きさは §3.3・§6.1 で切る |
| 表示名 | 各人が自分で付け、同じ名前が何人もありうるし、ほかの人やボットも名乗れる。`list_members`・`get_user` の説明に「人は ID で決め、名前だけで決めない。氏名・ユーザー名・ボットかを見比べ、迷えば尋ねる」と書く |
| WebSocket のフレーム | 長さ・op・予約ビット・マスク・UTF-8・メッセージの上限を確かめる（§5.2） |
| Socket Mode の JSON | 1 MiB までを厳格でなく読む（Slack は項目を足すので、知らない項目は無視する）。要る項目の型が違えば、その知らせを捨てて記録する |
| `apps.connections.open` の URL | `wss` と Slack のホストだけ |
| los の標準入力 | §6.1 |
| モデルが渡す道具の引数 | §3.4 の形で確かめ、`upload_file` のパスは `pathguard` |
| 設定ファイル | §1.2 |

## 8. 試験

### 8.1 試験と答えを決めるもの

| 部品 | 試験 | 答えを決めるもの |
|---|---|---|
| config | 探す順、権限 0644 の拒否、知らないキー、名指した env の欠け、空の値、形の違うトークン、HOME と XDG_CONFIG_HOME の差し替え | 本書 §1、ナレッジ |
| profile | 書いたファイルが 0600、既存の上書きの確認、端末でない入力 | 本書 §1.4 |
| slackapi | 偽の Slack（`httptest`）で、429 の待ちと回数、誤りの分け方、本体の上限、権限の見出しの読み方 | 本書 §2、Slack の文書、実測 M1・M4 |
| slackapi・tools（`maybe_done`） | 偽の Slack が、要求を受け取ってから切る、答えの途中で切る、答えずに期限が切れる、接続を断る、TLS の途中で切る、5xx・JSON でない答え・大きすぎる答え・リダイレクト、`internal_error` などの名前を返す。HTTP/1.1 と HTTP/2 の両方。使い回した接続に書けず、つなぎ直しも断られたときは `unreachable`。書くメソッドの全部（ソースから読む）と読むメソッドで分かれること。どの道具も、届いたかもしれないときに `retryable` を付けず、要求を 2 度出さないこと。`thread_ts` の確かめとファイルの準備の失敗は `maybe_done` にならないこと | 本書 §2.3・§2.4、Slack の文書、2026-12-31 の再現 |
| slackapi | `watch` のパッケージが `slackapi.Writer` を読み込んでいないこと（`go list -deps` で確かめる） | アーキテクチャ §5.1 |
| tools | 権限の組み合わせごとの道具の一覧、引数の形、応答の 3 段の上限、カーソルが別の問い合わせで断られること、誤りのコードと `get_usage` の表の一致、`tooltest.ProbeMatrix`・`SchemaContract` | 本書 §3、mcptool |
| tools（search_joined・list_members・get_user・窓） | `search_joined`：スレッドの返事が見つかること、範囲より前の親のスレッドを読まないこと、返事を `oldest` なしで新しい方から読むこと、`latest_reply` の順と早めの終わり（終えたときに、読まなかったスレッドにそれより新しい一致が無いこと。呼び出しの上限にちょうど当たるときも早めの終わりが先）、チャンネルの中で `limit` で止まらないこと、`thread_broadcast` を 1 度だけ数えること、`ts` が同じときの並び、`user` の絞り込みと `query` との組み合わせ、知らせ（入退室・トピックの変更・ピン留め）を除くこと、`bot_id` だけの投稿が `user` で出ないこと、`query` も `user` も無ければ断ること、`max_seconds` の範囲と既定、チャンネルの段が上限の半分で次の段へ進み、その後スレッドの段を終えても `incomplete` が付くこと、早めの終わりでも読み残しがあれば `incomplete` が付くこと、スレッドの段で上限に当たること、決めた 3 つの誤りだけを飛ばして `note` に数えること、そのほかの誤りが誤りになること、どちらの段の `rate_limited` も呼び出しを終えること、`time_cap` で一致を返すこと、呼び手の ctx が切れたら誤りになること、`threads_unread`・`channels_unread` の並びと 50 件の上限と `_total`、`scanned` の 3 つの数。窓（偽の時計）：41 回目が待つこと、先着順であること、`search_joined` が 31 回目で待ち、そのあいだにほかの道具が残りの 10 回を使えること、`read_channel`・`read_thread`・`post_message` のスレッドの確かめも同じ窓を使うこと、期限を越える窓の待ちと 429 の待ちをしないこと（`search_joined` では `time_cap`、ほかの道具では `rate_limited`）、`users.info` の 1 分 80 回の窓を `get_user` と `list_members` が分け合うこと。`list_members`：ボットが入っていない会話を `not_in_channel` で断ること、一覧の権限の無い種類を断ること、除く人と `include_bots`・`ids_only`、ID の形の確かめと `malformed`、1 人の失敗を `unresolved` にすること、時間の上限と `rate_limited` で残りを `unresolved` にして `note` を付けること、`unresolved` を除かないこと、除いた後の空のページと `next_cursor`。`get_user`：名前を `profile` から読むこと、`deleted`、Slackbot を `is_bot` にすること。`get_usage` と道具の説明が、スレッドの返事と窓について新しい決まりを述べること | 本書 §2.2・§3.4、実測 M3・M8・M9・M10、実測の記録 watch-measurements、Slack の文書（Tier・社内のアプリ） |
| tools（upload_file） | 設定ファイルのディレクトリ・状態のディレクトリ・資格情報の床の中のファイルを断る、`files.slack.com` 以外の URL とリダイレクトを断る、本体の送信にトークンが付かない | 本書 §3.4、pathguard |
| wsclient | 握手の `Sec-WebSocket-Accept`（RFC 6455 §1.3 の例：`dGhlIHNhbXBsZSBub25jZQ==` → `s3pPLMBiTxaQ9kYGzzhZRbK+xOo=`）、フレームの例（§5.7 の "Hello" の単一・マスク・断片・ping）、64 ビット長、予約ビット、上限、UTF-8 | RFC 6455 |
| wsclient | 書き手の列が一杯になる相手（読まないサーバ）でゴルーチンが増えないこと | ナレッジ |
| socketmode | 偽の Socket Mode のサーバ（試験の中の WebSocket のサーバ）で、挨拶、受け取りの返事の時（列に書いた後）、`disconnect` の切り替え（切り替えの間の `num_connections: 2` を分かれと取らない）、知らせの分かれ（§5.6：1 回の余りでは送らない・確かめの接続で確定して `split_delivery`・閉じ終えずに失った接続を T の間は自分の数に入れる・余り 0 で `ok: true` と読み直し・ほかの不調があるうちは `ok: true` を送らない）、pong の無い相手、閉じる手順（サーバから・こちらから）、つなぎ直しの間隔（偽の時計） | Slack の文書、RFC 6455 §5.5.1・§7.1、実測 M2 |
| socketmode・catchup | **生きたまま接続が死ぬ：** 偽のサーバが接続を黙って捨て（読まず、書かず）、偽の壁の時計を 10 分進める（回線が黙って切れていた間）。`alive.json` が捨てる前の時刻のまま、読み直しの始まりがそれより前になり、その間に偽の Slack に置いた返事が届くこと | 本書 §4.5、RFP 成功の基準 3 |
| catchup | 読み直しの途中で切れたとき・列が一杯で受け取りを返さなかったとき・最初の `watch` の前に置いた知らせがあるときに、`uncovered_since` が空にならず、次の読み直しがその範囲を含むこと。接続が生きたまま読み直しが失敗したら、間隔をおいて起こし直すこと。列が一杯の間、読み直しが待ち、反応の組を集合に足さないこと。`disconnect` の切り替えでは空にする条件が崩れないこと | 本書 §4.5 |
| events | 実測 M2a のフレームの形（ID を偽物に置き換えたもの）を入力に、分け方、ボット自身の除外、メンションの 2 重、`event_id` の重複、返事にメンションが含まれる場合 | 実測 M2a・M2b |
| catchup | 偽の Slack で、範囲の始まり、見張る投稿の返事と反応、反応の組の差分、チャンネルと DM、スレッドの中のメンション、1 分に 40 回の速さ（偽の時計）、7 日の境、初めて動くとき、jsonl の形で止まっている間のボット自身の投稿 | 本書 §4.5 |
| sink（los） | 偽のスーパーバイザで、`stimulus` の形が los 設計 §11.1 のとおりか、`ack` まで列に残る、起き直しで同じ `seq`、`reject`、標準入力が閉じたら終わる、長すぎる行、反応の名前の言い換え（`+1`・`+1::skin-tone-3`・`.` を含む名前・長い名前）、`--means` の頭、8 MiB を超える行を読み捨てて続ける | los 設計 §11.1・§2.1、実測 M5 |
| sink（jsonl） | 行の形、`gap`・`warning` | 本書 §6.2 |
| state | 壊れたファイルを脇に置いて続ける、上限、二重起動の拒否、モード 0600 | 本書 §4.7 |

試験の入力に、実在のワークスペース・チャンネル・利用者の ID と、トークンは入れない。

### 8.2 本物の Slack を相手にした試験（`make e2e`）

- 専用の私用チャンネルで行う。要る環境変数（チャンネル `SLACK_BOT_MCP_E2E_CHANNEL`、人の利用者トークン `SLACK_BOT_MCP_E2E_USER_TOKEN`、ボットのトークンと接続用のトークン `SLACK_BOT_MCP_E2E_BOT_TOKEN`・`SLACK_BOT_MCP_E2E_APP_TOKEN`、またはそれを持つプロファイル `SLACK_BOT_MCP_E2E_PROFILE`）が足りなければ、飛ばさずに失敗にする。人のトークン（利用者の権限 `chat:write`・`reactions:write`・`im:write`）は、e2e の中で返事・反応・話しかけ・DM を付けて消すためだけに使う。動かすのは `dist/slack-bot-mcp`（`mcp` と `watch --format jsonl`）。
- 道具：投稿・直す・消す・反応・読む・ファイル・チャンネルの一覧・人。人のトークンで付けたスレッドの返事を `search_joined` が見つけ、`user` で人の投稿だけに絞れること。`list_members` が、試験用のチャンネルと、人とボットの DM の両方で、参加者として人を名前付きで返すこと。
- 見張り：返事・反応・メンション・DM が届く。
- **切断の試験：** 見張りを止め、人のトークンで返事と反応を付け、止めてから 8 分たってから見張りを起こす（Slack の最後の送り直しの約 6 分を過ぎ、読み直しでしか届かないようにする。M2c-2）。返事と反応が、読み直しで届くこと（成功の基準 3。実測 M2c の再現）。
- 罠の固定：`channel_types=private_channel` を渡しても誤りにならず、ボットの検索が私用チャンネルを見つけないこと、👍 が `+1` で届くこと。`action_token` が返事に付かないことは固定しない（見張りは返事に付けないので、製品の出力では見えない。見るには 2 本目の Socket Mode の接続が要り、知らせを取り合うため。実測 M3 の記録のみ）。直っていたら「直った。記録を更新せよ」とログに出して通す。悪くなっていたら落とす（ナレッジ「黙って無視する上流」）。
