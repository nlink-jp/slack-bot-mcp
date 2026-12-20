# 開発計画：slack-bot-mcp

> Status: Approved（2026-12-20。同日、los の `split_delivery` を受けた改訂と、段 2b でスリープの確かめを外した改訂も承認）
> 改訂（v0.2.0、2026-12-20 承認）：段 5 を足した（2026-12-20、利用者の依頼）。
> 要件：[RFP](slack-bot-mcp-rfp.ja.md)　設計：[アーキテクチャ](architecture.ja.md)・[詳細設計](design.ja.md)

段ごとに、作るものと、終わりの条件を書く。実装は詳細設計に従う。設計の外の振る舞いを求める指摘は、設計の変更として利用者に出し、承認されるまでコードを変えない（ADR-029）。この計画には、この製品のリポジトリの外の作業を段として書かない（los の側の判断は、issue の下書きとして利用者に渡してある）。

## 段 0：実測（済み）

2026-12-20、本物の Slack で行った（[記録](work/2026-12-20-slack-measurements.ja.md)）。権限、Socket Mode の知らせ・送り直し・切断・接続 2 本、`action_token`、トークンの権限の読み取り、反応の名前。

## 段 1：設計

アーキテクチャ・詳細設計・この開発計画（日英）。

**終わりの条件：**
- 独立の検証を 1 回行う（下の「検証の決め事」）。所見を仕分け、直したものの差分を、もう 1 回だけ検証する。
- 利用者の承認。

## 段 2a：出力の核

雛形（組織の CONVENTIONS の段 2：Makefile・`make build` が `dist/` へ・README と AGENTS.md と CHANGELOG の骨組み・同梱のマニフェスト）、`config`・`profile`・`doctor`（`--socket` を除く）・`slackapi`・`tools` のうち `post_message`・`update_message`・`delete_message`・`add_reaction`・`read_channel`・`read_thread`・`list_channels`・`get_user`・`get_usage`、権限に合わせた道具の登録、応答の 3 段の上限。

初めに、使うメソッドに「不正な値・未知の引数・無いチャンネル」を当てて確かめる（ナレッジ「新しいエンドポイントの前に 3 つを実測する」）。結果は `docs/{ja,en}/work/` に残す。設計と違えば、作る前に利用者に出す。

**終わりの条件：**
- 詳細設計 §8.1 の config・profile・slackapi・tools の試験が通る（`go test ./...`、`make check`）。
- 実測用のアプリの組み立てで、Claude Code と nagent に MCP サーバとして登録し、私用チャンネルに投稿・返信・反応・読み取りができる（成功の基準 4）。権限を外したプロファイルで、道具が見えなくなる（成功の基準 2）。

## 段 2b：見張りの核

`wsclient`・`socketmode`・`events`（返事と反応）・`catchup`（見張る投稿）・`sink` の los の形（送り届けの列・`health`）・`state`・反応の名前の言い換え。

**終わりの条件：**
- 詳細設計 §8.1 の wsclient・socketmode・events・catchup・sink（los）・state の試験が通る。
- 本物の Slack で、偽のスーパーバイザ（試験の道具。los の約束 §11.1 で話す）の下で、返事と反応が届く。
- 成功の基準 3 の 2 つの形を、本物の Slack で確かめる。
  - プロセスが止まる形：見張りを止めて 8 分おき、その間に付けた返事と反応が、起こし直した後に届く。
  - プロセスが生きたまま接続が死ぬ形（回線が黙って切れたとき）：詳細設計 §8.1 の偽の Slack の試験で確かめる（接続を黙って捨て、壁の時計を 10 分進める）。動かす Mac はスリープさせないので、本物の Mac を眠らせる確かめは行わない。
- 見張りのプロセスを 10 分一時停止（`SIGSTOP`）して、Slack からは答えなくなったのに閉じられていない接続に見せ、再開後の `hello` の `num_connections` を記録して、Slack が死んだ接続を数え続ける時間を測る（実測 M7）。詳細設計 §5.6 の T をこれで決める。見張りを 2 つ動かし、`split_delivery` が確定して送られ、片方を止めると `ok: true` が送られることを確かめる。

