# 対話端末の接続・切断API

**日本語** | [English](../en/development/terminal-session-api.md)

**未リリース（main）**。[ワーカー管理](../commands/worker.md)から使える対話端末を、[Go API](../go-api.md)と[ローカルAPI v1](../local-api-sdk.md)で操作するための仕様です。対応するCLIとnodeを同じホストに導入してください。

VM AでCodexを実行したまま、同じVMの関連シェルで差分を確認したり、VM Bを操作したりできます。端末を閉じても、別のクライアントから実行中の各セッションに戻れます。

## 2台を切り替える例

| 操作 | APIで起こること | 利用者に見える結果 |
|---|---|---|
| `oaiso run --name a --agent codex --detach` | 端末付きで起動。接続数は0 | Codexは入力を待てる。ホストに戻る |
| `oaiso attach a` | Aのメイン端末に`control`で接続 | 現在の画面とカーソルが見える |
| `Ctrl+P`の後に`Ctrl+Q` | Aへの接続だけを`Detach` | 入力権が空く。Aの処理は継続 |
| `oaiso attach b` | 起動済みのBのメイン端末に接続 | Bのシェルを操作できる |
| Bから切断し、別の端末で`oaiso attach a` | 同じAのセッションに新しい接続を作成 | 離れている間の変更を反映した画面から続けられる |

- `exit`はシェルへの入力です。メインプロセスが終了すればVMも終了します。`Ctrl+C`はゲストへ送ります。
- 切断キーの判定とホスト端末の復元はCLI・TUIが担当します。APIに同じバイト列を書いた場合はそのままゲストへ送ります。
- CLIは名前を完全なワーカーIDに解決します。`--session`を省略した場合は`ListSessions`でメイン端末を選びます。選択後にVMが再起動したら、新しい端末には自動接続しません。
- タブの選択はクライアントごとに管理します。全利用者の操作先を変える`Switch`は設けません。貼り付け開始時に入力先を固定し、タブ切り替え後に残りを別のセッションへ送りません。
- タブを非表示にしても接続を保持すれば入力権は残ります。別の端末から操作する場合は、先に`Detach`で入力権を返します。

## 同じVMで関連シェルを開く

メイン端末に複数のシェルを関連付けられます。例えば、Codexを動かしたまま、シェルを1つ開いて`git diff`を確認し、もう1つでテストを実行できます。

次の`s1`、`s2`、`s3`は説明用の略記です。実際には`oaiso sessions a --json`で返された完全なIDを使います。TUIでは`F3`で端末一覧を開きます。タブを表示中は`Ctrl+P`を押してから`n`でシェルを開き、`[`と`]`で移動します。

```text
VM a
└── s1  Codex     (primary)
    ├── s2  Shell 1  (shell, parent_session_id=s1)
    └── s3  Shell 2  (shell, parent_session_id=s1)
```

| 操作 | 結果 |
|---|---|
| 端末一覧で`+ Shell`、または`oaiso shell a --parent s1` | 新しいシェル`s2`を作成して接続。親の画面と入力権はそのまま |
| もう一度`+ Shell` | 別のシェル`s3`を新しいタブで開く |
| `Shell 1`タブを選択 | 既存の`s2`を表示。切断済みなら同じIDに再接続 |
| `s2`で`Ctrl+P`の後に`Ctrl+Q` | `s2`の接続だけを解放。シェルと実行中の処理は継続 |
| `oaiso attach a --session s2` | `s2`の画面に戻る。終了済みならエラーを返し、代わりの端末を開かない |
| `s2`で`exit`、または`s2`に`TerminateSession` | `s2`だけが終了。`s1`と`s3`は継続 |

### 共有するものと分けるもの

