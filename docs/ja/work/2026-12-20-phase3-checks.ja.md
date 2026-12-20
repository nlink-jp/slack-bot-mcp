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
