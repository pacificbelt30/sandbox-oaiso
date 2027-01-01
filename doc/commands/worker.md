# ワーカー管理コマンド — ps / start / exec / wait / stop / rm / logs

> **日本語** | [English](../en/commands/worker.md)
>
> [← コマンドリファレンス一覧](../commands.md)

---

## `oaiso ps` — ワーカー一覧

実行中のコンテナを一覧表示します。
絞り込み・並び替え・構造化出力・snapshot比較はv0.0.6以降で利用できます。

```bash
oaiso ps [OPTIONS]
```

| オプション | 省略形 | デフォルト | 説明 |
|---|---|---|---|
| `--all` | `-a` | `false` | 停止済みのコンテナも含めて表示 |
| `--filter` | `-f` | | 文字列または `field:value` で絞り込み |
| `--sort` | | `name` | `name` / `status` / `newest` / `oldest` / `branch` / `policy` |
| `--format` | | `table` | `table` / `json` / `csv` |
| `--wide` | `-w` | `false` | 全列を省略せず表示 |
| `--columns` | | | 表示列をカンマ区切りで選択 |
| `--summary` | | `false` | 状態・イメージ・ポリシー別の集計を表示 |
| `--save-snapshot` | | | 現在の状態を0600のJSONへ保存 |
| `--compare-snapshot` | | | 保存状態との差分だけを表示 |

**`oaiso ps -a` の出力例（名前・経過時間・タスク・イメージは説明用）：**

```text
NAME               STATUS      UPTIME  BRANCH  TASK            IMAGE              POLICY
add-tests          ✅ running  5m      -       Add unit tests  codex-dock:latest  approve-for-me
codex-calm-beacon  ⏹ exited   2m      main    (interactive)   codex-dock:latest  interactive
```

- `✅ running`：実行中。タスク成功の意味ではない。
- `⏹ exited`：終了済み。`ps -a` で表示し、ログと終了コードを確認。
- `BRANCH` の `-`：worktree用のブランチ情報なし。
- `UPTIME`：最後の開始からの経過時間。終了後も増えます。
- ワーカーがない場合：列見出しだけを表示。

**v0.0.8以降**では、対応nodeの実際の開始・終了時刻を一覧に反映します。再起動すると開始時刻が変わり、snapshot比較やTUIの活動欄でも再起動を検出します。時刻通知に未対応の旧nodeは従来の作成時刻を使います。不正なfilter・sort・列名・出力形式は、nodeへの接続やsnapshot保存の前に拒否します。

```bash
oaiso ps -a --filter 'status:running !policy:restricted' --sort newest --wide
oaiso ps -a --format json --pretty
oaiso ps -a --save-snapshot ~/.local/state/oaiso/instances.json
oaiso ps -a --compare-snapshot ~/.local/state/oaiso/instances.json
```

**v0.0.8以降**：snapshot比較も`--format csv`に対応します。保存済みsnapshotに対して実行します。

```bash
oaiso ps -a --compare-snapshot ~/.local/state/oaiso/instances.json --format csv
```

列は`change,id,name,field,before,after`です。属性の変更ごとに1行を出し、追加・削除は属性欄が空の1行です。変更がなければヘッダーだけを出します。通常の一覧CSVの列とは異なります。

## 実行中の対話端末に戻る

**未リリース（main）**。[Kataホストの準備](../setup.md)を済ませ、対応するワーカーイメージを使います。共有してよいプロジェクトで、AI認証と一般通信を無効にしたシェルを起動します。ゲストから現在のディレクトリのファイルを変更できます。

```bash
oaiso run --name work-a --agent shell --no-ai --no-internet --detach
oaiso sessions work-a
oaiso attach work-a
```

1. `sessions`に`primary`が`running`で表示されることを確認します。接続したシェルでコマンドを途中まで入力します。
2. `Ctrl+P`を押して離し、続けて`Ctrl+Q`を押します。入力権を解放してホストに戻ります。`Ctrl+C`はゲストへ送ります。端末の接続が切れた場合もVMは動作を継続します。
3. 別のVMが起動済みなら`oaiso attach work-b`で移れます。切断して`oaiso attach work-a`で戻ると、元の画面と入力途中の行が残っています。

### 操作する端末を選ぶ

| コマンド | 動作 |
|---|---|
| `oaiso sessions work-a --json` | 端末の完全ID、状態、サイズ、入力権の使用状況、閲覧数、関連シェルの親を取得 |
| `oaiso attach work-a --observe` | メイン端末を閲覧。入力とサイズ変更は不可。各端末の操作は1接続、閲覧は8接続まで |
| `oaiso shell work-a --shell bash --workdir /workspace` | 別のログインシェルを作成して接続。同じキーで切断可能。`--parent ID`で親を固定し、`--request-id ID`で同じ条件の作成要求を照合できる |
| `oaiso attach work-a --session ID` | 完全IDを指定して関連シェルに戻る。`--observe`も指定可能 |
| `oaiso sessions work-a --terminate ID` | 関連シェルを強制終了。未保存の作業が失われる可能性がある。メイン端末は指定不可 |

関連シェルはVM・作業ファイル・権限を共有し、画面、入力、作業位置を個別に持ちます。メインシェルで`exit`するとVMが停止し、関連シェルもすべて終了します。例のVMを回収するには成果を保存し、稼働中なら`oaiso stop work-a`で停止してから`oaiso rm work-a`を実行します。