| 対象 | 扱い |
|---|---|
| VM・ファイル | 同じファイルシステムとworkspaceを使う。書き込みは親や他のシェルからも見え、書き込み可能なホスト共有にも反映される |
| ユーザー・権限 | ワーカーと同じ実行ユーザー、マウント、資源制限、通信・認証ポリシーを使う。作成時に権限を追加しない |
| 作業ディレクトリ | 明示指定を優先。省略時はゲスト内で確認できた親の現在位置、取得できなければ`/workspace`。開始後の`cd`は操作したシェルだけに反映 |
| 端末 | シェルごとに別の疑似端末（PTY）、画面、入力権、入力連番、サイズを持つ。親へのキー入力でシェルを起動しない |
| シェルの状態 | 変数・編集中の入力・コマンド履歴は端末ごとに管理。親プロセスの環境や履歴をコピーしない。利用者のシェル設定が同じ履歴ファイルを指定した場合は共有され得る |

**VMとエージェントの寿命を分ける機能は保留です。** VMの停止条件は変えません。

- 親のデタッチや、エージェントを終了して元のシェルに戻った場合は、メインプロセスが動いている間、関連シェルを維持します。
- メインプロセスが終了してVMが停止すると、関連シェルもすべて終了します。シェルを残すための待機処理や自動再起動は追加しません。

## 何を保持するか

| 対象 | 識別子 | 有効な期間 |
|---|---|---|
| ワーカー | `worker_id`（完全ID） | 作成から削除まで。同じVMを停止・再起動しても同じ値 |
| セッション | `session_id` | メイン端末の起動ごと、関連シェルの作成ごとに新しい値。接続数が0でも継続 |
| 親との関係 | `parent_session_id` | 関連シェルが属するメイン端末のID。切断や再接続で変わらない |
| 接続 | `attachment_id` | `Attach`の成功から切断まで。接続したクライアントだけが使える |
| 画面の更新位置 | `cursor` | そのセッション内の更新を示す文字列。値は解釈せずに渡す。画面上のカーソル位置は`caret` |

端末付きKataワーカーにはメイン端末（`kind=primary`）が1つ、関連シェル（`kind=shell`）が0個以上あります。管理サービス（node）が各端末の状態と入出力を管理し、CLI・TUI・[Python／TypeScript SDK](../local-api-sdk.md)は同じ操作を使います。

1. `Create`では端末の設定を保存し、セッションはまだ作りません。`Start`または`Launch`で新しいメイン端末を作ります。
2. 起動検証とゲートの解放を終え、入力を受け付けられる状態で`running`にします。画面が出てもAIの処理成功は意味しません。
3. 切断、SSH切断、クライアント終了では接続だけを解放します。ゲストの標準入力を閉じず、停止シグナルも送りません。
4. 各セッションの終了後は`exited`と判明した終了コードをVMの次の起動または削除まで照会できます。VMを再起動しても関連シェルは再作成せず、古いIDで新しい端末を操作できません。

### 既存APIとの使い分け

| 目的 | 契約 |
|---|---|
| 起動済みのメイン端末・関連シェルを操作 | 新しい`Attach`。プロセスの作成、再起動、コマンドの再実行は行わない |
| 再接続できる別のシェルを作る | `CreateShellSession`で作成し、返されたIDで`Attach`。`TerminateSession`は関連シェルだけが対象 |
| 別のシェルを一時的に開く | 既存の`oaiso connect`（v0.0.6以降）とGoの`StartSession`（v0.0.2以降）は従来どおり別の実行。`Session.Close`や取消で終了 |
| 対話なしのバックグラウンド処理 | 既存の`StartJob`（v0.0.2以降）。切断後も継続し、`JobLogs`で出力を読む |
| VMを停止する | 既存の`Stop`。認証トークンの失効と停止処理を維持する。`Remove`は別操作 |

既存の端末なしのVMやジョブに、過去の対話画面を後付けできません。`ListSessions`は空の一覧を返します。`attach`は理由と`connect`の案内を表示し、自動で別のシェルを開きません。

## 起動時の指定

`--detach`は**起動直後に接続するか**を決めます。端末を用意するかは次のように分けます。

