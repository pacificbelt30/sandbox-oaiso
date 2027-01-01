# Terminal attach and detach API

[日本語](../../development/terminal-session-api.md) | **English**

**Unreleased (main)**. Use the [Go API](../go-api.md) or [local API v1](../local-api-sdk.md) to operate the interactive terminals described in [worker management](../commands/worker.md). Install matching CLI and node builds on the same host.

While Codex runs in VM A, a user could inspect changes in a related shell in the same VM or work in VM B. After closing the terminal, another client could reconnect to each running session.

## Switching between two VMs

| Action | API behavior | User experience |
|---|---|---|
| `oaiso run --name a --agent codex --detach` | Start with a terminal and zero attachments | Codex can wait for input. The host prompt returns |
| `oaiso attach a` | Attach to A's primary terminal in `control` mode | See the current screen and caret |
| `Ctrl+P` followed by `Ctrl+Q` | `Detach` from A | Release input control. Work continues in A |
| `oaiso attach b` | Attach to B's already running primary terminal | Use B's shell |
| Detach from B and run `oaiso attach a` from another terminal | Create a new attachment to the same session in A | Resume on the screen updated while away |

- The shell interprets `exit`. The VM exits when its primary process exits. The guest receives `Ctrl+C`.
- The CLI and TUI handle the detach shortcut and restore the host terminal. Writing the same bytes through the API sends them to the guest unchanged.
- The CLI resolves the name to a full worker ID. When `--session` is omitted, it selects the primary terminal through `ListSessions`. If the worker restarts after selection, it must never attach to the new terminal automatically.
- Each client owns its tab selection. There is no global `Switch` operation. Pin the destination when a paste starts. Never redirect the rest of a paste to another session after switching tabs.
- A hidden tab retains control while attached. Use `Detach` first to release control for another terminal.

## Opening a related shell in the same VM

A primary terminal can have several related shells. For example, while Codex runs, open one shell to inspect `git diff` and another to run tests.

The examples abbreviate session IDs as `s1`, `s2` and `s3`. Use the full IDs from `oaiso sessions a --json`. In the TUI, `F3` opens the terminal list. In the tab view, press `Ctrl+P` followed by `n` to open a shell, or by `[` or `]` to switch tabs.

```text
VM a
└── s1  Codex     (primary)
    ├── s2  Shell 1  (shell, parent_session_id=s1)
    └── s3  Shell 2  (shell, parent_session_id=s1)
```

| Action | Result |
|---|---|
| Select `+ Shell` in the terminal list or run `oaiso shell a --parent s1` | Create and attach to `s2`. Preserve the parent's screen and input control |
| Select `+ Shell` again | Open another shell `s3` in a new tab |
| Select the `Shell 1` tab | Show the existing `s2`. If detached, reconnect using the same ID |
| Press `Ctrl+P` then `Ctrl+Q` in `s2` | Release only the attachment to `s2`. The shell and its work continue |
| `oaiso attach a --session s2` | Return to `s2`. If it has exited, report an error without opening a replacement |
| Run `exit` in `s2` or call `TerminateSession` on `s2` | End only `s2`. Both `s1` and `s3` continue |

### Shared and independent state

| Resource | Behavior |
|---|---|
| VM and files | Share the filesystem and workspace. Writes are visible to the parent, other shells and any writable host share involved |
| Identity and permissions | Use the worker's user, mounts, resource limits, network and authentication policies. Creation grants no additional privileges |
| Working directory | Prefer an explicit directory. Otherwise use the parent's verified current directory inside the guest, falling back to `/workspace`. Later `cd` commands affect only that shell |
| Terminal | Separate pseudoterminal (PTY), screen, controller, input sequence and dimensions per shell. Do not send keystrokes to the parent to start a shell |
| Shell state | Manage variables, partially typed input and command history per terminal. Never copy the parent process environment or history. User shell configuration may still point to a shared history file |

**Decoupling the VM and agent lifetimes is on hold.** Existing VM shutdown rules still apply.

