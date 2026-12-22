package remotecontrol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/remoteapp"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// Run the real in-container transport with a private test fixture, without
// introducing a host execution fallback into the product.
type emptyWorkers struct {
	Workers
	done chan error
}

// Only the test double runs in the host namespace. Give it a throwaway
// origin rather than assuming that the container's port is free here.
func fixtureOrigin(t *testing.T, root string) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	key := accountKey("", "", "fixture")
	dir := filepath.Join(root, key)
	if err := privateDir(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := saveJSON(filepath.Join(dir, "state.json"), state{Account: key, Port: ln.Addr().(*net.TCPAddr).Port}); err != nil {
		t.Fatal(err)
	}
}

func (emptyWorkers) RemoteEndpoint() string { return "test-node" }

func (w *emptyWorkers) StartRemoteApp(ctx context.Context, app sandbox.RemoteApp) error {
	name, release, err := unixPath(filepath.Join(app.IPC(), workerpolicy.RemoteDataSocket))
	if err != nil {
		return err
	}
	w.done = make(chan error, 1)
	done := w.done
	go func() {
		defer release()
		done <- remoteapp.Run(ctx, app.Image, app.Home(), filepath.Dir(name), app.Port)
	}()
	return nil
}

func (w *emptyWorkers) StopRemoteApp(ctx context.Context, _ sandbox.RemoteApp) error {
	if w.done == nil {
		return nil
	}
	select {
	case err := <-w.done:
		w.done = nil
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (emptyWorkers) CheckRemoteShares(_ context.Context, dir string) error {
	// Admission must reserve private storage before starting the app-server.
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		return errors.New("missing private directory")
	}
	return nil
}

func TestControllerProcessLifecycle(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("OPENAI_API_KEY", "test-only-parent")
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", "test-only-parent")
	var opened, closed atomic.Int32
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/mode":
			_, _ = io.WriteString(w, `{"worker_token_auth":true,"worker_mtls":true,"oauth_mode":true}`)
		case "/admin/remote-control":
			if r.Method == "DELETE" {
				closed.Add(1)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			opened.Add(1)
			_ = json.NewEncoder(w).Encode(authproxy.ControlCredentials{
				Account: "fixture", Token: "host-cdx-fixture", IDToken: "test-only", Expires: time.Now().Add(time.Minute),
			})
		default:
			t.Error("unexpected host request")
			http.NotFound(w, r)
		}
	}))
	defer admin.Close()
	proxy, err := authproxy.LocalControlProxy(t.Context(), admin.URL, strings.Repeat("p", 32), "")
	if err != nil {
		t.Fatal(err)
	}

	// A deterministic local CLI covers the actual child process, private HOME,
	// initialization, lifecycle signal and cleanup without a developer login.
	stub := `#!/bin/sh
set -eu
test "$CODEX_EXEC_SERVER_URL" = none
test "$CODEX_HOME" = "$HOME/.codex"
test "$PWD" = "$HOME"
test -f "$CODEX_HOME/auth.json"
test -z "${OPENAI_API_KEY:-}${CODEX_DOCK_PROXY_ADMIN_SECRET:-}"
if [ "$1" = "--version" ]; then
    echo "codex-cli ` + CodexVersion + `"
    exit
fi
test "$1 $2" = "app-server --stdio"
while IFS= read -r request; do
    case "$request" in
        *'"method":"initialize"'*) echo '{"id":1,"result":{}}' ;;
        *'"method":"initialized"'*) ;;
        *'"method":"remoteControl/enable"'*) echo '{"id":2,"result":{"status":"connected","environmentId":"env","installationId":"install"}}' ;;
        *) exit 1 ;;
    esac
done
`
	cfg := Config{Dir: filepath.Join(root, "rc"), Image: filepath.Join(root, "fixture-cli"), Model: "test", TTL: time.Minute}
	fixtureOrigin(t, cfg.Dir)
	if err = os.WriteFile(cfg.Image, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cfg.Dir, accountKey("", "", "fixture"))
	auth := filepath.Join(dir, "home", ".codex", "auth.json")
	port := 0
	for _, mode := range []string{"stop", "signal"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, announce := io.Pipe()
		cfg.Output = announce
		done := make(chan error, 1)
		go func(config Config) {
			defer announce.Close()
			done <- Run(ctx, config, proxy, &emptyWorkers{})
		}(cfg)
		line, readErr := bufio.NewReader(out).ReadString('\n')
		_ = out.Close()
		if readErr != nil || !strings.Contains(line, "connected") || strings.Contains(line, "fixture") {
			cancel()
			t.Fatalf("controller did not start cleanly (%v, %v)", readErr, <-done)
		}
		saved, err := loadState(dir)
		if err != nil || saved.Environment != "env" || saved.Installation != "install" || port != 0 && port != saved.Port {
			cancel()
			t.Fatal("registration not preserved")
		}
		port = saved.Port
		if mode == "stop" {
			stopped, stopErr := Request(ctx, cfg.Dir, Command{Action: "stop"})
			if stopErr != nil || stopped.Status != "stopped" {
				cancel()
				t.Fatalf("stop failed: %v", stopErr)
			}
			if _, err = os.Lstat(filepath.Join(cfg.Dir, journalName)); !os.IsNotExist(err) {
				cancel()
				t.Fatal("stop returned before cleanup")
			}
		} else {
			cancel()
		}
		select {
		case err = <-done:
			cancel()
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatal("controller did not exit")
		}
		for _, p := range []string{socketName(cfg.Dir), auth} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Fatal("controller retained socket or placeholder credentials")
			}
		}
	}
	if opened.Load() != 2 || closed.Load() != 2 {
		t.Fatal("controller lease not closed")
	}
}
