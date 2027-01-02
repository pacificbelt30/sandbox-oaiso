package authproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/credentialstore"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

func testConsole(t *testing.T, p *Proxy) ConsoleService {
	t.Helper()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	client, err := OpenConsole(t.Context(), "http://"+p.adminAddr, p.Endpoint(), p.cfg.AdminSecret, p.cfg.ProfileName)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func changeSession(t *testing.T, client ConsoleService, name, action string) SessionChange {
	t.Helper()
	d, err := client.InspectSession(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	change := SessionChange{Container: name, Revision: d.Revision, Action: action}
	if _, err := client.ControlSession(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	return change
}

func TestConsoleProjectionAndAdminBoundary(t *testing.T) {
	p := meteredProxy(t)
	p.cfg.AllowedModels = []string{"first", "second"}
	p.oauthCreds = &OAuthCredentials{AccountID: "sensitive-account", RefreshToken: "sensitive-refresh", AccessToken: "sensitive-access", IDToken: "sensitive-id", ExpiresAt: 1912320000}
	p.anthropicOAuth = &AnthropicOAuthCredentials{AccessToken: "sensitive-claude", ExpiresAt: 1912320000123}
	p.cfg.CredentialRoutes = []CredentialRoute{{Name: "sensitive-route", Upstream: "https://private.invalid"}}
	p.cfg.NetworkResources.MaxConnections = 50
	client := testConsole(t, p)
	const name = "a+worker&part=2"
	id := identity.Identity{CaseID: "sensitive-case", RunID: "sensitive-run", ConnectionVersion: "sensitive-version", Provider: "openai"}
	token, err := p.IssueTokenWithUsage(name, 60, id, &identity.ModelPolicy{AllowedModels: []string{"first"}}, &identity.UsagePolicy{MaxRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.IssueToken("z", 60); err != nil {
		t.Fatal(err)
	}
	if _, err = p.IssueToken("already-expired", 60); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.tokens["already-expired"].ExpiresAt = time.Now().Add(-time.Minute)
	p.mu.Unlock()
	ctx := t.Context()
	s, err := client.ProxyStatus(ctx)
	if err != nil || len(s.Sessions) != 2 || s.Sessions[0].Container != name || s.Sessions[1].Provider != "any" || s.StartedAt.IsZero() || s.ObservedAt.Before(s.StartedAt) {
		t.Fatal("invalid session list or observation time", err)
	}
	if s.OpenAI.Mode != "oauth" || !s.OpenAI.Refreshable || s.OpenAI.ExpiresAt.Unix() != 1912320000 || s.Anthropic.ExpiresAt.UnixMilli() != 1912320000123 || s.Anthropic.Refreshable || !s.UsageLedger || !s.Audit || s.BrokerRoutes != 1 || s.NetworkResources.MaxConnections != 50 {
		t.Fatal("missing provider or policy information")
	}
	d, err := client.InspectSession(ctx, name)
	if err != nil || d.Revision != s.Sessions[0].Revision || d.Provider != "openai" || d.Usage == nil || d.Usage.Policy.MaxRequests != 2 || d.ModelPolicy == nil || len(d.ModelPolicy.AllowedModels) != 1 || len(d.ProxyModels) != 2 {
		t.Fatal("incorrect session detail", err)
	}
	if _, err = client.InspectSession(ctx, "already-expired"); err == nil {
		t.Fatal("expired record visible before collection")
	}
	for _, path := range []string{"/admin/status", "/admin/status?view=traffic&container=a%2Bworker%26part%3D2", "/admin/status?view=events&limit=1", "/admin/session?container=a%2Bworker%26part%3D2"} {
		for _, check := range []struct {
			origin, secret string
			code           int
		}{
			{p.Endpoint(), p.cfg.AdminSecret, 404},
			{"http://" + p.adminAddr, "", 401},
			{"http://" + p.adminAddr, "wrong", 401},
			{"http://" + p.adminAddr, p.cfg.AdminSecret, 200},
		} {
			req, _ := http.NewRequestWithContext(ctx, "GET", check.origin+path, nil)
			req.Header.Set("X-Proxy-Admin-Secret", check.secret)
			if strings.Contains(path, "view=") {
				req.Header.Set(consoleVersionHeader, "2")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != check.code || check.code == 200 && resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("GET %s status %d, want %d", path, resp.StatusCode, check.code)
			}
			for _, secret := range []string{token, p.cfg.AdminSecret, "sensitive-", "private.invalid", p.apiKey, p.cfg.UsageStateDir} {
				if strings.Contains(string(data), secret) {
					t.Fatal("console response contained a secret, identity or private configuration")
				}
			}
		}
	}
}

func TestConsoleRequiresProtectedSplitListenerAndUnambiguousChange(t *testing.T) {
	for _, cfg := range []Config{
		{AdminSecret: "fixture"},
		{AdminListenAddr: "127.0.0.1:0"},
		{Role: RoleEgress, AdminSecret: "fixture", AdminListenAddr: "127.0.0.1:0"},
	} {
		p, err := NewProxy(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Stop)
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		origin := p.Endpoint()
		if p.adminAddr != "" {
			origin = "http://" + p.adminAddr
		}
		for _, path := range []string{"/admin/status", "/admin/session"} {
			req, _ := http.NewRequest("GET", origin+path, nil)
			req.Header.Set("X-Proxy-Admin-Secret", cfg.AdminSecret)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 404 {
				t.Fatalf("%s exposed without protected split admin (HTTP %d)", path, resp.StatusCode)
			}
		}
	}
	p := meteredProxy(t)
	client := testConsole(t, p)
	if _, err := p.IssueToken("target", 60); err != nil {
		t.Fatal(err)
	}
	d, err := client.InspectSession(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	valid := `{"container":"target","revision":"` + d.Revision + `","action":"revoke"}`
	for _, test := range []struct {
		origin, method, path, secret, body string
		code                               int
	}{
		{p.Endpoint(), "POST", "/admin/session", p.cfg.AdminSecret, valid, 404},
		{"", "POST", "/admin/session", "", valid, 401},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, valid + "{}", 400},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, strings.Replace(valid, "{", `{"Action":"resume",`, 1), 400},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, strings.Replace(valid, "{", `{"unexpected":true,`, 1), 400},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, strings.Replace(valid, "revoke", "issue", 1), 400},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, strings.Replace(valid, d.Revision, "", 1), 400},
		{"", "POST", "/admin/session", p.cfg.AdminSecret, valid + strings.Repeat(" ", 4096), 400},
		{"", "POST", "/admin/session?container=other", p.cfg.AdminSecret, valid, 400},
		{"", "GET", "/admin/session?container=a&container=b", p.cfg.AdminSecret, "", 400},
		{"", "POST", "/admin/status", p.cfg.AdminSecret, valid, 405},
		{"", "DELETE", "/admin/session", p.cfg.AdminSecret, valid, 405},
	} {
		if test.origin == "" {
			test.origin = "http://" + p.adminAddr
		}
		req, _ := http.NewRequest(test.method, test.origin+test.path, strings.NewReader(test.body))
		req.Header.Set("X-Proxy-Admin-Secret", test.secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != test.code {
			t.Fatalf("%s %s: got %d, want %d", test.method, test.path, resp.StatusCode, test.code)
		}
	}
	if after, err := client.InspectSession(t.Context(), "target"); err != nil || after.Revision != d.Revision {
		t.Fatal("invalid requests changed the session")
	}
}

func TestConsolePausesOneSessionRetainingExpiryPolicyAndBudget(t *testing.T) {
	p := meteredProxy(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)
	p.apiUpstreamURL = upstream.URL
	client := testConsole(t, p)
	token, err := p.IssueTokenWithUsage("target", 60, identity.Identity{}, &identity.ModelPolicy{AllowedModels: []string{"small"}}, &identity.UsagePolicy{MaxRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.IssueToken("other", 60)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if got := meteredRequest(t, p, token, `{"model":"small"}`).Code; got != 204 {
		t.Fatal(got)
	}
	before, err := client.InspectSession(ctx, "target")
	if err != nil || before.Requests != 1 || before.InFlight != 0 || before.LastRequestAt.IsZero() {
		t.Fatal("activity was not recorded", err)
	}
	change := changeSession(t, client, "target", Pause)
	health := httptest.NewRecorder()
	p.handleHealth(health, httptest.NewRequest("GET", "/health", nil))
	if !strings.Contains(health.Body.String(), `"active_tokens":1`) {
		t.Fatal("health counted a paused session as active")
	}
	if _, err := client.ControlSession(ctx, change); err == nil {
		t.Fatal("stale pause succeeded")
	}
	if got := meteredRequest(t, p, token, `{"model":"small"}`).Code; got != 401 {
		t.Fatal("paused session accessed AI", got)
	}
	for _, req := range []*http.Request{
		httptest.NewRequest("GET", "/token", nil),
		httptest.NewRequest("POST", "/oauth/token?cdx="+token, strings.NewReader("{}")),
	} {
		rec := httptest.NewRecorder()
		req.Header.Set("X-Codex-Token", token)
		p.server.Handler.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatal("paused session accessed bootstrap/refresh")
		}
	}
	if got := meteredRequest(t, p, other, "{}").Code; got != 204 {
		t.Fatal("unrelated worker lost access", got)
	}
	if err = p.RestoreToken("other", token, 60); err == nil {
		t.Fatal("paused placeholder was rebound")
	}
	paused, err := client.InspectSession(ctx, "target")
	if err != nil || paused.State != SessionPaused || paused.Revision == before.Revision || paused.Usage == nil || paused.Usage.Requests != 1 {
		t.Fatal("pause changed usage or lost state", err)
	}
	changeSession(t, client, "target", Resume)
	after, err := client.InspectSession(ctx, "target")
	if err != nil || after.State != SessionActive || after.ExpiresAt != before.ExpiresAt || after.IssuedAt != before.IssuedAt || after.Revision == paused.Revision {
		t.Fatal("resuming rewrote the lease", err)
	}
	for _, test := range []struct {
		model string
		code  int
	}{{"large", 403}, {"small", 204}, {"small", 429}} {
		if code := meteredRequest(t, p, token, `{"model":"`+test.model+`"}`).Code; code != test.code {
			t.Fatalf("model or metering policy lost: got %d, want %d", code, test.code)
		}
	}
	changeSession(t, client, "target", Revoke)
	if _, err = client.InspectSession(ctx, "target"); err == nil || meteredRequest(t, p, token, "{}").Code != 401 {
		t.Fatal("revoked session remained live")
	}
}

func TestConsoleFailsClosedOnReplacementExpiryAndAuditFailure(t *testing.T) {
	p := newTestProxy(t)
	t.Cleanup(p.Stop)
	p.cfg.AuditDirectory = filepath.Join(t.TempDir(), "audit")
	token, err := p.IssueToken("worker", 60)
	if err != nil {
		t.Fatal(err)
	}
	changeSession(t, p, "worker", Pause)
	d, err := p.InspectSession(t.Context(), "worker")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.RestoreToken("worker", token, 60); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{Revoke, Pause, Disconnect, Resume} {
		if _, err := p.ControlSession(t.Context(), SessionChange{"worker", d.Revision, action}); err == nil {
			t.Fatalf("stale %s targeted a replacement using the same placeholder", action)
		}
	}
	if err := os.WriteFile(filepath.Join(p.cfg.AuditDirectory, "head"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	changeSession(t, p, "worker", Pause)
	d, _ = p.InspectSession(t.Context(), "worker")
	if _, err := p.ControlSession(t.Context(), SessionChange{"worker", d.Revision, Resume}); err == nil {
		t.Fatal("audit failure allowed resumption")
	}
	changeSession(t, p, "worker", Revoke)
	p.cfg.AuditDirectory = ""
	if _, err = p.IssueToken("worker", 60); err != nil {
		t.Fatal(err)
	}
	changeSession(t, p, "worker", Pause)
	d, _ = p.InspectSession(t.Context(), "worker")
	p.tokens["worker"].ExpiresAt = time.Now().Add(-time.Second)
	if _, err := p.ControlSession(t.Context(), SessionChange{"worker", d.Revision, Resume}); err == nil {
		t.Fatal("expired session resumed")
	}
}

func TestConsoleRefusesReplacedProfileAndNeverFollowsRedirects(t *testing.T) {
	const secret = "fixture-private-console-secret-never-valid"
	store := &caseStore{items: map[string]credentialstore.Credentials{"work": {Version: "a", ConnectionVersion: "v1", OpenAIAPIKey: "sensitive-key"}}}
	p, err := NewProxy(Config{CredentialStore: store, ProfileName: "work", AdminListenAddr: "127.0.0.1:0", AdminSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	client := testConsole(t, p)
	if _, err = OpenConsole(t.Context(), "http://"+p.adminAddr, p.Endpoint(), secret, "other"); err == nil {
		t.Fatal("accepted a different auth profile")
	}
	if _, err = p.IssueToken("worker", 60); err != nil {
		t.Fatal(err)
	}
	changeSession(t, client, "worker", Pause)
	d, _ := client.InspectSession(t.Context(), "worker")
	delete(store.items, "work")
	if _, err = client.ControlSession(t.Context(), SessionChange{"worker", d.Revision, Resume}); err == nil {
		t.Fatal("resumed access after profile deletion")
	}
	s, err := client.ProxyStatus(t.Context())
	if err != nil || !s.Revoked || s.Profile != "work" || len(s.Sessions) != 0 {
		t.Fatal("credential revocation not reported", err)
	}
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	for _, u := range []string{redirect.URL, redirect.URL + "?key=" + secret, "http://name:" + secret + "@127.0.0.1"} {
		_, err = OpenConsole(t.Context(), u, p.Endpoint(), secret, "")
		if err == nil || strings.Contains(err.Error(), secret) || calls.Load() != 0 {
			t.Fatal("redirect or malformed endpoint exposed admin authority")
		}
	}
}

func TestConsoleConcurrentChangesSelectExactlyOneRevision(t *testing.T) {
	p := newTestProxy(t)
	t.Cleanup(p.Stop)
	token, err := p.IssueToken("worker", 60)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, _ := p.InspectSession(ctx, "worker")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.ControlSession(cancelled, SessionChange{"worker", d.Revision, Pause}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var wins atomic.Int32
	for i := range 24 {
		wg.Go(func() {
			action := []string{Pause, Disconnect}[i%2]
			if _, err := p.ControlSession(ctx, SessionChange{"worker", d.Revision, action}); err == nil {
				wins.Add(1)
			}
			status, _ := p.ProxyStatus(ctx)
			_, _ = json.Marshal(status)
		})
		wg.Go(func() {
			r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			if _, release, ok := p.workerRequest(r, false); ok {
				release()
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("expected exactly one change to the reviewed revision", wins.Load())
	}
}

type consoleReviewStore struct {
	*caseStore
	duringLoad func()
}

func (s *consoleReviewStore) Load(ctx context.Context, id string) (credentialstore.Credentials, error) {
	if s.duringLoad != nil {
		s.duringLoad()
	}
	return s.caseStore.Load(ctx, id)
}

func TestConsoleResumeStaysBlockedUntilAuditAndCredentialsAreReady(t *testing.T) {
	for _, outcome := range []string{"audit-write-failure", "revoked", "approved"} {
		t.Run(outcome, func(t *testing.T) {
			store := &consoleReviewStore{caseStore: &caseStore{items: map[string]credentialstore.Credentials{
				"work": {Version: "v1", ConnectionVersion: "one", OpenAIAPIKey: "synthetic-key"},
			}}}
			p, err := NewProxy(Config{
				CredentialStore: store, ProfileName: "work", AuditDirectory: filepath.Join(t.TempDir(), "audit"),
				AdminListenAddr: "127.0.0.1:0", AdminSecret: strings.Repeat("s", 32),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Stop)
			token, err := p.IssueToken("target", 60)
			if err != nil {
				t.Fatal(err)
			}
			changeSession(t, p, "target", Pause)
			ctx := t.Context()
			d, err := p.InspectSession(ctx, "target")
			if err != nil {
				t.Fatal(err)
			}
			change := SessionChange{Container: d.Container, Revision: d.Revision, Action: Resume}
			authorized := func() bool {
				r := httptest.NewRequest("GET", "/v1/models", nil)
				r.Header.Set("Authorization", "Bearer "+token)
				_, release, ok := p.workerRequest(r, false)
				if ok {
					release()
				}
				return ok
			}
			checked := false
			store.duringLoad = func() {
				checked = true
				if _, err := p.ControlSession(ctx, change); authorized() || err == nil {
					t.Fatal("pending resume granted access or accepted a competing resume")
				}
				switch outcome {
				case "audit-write-failure":
					// The intent is durable. Make just the result write fail.
					if err := os.WriteFile(filepath.Join(p.cfg.AuditDirectory, "head"), []byte("broken"), 0600); err != nil {
						t.Fatal(err)
					}
				case "revoked":
					changeSession(t, p, "target", Revoke)
				}
			}
			_, err = p.ControlSession(ctx, change)
			want := outcome == "approved"
			if !checked || (err == nil) != want || authorized() != want {
				t.Fatal("resume disagrees with approval outcome", err)
			}
		})
	}
}
