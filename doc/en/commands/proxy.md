# Manage proxies

[日本語](../../commands/proxy.md) | **English**

- `oaiso proxy` manages the auth and general egress proxies on containerd.
- See [auth proxy](../auth-proxy.md) and [update procedure](../../operations.md#cliプロキシを更新する) (Japanese).

- Release installations prepare required images from the installed static CLI during `init` / `proxy run`. Ordinary use does not require `proxy build`, a source checkout or Go.

## Start

```bash
oaiso proxy run
```

| Flag | Default | Purpose |
|---|---|---|
| `--name` | `codex-auth-proxy` | Auth container name |
| `--http-name` | `codex-http-proxy` | Egress container name |
| `--port`, `-p` | `18080` | Internal auth data port, not host-published |
| `--admin-port` | `18081` | Admin port published on host loopback |
| `--http-port` | `18082` | Internal egress port, not host-published |
| `--network` | `dock-net-proxy` | Shared egress network; created if missing |
| `--admin-secret` | Unset | Server secret; configure the same value in host clients |
| `--admin-secret-file` | Unset | Read admin authority from an owner-only 0600 file; mutually exclusive with a value |
| `--forward-default-deny` | `true` | Deny general egress without destination grants |
| `--allow-model` | Empty (unrestricted) | Repeat exact model IDs; constrained AI routes reject WebSocket |
| `--upstream-proxy` | Unset | Explicit HTTP(S) upstream proxy, using verified destination IPs |
| `--ca-bundle` | Unset | Additional proxy PEM roots |
| `--max-connections` / `--max-connections-per-source` | `0` | v0.0.4. Worker-facing TCP connections per proxy / source IP |
| `--network-bytes-per-second` | `0` | v0.0.4. Combined bytes/second per source IP. [Scope and behavior](../guides/resource-limits.md) |
| `--credential-routes` | Unset | Owner-only 0600 broker JSON; mounted into auth only |
| `--credential-store-socket` / `--case-id` | Unset | Case-specific Store connection; cannot combine with independent profiles |

- Policy flags are `--forward-allow-domain`, `--forward-deny-domain`, `--forward-allow-cidr`, `--forward-deny-cidr`, `--forward-allow-port` and `--forward-deny-port`.
- Domain/CIDR flags repeat; port flags repeat or accept comma-separated values.
- See [policy rules](../../proxy-policy.md) (Japanese).

- Legacy mode reads credentials as the caller's UID/GID through read-only binds under a private HOME.
- An [independent profile](auth.md#independent-profiles) selected by `--auth-profile NAME` mounts only its directory read-write for refresh and does not load host authentication.
- Old layouts, policy mismatches and missing worker-auth capability are rejected rather than silently updating existing containers.

## Inspect and control auth proxy sessions

**Unreleased (main)**. Run these commands from any directory as the host user who started the proxy.
Use a running, compatible auth proxy with a separate admin listener and an admin secret.
Local defaults use the managed secret file automatically. For other endpoints, see [connection settings](../configuration.md#proxy-settings).

### Check status

1. Check uptime, provider modes, model and connection limits, and unexpired sessions.

    ```bash
    oaiso proxy status
    ```

2. Pick a name from the `WORKER` column and replace `demo` below.

    ```bash
    oaiso proxy inspect demo
    ```

- Both commands accept `--json`. Exit code 0 means the admin API returned the requested information. Provider modes reflect loaded credentials. These checks make no upstream AI calls.
- `active` indicates a usable session and `paused` indicates suspension. With mutual TLS, `unbound` means the session has no client certificate yet and `tls-expired` means the certificate expired. Session and certificate expiry are separate.
- `Requests` counts authenticated AI and credential broker requests for this session, including policy denials. `In flight` counts those in progress. When a budget is configured, `inspect` shows execution usage and limits under `Budget`.

### Investigate traffic and authentication

When responses seem slow, watch one worker at roughly two-second intervals. Press `Ctrl+C` to stop watching. Requests continue to run.

```bash
oaiso proxy traffic demo --watch
```

| Command | TUI | What it shows |
|---|---|---|
| `traffic` | `T` | Requests, in-flight streams, error rate and mean time to response headers |
| `diagnose` | `D` | Pauses, certificates, budgets, recent failures within five minutes and suggested checks for local and upstream denials |
| `events` | `E` | Issuance, restore, binding, pause, resume, disconnect, revocation, authentication denials and failures in time order |
| `alerts` | `A` | OAuth, session and mTLS certificate expiry, plus request, token and byte budget warnings |

For authentication failures, omit the worker name to inspect the whole proxy. The proxy cannot attribute unauthenticated requests to a worker. TLS failures before HTTP are outside the event history.

```bash
oaiso proxy diagnose
```

To process history in a script, read the latest ten matching events and follow new ones.

```bash
oaiso proxy events demo --limit 10 --watch --json
```

- All four commands follow `oaiso proxy` and accept an optional worker name, `--watch` and `--json`. Combining the flags prints one JSON object per update. Reading a report succeeds even if there are warnings. These checks send no notifications and do not refresh credentials.
- With a compatible auth proxy, the CLI and TUI request the selected view and worker and fetch only new events on subsequent polls. Older proxies with session control return a full snapshot for local filtering. `oaiso proxy status --json` still returns the full snapshot.
- Proxy totals cover AI and credential broker requests since startup, including authentication denials. Per-worker counts cover the current authenticated session. Error rate counts HTTP 400 and higher and transfer failures divided by completed requests. Canceled requests count as completed and have a separate counter.
- Mean latency spans authentication success to response headers or the WebSocket upgrade result, including local denials. The proxy tracks elapsed time for up to 64 active requests and counts all in-flight requests.
- The proxy keeps the latest 256 events in memory. `--limit` (`-n`) sets the initial count after filtering, from 1 through 256, default 20. Worker history includes retired and reissued sessions with the same name. Watch reports overwritten proxy events in `missed_events` and a new process in `restarted`.
- Restart clears traffic and event history. They exclude URLs, bodies, headers and credentials. Alerts still use persisted execution budgets. See [audit records](../guides/audit.md) for durable operation history.
- Expiry within 15 minutes or usage at 80% triggers `warning`. Within five minutes or at 90%, severity rises to `critical`. Exhaustion shows 100%. Unlimited resources have no percentage alert. Unavailable or indeterminate usage is critical.

### Use the TUI

Press `Y` in `oaiso ui`. The dashboard selects the current worker's session when available.
To open only the auth proxy view without a worker node, run the following command.

```bash
oaiso proxy ui
```

1. The list refreshes about every two seconds. Press `I` for proxy details or connection errors and `R` to reload the list.
   Use the keys above to open a monitor. Press `W` to toggle the selected worker and the entire proxy, and `PgUp` / `PgDn` to scroll. A number after `!` counts active alerts.
2. Select a session with ↑ / ↓ and press `Enter`. Details are a snapshot. Use `Refresh` for a new reading.
3. Use `Tab` to choose an action and `Enter` to review it. The default is `Cancel`. Select `Confirm` to proceed or `Esc` to return.

### Use the interactive console

```bash
oaiso proxy console
```

At `auth-proxy>`, enter `status`, `list`, `inspect demo`, a monitor command such as `alerts demo`, or an action below.
Review the target and effect, then type `yes` only to apply a change. Use `help` for commands and `exit` to leave.
The console only supports admin API operations. It cannot run shell commands or retrieve credentials.

| Example | Effect on this session |
|---|---|
| `pause demo` | Cancel in-flight requests and block new ones until resumed |
| `resume demo` | Lift the pause and keep the original expiry, certificate, model limits and budget |
| `disconnect demo` | Cancel in-flight requests and allow immediate retries |
| `revoke demo` | Cancel requests and retire the session permanently. `resume` cannot restore it |

Actions apply to the selected auth session, including SSE and WebSockets. The VM, general egress and other workers keep running.
Newly issued or restored sessions, including after a worker restart, do not inherit a previous pause or revocation.

- When mTLS is required and the certificate is missing or expired, only `revoke` is available. Check worker startup and whether the worker needs to restart.
- When using an independent profile or external credential store, resume checks that the credentials have not been replaced.
- With [auditing](../guides/audit.md) enabled, failure to save the record blocks resume. Pause, disconnect and revoke remain available.

### Make a single CLI change

Each action also works after `oaiso proxy` and requires `--yes`.
To target only a reviewed session, replace `REVIEWED_REVISION` with the `Revision` from `inspect`.

```bash
oaiso proxy pause demo --revision REVIEWED_REVISION --yes
```

Success prints `Applied pause`. To resume, first check the state and then run the command below.

```bash
oaiso proxy resume demo --yes
```

- A change with `--json` returns `previous_revision` and the resulting `state` and `revision`. Revocation leaves no current revision. A legacy acknowledgement omits the new state and revision.
- Without `--revision`, the command looks up the current session by name when it starts. A change or replacement after lookup invalidates the revision. After a failure or lost response, check `status` and `inspect` before retrying.
- Older proxies and shared listeners cannot provide this console. Check the impact on retained workers before following the [upgrade procedure](../../operations.md#cliプロキシを更新する) (Japanese).

## Build

**For development and custom proxy images built from source.**

```bash
oaiso proxy build
oaiso proxy build --tag my-proxy:v1 -f ./docker/proxy/Dockerfile
```

- `--tag/-t` overrides `proxy_image`; `--dockerfile/-f` selects the Dockerfile.
- Standalone BuildKit imports OCI output into containerd.
- Build from the repository root: the current directory is the context and Go source is required.
- The search order is `docker/proxy/Dockerfile`, legacy `auth-proxy.Dockerfile` / `docker/auth-proxy.Dockerfile`, then the config directory.

## Authorize image identity (v0.0.7)

- Root node state stores the authorized digest and CLI version. Compatibility labels alone do not grant trust. A changed tag is rejected before secrets are supplied.
- `proxy build` authorizes its own build output. Automatic builds use the installed static CLI and never automatically trust a project's Dockerfile.
- Worker builds cannot use product-owned proxy/login references or an already authorized custom proxy reference. Choose a separate worker tag.
- For an imported custom image, review its content and publisher first, then explicitly authorize it as the ordinary operator connected to the same node. This operation does not automatically verify signatures or code safety.

```bash
oaiso proxy trust my-proxy:v1
```

- Go `EnsureCaseProxy` stores admin authority in protected node-owned storage and mounts a 0600 file into the proxy. The value is absent from arguments, environment and labels. It remains while a proxy is retained and is collected after confirmed removal.
- If an older proxy uses a different image or secret mechanism, finish its workers and review retained state before recreating it.

## Edit network settings

```bash
oaiso proxy configure
```

- Fields, saving and application: [proxy settings UI](ui.md#proxy-settings).
- Required order: [configure, check, recreate](../guides/networking.md).

## Stop and remove

**v0.0.8**: `proxy build/run/serve/stop/rm` reject extra positional arguments. Select a proxy to stop or remove with `--name`; input such as `proxy stop NAME` must not silently stop the default proxy.

```bash
# Both default proxies
oaiso proxy stop
oaiso proxy rm

# One named proxy
oaiso proxy stop --name codex-http-proxy
oaiso proxy rm --name codex-http-proxy
```

- Use `--name` for custom names.
- `proxy rm --force` removes a running container.
- Finish worker tasks first; these proxies are shared services.

## Local process

The internal `proxy serve` command is available for development and standalone use:

```bash
oaiso proxy serve --role auth \
  --listen 127.0.0.1:18080 --admin-listen 127.0.0.1:18081 \
  --admin-secret-file "$HOME/.config/codex-dock/proxy-admin-secret"
```

- Role `auth` serves AI/token/admin routes; `egress` forwards general traffic.
- [Create the admin-secret file first](auth.md#create-admin-authority-and-start-the-proxy); this keeps its value out of argv.
- The default data listen address is `0.0.0.0:18080`, so set loopback explicitly for local use.
- This command does not create Kata isolation or worker networks.
- See [standalone use](../proxy-standalone.md).

- Repeat `oaiso proxy run --allow-model model-id` to enforce exact model IDs in fixed AI request bodies.
- See [supported routes and limitations](../sandbox-features.md#model-authorization-and-staged-startup).
