# Worker Management — ps / stop / rm / logs

> [日本語](../../commands/worker.md) | **English**
>
> [← Command Reference](../commands.md)

---

## `oaiso ps`

```bash
oaiso ps --all --filter 'status:running !policy:restricted' --sort newest --wide
oaiso ps --all --format json --pretty
oaiso ps --all --save-snapshot ~/.local/state/oaiso/instances.json
oaiso ps --all --compare-snapshot ~/.local/state/oaiso/instances.json
```

Lists running (and optionally stopped) containers.
Filtering, ordering, structured output, and snapshot comparison are available in v0.0.6 and later.

Example `oaiso ps -a` output; names, elapsed times, tasks and images are illustrative:

```text
NAME               STATUS      UPTIME  BRANCH  TASK            IMAGE              POLICY
add-tests          ✅ running  5m      -       Add unit tests  codex-dock:latest  approve-for-me
codex-calm-beacon  ⏹ exited   2m      main    (interactive)   codex-dock:latest  interactive
```

- `✅ running`: executing; does not establish task success.
- `⏹ exited`: finished; use `ps -a`, then check logs and exit status.
- `BRANCH` of `-`: no managed worktree branch metadata.
- `UPTIME`: elapsed time since the latest start; it continues increasing after exit.
- No workers: only column headers are displayed.

**v0.0.8** nodes report observed start and finish timestamps in listings. Restart changes the start timestamp, allowing snapshot comparisons and the TUI activity log to detect it. Older nodes without timestamp support retain the creation-time fallback. Invalid filters, sort keys, columns and output formats are rejected before connecting to the node or saving a snapshot.

Filtering supports plain text and `name:`, `status:`, `branch:`, `task:`, `image:`, `id:`, or `policy:` predicates; prefix a predicate with `!` to exclude it. Output can be table, JSON, or CSV. Snapshots are owner-private JSON and comparison reports added, removed, started, stopped, restarted, and metadata-changed workers.

**v0.0.8**: snapshot comparison also honors `--format csv`. Run against a previously saved snapshot:

```bash
oaiso ps --all --compare-snapshot ~/.local/state/oaiso/instances.json --format csv
```

Columns are `change,id,name,field,before,after`: one row per changed field, or one row with empty field values for additions/removals. An unchanged snapshot produces only the header. This schema differs from ordinary instance-list CSV.

## Return to a running terminal

**Unreleased (main)**. On a [prepared Kata host](../../setup.md) with a current worker image, start a shell in a project you are willing to share. This example disables AI credentials and general network access. The guest can change files in the current directory.

```bash
oaiso run --name work-a --agent shell --no-ai --no-internet --detach
oaiso sessions work-a
oaiso attach work-a
```

1. Check that `sessions` shows a running `primary`. After attaching, type part of a command.
2. Press `Ctrl+P`, release it, then press `Ctrl+Q`. This releases control and returns to the host. `Ctrl+C` goes to the guest. A lost terminal connection also leaves the VM running.
3. Use `oaiso attach work-b` for a different running VM. After detaching, use `oaiso attach work-a` again to resume the original screen and unfinished input.

### Select a session

| Command | Effect |
|---|---|
| `oaiso sessions work-a --json` | Get full session IDs, status, size, controller and observer counts, and the parent of each shell |
| `oaiso attach work-a --observe` | View the primary without input or resize. Each session allows one controller and eight observers |
| `oaiso shell work-a --shell bash --workdir /workspace` | Create a separate login shell and attach. Detach with the same keys. Use `--parent ID` to pin a primary and `--request-id ID` to reconcile a creation request with identical options |
| `oaiso attach work-a --session ID` | Resume a related shell by its full ID. Add `--observe` for read-only access |
| `oaiso sessions work-a --terminate ID` | Force a related shell to exit. Unsaved work in that shell may be lost. The primary cannot be targeted |

A related shell shares the VM, workspace and permissions. Its terminal, input and working directory are independent. `exit` in the primary shell stops the VM and ends all related shells. To clean up the example after saving your work, run `oaiso stop work-a` if it is running, then `oaiso rm work-a`.

For an interactive agent with a configured proxy, use `oaiso run --name agent-a --agent codex --detach` or select `--agent claude`. Foreground interactive `run` supports the same detach keys. A confirmed primary exit during the original foreground run triggers normal cleanup unless `--keep` is set. After detach, `attach` never removes the worker. The [terminal API](../development/terminal-session-api.md) describes restart behavior and limits. For existing workers without a terminal, `connect` opens a temporary shell.

## `oaiso connect`

Available: **v0.0.6 and later**.

```bash
oaiso connect worker-name
oaiso connect --start --shell zsh worker-name
```

- Opens a new PTY exec session rather than attaching to the primary agent.
- Exiting returns to the host while the worker and agent continue.
- A stopped worker is rejected unless `--start` is explicit.
- `--workdir` and repeatable `--env KEY=value` are available.

---

## `oaiso start`

```bash
oaiso start NAME_OR_ID
```

- Restart a retained worker with the same ID and workspace.
- Kata checks run again and the saved placeholder is restored before user code is released.
- If a pinned proxy IP changed, create a new worker instead.
- `oaiso vm start` remains available for Kata VM inventory recovery.

## `oaiso exec`

```bash
oaiso exec --json worker-name -- sh -c 'echo ok; echo warning >&2'
```

```json
{"exit_code":0,"stdout":"ok\n","stderr":"warning\n"}
```

- Output streams are separate. This example writes to stderr but succeeds with `exit_code: 0`.
- Replace `worker-name` with a running worker's name.
- The CLI returns the guest exit code; timeout is 124, cancellation is 130.

## `oaiso wait`

```bash
oaiso wait --json worker-name
```

For a worker whose main program exited successfully:

```json
{"exit_code":0}
```

- `exit_code: 0` reports successful worker termination.
- `wait` itself exits with `0` when waiting succeeds; read its output value for the worker's result.
- Timeout is 124, cancellation is 130.

## `oaiso stop`

```bash
oaiso stop [NAME|ID...] [--all] [--timeout 10]
```

> Stopping a container also immediately revokes its Auth Proxy token.
> See [Token Lifecycle](../auth-proxy/tokens.md).

---

## `oaiso rm`

```bash
oaiso rm [NAME|ID...] [--force]
```

---

## `oaiso logs`

```bash
oaiso logs NAME|ID [--tail 100] [--follow]
```

---

## Related Documentation

- [TUI Dashboard](ui.md)
- [`oaiso run`](run.md)
- [Quick Start](../getting-started.md)

See [VM management](../../vm.md) (Japanese) for host process and allocation reconciliation.