この段が終われば、los の段 2.10 が使える（出力と返り道）。

## 段 3：追加の機能

メンションと DM（生の知らせと読み直し）、`search_joined`、`search_slack`、`upload_file`、jsonl の形、`doctor --socket`。

初めに、`assistant.search.context` の `limit`・`cursor` が効くかを実測する（実測 M6）。効かない引数は宣言しない（ナレッジ「黙って無視する上流」）。結果を記録に足す。

**終わりの条件：**
- 詳細設計 §8.1 の残りの試験が通る。
- 本物の Slack で、メンションと DM が届き、その `action_token` で `search_slack` が答える。切断の間の DM と、チャンネルの親の投稿のメンションが、読み直しで届く。

## 段 4：公開

`make e2e`（詳細設計 §8.2）、README（日英。登録の例：Claude Code・nagent の MCP の `args`、los の `[servers]`・`[hands]`・`[[connectors]]` と刺激の種類の宣言、権限を外して道具を減らす方法、読み直しの限界）、AGENTS.md、CHANGELOG、リリースの前の独立の検証（実装が詳細設計どおりか、1 回と、直した差分に 1 回）、リリース、Homebrew の tap、chatops-series への組み込み。組織のリリースの手順のとおりに進める。

**終わりの条件：**
- `make e2e` が通る。
- 組織のリリースの手順のすべての段（`make vuln`、署名と公証、`make verify-release`、tap、umbrella の更新、`check-org.sh`）が済む。

## 段 5：検索の広げと人を見分ける（v0.2.0）

詳細設計 §2.2 の窓と期限の決まり、§3.4 の `search_joined`（スレッドの返事・`user` の絞り込み・上限の引き上げと時間の区切り）、`list_members`、`get_user` の名前の読み方。道具の説明と `get_usage` の文（「スレッドの返事は探さない」「40 回」を直す）。実測 M8（`users.list`、記録 `work/2026-12-20-users-list.ja.md`）と M9・M10（`conversations.members`、記録 `work/2026-12-20-conversations-members.ja.md`）は済み。`make e2e` に、スレッドの返事の検索・`user` の絞り込み・`list_members`（試験用のチャンネルと DM）を足す。README（日英）・AGENTS.md・CHANGELOG。リリースの前の独立の検証（実装が詳細設計どおりか、1 回と、直した差分に 1 回）。リリースは組織の手順のとおり。

**終わりの条件：**
- 詳細設計 §8.1 の tools（search_joined・list_members・get_user）の試験が通る。
- `make e2e` が通る。
- 組織のリリースの手順のすべての段が済む。

## 段どうしの関係

- 段 2a と段 2b は、`config`・`slackapi` を共有する。2a を先に作る。2b は 2a の `slackapi` が出来てから始める。
- 段 3 は 2b の上に作る。
- それぞれの段は、終わりの条件で独立に確かめられる。

## 検証の決め事

**段 1（設計）の独立の検証：**
- 照らすもの：RFP（改訂版）、実測の記録、nlink-jp/knowledge と workspace memory、los 設計 §11.1・§2.1・§12（los とつなぐ約束）、Slack の文書（Socket Mode・Web API の各メソッド・回数制限）、RFC 6455。
- 問い：RFP の項目がすべて部品に当たり、部品がすべて RFP の項目に当たるか。部品ごとに入力・出力・上限・誤りと悪意のある入力の扱い・試験の答えが決まっているか。ナレッジのどの項目に反するか。Slack の文書・RFC・los の約束と食い違う所はどこか。
- 回数：1 回。所見を仕分け（設計の欠け → 直す、範囲の外 → 記録）、直した差分にもう 1 回だけ。3 回目は利用者の判断が要る。
- 止めどき：2 回目の所見が「直した差分の誤り」だけなら、それを直して終える。

**段 4（実装）の独立の検証：** 詳細設計への適合を見る。1 回と、直した差分に 1 回。