| 呼出し | 端末の選択 |
|---|---|
| Goの`LaunchRequest.Terminal == nil` | 現行の動作。`Agent`が空なら待機用ワーカー |
| `Terminal: &cxd.TerminalOptions{}` | 再接続可能。`Agent`が空なら対話シェル、`"codex"`／`"claude"`ならそのエージェント |
| CLIの`run`／`run --detach` | 通常の対話シェルと対話エージェントは端末付き。前面起動は続けて`Attach` |
| `--exec`・位置引数のコマンド・`--headless`での単発実行 | 現行の実行方式を維持。バックグラウンド実行に入力待ちを追加しない |
| `--task`／`--task-file`で初期指示を渡す場合 | 既定では従来どおり。対話を続ける場合は`--terminal=on`を指定。`--headless`との併用は拒否 |

- `Terminal`は省略可能なポインタとし、未指定時はJSONから省きます。既存の`RequestID`照合に使うバイト列を維持します。
- CLIではエージェントとコマンドの優先順位を解決してから判定します。`--terminal=on`と単発実行の組合せは拒否します。`--terminal=off`は従来の実行方式を選びます。
- 初期サイズは`Cols`と`Rows`で指定します。両方0なら80列×24行に正規化します。片方だけ0は拒否します。初期サイズと端末の有無は作成条件に含め、起動後のリサイズは含めません。
- 同じ`RequestID`と同じ条件の再送では、既存のワーカーを照合します。端末指定の変更は`conflict`です。`Launch`の戻り値は従来の`Worker`のままです。
- 前面の`run`が終了を見届けた場合の自動削除と`--keep`は維持します。起動確定後に切断した場合は`--detach`と同じ保持条件です。接続失敗を理由にVMを削除しません。

ローカルAPIで起動する場合の`launch.params`の例です。`open`で機能対応を確認済みとし、`ProjectDir`はホスト上の共有対象を表します。起動に成功したら、返された`Worker.ID`で`list_sessions`を呼びます。

```json
{
  "request": {
    "RequestID": "project-a/interactive/1",
    "ProjectDir": "/srv/work/project-a",
    "Agent": "codex",
    "Terminal": {"Cols": 120, "Rows": 32}
  }
}
```

## Go APIとローカルAPIの対応

`c`は`*cxd.Client`、`ref`は`SessionRef{WorkerID, SessionID}`、`a`は新しい`*Attachment`です。`ctx`は各呼出しの期限と取消に使います。

| Go API | ローカルAPI v1 | 成功時の戻り値 |
|---|---|---|
| `c.ListSessions(ctx, workerID)` | `list_sessions` | `[]SessionInfo`。対象VMの直近の起動に属するメイン端末と関連シェル |
| `c.GetSession(ctx, ref)` | `get_session` | `SessionInfo`。指定したセッションだけを照会 |
| `c.CreateShellSession(ctx, parent, req)` | `create_shell_session` | 関連シェルの`SessionInfo`。接続はまだ作らない |
| `c.TerminateSession(ctx, ref)` | `terminate_session` | 指定した関連シェルの終了を確認し、`SessionInfo`を返す |
| `c.Attach(ctx, ref, AttachOptions{Mode: Control})` | `attach` | 接続`a`とその時点の全画面`Screen` |
| `a.Snapshot(ctx)` | `snapshot` | 現在の全画面`Screen`。入力権は変えない |
| `a.ReadFrame(ctx, after, wait)` | `read_frame` | `Frame`。指定位置より後の画面更新、待機終了、またはプロセス終了 |
| `a.WriteInput(ctx, seq, data)` | `write_input` | 受け付けた`seq`とバイト数`accepted` |
| `a.Resize(ctx, size)` | `resize` | 適用後の`Size{Cols, Rows}` |
| `a.Detach(ctx)` | `detach` | 接続の解放。Goの`a.Close()`も同じ意味 |

