# Control a Kata VM from a phone (experimental)

[日本語](../../guides/remote-control.md) | **English**

- Available in unreleased main.
- Pair the Linux host once and share one conversation per selected VM. Codex runs in a dedicated container. The host needs neither a Codex CLI installation nor the desktop app.
- **Connectivity to the official mobile app and live service is unverified.** The tests simulate both the phone and service. The [official connection guide](https://learn.chatgpt.com/docs/remote-connections) starts setup in the desktop app. This Linux workflow is experimental.

## Before sharing

**Every paired device can submit work to every shared VM.** Tasks can modify files and incur model usage. Start with a disposable workspace that contains no sensitive data.

Run the following commands as the non-root Linux user managing the VMs.

- Prepare a [built-in worker image](../commands/build.md) containing Codex CLI 0.179.0 on the node. The controller and the VMs both use the standard Linux x86_64 npm package layout. Use the same development build of the Oaiso CLI, node, worker guard and auth proxy.
- Sign in with [ChatGPT OAuth](../commands/auth.md) and start the auth proxy. For an independent profile, add the same selection (for example, `--auth-profile work`) immediately after `oaiso` in every command below. API-key-only and external case proxies are unsupported.
- This example uses two [running Kata VMs](../commands/run.md) named `backend` and `frontend`. Each needs the built-in `interactive` policy, [mutual TLS](worker-tls.md) and a live Codex token issued by that proxy. Start the VMs separately.

### If you need test VMs

If you already have VMs, use the [dashboard](#use-the-dashboard) or [connect from the CLI](#connect-the-host). Otherwise check `oaiso ps --all` to make sure `backend` and `frontend` are unused. Run these commands in an empty writable directory. The node needs room for two small VMs.

```bash
mkdir -m 700 backend frontend &&
printf 'backend\n' > backend/check.txt &&
printf 'frontend\n' > frontend/check.txt &&
oaiso run --name backend --project "$PWD/backend" --profile-size small \
  --agent-policy interactive --detach --keep --no-internet --exec 'exec sleep 3600' &&
oaiso run --name frontend --project "$PWD/frontend" --profile-size small \
  --agent-policy interactive --detach --keep --no-internet --exec 'exec sleep 3600'
```

Check that both VMs are running with `oaiso ps`. Each VM stops after an hour. General internet access is disabled. The model can still run through the auth proxy and change files in the corresponding host directory.

## Use the dashboard

Open the [dashboard](../commands/ui.md) in a private terminal on the Linux host as the user who manages the VMs. You can connect and pair a phone before creating a VM.

```bash
oaiso ui
```

1. Press `Y` on the worker list. You can also press `F2` or `Space` and choose `Remote Control` from the actions menu. **Opening the panel and refreshing status never start the controller.**
2. If the panel says `Stopped`, press `S` to review the connection. The default button is `Cancel`. Scroll with `PgUp` / `PgDn`, press `Tab` to select `Start`, then press `Enter`. Look for `connected`. The controller restores previously shared VMs that are still on the same boot.
3. To register a new phone, choose `P` for a QR code or `M` for a manual code and confirm. **Keep the code private.** After pairing on the phone, press `Esc` to hide the code and `D` to check the device name and ID. An unused code may remain valid until it expires.
4. Press `A` and select a running VM. Review the VM name and scope, confirm `Share`, then press `V` and look for `ready`. All paired devices can now submit tasks to that VM.
5. **The session continues after you exit the dashboard.** To disconnect, press `X` in Remote Control and confirm `Stop`. The VMs and auth proxy keep running.

On confirmation screens, use `Tab` to select the action and `Enter` to confirm. Press `Esc` to cancel. The following keys apply inside Remote Control. They have different meanings on the worker list.

| Key | Action |
|---|---|
| `E` | While stopped, change the lifetime (default 8 hours, for example `30m`), model or trusted image. `Apply` only updates options. Blank fields keep their values. Returning to the worker list resets the defaults. |
| `R` / `I` | Refresh status or view session details, including pairing status, end time and conversation IDs. |
| `V` | Select a shared VM and confirm `Unshare` to remove its binding. The VM remains available locally. |
| `D` / `B` | Select a device with `D`, check the ID and confirm `Unpair`. If confirmation fails, use `B` to retry. |
| `X` | If a record remains after an interrupted session, choose `Clean up` to retry cleanup. If startup is still in progress, refresh with `R` first. |

If you see `Status unavailable`, press `R` to check again. Start, stop and sharing controls stay unavailable until the check succeeds.

Below 24 columns or 10 rows, the dashboard pauses input and asks you to resize. If the QR code needs more room, enlarge the terminal to the indicated dimensions to display the same code. To switch to manual entry, press `Esc`, then `M`.

## Connect the host

The steps below use the CLI. If you connected in the dashboard, you can go straight to [checking the registered device](#check-the-registered-device).

This command starts one dedicated runc container per auth profile. Once connected, it prints `Remote Control connected` and the expiry time, then returns control to the same terminal.

```bash
oaiso remote-control start
```

You do not need to publish a new TCP port on the host. Starting the regular auth proxy or a VM alone does not enable sharing.

| Location | Role |
|---|---|
| Linux host | Oaiso manages device registration and VM sharing in the background. It communicates with the dedicated container over Unix sockets. |
| Dedicated runc container | Codex app-server manages conversations. Networking is limited to private loopback. |
| Auth proxy | Manages OAuth credentials and relay tokens and connects to the external service. |
| Shared Kata VM | Runs the selected conversation's tasks in `/workspace`. |

Choose one method below to pair a new phone. **A code authorizes device registration.** Keep it out of shared screens, logs and external QR generation services. Skip this step for a registered device.

### Scan a QR code

```bash
oaiso remote-control pair --qr
```

Scan the QR code on the phone and finish registration before the deadline. The host encodes the [reported pairing link format](https://github.com/openai/codex/issues/32826) locally and displays it only in an interactive terminal. If space is limited, enlarge the terminal to the dimensions shown and try again.

### Enter a manual code

If the phone offers manual pairing, enter the following code before its deadline.

```bash
oaiso remote-control pair
```

### Check the registered device

```bash
oaiso remote-control status
oaiso remote-control devices
```

`pending` means the controller is waiting for the code to be used. `claimed` means it detected a claim. If the code is `expired`, issue a new one.

On first use, confirm that `devices` lists your phone and `status` shows no shared VMs. [Revoke any unfamiliar device](#stop-sharing) before adding VMs.

## Select VMs

```bash
oaiso remote-control add backend
oaiso remote-control add frontend
oaiso remote-control status
```

Example host output

```text
connected
Controller runc (background)
Session ends 2026-12-21T18:00:00Z
ready  [backend] Oaiso  thread-a
ready  [frontend] Oaiso  thread-b
```

- The controller returns conversations named `[backend] Oaiso` and `[frontend] Oaiso`. Each operates in `/workspace` inside its VM. Existing local CLI conversations remain private.
- `add` creates a conversation without a model turn. Repeating it for a live VM reuses the same conversation. You can share up to 32 VMs.
- A device can list and read conversations, resume a conversation, send text and interrupt a turn. The controller blocks direct host commands, host file access and changes to execution targets or permissions. Model requests use the target VM's existing policy and usage limits.

### Checks for a real phone

1. Select the same account and workspace as the host. Check that you can distinguish the two shared conversations.
2. Put a different `check.txt` in each VM's workspace. Ask each conversation to read its copy and report the contents. Sending a task incurs model usage.
3. Try interrupting a task, switching networks and reopening the app. Check that the history and target stay the same and that the task runs only once.
4. After removing a VM, check that its former conversation cannot submit work. After revoking the device, check that it cannot reconnect.

## Stop sharing

To remove a VM from the list and forget its binding, run the following command. This leaves the VM running.

```bash
oaiso remote-control remove backend
```

If you created both test VMs above, also unshare the other VM, then stop and delete only the VMs you created. Skip `stop` if they have already stopped. Host files remain in place.

```bash
oaiso remote-control remove frontend
oaiso stop backend frontend
oaiso rm backend frontend
```

To unpair a device, replace `CLIENT_ID` with the first column of its `devices` entry.

```bash
oaiso remote-control revoke CLIENT_ID
```

To disconnect all devices for the selected profile, run this command.

```bash
oaiso remote-control stop
```

When you see `stopped`, the dedicated container has been removed. The regular auth proxy and VMs keep running. Pairings and VM bindings are preserved. Running `start` with the same profile and account restores conversations only for the same VM and boot. Saved history and completed changes survive `remove`, `revoke` and `stop`.

## Settings and troubleshooting

| Goal or symptom | What to check |
|---|---|
| Limit connection time | Use `start --ttl 30m`. The default is eight hours. The range is one minute through 24 hours. This does not extend VM token lifetimes. |
| Keep the supervisor in the foreground | Use `start --foreground`. Keep that terminal open and press Ctrl-C to disconnect. Codex still runs inside the container. |
| Choose an image or model | Use `start --image codex-dock:latest --model gpt-5.4-mini`. The defaults are the configured `default_image` and the model shown here. Use only trusted images. The model applies to new conversations. |
| Image missing at startup | Prepare the built-in image with the pinned CLI on the node, then select it with `--image` if needed. Startup does not build images automatically. |
| Admin connection fails | Set [`proxy.admin_url`](../configuration.md) to `http://127.0.0.1` or `http://localhost` with an explicit port. Check the managed admin secret or a `proxy.admin_secret_file` (0600) containing at least 32 bytes. |
| A VM is `paused` | Check the VM and token lifetime. Retry `add` for the same boot. After a reboot or replacement, use `remove` followed by `add` even if the name stayed the same. |
| Connected but an operation is unavailable | Creating new threads, attaching files, changing permissions and granting approvals are unsupported. Select a conversation created by `add` and send text. Interrupt tasks waiting for approval and review them on the host. |
| Device revocation could not be confirmed | The host blocks the device locally. Retry `revoke` with the ID shown as `Blocked locally` in `status`, even after a restart. If saving the block also fails and you see `this session only`, retry before stopping. If you still cannot confirm removal, use `remove` on all shared VMs. |
| State checks fail | Keep `~/.local/state/oaiso/remote-control/` and its parents outside all VM shares. The directory must be private (0700). |
| A crash or cleanup failure left a container behind | Retry `oaiso remote-control stop` using the original node and profile. The next `start` also checks ownership before cleanup. After a host reboot, start the connection manually. |
| Parse output | Every operation except `start` and `pair --qr` accepts `--json`. Treat `pair --json` as secret because it also prints the manual pairing code. |

The host stores conversation history and connection metadata. The auth proxy keeps real OAuth and relay tokens and gives the dedicated Codex instance short-lived substitutes. See [security considerations](../security.md).
