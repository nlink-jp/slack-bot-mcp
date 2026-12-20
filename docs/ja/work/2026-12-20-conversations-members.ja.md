# `conversations.members` の実測（2026-12-20）

チャンネルの参加者を返す道具 `list_members` を設計する前に、ボットのトークンで `conversations.members` が返すものを本物の Slack で測った記録である。ID は書かない（道具は種類・件数・誤りの名前・時間だけを印字した）。

## 環境と道具

- 段 2a〜3 と同じ試験用のアプリとプロファイル（`dev`）。権限は `groups:read`・`im:read`・`users:read` など（マニフェストのとおり。`mpim:read` は無い）。
- `work/measure/members_test.go`（ビルドタグ `measure`）：ボットが入っている会話（`users.conversations`）から種類ごとに 2 つまで選び、`conversations.members` を `limit=2` と `limit=200` で呼び、参加者ごとに `users.info` を呼んで、削除済みとボットの数と、かかった時間を印字する。

## 結果（実測 M9）

- 私用チャンネル（2 つ）：参加者が返った。どちらも 2 人で、**ボット自身も含まれた**。`limit=2` で 2 人が返ったとき、ほかに参加者がいないのに `next_cursor` が付いた。**続きの印があっても、次のページが空のことがある。**
- DM（2 つ）：参加者が返った（1 人のものと 2 人のもの。どちらもボット自身を含む）。公式の Slack MCP の `slack_list_channel_members` は「DM には使えない」としているが、ボットのトークンの `conversations.members` は DM でも答えた。
- `users.conversations` に `mpim` を含めると、`missing_scope` で全体が断られた（アプリに `mpim:read` が無い）。
- `users.info` は 1 人 0.17 秒ほど（順に呼んだ）。
- ボットは公開チャンネルに入っていないので、公開チャンネルは測れていない。Slack の文書では、権限が `channels:read` に変わるだけで形は同じ。

## 設計への反映

- `list_members` は、私用チャンネルと DM でも使える。結果にボット自身が入るので、ボットを除く既定ではボット自身も除く（`include_bots` で載せる）。
- 次のページが空でも誤りにしない。`next_cursor` はそのまま返す。
- 1 ページ 30 人に、参加者ごとの `users.info` を足すと 5 秒ほど。1 ページの上限を 30 人にする（公式と同じ）。

## 設計の検証の後に足した実測（M10）

設計の独立検証で「`list_members` がボットの入っていない公開チャンネルの参加者も読めるのではないか」と指摘された。M9 では公開チャンネルを測っていなかったので、ボットのトークンで測った（`work/measure/nonmember_test.go`。種類と数と誤りの名前だけを印字し、ID は印字しない）。

| 確かめたこと | 結果 |
|---|---|
| `conversations.list`（公開チャンネル） | 19 件。ボットはどれにも入っていない |
| ボットが入っていない公開チャンネルに `conversations.members` | 答えた（ページに 2 人） |
| `conversations.info` の `is_member`：入っていない公開チャンネル | 付いていて false |
| 同：入っている私用チャンネル | 付いていて true |
| 同：ボットの DM 2 件 | 1 件は `channel_not_found`（Slackbot との DM と見られる。段 3 で読めないと分かっている）、1 件は答えたが `is_member` が付かない |
| ボットの DM 2 件に `conversations.members` | 2 件とも答えた |

設計が取り入れること：`list_members` は、ボットが入っていない会話を断る。入っているかは `users.conversations` の一覧で決める（`is_member` は DM に付かないので使わない）。
