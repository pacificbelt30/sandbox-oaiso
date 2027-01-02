# プロキシ管理

**日本語** | [English](../en/commands/proxy.md)

- `oaiso proxy` は、認証用と一般通信用の2つのプロキシを管理します。
- 仕組みは[認証プロキシ](../auth-proxy.md)、更新は[運用手順](../operations.md#cliプロキシを更新する)を参照してください。

- リリース版では `init` / `proxy run` が配置済みの静的CLIから必要なイメージを作成します。通常は `proxy build` の実行・ソース取得・Goの導入は不要です。

## 起動する

```bash
oaiso proxy run
```

| フラグ | 既定値 | 内容 |
|---|---|---|
| `--name` | `codex-auth-proxy` | 認証プロキシ名 |
| `--http-name` | `codex-http-proxy` | 一般通信用プロキシ名 |
| `--port`, `-p` | `18080` | 認証用dataポート。ホストへ公開しない |
| `--admin-port` | `18081` | ホストの127.0.0.1に公開する管理ポート |
| `--http-port` | `18082` | 一般通信ポート。ホストへ公開しない |
| `--network` | `dock-net-proxy` | 共通egressネットワーク。未作成なら作成 |
| `--admin-secret` | 未設定 | 管理APIのsecret。ホストCLI側にも同じ値を設定 |
| `--admin-secret-file` | 未設定 | 所有者の0600ファイルから管理secretを読む。値指定と併用不可 |
| `--forward-default-deny` | `true` | 宛先許可なしでは一般egressを拒否 |
| `--allow-model` | 空（制限なし） | 正確な上流モデルID。繰り返し可。対応AI HTTP経路だけを許可しWebSocket拒否 |
| `--upstream-proxy` | 未指定 | 宛先を検証済みIPで接続する上流HTTP(S) Proxy |
| `--ca-bundle` | 未指定 | Proxy側の追加PEM CA |
| `--max-connections` / `--max-connections-per-source` | `0` | v0.0.4。Proxy全体／接続元IPごとのTCP数 |
| `--network-bytes-per-second` | `0` | v0.0.4。接続元IPごとの双方向byte/秒。[対象と動作](../guides/resource-limits.md) |
| `--credential-routes` | 未指定 | 認証broker用のホスト0600 JSON。Auth Proxyだけへmount |
| `--credential-store-socket` / `--case-id` | 未指定 | ケース専用Store接続。組み込み向け。独立プロファイルとの併用不可 |

- 通信ルールには `--forward-allow-domain` / `--forward-deny-domain`、`--forward-allow-cidr` / `--forward-deny-cidr`、`--forward-allow-port` / `--forward-deny-port` を使います。
- ドメインとCIDRは繰り返し、ポートは繰り返しまたはカンマ区切りで指定できます。
- 例と判定順は[通信ポリシー](../proxy-policy.md)を参照してください。

- 従来の認証ファイルは呼出元のUID/GIDと専用HOMEで読み取り専用マウントします。
- `--auth-profile NAME` の[独立プロファイル](auth.md#独立プロファイル)では、そのディレクトリだけをOAuth更新用に読み書き可能でマウントし、ホスト認証を読みません。
- 認証ソースは[認証プロキシ](../auth-proxy.md#認証ソース)に記載しています。
- 既存のlayout・通信ルール・認証API能力が対応しない場合はエラーになり、既存プロキシを自動削除しません。

## 認証プロキシの状態とセッションを操作する

**未リリース（main）**。プロキシを起動したホストの一般ユーザーとして、任意のディレクトリで実行します。
対応する認証プロキシが稼働し、ワーカー用とは別の管理ポートと管理用の秘密情報が必要です。
既定のローカル構成では管理用ファイルを自動で読みます。接続先を変える場合は[接続設定](../configuration.md#proxy)を確認してください。

### 状態を調べる

1. プロキシの稼働時間、認証方式、モデル制限、接続制限と期限内のセッションを確認します。

    ```bash
    oaiso proxy status
    ```

2. 一覧の `WORKER` 列から名前を選びます。以下の `demo` をその名前に置き換えてください。

    ```bash
    oaiso proxy inspect demo
    ```

- どちらも `--json` で取得できます。終了コード 0 は管理 API から読み取れたことを示します。プロバイダーの表示は読み込み済みの認証情報に基づき、外部 AI への接続や推論は行いません。
- `active` は利用可能なセッション、`paused` は一時停止中です。`unbound` は相互 TLS の証明書が未登録、`tls-expired` は証明書の期限切れです。セッションの期限と証明書の期限は別です。
- `Requests` はこのセッションで認証した AI・認証ブローカーの要求数です。ポリシーで拒否した要求を含みます。`In flight` は処理中の数です。利用枠を設定した場合、`inspect` の `Budget` で実行単位の消費量と上限を確認できます。

### 通信と認証の問題を調べる

応答が遅い場合は、対象のワーカーを指定して約 2 秒ごとの変化を確認します。`Ctrl+C` で表示を終了しても通信は継続します。

```bash
oaiso proxy traffic demo --watch
```

| コマンド | TUI | 確認できること |
|---|---|---|
| `traffic` | `T` | 要求数、処理中の通信、エラー率、応答ヘッダーまでの平均時間 |
| `diagnose` | `D` | 一時停止、証明書、利用枠、直近 5 分の失敗と確認先。上流の拒否とローカルの制限を区別 |
| `events` | `E` | 発行、復元、証明書の登録、停止・再開、切断、失効、認証拒否、通信失敗などを時系列で表示 |
| `alerts` | `A` | OAuth、セッション、相互 TLS 証明書の期限と、要求数・トークン数・バイト数の利用枠の警告 |

たとえば認証に失敗したときは、ワーカー名を省略してプロキシ全体を調べます。認証を通過していない要求は特定のワーカーに割り当てません。HTTP に到達する前の TLS 接続失敗は履歴に残りません。

```bash
oaiso proxy diagnose
```

履歴を自動処理する場合は、次のように最新 10 件を取得してから新しいイベントを追跡できます。

```bash
oaiso proxy events demo --limit 10 --watch --json
```

- 4 コマンドとも `oaiso proxy` に続けて指定します。任意のワーカー名と `--watch`、`--json` を使えます。併用時は更新ごとに JSON オブジェクトを 1 行出力します。警告があっても取得に成功すれば終了コードは 0 です。外部通知や認証の更新は行いません。
- 対応する認証プロキシでは、CLI と TUI が選択中の画面やワーカーに必要な情報を取得し、イベントの監視では前回からの差分を受け取ります。従来のセッション管理対応版では全体の状態を取得して絞り込みます。`oaiso proxy status --json` は引き続き全体を返します。
- `traffic` の全体値はプロキシ起動後の AI・認証ブローカーの要求で、認証前の拒否も含みます。ワーカー別の値は現在のセッションが対象です。エラー率は完了数に占める HTTP 400 以上や転送失敗の割合です。切断などで中止した要求は完了数に含め、エラーとは別に数えます。
- 平均時間は認証を通過してから応答ヘッダーまたは WebSocket の接続結果を得るまでです。ローカルでの拒否も含みます。処理中の通信はプロキシ全体で最大 64 件の経過時間を表示し、総数は別に集計します。
- `events` はプロキシ全体で直近 256 件をメモリーに保持します。`--limit`（`-n`）は絞り込み後の初回表示件数で、既定は 20、範囲は 1〜256 です。失効したワーカーも名前で検索できます。同名で再発行した過去のセッションを含みます。追跡中の取りこぼしは `missed_events`、再起動は `restarted` で示します。
- 通信統計と履歴は再起動で消えます。URL、本文、ヘッダー、認証情報を記録しません。実行単位で保存した利用枠は再起動後も警告に反映します。操作記録を残すには[監査記録](../guides/audit.md)を使います。
- 期限の残りが 15 分以内、または利用率が 80% 以上で `warning`、残り 5 分以内、または 90% 以上で `critical` です。上限到達は 100% と表示します。上限のない項目に使用率の警告は出ません。利用量を確定できない場合も `critical` です。

### TUI で操作する

ワーカー管理画面の `oaiso ui` で `Y` を押します。選択中のワーカーに対応するセッションがあれば、その行を選びます。
管理ノードを使わず、認証プロキシの画面だけを開く場合は次を実行します。

```bash
oaiso proxy ui
```

1. 一覧は約 2 秒ごとに更新されます。`I` でプロキシの詳細、`R` で一覧を再取得します。接続できない場合も `I` で理由を確認できます。
   上表のキーで監視画面に移ります。`W` で選択したワーカーと全体を切り替え、`PgUp` / `PgDn` でスクロールします。`!` に続く数字は警告件数です。
2. ↑ / ↓ と `Enter` でセッションを開きます。詳細は取得時点の内容です。最新の状態を見るには `Refresh` を選びます。
3. `Tab` で操作を選び、`Enter` で内容を確認します。初期選択は `Cancel` です。実行する場合だけ `Confirm` を選びます。`Esc` で戻ります。

### 対話コンソールで操作する

```bash
oaiso proxy console
```

`auth-proxy>` で `status`、`list`、`inspect demo`、上表の監視コマンド（例は `alerts demo`）、下表の操作を入力します。
変更時は対象と影響を確認し、実行する場合だけ `yes` と入力します。`help` で一覧を表示し、`exit` で終了します。
コンソールは管理 API の操作に限定し、シェルの実行や認証情報の取り出しはできません。

| 入力例 | そのセッションへの影響 |
|---|---|
| `pause demo` | 処理中の通信を切断し、再開まで新しい認証要求を拒否 |
| `resume demo` | 一時停止を解除。元の期限、証明書、モデル制限、利用枠を維持 |
| `disconnect demo` | 処理中の通信を切断。直後から再接続可能 |
| `revoke demo` | 通信を切断してセッションを失効。`resume` では復元不可 |

操作は対象の認証セッションだけに適用されます。SSE・WebSocket も切断対象です。
VM、一般通信、他のワーカーは継続します。ワーカーの再起動などで新たに発行・復元されたセッションに、前の一時停止や失効は引き継がれません。

- 相互 TLS が必須で証明書が未登録または期限切れの場合、実行できる変更は `revoke` のみです。起動状況やワーカーの再起動の必要性を確認してください。
- 独立プロファイルや外部の認証ストアを使う場合、再開時に認証情報が差し替わっていないか確認します。
- [監査記録](../guides/audit.md)を有効にしている場合、保存できなければ再開を拒否します。一時停止・切断・失効は引き続き実行できます。

### CLI で 1 回だけ変更する

上表の各操作は `oaiso proxy` に続けて指定できます。`--yes` が必須です。
確認済みのセッションだけを操作するには、`inspect` の `Revision` を次の `REVIEWED_REVISION` に置き換えます。

```bash
oaiso proxy pause demo --revision REVIEWED_REVISION --yes
```

成功すると `Applied pause` と表示されます。再開する場合は状態を確認してから実行します。

```bash
oaiso proxy resume demo --yes
```

- 変更時の `--json` は変更前の `previous_revision` と変更後の `state`、`revision` を返します。`revoke` 後は `revision` がありません。旧形式の応答では変更後の状態と識別子を省略します。
- `--revision` を省略するとコマンド開始時に同名のセッションを取得します。変更や再発行で識別子が変わると操作は拒否されます。失敗や応答の途絶時は、再実行の前に `status` と `inspect` で再確認してください。
- 旧版のプロキシや管理ポートを分離していない構成では利用できません。既存ワーカーへの影響を確認してから[更新手順](../operations.md#cliプロキシを更新する)に従ってください。

## ビルドする

**開発・独自のProxyイメージをソースから作る場合の手順です。**

```bash
oaiso proxy build
oaiso proxy build --tag my-proxy:v1 -f ./docker/proxy/Dockerfile
```

| フラグ | 内容 |
|---|---|
| `--tag`, `-t` | タグ。既定は設定の `proxy_image` |
| `--dockerfile`, `-f` | Dockerfileのパス |

- BuildKitを使い、OCI出力を専用containerdへ取り込みます。
- ビルドコンテキストはカレントディレクトリです。
- Goソースが必要なため、リポジトリのルートで実行してください。
- Dockerfileは `docker/proxy/Dockerfile`、旧配置の `auth-proxy.Dockerfile` / `docker/auth-proxy.Dockerfile`、設定ディレクトリの順に探します。

## イメージの認可（v0.0.7）

- ProxyのdigestとCLI版の認可をrootのnode管理領域へ保存します。互換ラベルだけでは信頼しません。タグが変わると、秘密情報を渡す前に拒否します。
- `proxy build`は自分がビルドした出力を認可します。自動ビルドは配置済みの静的CLIを使い、プロジェクト内のDockerfileを自動で信頼しません。
- 通常のworkerビルドは製品用Proxy/loginタグと、既に認可された独自Proxyタグを使えません。別のタグを選んでください。
- 外部から取り込んだ独自イメージは、内容・配布元を管理者が確認してから、同じnodeへ接続する通常利用者として明示的に認可します。この操作は署名や安全性の自動検証ではありません。

```bash
oaiso proxy trust my-proxy:v1
```

- Goの`EnsureCaseProxy`は管理secretをnode所有の保護領域へ保存し、Proxyへ0600ファイルとして渡します。値をargv・環境・ラベルへ入れません。保持Proxyがある間は保存し、確認済みの削除後に回収します。
- 旧Proxyのイメージ・secret方式が異なる場合は、先に関連ワーカーの作業を終え、保持状態を確認してからProxyを再作成してください。

## 通信設定を編集する

```bash
oaiso proxy configure
```

- 編集範囲・保存・適用：[TUIのProxy設定画面](ui.md#proxy設定画面)。
- 操作順序：[宛先設定 → 検証 → 再作成](../guides/networking.md)。

## 停止・削除する

**v0.0.8以降**：`proxy build/run/serve/stop/rm`は余分な位置引数を拒否します。停止・削除するProxy名は`--name`で指定してください。`proxy stop NAME`のような入力で既定のProxyを誤って停止しないための検査です。

```bash
# 名前を省略すると既定の2つが対象
oaiso proxy stop
oaiso proxy rm

# 個別に指定
oaiso proxy stop --name codex-http-proxy
oaiso proxy rm --name codex-http-proxy
```

- `proxy rm --force` は実行中でも削除します。
- 共有するワーカーの認証・通信に影響するため、先にワーカーの作業を終えてください。
- 独自名で作成した場合は `--name` で個別に操作します。

## ローカルプロセスとして起動する

開発や単体利用には、内部コマンドの `proxy serve` を使えます。

```bash
oaiso proxy serve --role auth \
  --listen 127.0.0.1:18080 --admin-listen 127.0.0.1:18081 \
  --admin-secret-file "$HOME/.config/codex-dock/proxy-admin-secret"
```

- `--role auth` は認証用、`--role egress` は一般通信用です。
- 管理secretファイルは[先に作成](auth.md#管理シークレットを作成し起動する)。値をargvへ載せない例です。
- `serve` のdataリスナー既定は `0.0.0.0:18080` なので、単体利用では上のように明示してください。
- KataワーカーのネットワークやVM隔離は、このコマンドでは用意しません。
- 詳しくは[単体利用](../proxy-standalone.md)を参照してください。

- `oaiso proxy run --allow-model model-id` は繰返し指定でき、固定AI経路の要求本文でモデルを強制します。
- [対応経路と制約](../sandbox-features.md#モデル認可と段階的な起動)を確認してください。