- `SessionInfo`は`worker_id`、`session_id`、`kind`、`state`、`cols`、`rows`、`has_controller`、`observer_count`、任意の`exit_code`を返します。入力内容、画面、他の接続IDは含めません。
- `kind=shell`では`parent_session_id`が必須です。`kind=primary`では省略します。入力権と閲覧数はセッションごとに管理します。
- `state`は`starting`、`running`、`exited`、`unknown`です。接続を受け付けるのは`running`だけです。状態不明や終了コード未確定を成功扱いしません。
- ローカルAPIでは`ref`を`worker_id`と`session_id`で指定します。接続後の操作には同じパイプ上で受け取った`attachment_id`を使います。nodeで毎回ワーカー、起動世代、接続元と権限を照合します。
- `a.Done()`は接続の終了を通知します。プロセスの終了は`ReadFrame`か`GetSession`で確認します。
- `Attach`成功後の接続は呼出し用`ctx`の終了後も有効です。`ReadFrame`の取消はその待機だけを解除します。`Client.Close`や専用パイプの終了は、そのクライアントの接続をすべて解放します。

### Goの型と戻り値

`cxd`パッケージ内での型を示します。エラー時に`Attach`から有効な接続を返しません。

```go
type SessionRef struct{ WorkerID, SessionID string }
type ShellSessionRequest struct {
	ShellRequestID string
	Shell          string
	WorkingDir     string
	Cols, Rows     uint16
}
type TerminalOptions struct{ Cols, Rows uint16 }
type Size struct{ Cols, Rows uint16 }
type AttachMode string

const (
	Control AttachMode = "control"
	Observe AttachMode = "observe"
)

type AttachOptions struct{ Mode AttachMode }
type WriteResult struct {
	Seq      uint64
	Accepted int
}

func (c *Client) ListSessions(ctx context.Context, workerID string) ([]SessionInfo, error)
func (c *Client) GetSession(ctx context.Context, ref SessionRef) (SessionInfo, error)
func (c *Client) CreateShellSession(ctx context.Context, parent SessionRef, req ShellSessionRequest) (SessionInfo, error)
func (c *Client) TerminateSession(ctx context.Context, ref SessionRef) (SessionInfo, error)
func (c *Client) Attach(ctx context.Context, ref SessionRef, opts AttachOptions) (*Attachment, Screen, error)
func (a *Attachment) Snapshot(ctx context.Context) (Screen, error)
func (a *Attachment) ReadFrame(ctx context.Context, after string, wait time.Duration) (Frame, error)
func (a *Attachment) WriteInput(ctx context.Context, seq uint64, data []byte) (WriteResult, error)
func (a *Attachment) Resize(ctx context.Context, size Size) (Size, error)
func (a *Attachment) Detach(ctx context.Context) error
func (a *Attachment) Close() error
func (a *Attachment) Done() <-chan struct{}
```

### 関連シェルの作成と終了

`create_shell_session`の`params`例です。Goの`parent`には親のワーカーIDとセッションIDを渡します。親に接続していないときも、権限があれば作成できます。

```json
{
  "worker_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "parent_session_id": "s1",
  "shell_request_id": "review-1",
  "shell": "bash",
  "working_dir": "/workspace",
  "cols": 120,
  "rows": 32
}
```

1. 新規作成時は、同じVMの今回の起動に属する`running`のメイン端末を親に指定します。初版では関連シェルを親にできません。作成中にVMが停止・再起動しても、新しい起動には引き継ぎません。
2. `shell`は`auto`（省略時）、`sh`、`bash`、`zsh`から選びます。`auto`は`connect`と同じ`/bin/sh`です。`working_dir`を指定する場合は、ゲスト内の利用可能な絶対パスが必要です。パスは`/`から始め、`..`や末尾の余分な`/`を含めず、4096バイト以内にします。初期サイズの規則はメイン端末と共通です。
3. `shell_request_id`は親ごとに一意な作成要求IDです。空白だけの値を避け、UTF-8で1〜256バイトにします。応答消失時は同じ親・同じID・同じ指定で照合します。処理中は`in_progress`、作成済みなら終了後も同じセッションを返し、指定変更は`conflict`です。作業位置の自動選択は初回だけ行います。
4. 返された`session_id`（例では`s2`）で`Attach`します。接続の失敗や切断でシェルを作り直しません。再接続には`ListSessions`から既存のIDを選びます。
5. `terminate_session`は`worker_id`と対象シェルの`session_id`を受け取ります。終了済みなら保持中の結果を返します。応答を失った場合は`GetSession`で照合します。親・他のシェル・別のバックグラウンドジョブには停止要求を送りません。