認証Proxyを設定済みなら`oaiso run --name agent-a --agent codex --detach`で対話エージェントを起動できます。Claude Codeは`--agent claude`を指定します。前面で対話起動した`run`からも同じキーで切断できます。最初の前面起動中にメインの終了を確認した場合は、`--keep`がなければ通常どおり回収します。切断後に`attach`しても自動削除は行いません。再起動時の扱いや上限は[対話端末API](../development/terminal-session-api.md)を参照してください。端末のない既存ワーカーには`connect`で一時シェルを開けます。

## `oaiso connect` — 対話shellで接続

利用可能：**v0.0.6以降**。

```bash
oaiso connect worker-name
oaiso connect --start --shell zsh worker-name
```

- メインAgentへattachせず、新しいPTY execを作ります。
- `exit`するとホストへ戻り、Agentとワーカーは継続します。
- 停止済みワーカーは既定では拒否し、`--start` のときだけ先に起動します。
- `--workdir` と反復可能な `--env KEY=value` を指定できます。

---

## `oaiso start` — ワーカーの再起動

```bash
oaiso start NAME_OR_ID
```

- 停止済みワーカーを同じID・workspaceで再起動します。
- Kataの起動検証をやり直し、保存済みplaceholderを復元してから処理を解放します。
- プロキシIPが変わった場合は再起動を拒否するため、新しいワーカーを作成してください。
- Kata VM の台帳を指定して復旧する場合は、従来の `oaiso vm start` も使えます。

## `oaiso exec` — 既存ワーカーでの実行

```bash
oaiso exec --timeout 30s worker-name -- npm test
oaiso exec --json worker-name -- sh -c 'echo ok; echo warning >&2'
oaiso exec -i worker-name -- cat < input.txt
```

**2つ目のJSON実行例の出力**

```json
{"exit_code":0,"stdout":"ok\n","stderr":"warning\n"}
```

- `stderr` に文字列があっても、この例の終了コードは `0`。成功・失敗は `exit_code` で判断。

- 標準出力と標準エラーは別々に転送され、`oaiso exec` はゲストの終了コードをシェルへ返します。
- タイムアウトは124、Ctrl+Cによる取消は130です。
- `--json` は `exit_code`、`stdout`、`stderr`、失敗時の `error` を返します。
- メモリ使用を抑えるため、JSON出力は各ストリーム8 MiBまでです。

## `oaiso wait` — 終了待ち

```bash
exit_code=$(oaiso wait --timeout 5m worker-name)
oaiso wait --json worker-name
```

**JSON形式で、正常終了したワーカーを待った場合**

```json
{"exit_code":0}
```

- ワーカーの終了コードを表示します。
- `exit_code: 0`：ワーカーのメインプログラムが正常終了。
- `wait` 自体は、正常に待機できれば終了コード `0`。ワーカーの成功・失敗は表示された値で判断。
- 待機タイムアウトは124、Ctrl+Cは130です。

## `oaiso stop` — コンテナの停止

実行中のコンテナを停止します。

```bash
oaiso stop [NAME|ID...] [OPTIONS]
```

| オプション | 省略形 | デフォルト | 説明 |
|---|---|---|---|
| `--all` | `-a` | `false` | 実行中の全コンテナを停止 |
| `--timeout` | `-t` | `10` | 強制停止までの待機時間（秒） |

**使用例：**

```bash
# 特定のコンテナを停止
oaiso stop codex-brave-atlas

# 複数のコンテナを停止
oaiso stop codex-brave-atlas codex-calm-beacon

# 全コンテナを停止
oaiso stop --all
```

> コンテナ停止時に Auth Proxy の短命トークンも自動的に失効します。
> 詳細は [トークンライフサイクル](../auth-proxy/tokens.md) を参照してください。

---

## `oaiso rm` — コンテナの削除

停止済みのコンテナを削除します。

```bash
oaiso rm [NAME|ID...] [OPTIONS]
```

| オプション | 省略形 | デフォルト | 説明 |
|---|---|---|---|
| `--force` | `-f` | `false` | 実行中のコンテナも強制削除 |

**使用例：**

```bash
# 停止済みコンテナを削除
oaiso rm codex-brave-atlas

# 実行中のコンテナを強制削除
oaiso rm --force codex-brave-atlas
```

---

## `oaiso logs` — ログの表示

コンテナのログを表示します。

```bash
oaiso logs NAME|ID [OPTIONS]
```

| オプション | 省略形 | デフォルト | 説明 |
|---|---|---|---|
| `--tail` | `-n` | `100` | 末尾から表示する行数 |
| `--follow` | `-f` | `false` | ログをリアルタイムで追跡する |

**使用例：**

```bash
# 直近 100 行を表示
oaiso logs codex-brave-atlas

# リアルタイムでログを追跡
oaiso logs codex-brave-atlas --follow

# 直近 50 行を表示
oaiso logs codex-brave-atlas --tail 50
```

---

## 関連ドキュメント

- [TUI ダッシュボード](ui.md) — コンテナの一元管理
- [`oaiso run`](run.md) — コンテナの起動
- [クイックスタート](../getting-started.md) — 後片付けの手順

VMの実プロセス・cgroupと台帳の照合は[VM管理](../vm.md)を参照してください。
