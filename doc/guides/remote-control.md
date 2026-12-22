# スマホからKata VMを操作する（実験版）

**日本語** | [English](../en/guides/remote-control.md)

- 利用可能：未リリース（main）。
- Linuxホストを1回ペアリングし、選んだVMを1台につき1つの会話として共有します。Codexは専用コンテナで動くため、ホストにCodex CLIやデスクトップアプリを入れる必要はありません。
- **公式スマホアプリと実サービスでの接続は未確認です。** 試験では端末と接続先を模擬しています。[公式の接続案内](https://learn.chatgpt.com/docs/remote-connections)ではデスクトップアプリから設定します。ここで使うLinux向けの接続方法は実験段階です。

## 共有する前に

**ペアリング済みの全端末から、共有したすべてのVMに作業を依頼できます。** 作業にはファイルの変更やモデル利用が含まれます。最初は機密情報のない作業用ディレクトリを使ってください。

Linuxホスト上で、VMを管理する一般ユーザーとして操作します。

- Codex CLI 0.179.0を含む[組み込みイメージ](../commands/build.md)をノードに用意します。専用コンテナとVMの両方で、Linux x86_64用npmパッケージの標準配置を使います。Oaiso CLI・ノード・worker guard・認証Proxyの開発版をそろえてください。
- [ChatGPT OAuth](../commands/auth.md)でログインした認証Proxyが必要です。独立プロファイルを使う場合は、以下のすべてのコマンドで `oaiso` の直後に同じ指定（例 `--auth-profile work`）を付けます。APIキーだけの構成と外部案件用のProxyは対象外です。
- この例では、[起動中のKata VM](../commands/run.md) `backend` と `frontend` を使います。組み込みの `interactive` ポリシーと[相互TLS](worker-tls.md)が有効で、同じProxyが発行したCodex用トークンが必要です。VMの起動は別途行ってください。

### 試すためのVMが必要な場合

すでにVMがあれば[TUI](#tuiで操作する)か[コマンドでの接続](#ホストを接続する)へ進んでください。新しく試す場合は、`oaiso ps --all` で `backend` と `frontend` が未使用であることを確認し、書き込み可能な空のディレクトリで次を実行します。小さいVMを2台起動できる空きが必要です。

```bash
mkdir -m 700 backend frontend &&
printf 'backend\n' > backend/check.txt &&
printf 'frontend\n' > frontend/check.txt &&
oaiso run --name backend --project "$PWD/backend" --profile-size small \
  --agent-policy interactive --detach --keep --no-internet --exec 'exec sleep 3600' &&
oaiso run --name frontend --project "$PWD/frontend" --profile-size small \
  --agent-policy interactive --detach --keep --no-internet --exec 'exec sleep 3600'
```

`oaiso ps` で2台が起動していることを確認します。各VMは1時間後に停止します。一般のインターネット通信は無効ですが、認証Proxy経由のモデル利用は可能です。作業先はそれぞれのホスト側ディレクトリです。

## TUIで操作する

Linuxホストの非公開の端末で、VMを管理するユーザーとして[ダッシュボード](../commands/ui.md)を開きます。VMがない状態でも接続やペアリングができます。

```bash
oaiso ui
```

1. 一覧で `Y` を押します。`F2` または `Space` で操作メニューを開き、`Remote Control` を選ぶこともできます。**画面を開く操作と状態の更新では、専用コンテナは起動しません。**
2. `Stopped` なら `S` で接続内容を確認します。確認画面では `Cancel` が初期選択です。`PgUp` / `PgDn` で内容を読み、`Tab` で `Start` に移動して `Enter` で起動します。`connected` が表示されれば接続済みです。同じ起動のままのVMは、前回共有していたものだけが復帰します。
3. 初めて端末を登録するときは `P` でQRコード、または `M` で手入力コードを選び、表示を確定します。**コードは秘密情報です。** スマホで登録したら `Esc` で隠し、`D` で端末名とIDを確認します。画面を閉じても、未使用のコードは期限まで使える場合があります。
4. `A` で起動中のVMを選びます。VM名と共有範囲を確認して `Share` を確定します。`V` で対象のVMが `ready` になったことを確認します。共有すると、ペアリング済みの全端末からそのVMへ作業を依頼できます。
5. **TUIを終了しても接続は続きます。** 接続を終えるときはRemote Control画面で `X` → `Stop` を確定します。VMと認証Proxyは稼働を続けます。

確認画面では `Tab` で実行ボタンに移動し、`Enter` で確定します。`Esc` で取り消せます。以下はRemote Control画面内のキーです。一覧に戻ると各キーの動作が変わります。

| キー | できること |
|---|---|
| `E` | 停止中に接続時間（既定8時間、例 `30m`）、モデル、信頼できるイメージを変更。`Apply` は設定だけを反映します。空欄は現在値を保ち、一覧に戻ると既定値に戻ります。 |
| `R` / `I` | 状態を更新、または接続中の詳細を表示。登録結果、終了予定時刻、共有先の会話IDを確認できます。 |
| `V` | 共有一覧からVMを選んで `Unshare` を確定すると、そのVMの共有を解除します。VM自体は残ります。 |
| `D` / `B` | `D` で端末を選び、IDを照合して `Unpair` を確定します。解除を確認できない場合は `B` で再試行します。 |
| `X` | 異常終了で管理記録が残った場合は `Clean up` で回収を再試行できます。起動の途中なら `R` で再確認してください。 |

`Status unavailable` と表示されたら、`R` で状態を再取得してください。状態が確認できるまで、起動・停止や共有の変更はできません。

24列10行未満では操作を止めて拡大を案内します。QRコードが収まらない場合は、表示された大きさまで端末を広げると同じコードを表示できます。手入力に切り替えるには `Esc` で戻り、`M` を選びます。

## ホストを接続する

ここからはコマンドで操作する場合の手順です。TUIですでに接続している場合は、そのまま[登録先を確認](#登録先を確認する)できます。

次のコマンドは認証プロファイルごとに1つの専用runcコンテナを起動します。接続に成功すると `Remote Control connected` と終了予定時刻が表示され、同じ端末で次のコマンドを実行できます。

```bash
oaiso remote-control start
```

ホストに新しいTCPポートを公開する必要はありません。通常の認証ProxyやVMを起動しただけでは共有は始まりません。

| 動く場所 | 役割 |
|---|---|
| Linuxホスト | Oaisoがバックグラウンドで端末の登録と共有先を管理します。専用コンテナとの通信にはUnixソケットを使います。 |
| 専用runcコンテナ | Codex app-serverが会話を管理します。ネットワークはコンテナ内のループバックに限ります。 |
| 認証Proxy | OAuth認証情報と中継用トークンを管理し、外部サービスに接続します。 |
| 共有したKata VM | 選んだ会話の作業を `/workspace` で実行します。 |

初回は以下の2つの方法から1つ選び、スマホ用のコードを発行します。**コードは端末を登録できる秘密情報です。** 画面共有、ログへの貼り付け、外部のQRコード作成サイトへの入力を避けてください。登録済みならコードの発行は不要です。

### QRコードで登録する

```bash
oaiso remote-control pair --qr
```

表示されたQRコードをスマホで読み取り、期限内に登録を完了します。ホスト内で[報告されている接続リンク形式](https://github.com/openai/codex/issues/32826)をQRコードに変換します。対話端末でのみ表示します。表示領域が足りない場合は案内に従って端末を広げ、もう一度実行します。

### コードを手入力する

スマホ側で手入力を選べる場合は、次のコードを期限内に入力します。

```bash
oaiso remote-control pair
```

### 登録先を確認する

```bash
oaiso remote-control status
oaiso remote-control devices
```

`pending` は登録待ち、`claimed` はコードの使用を検出した状態です。期限切れの `expired` が出たら、新しいコードを発行してください。

初回は、`devices` に自分の端末があり、`status` に共有中のVMがないことを確認します。心当たりのない端末があれば、VMの追加前に[登録を解除](#共有をやめる)してください。

## VMを選ぶ

```bash
oaiso remote-control add backend
oaiso remote-control add frontend
oaiso remote-control status
```

次はホストの**出力例**です。

```text
connected
Controller runc (background)
Session ends 2026-12-21T18:00:00Z
ready  [backend] Oaiso  thread-a
ready  [frontend] Oaiso  thread-b
```

- 端末へ返す会話名は `[backend] Oaiso` と `[frontend] Oaiso` です。選んだ会話の作業先はそのVMの `/workspace` です。既存のローカルCLIの会話は共有しません。
- `add` は会話を用意するだけで、モデルへの指示は送りません。同じVMへの再実行で会話が増えることもありません。最大32台です。
- 端末での操作は一覧、履歴の参照、会話の再開、テキスト依頼と中断に絞っています。ホスト上での直接のコマンド実行、ファイル参照、接続先・権限の変更は許可しません。モデル通信には対象VMの既存のポリシーと利用上限が適用されます。

### 実機で試すときの確認項目

1. スマホでホストと同じアカウント・ワークスペースを選び、共有した2件の会話を見分けられるか確認します。
2. 各VMの作業用ディレクトリに異なる内容の `check.txt` を用意し、それぞれの会話で「check.txt を読んで内容を教えて」と依頼します。送信するとモデルを利用します。
3. 依頼の中断、回線の切り替え、アプリの再表示を試し、履歴と実行先が保たれ、同じ依頼が重複しないか確認します。
4. 共有解除後に元の会話から依頼できないこと、端末の登録解除後にその端末から再接続できないことを確認します。

## 共有をやめる

1台だけを一覧から外し、保存した対応付けを解除するには次を実行します。VM自体は残ります。

```bash
oaiso remote-control remove backend
```

試験用に2台を作成した場合は、続けてもう1台の共有を解除し、作成したVMだけを停止・削除します。すでに停止していれば `stop` を省きます。ホスト側のファイルは残ります。

```bash
oaiso remote-control remove frontend
oaiso stop backend frontend
oaiso rm backend frontend
```

端末の登録を解除する場合は、`devices` の先頭の列に表示されたIDで `CLIENT_ID` を置き換えます。

```bash
oaiso remote-control revoke CLIENT_ID
```

選択したプロファイルで全端末との接続を終了するには、次を実行します。

```bash
oaiso remote-control stop
```

`stopped` が表示されると、専用コンテナの削除は完了です。通常の認証ProxyとVMは動き続けます。ペアリングとVMの対応付けは残ります。同じプロファイルとアカウントで再び `start` すると、同じVMの同じ起動に限って会話を復元します。`remove`・`revoke`・`stop` は保存済みの会話履歴や完了済みの変更を消しません。

## 設定とトラブルシューティング

| 状況 | 確認すること |
|---|---|
| ホストを短時間だけ接続したい | `start --ttl 30m`。既定は8時間、指定範囲は1分から24時間です。VMのトークン期限は延長されません。 |
| 前面で動かしたい | `start --foreground`。起動した端末を開いたままにします。Ctrl-Cでも接続を終了できます。Codexはこの場合もコンテナで動きます。 |
| イメージやモデルを指定したい | `start --image codex-dock:latest --model gpt-5.4-mini`。既定は設定の `default_image` と、例のモデルです。信頼できるイメージだけを使ってください。モデルの指定は新しい会話に適用します。 |
| 起動時にイメージが見つからない | 自動ビルドは行いません。ノードに固定版の組み込みイメージを用意し、必要に応じて `--image` で選択してください。 |
| 管理接続に失敗する | [設定](../configuration.md)の `proxy.admin_url` はポート付きの `http://127.0.0.1` または `http://localhost` に限定します。標準の管理用secret、または32バイト以上の `proxy.admin_secret_file`（0600）を確認してください。 |
| VMが `paused` になる | VMの状態と認証期限を確認し、同じVMなら `add` を再実行します。再起動・再作成したVMは、名前が同じでも `remove` と `add` が必要です。 |
| 接続できたが操作を拒否される | 新しい会話の作成・添付・権限変更・承認の操作は対象外です。`add` で用意した会話を選び、テキストで依頼します。承認待ちになった処理は中断してホストで確認します。 |
| 登録解除を確認できない | このホストで端末をブロックします。再起動後も `status` の `Blocked locally` に表示されるIDで `revoke` を再実行してください。保存にも失敗して `this session only` と表示された場合は、接続を終了する前に再試行し、確認できなければ全VMを `remove` してください。 |
| 保存先の検査に失敗する | `~/.local/state/oaiso/remote-control/` とその親をVMへ共有しないでください。専用ディレクトリは所有者限定（0700）です。 |
| 異常終了した、または停止時に削除が保留された | 元のノードとプロファイルで `oaiso remote-control stop` を再実行します。次回の `start` でも所有情報を照合してから回収します。ホスト再起動時の自動接続はありません。 |
| 結果をプログラムから使う | `start` と `pair --qr` を除く各操作に `--json` を付けられます。`pair --json` にも秘密の手入力コードが含まれます。 |

ホストには会話履歴や接続情報を保存します。認証Proxyが本物のOAuth資格情報と中継トークンを保持し、専用コンテナのCodexには期限付きの代替値を渡します。[セキュリティ上の注意](../security.md)も参照してください。