作成直後の`result`例です。`session_id`は新しいシェル、`parent_session_id`は元の端末を指します。

```json
{
  "worker_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "session_id": "s2", "kind": "shell", "parent_session_id": "s1",
  "state": "running", "cols": 120, "rows": 32,
  "has_controller": false, "observer_count": 0
}
```

### 入力の競合と切断

| 権限 | 全画面・更新の取得 | 入力・サイズ変更 | 同時接続 |
|---|---|---|---|
| `control` | 可 | 可 | 各セッションに1つ。使用中は`busy` |
| `observe` | 可 | 不可 | 複数。上限に達したら`capacity` |

1. `mode`は必須です。入力権の取得と初期画面の確定を一括で行います。失敗時に入力権を残しません。使用中の接続を追い出したり、自動で閲覧に変更したりしません。
2. 入力・リサイズ・切断は接続ごとに順序を確定します。`Detach`の成功後は古い接続から新しい入力を受け付けません。すでに端末へ渡した入力は取り消せません。
3. 同じ接続の`Detach`は再度呼べます。後から取得した入力権は解放しません。切断した接続で待機中の`ReadFrame`は終了し、別の接続は維持します。
4. 入力は非空のバイト列です。`seq`は接続ごとに1から始まる連番です。ローカルAPIでは最大`2^53-1`です。重複、欠番、入力の並行送信は受け付けません。SDKは入力を直列化します。
5. 書き込み成功は端末への全バイトの引き渡しを表します。コマンドの実行や承認完了は判定できません。途中失敗や応答消失では自動再送せず、未送信分を破棄します。再接続後に画面と処理結果を確認してから入力を再開します。

### 再接続時の画面

ログ末尾だけでは、カーソル移動、行の上書き、全画面アプリの表示を復元できません。nodeが接続数0の間も疑似端末（PTY）の出力を読み、通常画面と代替画面を更新します。端末属性や位置の問い合わせに対する応答もnodeに集約します。

| データ | 内容 |
|---|---|
| `Screen` | `cursor`、`cols`、`rows`、`caret`（行・列・表示有無）、`alternate`、入力モード、全表示行、復元状態`complete` |
| 表示行 | 0始まりの行番号と左から並ぶセル。文字列、占有幅、前景色・背景色、装飾を持つ。空行の置換で古い文字を消す |
| `Frame` | `kind`、要求時の`after`、適用後の`cursor`と種類別の内容。差分は変更行全体と変更後のカーソル・入力モードを含む |

1. `Attach`は全画面とその更新位置を同時に返します。例えば`cursor="r41"`なら、最初の読取りは`after="r41"`です。応答が届く間の更新も次の読取りに含めます。
2. `kind=patch`では`after`が手元の位置に一致する場合だけ変更行を置き換えます。適用後に`cursor`を進めます。差分は複数の更新をまとめられます。
3. サイズ・代替画面・`complete`の変更時と差分の保持上限を超えた場合は`kind=replace`で全画面を返します。別セッション由来の位置は拒否します。順序が分からない場合は`Snapshot`から再開します。
4. 指定時間に更新がなければ`kind=idle`で位置を維持します。自然終了時は最終画面の更新を渡してから`kind=exit`と判明した終了コードを返します。通信断を`exit`として扱いません。
5. UTF-8や端末制御列の分割受信に対応し、全角文字の幅や結合文字を扱います。極端に長い絵文字の組合せや装飾は簡略化する場合があります。貼り付け・カーソルキーのモードも復元します。過去の制御列をホスト端末へ再送しません。

