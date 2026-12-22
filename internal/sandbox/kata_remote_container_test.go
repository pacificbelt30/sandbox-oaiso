package sandbox

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/engine"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

//go:embed testdata/terminal_screen.py
var remoteTerminalScreen string

//go:embed testdata/remote-control-ui.py
var remoteUIProbe string

// TestKataRemoteContainer drives the installed CLI, node, runc and the
// image's pinned Codex. Only the auth service and paired device are simulated.
// Use independent random profiles so the test never targets a user session.
func TestKataRemoteContainer(t *testing.T) {
	if os.Getenv("CODEX_DOCK_KATA_E2E") != "1" {
		t.Skip("set CODEX_DOCK_KATA_E2E=1 on an isolated matching node")
	}
	bin, image := os.Getenv("CODEX_DOCK_KATA_TEST_BINARY"), os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE")
	if image == "" {
		image = "codex-dock:latest"
	}
	if bin == "" || os.Geteuid() == 0 {
		t.Fatal("Remote Control acceptance needs a non-root operator, the matching CLI and the built-in worker image")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	m, err := NewManager(ManagerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	home := t.TempDir()
	const secret = "remote-control-acceptance-only-admin-fixture"
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CODEX_DOCK_PROXY_ADMIN_SECRET=" + secret,
		"CODEX_DOCK_KATA_NODE_SOCKET=" + engine.Socket(), "OPENAI_API_KEY=unrelated-parent-fixture"}
	type target struct {
		cli     func(args ...string) (string, error)
		ui      func() error
		name    string
		enrolls *atomic.Int32
	}
	newProfile := func() target {
		t.Helper()
		profile := "rc-" + randomSuffix()
		enrolls := new(atomic.Int32)
		proxy := remoteAppFixture(t, profile, secret, enrolls)
		t.Cleanup(proxy.Close)
		config := filepath.Join(home, profile+".toml")
		settings := fmt.Sprintf("default_image = %q\n[proxy]\nadmin_url = %q\n", image, proxy.URL)
		if err := os.WriteFile(config, []byte(settings), 0600); err != nil {
			t.Fatal(err)
		}
		run := func(args ...string) (string, error) {
			callCtx := ctx
			if args[0] == "stop" {
				// Cleanup must still reach this profile if the test times out.
				stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
				defer stop()
				callCtx = stopCtx
			}
			command := exec.CommandContext(callCtx, bin, append([]string{"--config", config, "--auth-profile", profile, "remote-control"}, args...)...)
			command.Env = env
			output, err := command.CombinedOutput()
			if bytes.Contains(output, []byte(secret)) || bytes.Contains(output, []byte("host-cdx-")) {
				t.Fatal("private controller settings reached CLI output")
			}
			return string(output), err
		}
		ui := func() error {
			probe := exec.CommandContext(ctx, "python3", "-c", remoteTerminalScreen+"\n"+remoteUIProbe, bin, config, profile)
			probe.Env = env
			probe.Stderr = os.Stderr
			return probe.Run()
		}
		return target{cli: run, ui: ui, name: (RemoteApp{Profile: profile}).name(), enrolls: enrolls}
	}
	first, second := newProfile(), newProfile()
	active := map[string]target{}
	defer func() {
		for _, app := range active {
			if _, err := app.cli("stop"); err != nil {
				t.Errorf("cleanup %s: %v", app.name, err)
			}
		}
	}()
	start := func(app target) string {
		t.Helper()
		out, err := app.cli("start", "--ttl", "5m")
		if err != nil {
			t.Fatalf("start %s: %v %s", app.name, err, out)
		}
		active[app.name] = app
		if !strings.Contains(out, "Remote Control connected") {
			t.Fatal("start returned without readiness")
		}
		if status, err := app.cli("status", "--json"); err != nil || !strings.Contains(status, `"status":"connected"`) ||
			!strings.Contains(status, `"runtime":"runc"`) || !strings.Contains(status, `"mode":"background"`) {
			t.Fatalf("status after detached start: %v %s", err, status)
		}
		v, err := m.cli.ContainerInspect(ctx, app.name)
		if err != nil || v.ContainerJSONBase == nil || v.State == nil || !v.State.Running || v.HostConfig == nil || v.Config == nil ||
			v.HostConfig.Runtime != RuntimeRunc || !v.HostConfig.ReadonlyRootfs || v.HostConfig.NetworkMode != "none" ||
			len(v.HostConfig.Mounts) != 3 || v.NetworkSettings == nil || len(v.NetworkSettings.Networks) != 0 || len(v.NetworkSettings.Ports) != 0 ||
			v.Config.Labels[workerpolicy.RemoteLabel] == "" || v.Config.Labels[labelManaged] != "" {
			t.Fatalf("invalid isolated Remote Control service (%v)", err)
		}
		spec, err := json.Marshal(v)
		if err != nil || bytes.Contains(spec, []byte(secret)) || bytes.Contains(spec, []byte("host-cdx-")) || bytes.Contains(spec, []byte("unrelated-parent-fixture")) {
			t.Fatal("sensitive settings in the container spec")
		}
		if probe, err := m.execTrusted(ctx, v.ID, []string{"/usr/bin/python3", "-c", remoteAppProbe}); err != nil || string(probe) != "isolated\n" {
			t.Fatalf("controller isolation check: %v", err)
		}
		return v.ID
	}
	stop := func(app target, id string) {
		t.Helper()
		if out, err := app.cli("stop"); err != nil || strings.TrimSpace(out) != "stopped" {
			t.Fatalf("stop %s: %v %s", app.name, err, out)
		}
		delete(active, app.name)
		if _, err := m.cli.ContainerInspect(ctx, id); !errdefs.IsNotFound(err) {
			t.Fatalf("controller remained after stop: %v", err)
		}
	}
	active[first.name] = first
	if err := first.ui(); err != nil {
		t.Fatalf("public Remote Control TUI: %v", err)
	}
	if _, err := m.cli.ContainerInspect(ctx, first.name); !errdefs.IsNotFound(err) || first.enrolls.Load() != 1 {
		t.Fatal("TUI did not complete a single registration and remove its controller")
	}
	delete(active, first.name)
	t.Log("verified TUI opt-in, profile, detached session, CLI status and explicit stop")
	id := start(first)
	if _, err := first.cli("start"); err == nil {
		t.Fatal("duplicate supervisor started")
	}
	other := start(second)
	if other == id {
		t.Fatal("profiles share a container")
	}
	stop(first, id)
	if _, err := second.cli("status"); err != nil {
		t.Fatal("stop affected another profile")
	}
	restarted := start(first)
	if restarted == id || first.enrolls.Load() != 1 || second.enrolls.Load() != 1 {
		t.Fatal("fresh container did not reuse the same registration")
	}
	stop(first, restarted)
	stop(second, other)
}

// The probe runs with the container's own UID, capabilities and namespaces.
const remoteAppProbe = `
import os, pathlib, socket
P = pathlib.Path
assert os.geteuid() != 0 and os.getegid() != 0
assert [name for _, name in socket.if_nameindex()] == ["lo"]
assert os.statvfs("/").f_flag & os.ST_RDONLY
assert os.statvfs("/run/oaiso-remote").f_flag & os.ST_RDONLY
assert sorted(p.name for p in P("/run/oaiso-remote").iterdir()) == ["data.sock"]
assert P("/run/oaiso-remote/data.sock").is_socket()
assert not any(P(p).exists() for p in ["/run/codex-dock-node.sock", "/run/codex-dock-containerd/containerd.sock", "/run/cxd-admin-secret"])
s = P("/proc/1/status").read_text()
for flag in ["NoNewPrivs:\t1", "Seccomp:\t2", "CapEff:\t0000000000000000", "CapBnd:\t0000000000000000"]:
    assert flag in s
assert any(p.read_bytes().split(b"\0")[1:3] == [b"app-server", b"--stdio"] for p in P("/proc").glob("[0-9]*/cmdline"))
assert not any(p.name == "host.sock" for p in P("/home/codex").rglob("*.sock"))
print("isolated")
`

func remoteAppFixture(t *testing.T, profile, secret string, enrolls *atomic.Int32) *httptest.Server {
	t.Helper()
	const admin = "/admin/remote-control"
	const relay = admin + "/chatgpt/wham/remote/control/server"
	expires := time.Now().UTC().Add(5 * time.Minute)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Proxy-Admin-Secret") != secret {
			http.Error(w, "missing administrator", http.StatusForbidden)
			return
		}
		write := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		switch r.URL.Path {
		case "/admin/mode":
			w.Header().Set("X-Cxd-Auth-Profile", profile)
			w.Header().Set("X-Cxd-Connection-Version", "fixture-v1")
			write(map[string]bool{"independent_profile": true, "worker_token_auth": true, "worker_mtls": true, "oauth_mode": true})
		case admin:
			if r.Method == "DELETE" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			payload := `{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture","chatgpt_plan_type":"plus"}}`
			write(authproxy.ControlCredentials{Token: "host-cdx-test", Account: "fixture", IDToken: "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".placeholder", Expires: expires, LastRefresh: time.Now().UTC().Format(time.RFC3339)})
		case relay + "/enroll", relay + "/refresh":
			if r.URL.Path == relay+"/enroll" {
				enrolls.Add(1)
			}
			write(map[string]any{"server_id": "host", "environment_id": "env", "remote_control_token": "relay-cdx-test", "expires_at": expires})
		case relay:
			up := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
			ws, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = ws.Close() }()
			_ = ws.SetReadDeadline(expires)
			for {
				if _, _, err := ws.ReadMessage(); err != nil {
					return
				}
			}
		default:
			if r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			write(map[string]any{"models": []string{}})
		}
	}))
}
