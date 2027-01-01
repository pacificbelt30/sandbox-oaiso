package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/spf13/viper"
)

func TestProxyConsoleCommandsUseConfiguredAuthorityAndReviewedRevision(t *testing.T) {
	isolatedProfiles(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", "")
	const secret = "private-console-fixture-secret-at-least-32-bytes"
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	d := authproxy.SessionDetail{Session: authproxy.Session{
		Container: "test&worker", Provider: "openai", Revision: "first-revision", State: authproxy.SessionActive,
		IssuedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}, ObservedAt: time.Now().UTC()}
	var reads, changes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Proxy-Admin-Secret") != secret {
			http.Error(w, "sensitive-body", http.StatusUnauthorized)
			return
		}
		reads.Add(1)
		switch r.URL.Path {
		case "/admin/mode":
			_, _ = fmt.Fprint(w, `{"worker_token_auth":true,"session_control":true}`)
		case "/admin/status":
			_ = json.NewEncoder(w).Encode(authproxy.ProxyStatus{
				Version: "test-build", StartedAt: d.IssuedAt, ObservedAt: d.ObservedAt,
				Sessions: []authproxy.Session{d.Session},
			})
		case "/admin/session":
			if r.Method == "GET" && r.URL.Query().Get("container") == d.Container {
				_ = json.NewEncoder(w).Encode(d)
				return
			}
			var change authproxy.SessionChange
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&change) != nil || change.Container != d.Container || change.Revision != d.Revision || change.Action != authproxy.Pause {
				http.Error(w, "sensitive-body", http.StatusBadRequest)
				return
			}
			changes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected API path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	viper.Set("proxy.admin_url", server.URL)
	viper.Set("proxy.admin_secret_file", file)
	run := func(use string, args ...string) (string, error) {
		t.Helper()
		cmd := newProxyConsoleCommand(use, "test")
		out := new(strings.Builder)
		cmd.SetOut(out)
		cmd.SetErr(out)
		cmd.SetArgs(args)
		cmd.SilenceUsage = true
		err := cmd.ExecuteContext(t.Context())
		if strings.Contains(out.String(), secret) || strings.Contains(out.String(), "sensitive-body") {
			t.Fatal("admin authority or upstream error body leaked")
		}
		return out.String(), err
	}
	for _, test := range []struct {
		use  string
		args []string
	}{
		{"status", []string{"extra"}},
		{"traffic [WORKER]", []string{"a", "b"}},
		{"events [WORKER]", []string{"--limit=0"}},
		{"events [WORKER]", []string{"--limit=257"}},
		{"alerts [WORKER]", []string{""}},
		{"diagnose [WORKER]", []string{"--yes"}},
		{"inspect WORKER", []string{}},
		{"revoke WORKER", []string{"one", "two", "--yes"}},
		{"pause WORKER", []string{d.Container}},
		{"pause WORKER", []string{d.Container, "--yes", "--revision="}},
		{"status", []string{"--admin-url="}},
	} {
		if _, err := run(test.use, test.args...); err == nil {
			t.Fatalf("invalid arguments accepted for %s", test.use)
		}
	}
	if reads.Load() != 0 {
		t.Fatal("invalid input made a network request")
	}
	output, err := run("status")
	if err != nil || !strings.Contains(output, "test-build") || !strings.Contains(output, d.Container) {
		t.Fatal(output, err)
	}
	output, err = run("status", "--json")
	var s authproxy.ProxyStatus
	if err != nil || json.Unmarshal([]byte(output), &s) != nil || len(s.Sessions) != 1 || s.Sessions[0].Container != d.Container {
		t.Fatal(output, err)
	}
	output, err = run("inspect WORKER", d.Container, "--json")
	var detail authproxy.SessionDetail
	if err != nil || json.Unmarshal([]byte(output), &detail) != nil || detail.Revision != d.Revision {
		t.Fatal(output, err)
	}
	if _, err := run("pause WORKER", "--yes", "--revision=stale", d.Container); err == nil || changes.Load() != 0 {
		t.Fatal("old revision accepted")
	}
	output, err = run("pause WORKER", "-y", "--revision", d.Revision, d.Container, "--json")
	var receipt authproxy.SessionResult
	if err != nil || changes.Load() != 1 || json.Unmarshal([]byte(output), &receipt) != nil || receipt.Revision != "" || receipt.PreviousRevision != d.Revision {
		t.Fatal("legacy change reported a stale revision", err)
	}
	if _, err := run("traffic [WORKER]"); err == nil || !strings.Contains(err.Error(), "monitoring unavailable") {
		t.Fatal("reported fabricated legacy traffic", err)
	}
	// An override must not carry a configured or implicit admin secret with it.
	viper.Set("proxy.admin_url", "http://127.0.0.1:18081")
	reads.Store(0)
	if _, err := run("status", "--admin-url", server.URL); err == nil || reads.Load() != 0 {
		t.Fatal("inherited admin authority across endpoints")
	}
	if _, err := run("status", "--admin-url", server.URL, "--admin-secret-file", file); err != nil {
		t.Fatal(err)
	}
}

