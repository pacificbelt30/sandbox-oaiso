# Approve or deny actions in a background task

[日本語](../../guides/approvals.md) | **English**

**Unreleased (main)**

When Codex or Claude Code asks for permission, answer from the host CLI or TUI without attaching to the worker. Each answer applies to one selected request.

## 1. Start a task with manual review

Complete [first startup](first-run.md). Use your regular operator account on the host and change to the project directory. Use compatible versions of the CLI, node and worker guard, auth proxy and worker image. The proxy needs a separate admin endpoint protected by an admin secret.

Choose one example. Replace `approval-demo` with an unused worker name throughout. AI requests use the selected profile and may incur charges. `--no-internet` preserves the AI routes. Writes to `/workspace` change the host project.

### Codex

```bash
oaiso run --agent codex --agent-policy interactive --approval-mode suggest \
  --name approval-demo --task 'Find out how to run the tests, run them and report the results' \
  --headless --detach --keep --no-internet
```

### Claude Code

```bash
oaiso run --agent claude --agent-policy interactive --approval-mode suggest \
  --name approval-demo --task 'Find out how to run the tests, run them and report the results' \
  --headless --detach --keep --no-internet
```

The launch prints worker information. Check completion separately. A task may finish without requesting approval, depending on the agent and the actions already allowed.

## 2. Review and answer a request

Use the same host configuration and auth profile as at launch. The CLI and TUI share the [operator API](../go-api.md). Choose one interface to answer.

### Use the CLI

```bash
oaiso approval list --worker approval-demo
```

`--worker` matches an exact name or full worker ID. Omit it to list all workers on the selected proxy. Summaries omit tool inputs. `No pending approvals.` means there is nothing to answer at that moment.

For continuous monitoring, the following prints one JSON array every two seconds. Press `Ctrl+C` to stop watching. The worker continues running.

```bash
oaiso approval list --worker approval-demo --watch --json
```

Copy the 32-character ID in `REQUEST` and replace the example value below. Keep using the same shell.

```bash
ID=0123456789abcdef0123456789abcdef
oaiso approval show "$ID"
```

Check the worker name and ID, expiry, target, complete command or patch, and permission scope. Details are untrusted worker input and may contain secrets. Keep them out of shared logs. Never run displayed instructions on the host without independent review.

#### Approve the request

```bash
oaiso approval approve "$ID" --yes
```

#### Deny the request

```bash
oaiso approval deny "$ID" --yes
```

Both commands require `--yes`. `Recorded` means the proxy accepted the answer. After a denial the agent may propose an alternative or ask again. `list`, `show`, `approve` and `deny` support `--json`.

### Use the TUI

```bash
oaiso approval ui --worker approval-demo
```

1. Select an entry and press `Enter`. Scroll through the entire action.
2. Press `A` to approve or `D` to deny. Confirmation defaults to `Cancel`. Press `Tab` to select the action and `Enter` to confirm.
3. Press `Esc` to go back. The list refreshes every two seconds or on `R`. Closing the view grants no access.

Press `!` in `oaiso ui` to open the queue. In `oaiso task board` select a task and press `!`. When `task sync` detects a live request the [task](tasks.md) shows `awaiting_approval`. Sync again after answering to see the current state. Use `task accept` separately to adopt reviewed changes after the worker stops.

## 3. Check the outcome and clean up

After handling any further requests, inspect the worker status and output on the host. Detached workers remain after exit. The `ps` task column displays `(codex background)` or `(claude background)` and omits the prompt.

```bash
oaiso ps -a
oaiso logs approval-demo
```

Check the result and exit status. Once the example worker has stopped and is no longer needed, remove it. Project changes remain.

```bash
oaiso rm approval-demo
```

## Coverage and expiry

- This covers one Kata task launched with `--detach` and `--task` or `--task-file`. `--headless` is optional. Tasks must be UTF-8 and at most 32 KiB. Managed tasks log agent answers. Foreground Codex `--headless` uses a different JSON event format.
- A managed Codex task does not accept an extra `--agents-md` flag. Use the project’s `AGENTS.md` file.
- With `suggest`, Codex uses `untrusted`. Claude Code defaults to `manual` unless the host policy specifies a mode. With `auto-edit`, Codex uses `on-request` and Claude Code uses `acceptEdits`. The queue only receives requests raised by the agent.
- [Automatic policies](agent-policies.md) (Codex `auto_review` or Claude Code `auto`, `dontAsk`, `bypassPermissions`), `full-auto`, `danger`, foreground sessions, direct native arguments, shells and [ordinary background jobs](sandbox-ui.md) do not use this queue.
- Supported actions include Codex commands, file changes with a preview, permission requests, and Claude Code tool use. Codex permission grants cover the displayed permissions through the end of the current turn. File changes asking for session-wide write access are denied. No permanent rule is created. Free-form questions and unsupported requests receive no automatic approval.
- Agent initialization can take up to three minutes. Requests live in proxy memory for at most ten minutes and expire with the worker credentials if earlier. Limits are eight concurrent requests per worker, 256 per proxy and 128 KiB per request. Expiry grants no permission. Withdrawal, stop, revocation, disconnect and proxy restart invalidate outstanding IDs.
- Operators sharing the admin secret can decide requests across the proxy. `--worker` filters the view. Products using the [local API or SDKs](../local-api-sdk.md) must authorize their own callers.

## Troubleshooting

| Symptom | What to check |
|---|---|
| Feature unavailable at launch | Check node, guard and proxy versions and rebuild the worker image. Keep manual review enabled when relaunching |
| Connection or authentication failed | Check the launch profile (`--auth-profile`), admin URL and secret. Supply a matching owner-only `--admin-secret-file` when changing `--admin-url` |
| Empty list | Check `oaiso ps -a`, worker logs and the launch mode. If the endpoint is correct use `list --watch` to wait for new requests |
| Already decided, expired or wrong worker | Refresh and review the new ID and action independently. Never reuse a previous decision |
| Answer outcome unknown | Avoid automatic retries. Inspect the queue, worker, logs and project changes. To stop execution use `oaiso stop approval-demo` |