画面APIが返すのは現在の表示範囲です。全出力の保存、スクロール履歴、エージェントの会話履歴は保証しません。`Snapshot`は[ディスクの復元点](../guides/disk-checkpoint.md)と独立です。

## Python・TypeScriptからの利用

[ローカルAPI v1](../local-api-sdk.md)の専用パイプで、1要求につき1応答を返します。`open`の`node.Features`の`terminal-sessions-v1`と、`methods`の対象操作を確認します。未対応なら端末付き起動の前にエラーを返します。

下は関連シェル`s2`へ接続して`pwd`とEnterを送り、出力を読んで離れる場合の**NDJSON要求例**です。IDと更新位置は架空です。各行の成功を確認してから次へ進みます。

```text
{"version":1,"id":1,"method":"open","params":{"options":{}}}
{"version":1,"id":2,"method":"list_sessions","params":{"worker_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
{"version":1,"id":3,"method":"attach","params":{"worker_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","session_id":"s2","mode":"control"}}
{"version":1,"id":4,"method":"write_input","params":{"attachment_id":"a1","seq":1,"data":"cHdkDQ=="}}
{"version":1,"id":5,"method":"read_frame","params":{"attachment_id":"a1","after":"r41","wait_ms":1000}}
{"version":1,"id":6,"method":"detach","params":{"attachment_id":"a1"}}
```

