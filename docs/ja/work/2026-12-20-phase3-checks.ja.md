# 段 3：本物の Slack での実測と確かめ（2026-12-20）

開発計画の段 3 の、本物の Slack を相手にした実測と確かめの記録である。ワークスペース・チャンネル・利用者の ID、`ts`、`action_token` の値は書かない（道具は長さと件数だけを印字した）。

## 環境と道具

- 段 2a・2b と同じ試験用のアプリとプロファイル（`dev`）。
- `work/measure/search_test.go`（ビルドタグ `measure`）：Socket Mode でつなぎ、ボットへの話しかけか DM に付いてくる `action_token` を待つ。届いたら、その値を印字せずに `assistant.search.context` を 7 秒以上の間を空けて呼び、件数・`next_cursor` の有無・`page_limit_reached`・本文の最長の文字数・`warnings` だけを印字する。
- 話しかけは、利用者が試験用の私用チャンネルで手で書いた。

## 1. 実測 M6：`assistant.search.context` の `limit` と `cursor`

`action_token` は、話しかけ 1 回で `message` と `app_mention` の両方に付いてきた（どちらも 60 文字。M3 と同じ）。

| 呼び方 | 件数 | `next_cursor` | 備考 |
|---|---|---|---|
| 1 つ目の問い合わせ、`limit` なし | 0 | なし | 当たりの無い語 |
| 2 つ目の問い合わせ、`limit` なし | 20 | あり | 文書の既定の 20 |
| `limit=2` | 2 | あり | |
| `limit=2` と 1 ページ目の `cursor` | 2 | あり | 1 ページ目と重なる投稿は 0 件 |
| 別の問い合わせに 1 ページ目の `cursor` | 0 | なし | **誤りにならず、黙って 0 件** |
| `limit=1` | 1 | あり | |
| `limit=20` | 20 | あり | |
| `limit=21` | 20 | あり | **黙って 20 に下げる** |
| `limit=0` | 1 | あり | 黙って 1 として扱う |
| `limit=x` | — | — | `invalid_arguments` |
| `cursor` にでたらめな値 | — | — | `invalid_cursor` |
| 知らない引数 | 20 | あり | **黙って無視する** |

- `page_limit_reached` は一度も出なかった。`warnings` は空だった。本文の最長は 610 文字。
- `action_token` は、届いてから 1 分 17 秒後も使えた（M3 の 20〜30 分と矛盾しない）。

## 2. 設計への入力

- `limit` は効く。1〜20 を宣言し（文書のとおり）、範囲の外は呼ぶ前に断る（Slack は 21 を黙って 20 に、0 を 1 にする）。省けば Slack の既定の 20。
- `cursor` は効き、ページは重ならない。ただし別の問い合わせに渡すと黙って 0 件になるので、ほかの道具と同じく、問い合わせに結び付けて包んだ `cursor` だけを受ける（§3.3）。
- 知らない引数は黙って無視されるので、道具の側で断る（`additionalProperties: false`。`channel_types` を受けないのと同じ理由）。
- `page_limit_reached` は観測できなかった。文書のとおり、出たら `next_cursor` を返さずに書き添える。

## 3. 話しかけと DM が届く

偽のスーパーバイザ `work/fakesup`（ビルドタグ `measure`）で `dist/slack-bot-mcp watch --format los` を動かした。届いた刺激を印字し、`action_token` は値の代わりに長さを印字する（値は作業ディレクトリの権限 600 のファイルにだけ残し、次の 4 で使う）。利用者が、私用チャンネルの親の投稿としてボットへの話しかけを 1 つ、ボットへの DM を 1 つ書いた。

```
18:40:22 stimulus {"type":"stimulus","seq":1,"kind":"slack.mention",...,"fields":{"action_token":"<60 characters>","author":"<id>","channel":"<id>","external_id":"<ts>"},"text":"<@<id>> 呼びだし"}
18:40:36 stimulus {"type":"stimulus","seq":2,"kind":"slack.dm",...,"fields":{"action_token":"<60 characters>","author":"<id>","channel":"<id>","external_id":"<ts>"},"text":"テストDM２"}
```

