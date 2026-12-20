# 実測の記録：見張りが新しく使うメソッド（2026-12-20）

開発計画の段 2b の初めの実測の記録である。見張りが段 2a の道具に加えて使うメソッド（`reactions.get`・`apps.connections.open`）に「形の誤った値」「知らない引数」「無いチャンネル」を渡したときの答えと、読み直し（詳細設計 §4.5）が頼る `conversations.replies` のページの返し方を確かめた。ワークスペース・チャンネル・利用者の ID は書かない。環境と書き方は[段 2a の記録](2026-12-20-output-core-measurements.ja.md)と同じ。

## `reactions.get`

| 渡したもの | 答え |
|---|---|
| `timestamp` が形でない・無い `ts` | `slack_error / message_not_found` |
| 無いチャンネル | `not_in_channel / channel_not_found` |
| 知らない引数 | 成功（無視する） |
| 反応のある投稿（`full=true`） | `type: "message"`、`message.reactions[]` に `name`・`count`・`users`（人の ID の配列） |
| 同じく `full` なし | 同じ形（反応が少ないときは差が無い） |
| 反応の無い投稿 | 成功。`message.reactions` が無い |

`+1` で付けた反応は、`reactions.get` でも `+1` の名前で返る（実測 M5 と同じ）。

## `conversations.replies` のページ

親の投稿の後に返事を 3 つ（古い順に 0・1・2）付けて読んだ。

| 呼び方 | 1 ページ目 | 2 ページ目 |
|---|---|---|
| `oldest` = 親と返事の間 | 親・返事 0・1・2（続きなし） | |
| `oldest` = 返事 1（`inclusive` なし） | 親・返事 2 | |
| `limit` = 2、`oldest` なし | 親・返事 1・2（続きあり） | 親・返事 0 |
| `limit` = 2、`oldest` = 親と返事の間 | 親・返事 0・1（続きあり） | |

**分かったこと：**

- 親の投稿は、`oldest` より古くても、**どのページにも先頭に付く**。`limit` に親は数えない。
- `oldest` が無いと、ページは新しい返事の側から返る。`oldest` があると、古い側から返る。どちらも最後のページまで読めば、範囲の返事がそろう。
- `oldest` は `inclusive` が無ければ、その `ts` の投稿を含まない。

## `apps.connections.open`

| 渡したもの | 答え |
|---|---|
| 接続用のトークン | 成功。URL は `wss`、ホストは `*.slack.com`、問い合わせに `ticket` と `app_id`。`X-Oauth-Scopes` は `connections:write` |
| 知らない引数 | 成功（無視する） |
| ボットのトークン | `auth / not_allowed_token_type`（実測 M1 と同じ） |

## 設計に合う点

- 読み直しは「最後のページまで読む」（§4.5）ので、ページが新しい側からでも古い側からでも範囲がそろう。親がどのページにも付くので、返事を知らせるときは `ts` がスレッドの `ts` と同じものを除く（親はボット自身の投稿なので、ボット自身の除外でも外れる）。
- 接続の URL を `wss` と Slack のホストに限り、誤りの文から問い合わせ（`ticket`）を外す設計（§2.3・§5.1）は、URL の形に合う。

設計と違う点は無かった。
