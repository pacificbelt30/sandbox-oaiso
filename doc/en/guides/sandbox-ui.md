# Use sandboxes from the TUI

[日本語](../../guides/sandbox-ui.md) | **English**

Available: **v0.0.8**. Create Kata VMs, inspect and transfer workspace files, and preview web applications without AI credentials.

## Prerequisites and startup

- Creation, file operations and preview management on this page require **v0.0.8 or later**. Follow [installation and updates](../installation.md) and install the CLI, node, guard and logger from the same bundle. These features are absent from v0.0.7 and earlier.
- An administrator must prepare the Linux/KVM node and grant node socket access. Use your normal operator-group account for routine commands.
- Writable rootfs requires [dedicated quota-capable storage](storage-migration.md). Review migration instructions before changing a host with existing data.
- Run from the host project directory:

```bash
oaiso --version
oaiso runtime-check
```

Continue when `runtime-check` exits with code 0. Otherwise follow the displayed recovery instructions. Keep Kata verification enabled.

## Prepare the worker image

If a compatible image is not ready, build the built-in `plain` template as the same normal user. For a project Dockerfile, follow the [image guide](../commands/build.md).

```bash
oaiso build --template plain --tag codex-dock:latest
```

- Skip this build if a compatible image has already been prepared and checked.
- Builds need host access to registries and package sources, separately from the VM's Offline setting.
- `plain` also contains Codex/Claude Code tooling. `--no-ai` avoids host AI credentials and the auth proxy; it does not uninstall tools.
- This credential-free workflow does not require login, credential-profile registration, init or auth-proxy startup.

## Open the TUI

After preparing the image, launch from the project directory to share:

```bash
oaiso ui
```