- 話しかけは Slack から `message` と `app_mention` の 2 つで届くが、刺激は 1 つだった（重複の鍵 `msg:<チャンネル>:<ts>` でまとまる）。
- どちらにも `action_token` が付いた。

## 4. 新しい道具を本物の Slack で呼ぶ

`work/fakesup -tools` は `dist/slack-bot-mcp mcp` を起動し、MCP のクライアントとして道具を呼び、形と件数だけを印字する。

| 道具 | 結果 |
|---|---|
| `search_slack`（3 の DM の `action_token`、語 `slack-bot-mcp`） | 誤りなく 0 件（公開チャンネルに当たりが無い） |
| `search_slack`（同じ `action_token`、語 `slack`、`limit` 5） | 5 件、5 件ともに `https://` の `permalink`、本文の最長 594 文字 |
| `search_joined`（語 `slack-bot-mcp`、7 日） | 2 件、3 つの会話の 12 件を読んだ、`incomplete` なし |
| `upload_file`（作業ディレクトリの小さな文のファイルを、親の投稿のスレッドへ） | `file_id` あり、`channel` は親のもの、`ts` あり |

- `upload_file` の送り先の URL は `https` の `files.slack.com` だった（それ以外なら道具が断る）。
- 守る場所（設定ファイル）を名指して断られることの確かめは、本物の設定ファイルを名指すと、守りが効かなかったときにトークンが Slack に出るので、ここでは行わない。仮のディレクトリを使った単体の試験で確かめる。

## 5. 止まっている間の DM と話しかけを読み直す（終わりの条件）

見張りを 18:41:44 に止め（標準入力を閉じた）、その間に利用者が DM を 1 つと、私用チャンネルの親の投稿としての話しかけを 1 つ書いた。18:42:48 に再起動した。

```
18:42:49 stderr: socketmode: connected; Slack counts 1 connections for the app, 1 of them this watch's
18:42:54 stimulus {"seq":3,"kind":"slack.mention","occurred_at":"2026-12-20T09:42:35Z",...,"text":"<@<id>> 呼びだし２"}
18:42:54 stimulus {"seq":4,"kind":"slack.mention","occurred_at":"2026-12-20T09:40:21Z",...,"text":"<@<id>> 呼びだし"}
18:42:56 stderr: catchup: <id> cannot be read (not_in_channel: ... (channel_not_found)); skipped
18:42:57 stimulus {"seq":5,"kind":"slack.dm","occurred_at":"2026-12-20T09:42:43Z",...,"text":"テストDM３"}
18:42:57 stimulus {"seq":6,"kind":"slack.dm","occurred_at":"2026-12-20T09:40:36Z",...,"text":"テストDM２"}
```

- 止まっている間の話しかけ（seq 3）と DM（seq 5）が、読み直しで届いた。
- 読み直しで届いた刺激に `action_token` は無い（Slack の履歴の投稿には付かない）。
- 3 で届けた 2 つ（seq 4・6）も届いた。読み直しの範囲は、最後に生きていた時刻の 120 秒前から始まる（設計 §4.5）ので、設計どおりである。重複の鍵が 3 と同じなので、los がまとめる。

## 6. 読めない会話：Slackbot との DM

5 の読み直しで、ボットの会話の 1 つが `channel_not_found` で飛ばされた。`work/measure/convs_test.go` で、ボットの会話を読み直しと同じ一覧の取り方で並べ、それぞれ 1 件を読んだ（ID は印字しない）。

| 会話 | `conversations.history` |
|---|---|
| 私用チャンネル | 読める |
| 人との DM | 読める |
| Slackbot（`USLACKBOT`）との DM | `channel_not_found` |

Slackbot との DM は、`users.conversations` の一覧には出るが、ボットのトークンでは読めない。読み直しのたびに呼び出しが 1 回むだになり、同じ行が標準エラーに出るので、読み直しと `search_joined` の一覧から外した（設計 §3.4・§4.5 に追記）。