- Detaching the parent or exiting an agent back to the original shell preserves related shells while the primary process runs.
- When the primary process exits and the VM stops, all related shells end. No standby process or automatic restart keeps them alive.

## Lifetimes and identifiers

| Object | Identifier | Lifetime |
|---|---|---|
| Worker | Full `worker_id` | Creation through removal. Stopping and restarting the same worker preserves its ID |
| Session | `session_id` | A new value for each primary terminal start and each related shell. The session survives with zero attachments |
| Parent relationship | `parent_session_id` | ID of the primary terminal associated with the shell. Stable across detach and reattachment |
| Attachment | `attachment_id` | Successful `Attach` through disconnection. Scoped to the client that attached |
| Screen revision | `cursor` | Opaque string for updates within one session. Pass it back unchanged. `caret` identifies the visible cursor position |

A terminal-enabled Kata worker has one primary terminal (`kind=primary`) and zero or more related shells (`kind=shell`). The node manages each terminal's state and I/O. The CLI, TUI and [Python and TypeScript SDKs](../local-api-sdk.md) share these operations.

1. `Create` records the terminal settings. `Start` or `Launch` creates a new primary terminal.
2. The session becomes `running` after startup verification and gate release, once it can accept input. A visible screen says nothing about AI task success.
3. Detach, SSH disconnection or client exit releases only the attachment. Guest stdin remains open and the process receives no stop signal.
4. After each session exits, `exited` and any confirmed exit code remain available until the next worker start or removal. A restart never recreates related shells or allows stale IDs to control new terminals.

### Choosing an API

| Goal | Contract |
|---|---|
| Control an existing primary terminal or related shell | `Attach`. No process creation, restart or command replay |
| Create a reattachable extra shell | Call `CreateShellSession` and then `Attach` with the returned ID. `TerminateSession` targets related shells only |
| Open a temporary extra shell | Existing `oaiso connect` (v0.0.6+) and Go `StartSession` (v0.0.2+) still run separate processes. `Session.Close` or cancellation ends the Go session |
| Run a noninteractive job in the background | Existing `StartJob` (v0.0.2+). Work continues after disconnection. `JobLogs` reads the output |
| Stop the VM | Existing `Stop` retains token revocation and shutdown behavior. `Remove` remains separate |

A worker or job started without a terminal has no prior interactive screen to recover. `ListSessions` returns an empty list for such a worker. The CLI explains why `attach` is unavailable and suggests `connect` without opening another shell automatically.

## Launch options

`--detach` determines **whether to attach immediately**. The following options control terminal allocation.

| Call | Terminal selection |
|---|---|
| Go `LaunchRequest.Terminal == nil` | Current behavior. An empty `Agent` launches an idle worker |
| `Terminal: &cxd.TerminalOptions{}` | Reattachable. Empty `Agent` starts an interactive shell. `"codex"` and `"claude"` select the respective agent |
| CLI `run` or `run --detach` | Ordinary interactive shells and interactive agents get a terminal. Foreground runs immediately call `Attach` |
| One-shot execution with `--exec`, positional commands or `--headless` | Preserve existing behavior. Background runs do not acquire an input dependency |
| Initial prompt via `--task` or `--task-file` | Keep current defaults. `--terminal=on` explicitly enables continued interaction. Reject it with `--headless` |

- `Terminal` is an optional pointer. Omit the field from JSON when unset to preserve the bytes used for existing `RequestID` comparisons.
- The CLI resolves agent and command precedence before choosing the terminal. Reject `--terminal=on` for one-shot execution. `--terminal=off` selects legacy behavior.
- Set initial `Cols` and `Rows` together. Normalize two zeros to 80 columns and 24 rows. Reject a single zero. Include terminal presence and initial size in creation identity. Later resizes leave it unchanged.
- A retry with the same `RequestID` and settings reconciles the existing worker. Changing terminal settings yields `conflict`. `Launch` still returns `Worker`.
- When a foreground `run` observes process exit, current cleanup and `--keep` rules apply. After confirmed launch, detaching uses the retention behavior of `--detach`. Attachment failure never removes the VM.

