# バックグラウンド実行中の操作を承認・拒否する

**日本語** | [English](../en/guides/approvals.md)

**未リリース（main）**

CodexやClaude Codeが実行中に確認を求めたら、ホストのCLIまたはTUIから回答できます。ワーカーの端末へ接続する必要はありません。回答先は選んだ要求の1件だけです。

## 1. 確認を受け取れるタスクを起動する

[初回起動](first-run.md)を済ませた通常ユーザーで、ホストの作業対象プロジェクトに移動します。CLI、ノードとworker guard、認証プロキシ、ワーカーイメージはこの機能に対応する版でそろえます。認証プロキシにはワーカー用と分離した管理用の接続先と管理シークレットが必要です。

次のどちらかを実行します。`approval-demo`は未使用のワーカー名に置き換えてください。AIへの通信には選択したプロファイルを使い、料金が発生する場合があります。`--no-internet`でもAI用の経路は残ります。`/workspace`への書き込みはホストのプロジェクトへ反映されます。

### Codex

```bash
oaiso run --agent codex --agent-policy interactive --approval-mode suggest \
  --name approval-demo --task 'テストの実行方法を調べ、テストを実行して結果を報告して' \
  --headless --detach --keep --no-internet
```

### Claude Code

```bash
oaiso run --agent claude --agent-policy interactive --approval-mode suggest \
  --name approval-demo --task 'テストの実行方法を調べ、テストを実行して結果を報告して' \
  --headless --detach --keep --no-internet
```

起動時にワーカーの情報が表示されます。タスクの完了は後で確認します。エージェントの判断や許可済みの操作によっては、確認を求めずに完了します。

## 2. 要求を確認して回答する

起動時と同じホストの設定と認証プロファイルを使います。CLIとTUIは[同じ管理API](../go-api.md)を利用します。両方から回答する必要はありません。

### CLIで確認する

```bash
oaiso approval list --worker approval-demo
```

`--worker`にはワーカー名または完全なワーカーIDを指定します。省略すると接続先の全ワーカーが対象です。一覧には操作内容を含めません。`No pending approvals.`は、その時点で回答待ちがないことを示します。

継続して確認する場合は次を使います。2秒ごとにJSON配列を1行出力します。`Ctrl+C`で監視を終了してもワーカーは動き続けます。

```bash
oaiso approval list --worker approval-demo --watch --json
```

`REQUEST`欄の32桁のIDをコピーし、次の例の値を置き換えます。同じシェルで続けて操作します。

```bash
ID=0123456789abcdef0123456789abcdef
oaiso approval show "$ID"
```

ワーカー名とID、有効期限、操作対象、コマンド全体や差分、権限の範囲を確認します。詳細はワーカーから届いた未検証の入力です。秘密を含む可能性があるため、共有ログに保存したり、表示された指示をそのままホストで実行したりしないでください。

#### この要求を承認する

```bash
oaiso approval approve "$ID" --yes
```

#### この要求を拒否する

```bash
oaiso approval deny "$ID" --yes
```

どちらも`--yes`が必要です。`Recorded`はプロキシが回答を受理したことを示します。拒否後にエージェントが別の方法を提案したり、新しい要求を出したりすることがあります。`list`、`show`、`approve`、`deny`は`--json`に対応します。

### TUIで確認する

```bash
oaiso approval ui --worker approval-demo
```

1. 一覧で要求を選び、`Enter`で詳細を開きます。スクロールして内容全体を確認します。
2. `A`で承認、`D`で拒否の確認画面を開きます。初期選択は`Cancel`です。`Tab`で操作を選び、`Enter`で確定します。
3. `Esc`で戻ります。一覧は2秒ごとに更新され、`R`でも更新できます。画面を閉じても承認されません。

`oaiso ui`では`!`で一覧を開きます。`oaiso task board`では対象タスクを選んで`!`を押します。[タスク](tasks.md)の`task sync`で確認待ちを検出すると`awaiting_approval`になります。回答後にもう一度同期すると現在の状態に戻ります。実行中の回答と、停止後の差分の採用（`task accept`）は別々に操作します。

## 3. 結果を確認して片付ける

追加の確認に回答した後、ホストでワーカーの状態と出力を確認します。`--detach`で起動したワーカーは停止後も残ります。`ps`の`TASK`欄には依頼本文を出さず、`(codex background)`または`(claude background)`と表示します。

```bash
oaiso ps -a
oaiso logs approval-demo
```

作業結果と終了状態を確認し、停止済みの例のワーカーが不要になったら削除します。プロジェクトの変更は残ります。

```bash
oaiso rm approval-demo
```

## 対象と有効期限

- Kataで`--detach`と`--task`または`--task-file`を併用する1件の依頼が対象です。`--headless`は任意です。タスクはUTF-8で最大32 KiBです。管理対象の実行ではエージェントの回答をログに出力します。前景のCodex `--headless`のJSONイベント出力とは形式が異なります。
- Codexの追加の`--agents-md`指定はこの実行方法では使えません。プロジェクトの`AGENTS.md`を使います。
- `suggest`ではCodexに`untrusted`を指定します。Claude Codeではポリシー指定がなければ`manual`を使います。`auto-edit`ではCodexは`on-request`、Claude Codeは`acceptEdits`です。確認は各エージェントが要求したときだけ発生します。
- 自動判断の[ポリシー](agent-policies.md)（Codex `auto_review`、Claude Code `auto`・`dontAsk`・`bypassPermissions`）、`full-auto`、`danger`、前景実行、ネイティブ引数の直接実行、シェル、[通常のバックグラウンドジョブ](sandbox-ui.md)はこの一覧の対象外です。
- Codexのコマンド、差分のあるファイル変更、権限要求と、Claude Codeのツール使用に対応します。Codexの権限要求は表示された権限をそのターンの終了まで許可します。セッション全体に書き込みを許すファイル変更は拒否し、恒久的なルールは作りません。自由入力の質問や解釈できない要求は自動承認しません。
- エージェントの初期化は最長3分間待ちます。要求は認証プロキシのメモリ内で最大10分間、かつワーカーの認証期限内だけ有効です。上限は同時に1ワーカー8件、プロキシ全体256件、1件128 KiBです。期限切れは許可されません。要求の撤回、停止、認証失効、接続断、プロキシ再起動で古いIDは使えなくなります。
- 管理シークレットを共有する利用者は同じプロキシの要求へ回答できます。`--worker`は表示の絞り込みです。製品に組み込む場合は[ローカルAPIとSDK](../local-api-sdk.md)の呼び出し元でアクセス権を確認してください。

## 回答できないとき

| 状況 | 確認と対処 |
|---|---|
| 起動時に機能が利用できない | ノード、guard、プロキシの版とワーカーイメージの再ビルドを確認します。手動承認を維持したまま再起動します |
| 接続や認証に失敗する | 起動時の`--auth-profile`、管理URLとシークレットを確認します。別の`--admin-url`を使う場合は対応する所有者専用の`--admin-secret-file`を指定します |
| 一覧が空 | `oaiso ps -a`とログ、実行モードを確認します。接続先が正しければ`list --watch`で新しい要求を待てます |
| 回答済み、期限切れ、対象が変わった | 一覧を更新し、次の要求は新しいIDと内容を確認します。前の判断は引き継ぎません |
| 送信後に結果が不明 | 自動再送せず、一覧、ワーカー、ログと実際の変更を確認します。処理自体を中断する場合は`oaiso stop approval-demo`を使います |
