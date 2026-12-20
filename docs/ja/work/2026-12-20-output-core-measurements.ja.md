# 実測の記録：出力の中核が使うメソッドの答え方（2026-12-20）

開発計画の段 2a の初めの実測の記録である。出力の中核（段 2a の道具）が使う Slack のメソッドに、「形の誤った値」「知らない引数」「無いチャンネル」を渡したときの答えと、`read_thread` の `message_ts` の呼び方の答えを確かめた。ワークスペース・チャンネル・利用者の ID は書かない。

## 環境

- アプリ：同梱のマニフェスト（[`internal/manifest/slack-app-manifest.json`](../../../internal/manifest/slack-app-manifest.json)）から作った社内のアプリ 1 つ。`doctor` で、マニフェストの権限がすべてトークンにあることを確かめた。
- 実測の道具：[`work/measure/`](../../../work/measure/)（`go test -tags measure`）。Slack の誤りの名前だけを印字し、ID と本文は印字しない。
- ボットと利用者だけがいる私用チャンネル 1 つ。実測で投稿したものは、終わりにすべて消し、直近 100 件に残っていないことを確かめた。
- 誤りの欄は「こちらの分類 / Slack の誤りの名前」。無いチャンネルは `C0000000000`、無い `ts` は `1000000000.000001`、無い利用者は `U0000000000` を使った。

## 読むメソッド

| メソッド | 渡したもの | 答え |
|---|---|---|
| `conversations.history` | `limit` が数でない | `slack_error / invalid_arguments` |
| | `limit` が 1000 | 成功（黙って受ける） |
| | `oldest` が `ts` の形でない | `slack_error / invalid_ts_oldest` |
| | 知らない引数 | 成功（無視する） |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| | チャンネルの形でない文字列 | `not_in_channel / channel_not_found` |
| `conversations.replies` | `ts` が形でない | `slack_error / thread_not_found` |
| | 形は正しいが無い `ts` | `slack_error / thread_not_found` |
| | 知らない引数 | 成功（無視する） |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| `users.conversations` | `types` が知らない値 | `slack_error / invalid_types` |
| | `limit` が数でない | `slack_error / invalid_arguments` |
| | 知らない引数 | 成功（無視する） |
| `users.info` | 形でない利用者 | `slack_error / user_not_found` |
| | 無い利用者 | `slack_error / user_not_found` |
| | 知らない引数（在る利用者） | 成功（無視する） |

## 書くメソッド

| メソッド | 渡したもの | 答え |
|---|---|---|
| `chat.postMessage` | `thread_ts` が形でない | `slack_error / invalid_thread_ts` |
| | **形は正しいが無い `thread_ts`** | **成功。スレッドにせず、チャンネルにふつうの投稿として出る**（下の「設計と違う点」） |
| | `blocks` の中身が誤り | `slack_error / invalid_blocks` |
| | 知らない引数（在るチャンネル） | 成功（無視する） |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| `chat.update` | `ts` が形でない・無い `ts` | `slack_error / message_not_found` |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| `chat.delete` | `ts` が形でない・無い `ts` | `slack_error / message_not_found` |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| | 知らない引数 | 成功（無視する） |
| | 同じ投稿を 2 度 | 2 度目は `slack_error / message_not_found` |
| `reactions.add` | 形でない名前・無い絵文字 | `slack_error / invalid_name`（区別しない） |
| | `+1` の後に `thumbsup` | 2 度目は `already_reacted`（同じ絵文字の別名。実測 M5 と同じ） |
| | `wave::skin-tone-3` | 成功 |
| | 無い `ts` | `slack_error / message_not_found` |
| | 無いチャンネル | `not_in_channel / channel_not_found` |
| | 知らない引数 | 成功（無視する） |

## スレッドの読み方と返事の行き先

| 呼び方 | 答え |
|---|---|
| `conversations.replies`、`ts` = 親、`oldest` = `latest` = 返事、`inclusive`、`limit` = 2 | 親と返事の 2 件（親が先） |
| 同じく `oldest` = `latest` = 親 | 親の 1 件 |
| `ts` = 返事の無い投稿 | その投稿の 1 件 |
| `ts` = スレッドの中の返事 | その返事の 1 件だけ（親は付かない） |
| `chat.postMessage`、`thread_ts` = 返事の無い投稿 | その投稿のスレッドになる（答えの `message.thread_ts` がその投稿の `ts`） |
| `chat.postMessage`、`thread_ts` = スレッドの中の返事 | 親のスレッドに入る（答えの `message.thread_ts` は親の `ts`） |
| `chat.postMessage`、`thread_ts` = 無い `ts` | チャンネルにふつうの投稿として出る（答えの `message.thread_ts` が無い。`conversations.history` にも `thread_ts` なしで載る） |

## 権限を外したとき

アプリの設定で `reactions:write` を外し、入れ直した（reinstall）後も、ボットのトークンには `reactions:write` が残り（`X-Oauth-Scopes`）、`reactions.add` も成功した。Slack の文書（[Installing with OAuth](https://docs.slack.dev/authentication/installing-with-oauth/)）のとおりで、入れるたびに権限は足されるだけで、今のトークンから権限を減らすには、トークンを取り消すしかない。

トークンを取り消して入れ直し、新しいトークンを保存し直すと、`doctor` は `reactions:write` を欠けとして示し、MCP の道具の一覧から `add_reaction` が消えた。呼ぶと `unknown tool` になった（RFP の成功の基準 2）。取り消すと、ボットは私用チャンネルから外れた。入れ直した後に招き直す必要がある。

権限を戻すとき（`reactions:write` を足して入れ直す）は、取り消しは要らず、同じトークンに権限が付いた。保存し直さずに、`add_reaction` が再び現れた。

したがって、権限を外して道具を隠すには、外した後にトークンを取り消してから入れ直し、新しいボットのトークンを保存し直す必要がある。README の手順をこれに合わせた。

## 設計に合う点

- Slack は知らない引数を黙って無視し、`limit` の上限も黙って縮める。道具の入力は `additionalProperties: false` と範囲の確かめで、Slack に送る前に断る（設計 §3.3）。
- `ts` やチャンネルの形の誤りを、Slack は「無い」と答える（`message_not_found`・`thread_not_found`・`channel_not_found`）。形をこちらで先に確かめる設計（§3.3）で、誤りの理由を正しく返せる。
- 無いチャンネルは、どのメソッドも `channel_not_found`。設計どおり `not_in_channel` に分類する（§3.5、実測 M1）。
- `already_reacted` は別名でも出る。設計どおり誤りにしない。
- `read_thread` の `message_ts` の呼び方（`oldest` = `latest` = `message_ts`、`inclusive`、`limit` = 2）は親を先に含めて返すので、`ts` が一致する 1 件を選ぶ実装で正しい。返事の無いチャンネルの投稿も `thread_ts` に同じ `ts` を渡せば読める（§3.4 のとおり）。

## 設計と違う点

- **`post_message` の `thread_ts` が無い投稿を指すと、Slack は断らず、チャンネルにふつうの投稿として出す。** 設計はこの場合を書いていない。エージェントがスレッドの中だけで返すつもりの文が、チャンネルの全員に見える場所へ出る。利用者の判断で、投稿の前に親の投稿が在るかを確かめることにした（設計 §3.4 の `post_message`）。
- 他人の投稿への `chat.update` が `cant_update_message` になることは、利用者の投稿に書き込みを試みることになるので実測していない（設計 §3.4 は文書による）。