Example `launch.params` on the local API after checking support via `open`. `ProjectDir` identifies the shared directory on the host. After a successful launch, pass the returned `Worker.ID` to `list_sessions`.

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

## Go and local API operations

`c` is a `*cxd.Client`, `ref` is a `SessionRef{WorkerID, SessionID}` and `a` is a new `*Attachment`. Each `ctx` controls the deadline and cancellation for that call.

| Go call | Local API v1 | Success result |
|---|---|---|
| `c.ListSessions(ctx, workerID)` | `list_sessions` | `[]SessionInfo` for the primary terminal and related shells of the worker's most recent start |
| `c.GetSession(ctx, ref)` | `get_session` | `SessionInfo` for that specific session |
| `c.CreateShellSession(ctx, parent, req)` | `create_shell_session` | `SessionInfo` for the new shell, initially unattached |
| `c.TerminateSession(ctx, ref)` | `terminate_session` | `SessionInfo` after confirming exit of the selected related shell |
| `c.Attach(ctx, ref, AttachOptions{Mode: Control})` | `attach` | Attachment `a` and the current full `Screen` |
| `a.Snapshot(ctx)` | `snapshot` | Current full `Screen` without changing control |
| `a.ReadFrame(ctx, after, wait)` | `read_frame` | `Frame` with screen changes after the requested revision, an idle result, or process exit |
| `a.WriteInput(ctx, seq, data)` | `write_input` | Accepted `seq` and byte count `accepted` |
| `a.Resize(ctx, size)` | `resize` | Applied `Size{Cols, Rows}` |
| `a.Detach(ctx)` | `detach` | Release the attachment. Go `a.Close()` has the same meaning |

- `SessionInfo` contains `worker_id`, `session_id`, `kind`, `state`, `cols`, `rows`, `has_controller`, `observer_count` and optional `exit_code`. It excludes input, screen content and other attachment IDs.
- `kind=shell` requires `parent_session_id`. Omit it for `kind=primary`. Each session has its own controller and observer count.
- `state` is one of `starting`, `running`, `exited` or `unknown`. Only `running` accepts attachments. An unknown state or missing exit code leaves success undetermined.
- Local API requests use `worker_id` and `session_id` for `ref`. Subsequent operations use the `attachment_id` returned on the same pipe. The node checks worker, process generation, caller and rights on every operation.
- The attachment survives expiry of the successful `Attach` call's `ctx`. Canceling `ReadFrame` ends only that wait. `Client.Close` or private pipe closure releases all attachments of that client.

### Go types and return values

`a.Done()` signals the end of an attachment. Check `ReadFrame` or `GetSession` to confirm process exit. These declarations illustrate the `cxd` package. A failed `Attach` returns no usable attachment.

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

### Creating and terminating related shells

Sample `params` for `create_shell_session`. The Go argument `parent` identifies the parent by worker and session IDs. Authorized callers can create a shell even while detached from the parent.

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

1. A new shell requires a `running` primary terminal belonging to the current start of the same VM. Only a primary terminal can be a parent. Creation racing with a stop or restart must never carry over to a new start.
2. Select `auto` (default), `sh`, `bash` or `zsh` for `shell`. As with `connect`, `auto` uses `/bin/sh`. An explicit `working_dir` must be a usable absolute guest path. Use a clean path of at most 4096 bytes without `..` or a trailing separator. Initial dimensions follow the primary terminal rules.
3. Each `shell_request_id` identifies one creation under its parent. Use 1–256 UTF-8 bytes and at least one non-space character. After a lost response, reconcile using the same parent, ID and settings. Return `in_progress` while pending or `conflict` for changed settings. Once created, return the same session even after exit. Resolve an automatic working directory only on the first creation.
4. Call `Attach` with the returned `session_id` (`s2` here). Attachment failure or disconnection never recreates the shell. To reconnect, select the existing ID from `ListSessions`.
5. `terminate_session` takes `worker_id` and the target shell's `session_id`. If it has already exited, return the retained result. After a lost response, check `GetSession`. Never send stop requests to the parent, other shells or separate background jobs.