| Action | Input |
|---|---|
| Choose from a menu | Click `Actions F2`, or press `F2` / `Space` |
| Select, confirm, cancel in menus | Arrows select; Enter or a displayed shortcut confirms; Esc returns |
| Create and connect | `N` creates; select a VM and press `C` for a shell |
| Files, web and details | `F` files, `U` previews, `I` full details |
| Egress denials and permissions | `E` [shared proxy history and change review](live-policy.md#review-a-recorded-denial-in-the-tui) (v0.0.10 and later) |
| Changes, artifacts and limits | `W` changes/export, `L` lifetime/storage/supervision |
| One-off command | `X` opens the form; `Run` executes. Before execution, Esc cancels from the input or either button |
| Move within forms | Tab / Shift-Tab; Space toggles checkboxes |

Menus show actions appropriate to the VM state. Use `I` to inspect fields hidden on a narrow screen. Below 24 columns × 10 rows, the TUI asks you to enlarge the terminal. Enlarging it restores the current screen.

The list's detail pane preserves its scroll position when the same VM refreshes and returns to the top when another VM is selected. Names and tasks display strings such as `[red]` literally. Command and agent-policy edit dialogs shrink to fit the terminal width.

## Cancel a pending read

Available: **v0.0.8**. Cancel or Esc interrupts list reads, text previews, changes/storage diagnostics and artifact review preparation. Reads have a 30 second deadline; Retry requests a fresh result after failure. Late results from cancelled reads are discarded.

Wait for VM creation/deletion, save, upload and download operations to finish. These operations modify data; hiding a late success would leave the outcome unclear.

## Create a VM

1. Select `New sandbox` from `Actions F2`, or press `N` on the instance list.
2. Enter the host project, prepared image (`codex-dock:latest` in the example above) and optional startup command. **Unreleased (main)**. Leave the command blank to start an interactive shell in the background. [Open its terminal with `F3`](../commands/ui.md). Use `C` for a temporary shell.
3. Check CPU/memory, shared folders and networking, then select `Review`.
4. Confirm creation. After `Created sandbox`, return to the list, select it and use `C` to connect or `Enter` to view logs.

| Setting | Default and meaning |
|---|---|
| Runtime | Kata, with the normal startup verification |
| Name | Generated when blank |
| Image | Blank uses host/project resolution rules |
| Command | **Unreleased (main)**. Blank starts a reattachable primary shell. Exiting that shell ends the VM. A supplied command travels through stdin and runs as a one-shot task |
| CPU / memory | Select a node-approved resource profile; default inherits existing settings |
| Project access / Image rootfs | Inherit existing settings, read-only, or writable |
| Storage | Shows node rootfs byte/inode ceilings; shared host folders are outside this quota |
| Internet access | Offline by default; host policy, dependency registries or explicit domains are also available. Host deny rules remain effective |
| Enable AI services (optional) | Off by default: no auth proxy or AI credentials. Allowed general egress uses a credential-free proxy |
| Extra mounts | One normal `--mount` specification per line; review the shared scope |

- Launch uses normal `oaiso run`. Unspecified options inherit host/project defaults; host settings are not changed.
- `Esc` cancels input or confirmation. Wait for an in-progress launch. If an error names a sandbox, inspect the list before retrying.
- Writable projects expose guest edits to the shared host folder. Use a copied project or read-only sharing when needed.
- Configure [authentication](authentication.md) first if enabling `Enable AI services (optional)`.

## Try changes without modifying the original project

Available: **v0.0.8**. Select `Independent Git copy` under `Workspace source` and enter a new absolute `New copy directory` in the creation form.

1. As your normal user, prepare a private parent directory outside the shared source project. This example creates a new directory; skip it when using an existing owner-private directory.

    ```bash
    mkdir -m 700 "$HOME/oaiso-copies"
    ```

2. Choose a destination such as `/home/alice/oaiso-copies/experiment-1`, replacing `alice` with your username. Its parent must be owned by you with mode 0700; the destination must not exist.
3. Choose `Review` or press `Ctrl-R` to check the source, destination and pinned commit. Scroll through the settings, then Tab to Cancel or Confirm.
4. Confirmation creates the independent copy and shares it at `/workspace`. The original project is not mounted automatically. Extra mounts can still expose host data.

| Data or action | Copy behavior |
|---|---|
| Committed files | Pinned to the reviewed commit, including any secrets committed to Git |
| Uncommitted, untracked and ignored files | Not copied |
| Git metadata | Independent objects; external `.git` pointers, linked worktrees, shared object stores and metadata symlinks are rejected; metadata is limited to 100,000 entries and 64 directory levels |
| Launch failure, VM removal or retention expiry | The host copy remains; retries never overwrite or automatically adopt it |
| Normal sharing | Remains available, including read-only Project access |

For destination errors, check parent ownership, mode 0700, symlinks and existing paths. The source must be a standalone repository root with a real `.git` directory. Cancelling review does not create a copy.

For current uncommitted/untracked files or a non-Git folder, choose a [bounded managed workspace](managed-workspaces.md). Its dedicated disk avoids sharing the original and supports stopped-VM save/new-VM restore. Use `M` for management, `K` to save a stopped VM, and `Z` to restore.

## Save reusable environments

Available: **v0.0.8**. Fill in creation settings, choose `Save environment` / `Ctrl-S`, enter a name and review before saving. Choose `Load environment` / `Ctrl-O` and review the saved settings before loading. Loading still requires a separate normal launch review.

| Saved | Excluded or reset when loading |
|---|---|
| Image, startup command and resource profile | No worker name, project path or copy destination |
| Workspace mode, managed capacity/inode ceiling and read-only settings | Form-entered extra mounts are excluded and cleared on load |
| Network mode, explicit domains and lifecycle | No AI credentials, authentication settings or AI enablement; AI is disabled after loading |

- Host/project defaults still apply. Loading does not disable extra mounts or other defaults configured on the host.
- Avoid embedding secrets in startup commands. Save review displays the full command.
- Names support Japanese and other letters/numbers, plus `.`, `_` and `-`, with 1–64 characters and a letter/number first. For example, `Python検証`.
- The host file is `~/.config/codex-dock/sandbox-environments/config.json`, or under `XDG_CONFIG_HOME` when configured. The parent is 0700, the file 0600, and at most 32 environments can be stored.
- `D` on the saved list confirms deletion of settings only; existing VMs are unaffected. Saving an existing name explicitly reviews replacement. Concurrent changes reject the save and retain the draft; reopen the save form and review again.
- Loading rejects a resource profile unavailable on the node. Host egress permission limits remain in force.

## Inspect and manage lifetime and storage

Available: **v0.0.8**. New VMs can optionally set these fields. Leave all three duration fields blank to preserve host/project defaults. When overriding, fill in all three, using `0s` to disable a limit.

| Creation field | Behavior and example |
|---|---|
| Maximum lifetime | Since creation, e.g. `2h`; restarting does not reset its origin |
| Idle timeout | Since management exec/activity, e.g. `30m`; not guest CPU, filesystem or network idle |
| Retention after exit | Time until removal after stopping/exiting, e.g. `24h` |
| Protect running main from idle | Protect a running primary process from idle collection; never extend maximum lifetime |
| Supervise this VM while TUI is open | Enforce policy every two seconds for this newly created VM only |

- Press `L` on a selected VM for deadlines, remaining time at refresh, and host-observed rootfs bytes/inode usage and limits. Use Refresh to update. Failed observations are shown as unavailable. Shared folders and independent copies use host storage and are outside rootfs quota.
- `Supervise this VM…` confirms supervision of that one VM's existing policy. Already expired policy can immediately stop or remove it. `Stop TUI supervision` stops only this TUI's supervision.
- `Review due action…` previews that VM's due action. Approval rechecks current state before applying it. A reviewed stop cannot silently become retention removal; a changed action requires another review. Stop retains the VM; retention removal also reclaims managed worktrees. Independent copies remain.
- **Saving a lifetime policy does not start automatic collection.** This TUI's supervisor ends on exit. For continued enforcement, run the following in another normal-user host terminal or supervised service. This command covers all workers with explicitly configured lifecycle policies.

    ```bash
    oaiso reap --watch
    ```

- This page does not write new lifecycle settings into existing VMs. See [lifetime and reproducibility](../../sandbox-features.md#寿命と再現性) (Japanese).

### CPU, memory and stop evidence

Available: **v0.0.8**. `L` also displays host cgroup CPU time, memory usage/limit, and OOM kill event counts. Two samples obtained with `Refresh` provide average CPU utilization for that interval (100% means one host core). These observations include VMM and other host-side costs, rather than guest-only RSS.

- Memory, rootfs bytes and inodes at 90% or more of their limits produce warnings. Shared host folders remain outside rootfs quota.
- After stop, the view shows the last retained host observation and timestamp, exit code, and recorded maximum-lifetime, management-idle, or stop request. Restart clears the earlier stop request.
- Created and paused VMs are not treated as completed and have no displayed exit code. A completed VM with exit code 0 still displays that code.
- Missing observations remain unknown. Guest OOM and filesystem errors may occur without a host OOM event. Exit code 137 or a quota warning alone does not prove the cause.

## Manage background jobs

Available: **v0.0.8**. Select a VM and press uppercase `J`, or choose `Background jobs` from `F2`. Lowercase `j` retains list navigation.

1. Choose `New job…`, enter a command, select `Run`, and approve the command review. The working directory is guest `/workspace`. Start a stopped VM with `R` first.
2. Press `Enter` on a job to follow output. `Space` pauses/resumes automatic scrolling; `Tab` moves to buttons. Use `Refresh` to reload the list.
3. Returning with `Esc` or exiting the TUI leaves jobs running. Reopen the TUI and select the same VM to inspect them.
4. Choose `Stop job…`, review the target ID, and confirm to stop only that job. The VM and other jobs remain. The view obtains the final exit code from the management API.

- The view retains the latest 256KiB of input from retained logs and escapes control characters. The node retains up to 16MiB per job and discards output beyond that limit; the view indicates when the limit is reached. Read failures remain visible while retrying.
- `Space` pauses only automatic scrolling. Fetching and retention limits continue, so older displayed content may leave the retained range during a long pause.
- Stopping/removing the VM or enforcing its lifetime policy also terminates its jobs.
- The list contains retained records. Running jobs have no final exit code; unavailable status is never displayed as success. Output is not retained after VM removal.
- Commands execute inside the guest. Changes to writable shared directories also affect the host.

### Retry a failed job

Available: **v0.0.10 and later**. Use a matching TUI and node and keep the original VM running.

1. Open a job with a nonzero exit code and choose **Retry…**.
2. Review the original job ID, exit code, worker, guest working directory, and command. Choose **Confirm** to run the same command as a new job.
3. Check the new output and exit code. Choose **Previous output** (**Prev log** in narrow terminals) to see the original output and exit code, then press `Esc` to return to the retry. After reopening the TUI, open either output from the job list.

- The retry uses the current VM and files. It requires a retained working directory and a job without per-job environment overrides.
- If the TUI cannot confirm the start, refresh the job list and check whether a new job appeared before trying again.

## Inspect and transfer files

Select a running VM and press `F`. Operations stay within guest `/workspace`.

| Key | Action |
|---|---|
| `Enter` | Open a real directory or display a text file |
| `Backspace` | Parent directory, selecting the folder just left |
| `G` | Refresh, retaining the selected name when it still exists |
| `D` | Download the selected file to a new host file |
| `U` | Upload a host file beneath the current workspace directory |
| `Esc` | Close the viewer/form or return to the list |

- Text preview shows at most 256 KiB. Binary/non-UTF-8 files require download. Control characters are escaped for display.
- A failed directory read keeps the previous path, listing and selection. Close the error to continue; press `G` to retry an initial listing failure.
- Transfers allow up to 64 MiB per file. Neither side overwrites existing files or creates missing directories.
- Symlinks cannot be opened. Host transfer paths also refuse symlinks in every parent directory and the final component.
- Upload freezes the contents before confirmation, showing size and SHA-256. `Esc` cancels it.
- Download fetches after confirmation and publishes a new `0600` host file only on success. A guest modifying its file during transfer can still change the retrieved contents.
- Uploading into a shared workspace also changes the host project.

## Inspect changes and recover selected artifacts

Available: **v0.0.8**. Select a running VM and press `W`.

1. By default, inspect guest Git status and **uncommitted diff against its current HEAD**, up to 256 KiB. This view does not compare guest-created commit history or display untracked contents. Choose [launch comparison and per-file review](#compare-with-launch-and-review-individual-files) for those workflows. Guest Git configuration is never executed on the host for inspection.
2. Tab to `Export selected files…`. Enter relative paths one per line, or use `Choose files…`. Enter opens folders; Space selects regular files. Selection survives directory changes. `Use selected files` updates the form and focuses the new host tar destination. Esc discards picker edits and retains the original input.
3. Choose Review export to inspect selected files, size, SHA-256, guest HEAD and destination; approve from the scrollable review page. Selecting files alone never exports them.
4. `Saved reviewed artifacts` confirms completion. The VM and independent copy remain. Inspecting/adopting the saved content and removing the VM are separate actions.

- Existing host files, symlinks, credential paths and selections over 256 files / 32 MiB are rejected. A change to selected content, diff or HEAD after review rejects export without publishing a partial file.
- The tar contains selected files, their `changes.patch` and a manifest. The host file is mode 0600. No changes are automatically applied to the original project.
- Managed workspaces support [initial-import hash comparison and non-Git export](managed-workspaces.md#retrieve-changes). Other non-Git workspaces or oversized diffs display an error. Use `F` for individual file recovery. See [artifact specifications](artifacts.md).

### Compare with launch and review individual files

Available: **v0.0.8**. For Git workspaces, choose `W` → `Since launch` to compare against the commit captured once before the bootstrap gate releases user code. This includes changes already committed inside the guest. `Current HEAD` restores the previous comparison.

- `Browse changes…` lists modified, added, deleted and untracked paths. `Enter` displays a file diff, or current text for an untracked file. Known credential paths are excluded.
- Select paths with `Space`, then choose `Export selected…` for the existing hash review. Launch comparisons use the same commit for the exported patch. Deleted/type-changed paths can be reviewed; export requires currently existing regular files.
- Stop/restart retains the reference. Legacy/non-Git workers and missing Git objects never receive an inferred launch reference. Managed workspaces keep their initial-import hash comparison and hide the Git-specific toggle.
- Display is limited to 256KiB; the comparison list contains at most 4096 entries. Links cannot be exported. There is no general secret detector or automatic adoption of results.

## Preview a web application

To try serving the workspace with the built-in `plain` image, paste this into the **Command field when creating the VM**. Do not run it in the host terminal.

```bash
exec python3 -u -m http.server 3000 --bind 127.0.0.1 --directory /workspace
```

Review the settings and create the VM to start the server inside it. For your own app, substitute its startup command and port.

1. Start a web server inside the VM, listening on a guest loopback port.
2. Select the VM on the instance list and press `U`.
3. Select the port and lifetime (5 minutes, 15 minutes, 30 minutes or 1 hour), then `Start`.
4. Open the displayed authenticated localhost URL in a browser on the host running this TUI.

- Default port: 3000; lifetime: 30 minutes. At most four previews, with duplicate VM/port pairs refused.
- Treat URLs as secrets. The browser is not opened automatically. A TUI running on an SSH host does not expose that URL on your local machine; see [preview networking](preview.md).
- Tab cycles fields, buttons and the URL list; Shift-Tab reverses direction. Ctrl-L directly focuses URLs. Esc returns to the instance list from either area.
- On the URL list, `Enter` asks to stop the selected preview. You can also select `Stop all for this worker`.
- Previews remain active when returning to the instance list. Explicit stop, expiry, VM stop and TUI exit close existing connections.
- Stopping a preview does not stop its guest server. Use `S` / `D` on the instance list to stop or remove an unwanted VM.
- Quitting with `Q` leaves VMs running. Stop or remove unwanted VMs separately.

For launch errors, check `oaiso runtime-check` and the displayed reason. For file errors, check VM state, permissions and size. For preview errors, check the guest listening port.

## Check a single command from the CLI

v0.0.8: use the same prepared host and image without opening the TUI. Run as your normal user from the project directory. This example shares the workspace read-only.

```bash
oaiso run --runtime kata --agent shell --no-ai --no-internet \
  --image codex-dock:latest --read-only \
  -- python3 -I -c 'import os; print("sandbox-ok", os.getuid())'
```

Example output excerpt; the UID depends on the environment:

```text
sandbox-ok 1000
```

Exit code 0 means this command succeeded inside the VM. The completed worker is removed by default. This does not check AI authentication or inference. See [`run`](../commands/run.md#sandbox-without-ai-credentials) for flags.

## Distinguish exit, stop and removal

| Action | Effect on the VM and saved data |
|---|---|
| `exit` in a connected shell | Return to the TUI; the VM keeps running |
| `Q` on the instance list | Close that TUI's previews; keep its created VMs |
| Select a VM and press `S` | Stop it and retain it for restart |
| `R` on a stopped VM | Rerun its saved startup command; memory state is not resumed |
| `D` on a selected VM | Remove the VM and managed resources after confirmation; recover needed files first |

Ordinary shared projects remain on the host. Managed Git worktrees are removed. Review [file sharing and ownership](../../workspace.md) (Japanese), and download needed files before removal.