func TestProxyConsoleRejectsLegacyAndUnauthorizedWithoutReturningBodies(t *testing.T) {
	isolatedProfiles(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", "private-test-admin-secret")
	for _, code := range []int{200, 401, 503} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/admin/mode" {
				t.Errorf("unexpected legacy fallback: %s", r.URL.Path)
			}
			w.WriteHeader(code)
			if code == 200 {
				_, _ = fmt.Fprint(w, `{"worker_token_auth":true}`)
			} else {
				_, _ = fmt.Fprint(w, "private-response")
			}
		}))
		viper.Set("proxy.admin_url", server.URL)
		_, err := proxyConsoleConnector("", "")(t.Context())
		server.Close()
		if err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatal("legacy or inaccessible proxy was accepted or disclosed private data")
		}
		if code == 401 && !strings.Contains(err.Error(), "denied access") {
			t.Fatal("missing actionable authority error", err)
		}
	}
}

func TestProxyConsoleMonitorCommandsAndNewRevision(t *testing.T) {
	isolatedProfiles(t)
	t.Setenv("HOME", t.TempDir())
	const secret = "private-test-admin-secret"
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", secret)
	now := time.Now().UTC()
	session := authproxy.Session{Container: "worker", State: authproxy.SessionActive, Revision: "reviewed", Provider: "any", Traffic: &authproxy.Traffic{Requests: 4}}
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Proxy-Admin-Secret") != secret {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/admin/mode" {
			_, _ = fmt.Fprint(w, `{"worker_token_auth":true,"session_control":true}`)
			return
		}
		if r.Header.Get("X-Oaiso-Console-Version") != "2" {
			w.WriteHeader(400)
			return
		}
		switch {
		case r.URL.Path == "/admin/status" && r.Method == "GET":
			_ = json.NewEncoder(w).Encode(authproxy.ProxyStatus{
				StartedAt: now.Add(-time.Minute), ObservedAt: now, Sessions: []authproxy.Session{session},
				Monitor: &authproxy.Monitor{
					Traffic:     authproxy.Traffic{Requests: 12},
					Events:      []authproxy.ConsoleEvent{{Sequence: 1, Action: "issue", Container: "worker"}, {Sequence: 2, Action: "bind", Container: "worker"}},
					Alerts:      []authproxy.Finding{{Level: "warning", Code: "session_expiring", Container: "worker"}},
					Diagnostics: []authproxy.Finding{{Level: "warning", Code: "usage_limit", Container: "worker"}},
				},
			})
		case r.URL.Path == "/admin/session" && r.Method == "GET":
			_ = json.NewEncoder(w).Encode(authproxy.SessionDetail{Session: session, ObservedAt: now})
		case r.URL.Path == "/admin/session" && r.Method == "POST":
			n := writes.Add(1)
			revision := "new-revision"
			if n > 1 {
				revision = session.Revision
			}
			_ = json.NewEncoder(w).Encode(authproxy.SessionResult{Action: "pause", Container: session.Container, PreviousRevision: session.Revision, Revision: revision, State: authproxy.SessionPaused})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	viper.Set("proxy.admin_url", server.URL)
	run := func(use string, args ...string) (string, error) {
		t.Helper()
		c := newProxyConsoleCommand(use, "test")
		var out strings.Builder
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(args)
		c.SilenceUsage = true
		err := c.ExecuteContext(t.Context())
		if strings.Contains(out.String(), secret) {
			t.Fatal("disclosed fixture secret")
		}
		return out.String(), err
	}
	for _, tc := range []struct {
		use  string
		args []string
		want string
	}{
		{"traffic [WORKER]", []string{"--json"}, `"requests":12`},
		{"traffic [WORKER]", []string{"worker"}, "4 requests"},
		{"diagnose [WORKER]", []string{"worker"}, "usage_limit"},
		{"alerts [WORKER]", []string{"worker", "--json"}, `"code":"session_expiring"`},
		{"events [WORKER]", []string{"worker", "-n", "1", "--json"}, `"action":"bind"`},
	} {
		output, err := run(tc.use, tc.args...)
		if err != nil || !strings.Contains(output, tc.want) || strings.Contains(output, `"action":"issue"`) || writes.Load() != 0 {
			t.Fatalf("bad read-only output for %s %q %v", tc.use, output, err)
		}
	}
	output, err := run("pause WORKER", "worker", "-y", "--json")
	var result authproxy.SessionResult
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Revision != "new-revision" || result.PreviousRevision != "reviewed" || result.State != "paused" || writes.Load() != 1 {
		t.Fatal("stale or missing receipt", err)
	}
	if _, err := run("pause WORKER", "worker", "-y", "--json"); err == nil || !strings.Contains(err.Error(), "outcome unknown") || writes.Load() != 2 {
		t.Fatal("accepted a stale receipt or retried a mutation", err)
	}
}