Sample `result` immediately after creation. `session_id` identifies the new shell and `parent_session_id` identifies the original terminal.

```json
{
  "worker_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "session_id": "s2", "kind": "shell", "parent_session_id": "s1",
  "state": "running", "cols": 120, "rows": 32,
  "has_controller": false, "observer_count": 0
}
```

### Input contention and disconnection

| Mode | Screen and updates | Input and resize | Concurrency |
|---|---|---|---|
| `control` | Yes | Yes | One per session. Return `busy` when occupied |
| `observe` | Yes | No | Multiple. Return `capacity` at the limit |

1. Require an explicit `mode`. Acquire control and capture the initial screen atomically. A failed operation leaves no control rights behind. Never evict a controller or silently switch a request to observation.
2. Order input, resize and detach per attachment. Once `Detach` succeeds, reject further input from that attachment. Bytes already delivered to the terminal cannot be recalled.
3. Repeating `Detach` for the same attachment is safe. It cannot release control acquired later. Pending `ReadFrame` calls on that attachment end. Other attachments stay open.
4. Input is a nonempty byte sequence. `seq` starts at 1 per attachment and increases by one, up to `2^53-1` on the local API. Reject duplicates, gaps and concurrent writes. SDKs serialize input.
5. A successful write confirms delivery of all bytes to the terminal. Command execution or approval requires separate confirmation. After a partial failure or lost response, discard unsent bytes and never replay input automatically. Reattach and inspect the screen and outcome before resuming input.

### Screen recovery

Log tails cannot reconstruct cursor movements, row overwrites or full-screen applications. Even without clients, the node reads the pseudoterminal (PTY), updates normal and alternate screens and handles terminal attribute and position queries centrally.

| Data | Contents |
|---|---|
| `Screen` | `cursor`, `cols`, `rows`, `caret` (row, column and visibility), `alternate`, input modes, all visible rows and recovery status `complete` |
| Row | Zero-based row index and cells in display order. Cells carry text, display width, foreground and background colors and styles. Replacing a row with a blank one clears old characters |
| `Frame` | `kind`, requested `after`, resulting `cursor` and a payload by kind. A patch includes full changed rows, the resulting caret and input modes |

1. `Attach` returns the screen and its revision together. For `cursor="r41"`, the first read uses `after="r41"`. The next read includes changes made while the response was in transit.
2. Apply `kind=patch` only if `after` matches the local revision. Replace the changed rows and advance `cursor`. A patch may combine multiple updates.
3. Return `kind=replace` with a full screen when the size, alternate buffer selection or `complete` changes or when patch history is exhausted. Reject cursors from another session. Use `Snapshot` to recover from uncertain ordering.
4. When the wait expires without changes, `kind=idle` preserves the cursor. On natural process exit, deliver final display updates before `kind=exit` and any confirmed exit code. Never turn transport loss into an `exit` frame.
5. Handle fragmented UTF-8, control sequences, wide characters and combining marks. Long emoji sequences and complex styling may be simplified. Restore paste and cursor-key modes. Do not replay historical control sequences on the host terminal.

The API covers the current viewport. It gives no guarantee of complete output, scrollback or agent conversation history. `Snapshot` is independent of [disk checkpoints](../guides/disk-checkpoint.md).

## Python and TypeScript clients

The [local API v1](../local-api-sdk.md) private pipe returns one response per request. Check the `open` result for `terminal-sessions-v1` in `node.Features` and the required operations in `methods`. Report missing support before launching a worker with a terminal.

These **sample NDJSON requests** connect to related shell `s2`, send `pwd` and Enter, read an update and detach. The identifiers and cursor are illustrative. Wait for success before sending each subsequent request.

```text
{"version":1,"id":1,"method":"open","params":{"options":{}}}
{"version":1,"id":2,"method":"list_sessions","params":{"worker_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
{"version":1,"id":3,"method":"attach","params":{"worker_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","session_id":"s2","mode":"control"}}
{"version":1,"id":4,"method":"write_input","params":{"attachment_id":"a1","seq":1,"data":"cHdkDQ=="}}
{"version":1,"id":5,"method":"read_frame","params":{"attachment_id":"a1","after":"r41","wait_ms":1000}}
{"version":1,"id":6,"method":"detach","params":{"attachment_id":"a1"}}
```

