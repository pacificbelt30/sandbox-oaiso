# 認証API

**日本語** | [English](../en/auth-proxy/endpoints.md)

- [認証プロキシの概要](../auth-proxy.md)と[短命トークン](tokens.md)も参照してください。
- 以下はauthロールのAPIです。
- egressロールは一般通信とhealthだけを提供します。

## 接続先

| リスナー | 既定URL | 接続元 |
|---|---|---|
| data | `http://codex-auth-proxy:18080` | ワーカー |
| admin | `http://127.0.0.1:18081` | ホストCLI |

- `proxy run` は管理APIを別リスナーへ分離します。
- `proxy serve` を独自配置する場合は、`--admin-listen` も明示してください。
- 管理secretを設定した場合、管理APIは `X-Proxy-Admin-Secret` ヘッダーを要求します。

## API一覧

| メソッド | パス | 用途・認証 |
|---|---|---|
| GET | `/token` | placeholder取得。`X-Codex-Token` |
| POST | `/oauth/token` | OpenAI OAuth更新。`?cdx=<短命トークン>` |
| ANY / WS | `/v1/*` | OpenAI API。Bearer |
| ANY / WS | `/chatgpt/*` | ChatGPT backend API。Bearer |
| ANY / WS | `/anthropic/*` | Anthropic API。`x-api-key` またはBearer |
| GET | `/health` | プロセスのhealth。認証不要 |
| POST | `/revoke` | 旧互換の失効API。通常の管理には `/admin/revoke` を使う |
| POST | `/admin/issue` | トークン発行 |
| POST | `/admin/restore` | 保存済みplaceholderの復元 |
| POST | `/admin/revoke` | トークン失効 |
| GET | `/admin/mode` | 認証モードと対応能力 |
| GET | `/admin/status` | 未リリース（main）。認証プロキシの設定と期限内のセッション |
| GET / POST | `/admin/session` | 未リリース（main）。個別セッションの確認と変更 |

- 独立profileでは、管理用 `/admin/mode` の `independent_profile` がtrueで、`X-Cxd-Auth-Profile` と `X-Cxd-Connection-Version` ヘッダーに名前と接続世代を返します。
- `case_proxy` は外部ケース用であり、ローカルprofileではfalseです。
- この情報に実資格情報は含みません。
- profileは管理secret32byte以上・別admin listenerを必須とします。

## `GET /token`

```http
GET /token HTTP/1.1
X-Codex-Token: cdx-<64桁の16進数>
```

- 200のJSON本文を返します。
- APIキーモードの例です。

```json
{"api_key": "cdx-<64桁の16進数>", "container_name": "worker-name"}
```

OAuthモードでは次の情報を返します。

```json
{
  "oauth_access_token": "cdx-<64桁の16進数>",
  "oauth_id_token": "<dummy JWT containing selected account metadata>",
  "oauth_account_id": "<account ID>",
  "oauth_last_refresh": "<timestamp>",
  "container_name": "worker-name"
}
```

- `api_key` と `oauth_access_token` は提示した短命トークンと同じplaceholderです。
- 実access token・refresh token・ID tokenは返しません。
- ID欄はaccount ID・plan・FedRAMPフラグだけを持つ新規ダミーJWTです。
- 元の署名・任意claimは含みません。
- 正常応答には`Cache-Control: no-store`を設定します。
- 無効・欠落・期限切れのトークンは401、GET以外は405です。

## `POST /oauth/token`

- `CODEX_REFRESH_TOKEN_URL_OVERRIDE` から使うOpenAI OAuth更新の中継です。
- クライアントがカスタム認証ヘッダーを付けないため、短命トークンは `?cdx=...` に指定します。

```json
{
  "client_id": "<client ID>",
  "grant_type": "refresh_token",
  "refresh_token": ""
}
```