- `id=2`の結果から`session_id`を選びます。`id=3`の`result.attachment_id`と`result.screen.cursor`を後続の操作に使います。`data`は`pwd\r`のbase64です。
- `get_session`は`worker_id`と`session_id`、`snapshot`は`attachment_id`を指定します。`resize`は`attachment_id`、`cols`、`rows`を指定します。各操作の戻り値を直接`result`に入れます。
- `write_input`の成功例は`{"seq":1,"accepted":4}`、`detach`の成功例は`{"ok":true}`です。いずれも`result`部分だけを示しています。
- `id=5`の1回で結果が出そろう保証はありません。表示を続ける間は更新位置を渡して読取りを繰り返します。要求の`id`、入力の`seq`、画面の`cursor`、起動の`RequestID`は別の値です。
- Pythonの`read_frame`／`write_input`、TypeScriptの`readFrame`／`writeInput`が位置と連番を管理します。入力には`bytes`／`Uint8Array`を使い、SDKがbase64へ変換します。
- 関連シェルの作成・終了は、Pythonでは`create_shell_session`／`terminate_session`、TypeScriptでは`createShellSession`／`terminateSession`を使います。再接続・画面操作はメイン端末と共通です。
- [JSON Schema](https://github.com/pacificbelt30/sandbox-oasis/blob/main/api/local-v1/schema.json)で型と上限を確認できます。nodeの内部HTTP経路は公開APIの対象外です。

**初期画面と更新の応答例**。再接続前に`s2`を12列×2行に縮めた例です。実際の応答はそれぞれ1行です。先に`id=3`で全画面を受け取ります。

```json
{
  "version": 1, "id": 3,
  "result": {
    "attachment_id": "a1",
    "screen": {
      "cursor": "r41", "cols": 12, "rows": 2,
      "alternate": false, "complete": true,
      "lines": [
        {"row": 0, "runs": [{"text": "$", "width": 1}]},
        {"row": 1, "runs": []}
      ],
      "caret": {"row": 0, "col": 2, "visible": true},
      "modes": {"bracketed_paste": true, "application_cursor": false}
    }
  }
}
```

`id=5`で先頭行が`/workspace`に変わります。`lines`に含まれない行はそのまま残します。

```json
{
  "version": 1, "id": 5,
  "result": {
    "kind": "patch", "after": "r41", "cursor": "r42",
    "lines": [{"row": 0, "runs": [{"text": "/workspace", "width": 10}]}],
    "caret": {"row": 1, "col": 0, "visible": true},
    "modes": {"bracketed_paste": true, "application_cursor": false}
  }
}
```

`runs`は同じ表示属性の連続したセルです。`width`は表示列数です。属性の省略は既定の色・装飾を表し、行末の空きは空白で埋めます。`replace`では`screen`を丸ごと差し替え、`exit`では確定した場合だけ`exit_code`を返します。

`fg`と`bg`は`#rrggbb`形式、`attrs`は太字1、薄字2、斜体4、下線8、反転16、取り消し線32のビット和です。`caret.row`と`caret.col`は0始まりです。

### 上限

| 項目 | 上限 |
|---|---|
| 端末サイズ | 各辺1以上、最大320列×120行。範囲外は変更前に拒否 |
| 入力 | 1回64 KiBまで。SDKは大きな貼り付けを分割し、応答を待って次を送る |
| 画面更新 | `after`は必須。`wait_ms`は0〜1000の整数。省略時と0は即時取得。1接続で待機中の読取りは1件まで |
| 待機と操作の両立 | 既存の同時16呼出しのうち待機読取りは最大8件。入力や切断に枠を残す |
| 閲覧と差分 | 1セッションに閲覧8接続。行ごとに最新の変更を保持し、前回の位置から出力が1 MiBを超えた場合は全画面で再開 |
| 関連シェル | VMの起動ごとに同時8件、終了済みや結果不明の作成記録を含めて通算128件 |
| 自然終了後の画面 | 接続ごとに`exit`の受取りか切断まで保持。最大30秒で解放。再起動・削除時はすぐに破棄 |

既存の要求1 MiB・応答4 MiBの上限を守ります。全画面が収まるようセルと装飾の表現を制限します。表示の遅い接続や診断ログの保存上限で、ゲスト出力の読取りを止めません。

## 失敗と復旧

| 状況 | 応答と復旧 |
|---|---|
| 非対応の版・機能 | `version_mismatch`。端末なしの起動への自動変更を禁止 |
| 関連シェルを親に指定、またはメイン端末に`TerminateSession` | `invalid_argument`。VMと全セッションは変更しない |
| 関連シェルの作成・終了権限がない | `permission_denied`。閲覧権や端末IDだけでは実行できない |
| シェルの作成枠を使い切った | `capacity`。既存のシェルを終了・再利用せず、一覧を確認できるようにする |
| 入力権を使用中 | `busy`。`observe`を選ぶか、先の接続が切断されるまで待つ |
| 閲覧接続からの入力・リサイズ | `permission_denied`。端末への副作用なし |
| 別VMのID、再起動前のセッション、失効した接続 | `not_found`。同じ接続への`detach`の再送だけは成功。`ListSessions`で照合して接続し直す |
| 起動中・状態不明の端末へ接続 | `in_progress`。照合が済むまで入力不可 |
| 終了した端末への新しい接続・入力 | `not_found`。保持期間内は`GetSession`で終了状態を確認 |
| 入力の重複・欠番、不正な位置やサイズ | `invalid_argument`。入力を自動修正して送り直さない |
| `Attach`の応答消失 | 同じパイプが生きていれば、下記の方法でその接続だけを解放する |
| 入力や変更の成否が不明 | `outcome_unknown`またはSDKの`transport_lost`。`requires_reconciliation`を確認し、再送せず結果を照合 |

### 接続の応答だけを失ったとき

`detach`には`attachment_id`と`attach_call_id`のどちらか一方を指定します。後者は同じパイプ上で先に送った`attach`の要求番号です。例えば上の`id=3`の応答を受け取れなければ、`id=4`以降の入力を送らず、次の要求を送ります。

```json
{"version":1,"id":4,"method":"detach","params":{"attach_call_id":3}}
```

- 受付順に接続要求を登録します。処理中なら取り消し、完了済みならその接続だけを解放します。成功応答の後に古い要求が入力権を取得することはありません。遅れて届いた`attach`の応答をクライアントは破棄します。
- パイプ自体が切れた場合は、そのパイプの接続がすべて解放されます。別のパイプで同じ番号を使っても、元の接続は操作できません。

### nodeの再起動とVMの停止

- node再起動では全接続を無効化します。照合で同じ稼働中のプロセスと確認できた場合だけ`session_id`を維持し、新しい接続を受け付けます。復旧のためにVMを作り直しません。
- 画面を完全に再構成できなければ`complete=false`を返します。古いログを完全な画面として表示せず、クライアントに再描画が必要と伝えます。通常のクライアント切断では画面を保持します。
- `Stop`、`Quarantine`、`Remove`では全セッションへの入力受付と接続を閉じ、新しいシェルの作成も拒否します。隔離後は再接続を拒否します。削除時は画面・接続情報・シェル作成記録を回収します。
- 利用者の入力が成功したときに管理側の最終活動時刻を更新します。閲覧、画面取得、端末の自動応答は活動に数えません。[idle回収と最大寿命](../sandbox-features.md)は切断後も適用され、入力で最大寿命や認証期限は延びません。

### 権限と記録

- 既存の信頼済みホストと管理ソケットの権限を前提にします。`observe`はその接続の操作制限です。利用者ごとの認可は組み込み元で行います。
- 関連シェルの作成はゲスト内でのコマンド実行です。既存の`Exec`と同じ検証を通し、作成・終了の認可を端末の閲覧や入力の権限とは別に確認します。
- ゲストの出力を信頼せず、制御列の長さ、セルの文字数、解析用メモリに上限を設けます。クリップボードなどホストへの操作は中継せず、表示テキストに制御文字を通しません。
- 起動検証を通った管理対象ワーカーだけに接続します。認証専用VM、Proxy、管理ソケットや認証用の標準入力は対象外です。従来の入力・リサイズ経路からも入力権の制限を迂回できないようにします。
- 画面には利用者が入力した秘密が映る可能性があります。追加の画面履歴はメモリ内に限定し、入力、画面、接続IDを監査・エラー・診断へ記録しません。既存のワーカーログにはゲストが表示した内容が残り得ます。

## 検証項目

[実Kataの受け入れ手順](../testing.md)では`TestKataTerminalSessions`と`TestKataGoAPI`を選びます。以下は確認項目で、実施済みの範囲は各試験の記録を参照してください。

1. 実Kataの2台で画面を切り替え、シェル変数・作業ディレクトリ・PID・入力途中の文字列を保持し、別のVMへ入力が混ざらないことを確認する。
2. Codex／Claude Codeを接続数0で起動し、初回接続・前面からの切断・SSH切断後の再接続で同じプロセスが継続することを確認する。
3. 全角・結合文字、貼り付け、代替画面、リサイズ、更新中の接続、差分上限超過、最終出力と終了の順序を実端末で確認する。
4. 2つの入力権取得の競合、切断直後の古い入力、閲覧からの書き込み、応答消失と重複送信をGoと両SDKで検査する。`attach_call_id`で処理中の接続だけを取り消し、別タブの入力権を保つ。
5. node再起動とVM再起動を分けて検査する。隔離・期限切れ・削除後の接続拒否、不要な画面情報の回収、旧APIの切断動作と起動要求の互換性を確認する。
6. 同じ親に関連シェルを2つ作り、親の切断後に両方へ再接続する。ファイルの共有、別々の作業位置・入力・サイズ、一方だけの終了、メイン端末の終了要求の拒否を確認する。
7. 作成応答の消失・再送でシェルが増えず、作成とVM停止が競合してもシェルが残らないことを確認する。関連シェルが実行中でも、メインプロセス終了時にVMと全シェルが終了することを検査する。
