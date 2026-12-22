package remoteapp

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

func fixture(t *testing.T, version, token string) (string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "oaiso-rc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Mkdir(filepath.Join(dir, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"tokens":{"access_token":"` + token + `"}}`)
	if err := os.WriteFile(filepath.Join(dir, ".codex", "auth.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "codex")
	stub := `#!/bin/sh
set -eu
if [ "$1" = "--version" ]; then
    echo "codex-cli ` + version + `"
    exit
fi
test "$1 $2" = 'app-server --stdio'
test -z "${CODEX_DOCK_PROXY_ADMIN_SECRET:-}${OPENAI_API_KEY:-}"
test "$CODEX_EXEC_SERVER_URL" = none
test "$PWD" = "$HOME"
exec /bin/cat
`
	if err := os.WriteFile(bin, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, bin
}

func TestControllerValidatesBeforeRPC(t *testing.T) {
	for _, tc := range []struct{ version, token, want string }{
		{"0.0.0", "host-cdx-test", "incompatible"},
		{workerpolicy.RemoteCodexVersion, "worker-cdx-test", "missing Remote Control grant"},
		{workerpolicy.RemoteCodexVersion, "host-cdx-test", "controller unavailable"},
	} {
		dir, bin := fixture(t, tc.version, tc.token)
		err := Run(t.Context(), bin, dir, dir, 0)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.token) {
			t.Fatalf("expected %q, got %v", tc.want, err)
		}
	}
}

func TestSupervisorLossStopsApp(t *testing.T) {
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", "test-only")
	t.Setenv("OPENAI_API_KEY", "test-only")
	dir, bin := fixture(t, workerpolicy.RemoteCodexVersion, "host-cdx-test")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, workerpolicy.RemoteRPCSocket), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_ = ln.SetDeadline(deadline)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, bin, dir, dir, 0) }()
	rpc, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Close()
	_ = rpc.SetDeadline(deadline)
	roundTrip(t, rpc, rpc)
	// Keep the read end open. Even a half-close must tear down the child.
	if err := rpc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil || ctx.Err() != nil {
			t.Fatalf("app did not exit cleanly on EOF: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("app survived the supervisor")
	}
}

func TestPrivateLoopbackForwarder(t *testing.T) {
	dir, _ := fixture(t, workerpolicy.RemoteCodexVersion, "host-cdx-test")
	path := filepath.Join(dir, workerpolicy.RemoteDataSocket)
	endpoint, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = endpoint.SetDeadline(deadline)
	go forward(ctx, ln, path)
	client, err := (&net.Dialer{}).DialContext(ctx, "tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := endpoint.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	_ = server.SetDeadline(deadline)
	_ = client.SetDeadline(deadline)
	roundTrip(t, client, server)
	roundTrip(t, server, client)
	cancel()
	for _, c := range []net.Conn{client, server} {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("connection outlived cancellation: %v", err)
		}
	}
}

func roundTrip(t *testing.T, from, to net.Conn) {
	t.Helper()
	const payload = "private test message\n"
	if _, err := io.WriteString(from, payload); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(to, buf); err != nil || string(buf) != payload {
		t.Fatalf("message did not arrive: %v", err)
	}
}