- リクエストのrefresh tokenをホストの本物に差し替え、OpenAIのOAuth endpointへ送ります。
- 成功応答は`access_token`（placeholder）と`id_token`（新規ダミーJWT）の2項目だけです。
- 実refresh tokenや、上流が追加した任意フィールドは返しません。
- 更新後の本物の認証情報はプロキシ側で保存します。
- 上流のエラーstatusは保持し、本文は`{"error":"<code>"}`へ置き換えます。
- `refresh_token_expired`・`refresh_token_reused`・`refresh_token_invalidated`・`invalid_grant`だけを正規化して保持し、それ以外は`oauth_refresh_failed`です。
- エラー本文に反射された資格情報や任意の説明文は返しません。
- 成功・上流エラー応答は`Cache-Control: no-store`とします。

| ステータス | 条件 |
|---|---|
| 400 | OAuthモードではない、または不正なリクエスト |
| 401 | 短命トークンが無効・欠落・期限切れ |
| 405 | POST以外 |
| 502 | 上流への転送失敗 |

## AI APIのHTTP・WebSocket

- `/v1/*` と `/chatgpt/*` は `Authorization: Bearer <短命トークン>` を要求します。
- `/anthropic/*` は `x-api-key` またはBearerで受け付けます。
- 両方を指定する場合は同じ値が必要です。

- 未発行・失効・期限切れ・重複・矛盾する認証を、上流へ接続する前に401で拒否します。
- HTTPとWebSocket upgradeに同じ検証を行います。
- 失効・期限切れ・置換時には、そのトークンの既存stream/tunnelも終了します。

| 経路・認証 | 上流 |
|---|---|
| `/v1/*`、OpenAI APIキー | `https://api.openai.com/v1/*` |
| `/v1/*`、ChatGPT OAuth | `https://chatgpt.com/backend-api/codex/*` |
| `/chatgpt/*` | `https://chatgpt.com/backend-api/*` |
| `/anthropic/*` | `https://api.anthropic.com/*` |

- ワーカー用の認証ヘッダーを除去し、プロバイダーに対応する実認証を注入します。
- ChatGPTではaccount IDも正しい値に上書きします。
- HTTPのhop-by-hopヘッダーを除去し、上流のstatus・bodyと必要なヘッダーを返します。
- SSEは逐次転送し、WebSocketは検証済み接続をトンネルします。

## `GET /health`

```json
{"status": "ok", "active_tokens": 3}
```

- **未リリース（main）** の `active_tokens` は、一時停止中、期限切れ、必要なクライアント証明書が未登録または期限切れのセッションを除きます。旧版はメモリ上の登録数を数えます。
- プロセスの応答を示します。上流 AI への疎通や利用枠は確認しません。

## 管理API

管理secretを設定した場合は、すべての `/admin/*` に次のヘッダーを付けます。

```http
X-Proxy-Admin-Secret: <管理secret>
```

不一致は401、指定メソッド以外は405です。

### `POST /admin/issue`

```json
{"container": "worker-name", "ttl": 3600}
```

- `container` は必須です。
- `ttl` の省略または0以下はプロキシの既定値を使います。
- 成功は200で `{"token": "cdx-..."}` を返します。
- 不正なJSONや空の名前は400です。
- 同じ名前へ再発行すると、前のリースとその接続を取り消します。

### `POST /admin/restore`

```json
{"container": "worker-name", "token": "cdx-<64桁の16進数>", "ttl": 3600}
```

- 停止ワーカーの保存済みplaceholderを再有効化します。
- 成功は204です。
- 不正な名前・形式・TTL、別ワーカーに割り当て済みのトークンは400です。
- 実APIキーは受け付けません。
- 通常は `oaiso vm start` が行います。

### `POST /admin/revoke`

- `?container=worker-name` で対象を指定します。
- 成功は200、名前の欠落は400です。
- 対象のリースと接続を取り消します。
- 旧data APIの `POST /revoke` も同じquery形式ですが、管理secretの検証はありません。
- 外部管理ツールは分離した `/admin/revoke` を使ってください。

### `GET /admin/mode`

```json
{
  "oauth_mode": true,
  "anthropic_available": false,
  "anthropic_oauth_mode": false,
  "worker_token_auth": true,
  "session_control": true
}
```