- Select `session_id` from the response to `id=2`. Use `result.attachment_id` and `result.screen.cursor` from `id=3` in subsequent calls. `data` encodes `pwd\r` in base64.
- `get_session` takes `worker_id` and `session_id`. `snapshot` takes `attachment_id`. `resize` takes `attachment_id`, `cols` and `rows`. Each return value goes directly into `result`.
- Sample success results for `write_input` and `detach` are `{"seq":1,"accepted":4}` and `{"ok":true}`, respectively. These show only the `result` field.
- One read at `id=5` may capture only part of the result. Keep reading from the returned cursor while displaying the session. Request `id`, input `seq`, screen `cursor` and launch `RequestID` are separate values.
- Python `read_frame` and `write_input` and TypeScript `readFrame` and `writeInput` manage revisions and input sequence numbers. SDKs base64-encode `bytes` or `Uint8Array`.
- To create and end shells, Python uses `create_shell_session` and `terminate_session`. TypeScript uses `createShellSession` and `terminateSession`. Reconnection and screen operations match the primary terminal.
- Check the [JSON Schema](https://github.com/pacificbelt30/sandbox-oasis/blob/main/api/local-v1/schema.json) for types and limits. The node HTTP routes are internal.

**Sample initial screen and update.** In this example `s2` was resized to 12 columns and two rows before reconnection. Each response occupies one line on the wire. First, `id=3` returns the full screen.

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

The response to `id=5` changes the top row to `/workspace`. Rows absent from `lines` retain their previous contents.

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

`runs` groups adjacent cells with the same display attributes. `width` counts display columns. Omitted attributes select default colors and styles. Pad the rest of the row with spaces. A `replace` swaps in the entire `screen`. An `exit` includes `exit_code` only when confirmed.

`fg` and `bg` use `#rrggbb`. The `attrs` bitmask uses 1 for bold, 2 for faint, 4 for italic, 8 for underline, 16 for reverse and 32 for strikethrough. Both `caret.row` and `caret.col` start at zero.

### Limits

| Item | Limit |
|---|---|
| Terminal size | At least one column and row, at most 320 columns and 120 rows. Reject invalid dimensions before changing the terminal |
| Input | 64 KiB per call. SDKs split larger pastes and await each acknowledgement |
| Screen updates | Require `after`. Integer `wait_ms` ranges from 0 to 1000. Zero or omission returns immediately. One outstanding waiting read per attachment |
| Capacity for other operations | At most eight waiting reads within the existing 16 concurrent calls. Preserve capacity for input and detach |
| Observers and patches | Eight observers per session. Keep the latest change per row. Replace the full screen after more than 1 MiB of output since the previous cursor |
| Related shells | Eight concurrent shells and 128 creation records per VM start, including ended and uncertain attempts |
| Screen after natural exit | Retain for each attachment until it reads `exit` or detaches, up to 30 seconds. Discard immediately on restart or removal |

Keep the existing 1 MiB request and 4 MiB response limits. Bound cell and style representations so a full screen fits. Continue draining guest output even if a client is slow or diagnostic log retention is exhausted.

## Failures and recovery

| Condition | Response and recovery |
|---|---|
| Unsupported version or feature | `version_mismatch`. Never silently launch without a terminal |
| Related shell selected as parent, or `TerminateSession` targeting the primary terminal | `invalid_argument`. Leave the VM and all sessions unchanged |
| No permission to create or terminate a shell | `permission_denied`. Viewing access or a terminal ID alone grants no authority to do either |
| Shell capacity exhausted | `capacity`. Keep the existing shells available for inspection without terminating or reusing them |
| Controller present | `busy`. Select `observe` or wait for the previous attachment to detach |
| Observer attempts input or resize | `permission_denied`. No change to the terminal |
| Wrong worker, previous session after restart, or expired attachment | `not_found`. A repeat `detach` for the same attachment still succeeds. Check `ListSessions` and explicitly select a new attachment |
| Attach to a starting or unverified session | `in_progress`. Input stays disabled until verified |
| New attachment or input after exit | `not_found`. Inspect `GetSession` while exit state remains available |
| Duplicate or skipped sequence, invalid cursor or size | `invalid_argument`. Do not automatically modify and resubmit input |
| Lost `Attach` response | If the pipe is still open, release just that attachment using the procedure below |
| Uncertain write or mutation | `outcome_unknown` or SDK `transport_lost`. Check `requires_reconciliation` and inspect the outcome without replaying the operation |

### Recovering a lost attach response

Pass exactly one of `attachment_id` or `attach_call_id` to `detach`. The latter is the request ID of a preceding `attach` on the same pipe. If the response to `id=3` above is lost, replace `id=4` and the remaining requests with this single request.

```json
{"version":1,"id":4,"method":"detach","params":{"attach_call_id":3}}
```

- Register attachment requests in arrival order. Cancel the pending request or release just the attachment it created. The old request can never acquire control after successful release. The client discards a late `attach` response.
- Losing the pipe releases all attachments on that pipe. The same request number on another pipe cannot control an attachment on the original one.

### Node restart and VM shutdown

- A node restart invalidates all attachments. Retain the `session_id` and accept new attachments only after verifying the same running process. Recovery must never recreate the VM.
- Report `complete=false` when full screen state cannot be reconstructed. Indicate that a redraw is needed. Never present old logs as a complete screen. Ordinary client disconnection preserves the screen.
- `Stop`, `Quarantine` and `Remove` close attachments and block input for every session. They also reject new shells. Quarantine prevents reattachment. Removal releases screens, attachment state and shell creation records.
- Successful user input updates the last activity timestamp. Observation, screen reads and automatic terminal responses do not count as activity. [Idle reaping and maximum lifetime](../sandbox-features.md) apply while detached. Input never extends maximum lifetime or credential expiry.

### Authorization and records

- Keep the trusted host and existing management socket authority. `observe` limits operations on one attachment. The embedding product authorizes individual users.
- Creating a related shell executes a command inside the guest. Apply the existing `Exec` checks and authorize creation and termination separately from screen viewing and input control.
- Accept attachments only for verified managed workers. Exclude login VMs, proxies, management sockets and credential input. Apply the same controller checks to older input and resize paths.
- Treat guest output as untrusted. Bound control sequence length, characters per cell and parser memory. Do not forward host actions such as clipboard access or allow control characters in display text.
- Screens may show sensitive user input. Keep additional screen history in memory only. Exclude input, screen content and attachment IDs from audit records, errors and diagnostics. Existing worker logs can still contain guest output.

## Acceptance checks

Select `TestKataTerminalSessions` and `TestKataGoAPI` in the [real Kata verification procedure](../../testing.md). The checklist below describes the intended coverage. Consult individual test reports for the results.

1. Switch between two real Kata VMs. Preserve shell variables, working directory, PID and partially typed text. Verify that no input reaches the other VM.
2. Start Codex and Claude Code without any clients. Verify process continuity on initial attach, foreground detach and reattachment after SSH disconnection.
3. Check wide characters, combining marks, paste, alternate screen, resize, concurrent updates during attach, patch history overflow, final output and exit ordering on a real terminal.
4. Exercise competing controllers, stale input after detach, observer writes, lost responses and duplicate input through Go and both SDKs. Cancel just one pending request by `attach_call_id` while retaining control in a different tab.
5. Test node and worker restarts separately. Verify denial after quarantine, expiry and removal, cleanup of screen state, legacy disconnect behavior and launch request compatibility.
6. Create two related shells under one parent and reconnect to both after detaching the parent. Check shared files, independent working directories, input and dimensions, targeted termination and rejection of primary terminal termination.
7. Lose a creation response and retry without duplicating a shell. Race creation with VM stop and verify no surviving shell. Check that primary process exit ends the VM and all its shells even while related shells are busy.
