package cmd

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dockerdefaults "github.com/pacificbelt30/codex-dock/docker"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

func controlCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	c := newRemoteControlCommand()
	c.SetArgs(args)
	c.SilenceErrors, c.SilenceUsage = true, true
	var out bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&out)
	err := c.ExecuteContext(t.Context())
	return out.String(), err
}

func TestRemoteControlUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	help, err := controlCLI(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"start", "status", "pair", "devices", "revoke", "add", "remove", "stop"} {
		if !strings.Contains(help, name) {
			t.Errorf("missing %s in help", name)
		}
	}
	if !bytes.Contains(dockerdefaults.Dockerfile, []byte("ARG CODEX_CLI_VERSION="+remotecontrol.CodexVersion+"\n")) {
		t.Error("review the Remote Control protocol before updating the worker CLI")
	}
	for _, args := range [][]string{
		{"pair", "--qr", "--json"}, {"status", "--qr"},
		{"pair", "guest"}, {"add"}, {"stop", "extra"}, {"remove"}, {"revoke"}, {"devices", "extra"},
		{"start", "--ttl", "0"}, {"start", "--ttl", "25h"}, {"start", "--model", "bad\nsetting"},
		{"start", "--codex=/tmp/codex"}, {"start", "--image="}, {"start", "--json"}, {"start", "--listen", "0.0.0.0:80"},
	} {
		if _, err := controlCLI(t, args...); err == nil {
			t.Errorf("accepted invalid arguments %q", args)
		}
	}
	if out, err := controlCLI(t, "pair", "--qr"); err == nil || out != "" || !strings.Contains(err.Error(), "private interactive terminal") {
		t.Fatal("QR output was not limited to an interactive terminal")
	}
	if _, err := controlCLI(t, "status"); err == nil || !strings.Contains(err.Error(), "remote-control start") {
		t.Fatal("missing recovery hint for a stopped controller")
	}
}

func TestRemoteControlUIIsLazy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	host := remoteControlUI()
	if host.Profile != selectedAuthProfile() || host.Defaults.TTL != 8*time.Hour || host.Defaults.Model != "gpt-5.4-mini" {
		t.Fatal("TUI and CLI have different Remote Control defaults")
	}
	if _, err := host.Request(t.Context(), remotecontrol.Command{Action: "status", Profile: host.Profile}); err != remotecontrol.ErrInactive {
		t.Fatalf("inactive status returned %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("dashboard or status created host state: %v, %v", entries, err)
	}
	dir, err := sandbox.RemoteControlDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "container.json")
	if err = os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := host.Request(t.Context(), remotecontrol.Command{Action: "status"})
	if err != remotecontrol.ErrInactive || !res.CleanupPending {
		t.Fatal("missing pending cleanup indication")
	}
	if _, err = host.Request(t.Context(), remotecontrol.Command{Action: "cleanup"}); err == nil {
		t.Fatal("recovered from an invalid ownership record")
	}
	if contents, err := os.ReadFile(file); err != nil || string(contents) != "invalid" {
		t.Fatal("status or failed cleanup changed the journal")
	}
}

func TestRemoteControlOutput(t *testing.T) {
	home, err := os.MkdirTemp("", "rc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	dir, err := sandbox.RemoteControlDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "host.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, tc := range []struct {
		args           []string
		response, want string
	}{
		{[]string{"status"}, `{"status":"connected","runtime":"runc","mode":"background","expires_at":"2026-12-21T18:00:00Z"}`, "Controller runc (background)"},
		{[]string{"status"}, `{"status":"connected","workers":[{"name":"backend","ready":false,"thread_id":"t1"}]}`, "paused  [backend] Oaiso  t1"},
		{[]string{"pair"}, `{"manual_pairing_code":"TEST-ONLY","expires_at":"2026-12-20T12:00:00Z"}`, "TEST-ONLY (private, expires 2026-12-20T12:00:00Z)"},
		{[]string{"devices"}, `{"devices":[{"clientId":"phone","displayName":"abc\u001b[31m"}]}`, `phone  "abc\x1b[31m"`},
		{[]string{"add", "backend", "--json"}, `{"workers":[{"name":"backend","thread_id":"t1","ready":true}]}`, `"thread_id":"t1"`},
		{[]string{"remove", "backend"}, `{"status":"removed"}`, "removed"},
	} {
		ch := make(chan error, 1)
		go func() {
			_ = listener.SetDeadline(time.Now().Add(5 * time.Second))
			conn, err := listener.AcceptUnix()
			if err != nil {
				ch <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			var req struct{ Action, Name string }
			if err = json.NewDecoder(conn).Decode(&req); err == nil {
				if req.Action != tc.args[0] || (len(tc.args) > 1 && req.Name != "backend") {
					t.Error("wrong management request")
				}
				_, err = conn.Write([]byte(tc.response))
			}
			ch <- err
		}()
		out, err := controlCLI(t, tc.args...)
		if serverErr := <-ch; serverErr != nil {
			t.Fatal(serverErr)
		}
		if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "\x1b") {
			t.Errorf("unexpected %q output %q (%v)", tc.args, out, err)
		}
	}
}