- `worker_token_auth` はワーカーのAI経路認証を実装していることを示します。
- 現行CLIはtrueでない旧プロキシを拒否します。
- [プロキシを更新・再作成](../operations.md#cliプロキシを更新する)してからワーカーを作成してください。

### 認証セッションの管理

**未リリース（main）**。`session_control: true` は、認証用プロキシの独立した管理ポートで、管理用の秘密情報を設定した場合に返します。
以下はそのポートだけで利用でき、すべての応答に `Cache-Control: no-store` が付きます。

| リクエスト | 成功時の応答 |
|---|---|
| `GET /admin/status` | 200。取得時刻、認証方式、制限、ワーカー名順の `sessions` |
| `GET /admin/session?container=demo` | 200。1 件の状態、期限、通信状況、モデル制限、設定時の利用枠と消費量 |
| `POST /admin/session` | 確認済みのセッションを変更。標準は 204、下記の拡張形式は 200 |

現行の CLI と TUI は `X-Oaiso-Console-Version: 2` を付けて拡張形式を要求します。ヘッダーを省くと従来の形式で応答します。

- `status` は `monitor` に `traffic`、`flights`、`events`、`alerts`、`diagnostics` を返します。履歴の `sequence` は同じ起動時刻 `started_at` の中で単調に増えます。[集計範囲と上限](../commands/proxy.md#通信と認証の問題を調べる)も参照してください。
- 各セッションに `traffic` が加わります。個別取得では該当する `alerts` と `diagnostics` も返します。プロバイダー全体の警告は `status` で確認します。
- 変更が成功すると `container`、`action`、`previous_revision`、変更後の `state` と `revision` を返します。`revoke` は `state` が `revoked` となり、`revision` を省きます。

変更時は次の JSON で `container` と `revision` を取得時の値に置き換えます。`revision` は操作対象を識別する値で、ワーカーの認証には使えません。

```json
{"container":"demo","revision":"REVIEWED_REVISION","action":"pause"}
```

- `action` は `pause`、`resume`、`disconnect`、`revoke` のいずれかです。[操作の影響と確認方法](../commands/proxy.md#認証プロキシの状態とセッションを操作する)を参照してください。
- 不正なクエリ、4 KiB を超える本文、項目の重複、未知の項目は 400 です。取得時に対象がなければ 404、変更時の期限切れ・世代不一致・操作拒否は 409 です。必要な相互 TLS 証明書の未登録・期限切れで変更できない場合は 422 です。
- 応答に API キー、OAuth トークン、ワーカーの短命トークン、秘密鍵は含めません。利用枠が有効でも読み取れない場合は `metered: true` のまま `usage` を省略します。

### 画面やワーカーを指定した状態取得

**未リリース（main）**。`GET /admin/mode` が `scoped_status: true` を返す場合、管理ポートで `X-Oaiso-Console-Version: 2` を付けて次の指定ができます。応答の `query` は取得条件、`status` はその条件での状態です。クエリを省くと従来の全体形式を返します。

| リクエスト例 | 取得する内容 |
|---|---|
| `GET /admin/status?view=summary` | プロキシの概要とセッション一覧 |
| `GET /admin/status?view=traffic&container=demo` | 現在のセッションの通信量と処理中の要求 |
| `GET /admin/status?view=alerts&container=demo` | 対象に関係する警告 |
| `GET /admin/status?view=diagnose&container=demo` | 対象に関係する警告と診断 |
| `GET /admin/status?view=events&container=demo&limit=20` | 対象の最新20件を古い順に表示 |

- `summary` 以外では `container` を省くと全体が対象です。`events` だけに必須の `limit` は1〜256です。未知の項目や重複した指定、不正な組み合わせは400です。
- `events` の `status.monitor.event_window` にある `first` と `last` は、ワーカーで絞る前の履歴の範囲です。履歴が空なら両方とも0です。
- 続けて監視するには、前回の `status.started_at`（UTC の RFC 3339、秒未満の桁も維持）と `last` を `started_at` と `after` に指定します。同じ起動中なら、`limit` を超えても残っている新着分を最大256件返します。再起動後は新しい履歴から `limit` 件まで返します。
