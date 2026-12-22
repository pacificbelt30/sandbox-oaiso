package authproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/auditlog"
)

const fixtureControlToken = "test-only-control-secret"
const fixtureAccess = "test-only-account-access"

func controlFixture(t *testing.T, up http.Handler, mtls bool) (*Proxy, *RemoteProxy, *ControlClient) {
	t.Helper()
	return controlFixtureWithAudit(t, up, mtls, "")
}

func controlFixtureWithAudit(t *testing.T, up http.Handler, mtls bool, audit string) (*Proxy, *RemoteProxy, *ControlClient) {
	t.Helper()
	u := httptest.NewServer(up)
	t.Cleanup(u.Close)
	secret := strings.Repeat("a", 32)
	p, err := NewProxy(Config{WorkerMTLS: mtls, TokenTTL: 60, AdminSecret: secret, AuditDirectory: audit, ListenAddr: "127.0.0.1:0", AdminListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	p.oauthCreds = &OAuthCredentials{AccessToken: fixtureAccess, AccountID: "account", RefreshToken: "test-only-account-refresh", IDToken: privacyIDToken(t), LastRefresh: time.Now().UTC().Format(time.RFC3339)}
	p.chatgptURL = u.URL
	p.oauthTokenURL = u.URL + "/oauth/token"
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	remote, err := LocalControlProxy(t.Context(), "http://"+p.adminAddr, secret, "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := remote.OpenRemoteControl(t.Context(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return p, remote, c
}

func controlCall(handler http.Handler, method, path, token string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+token)
	handler.ServeHTTP(w, r)
	return w
}

func testEnrollment() enrollment {
	return enrollment{Server: "server-a", Environment: "env-a", Token: fixtureControlToken, Expires: time.Now().Add(time.Minute)}
}

func TestRemoteControlAuditFailureBlocksPairingButAllowsRevocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	p, _, c := controlFixtureWithAudit(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.HasSuffix(r.URL.Path, "/enroll") {
			_ = json.NewEncoder(w).Encode(testEnrollment())
			return
		}
		_, _ = io.WriteString(w, `{"manual_pairing_code":"TEST-ONLY"}`)
	}), false, dir)
	alias := enrollFixture(t, c, "enroll")
	h := c.Handler(nil, nil)
	if res := controlCall(h, "POST", controlServer+"/pair", alias); res.Code != http.StatusOK {
		t.Fatal("pairing failed")
	}
	report, err := p.auditJournal().Read()
	if err != nil || len(report.Pending) != 0 || len(report.Records) != 4 ||
		report.Records[3].Subject != auditlog.Digest("remote-control/pair") || report.Records[3].Result != "ok" {
		t.Fatalf("missing audit result (%v)", err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if res := controlCall(h, "POST", controlServer+"/pair", alias); res.Code != http.StatusServiceUnavailable || hits.Load() != 2 {
		t.Fatal("unrecorded pairing reached upstream")
	}
	if res := controlCall(h, "DELETE", controlClients+"env-a/clients/phone", c.credentials.Token); res.Code != http.StatusOK || hits.Load() != 3 {
		t.Fatal("audit failure prevented device revocation")
	}
}

func TestRemoteControlAdminOriginAndProfile(t *testing.T) {
	secret := strings.Repeat("a", 32)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/admin/mode" || r.Header.Get(adminHeader) != secret {
			t.Error("unexpected management request")
			return
		}
		http.Redirect(w, r, "/unexpected", http.StatusFound)
	}))
	defer server.Close()
	for _, endpoint := range []string{
		"http://192.0.2.1:18081", "http://127.0.0.1:65536", "https://localhost:18081",
		"http://127.0.0.1", "http://user@localhost:18081", server.URL + "/", server.URL + "?q", server.URL + "#test",
	} {
		if _, err := LocalControlProxy(t.Context(), endpoint, secret, ""); err == nil {
			t.Errorf("accepted endpoint %q", endpoint)
		}
	}
	if _, err := LocalControlProxy(t.Context(), server.URL, secret[:31], ""); err == nil || hits.Load() != 0 {
		t.Fatal("contacted an unprotected admin endpoint")
	}
	if _, err := LocalControlProxy(t.Context(), strings.Replace(server.URL, "127.0.0.1", "localhost", 1), secret, ""); err == nil || hits.Load() != 1 {
		t.Fatal("accepted or followed an admin redirect")
	}
	for _, tc := range []struct {
		body, profile string
		allowed       bool
	}{
		{`{"worker_token_auth":true,"oauth_mode":false}`, "", false},
		{`{"worker_token_auth":true,"oauth_mode":true,"case_proxy":true}`, "", false},
		{`{"worker_token_auth":true,"oauth_mode":true}`, "work", false},
		{`{"worker_token_auth":true,"oauth_mode":true,"independent_profile":true}`, "other", false},
		{`{"worker_token_auth":true,"oauth_mode":true,"independent_profile":true}`, "work", true},
	} {
		mode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Cxd-Auth-Profile", "work")
			w.Header().Set("X-Cxd-Connection-Version", "login-a")
			_, _ = io.WriteString(w, tc.body)
		}))
		_, err := LocalControlProxy(t.Context(), mode.URL, secret, tc.profile)
		mode.Close()
		if (err == nil) != tc.allowed {
			t.Errorf("wrong eligibility for %s %q (%v)", tc.body, tc.profile, err)
		}
	}
}

func TestRemoteControlWorkerRedirect(t *testing.T) {
	var hits atomic.Int32
	p, _, _ := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/ordinary":
			http.Redirect(w, r, "/permitted", http.StatusFound)
		case "/permitted":
			w.WriteHeader(http.StatusNoContent)
		case "/initial", "/codex/initial":
			http.Redirect(w, r, "/wham/%2572emote/control/server/enroll", http.StatusFound)
		default:
			t.Error("redirect entered remote control")
		}
	}), false)
	token, err := p.IssueToken("worker", 30)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/chatgpt/initial", "/v1/initial"} {
		if res := controlCall(p.server.Handler, "GET", path, token); res.Code != http.StatusFound {
			t.Errorf("unexpected redirect result for %s (%d)", path, res.Code)
		}
	}
	if res := controlCall(p.server.Handler, "GET", "/chatgpt/ordinary", token); res.Code != http.StatusNoContent || hits.Load() != 4 {
		t.Fatal("ordinary redirect handling changed")
	}
}

func enrollFixture(t *testing.T, c *ControlClient, action string) string {
	t.Helper()
	res := controlCall(c.Handler(nil, nil), "POST", controlServer+"/"+action, c.credentials.Token)
	var result enrollment
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil || !strings.HasPrefix(result.Token, "relay-cdx-") ||
		strings.Contains(res.Body.String(), fixtureControlToken) || strings.Contains(res.Body.String(), fixtureAccess) ||
		res.Header().Get("Cache-Control") != "no-store" || result.Expires.After(c.credentials.Expires) {
		t.Fatalf("invalid enrollment response (HTTP %d)", res.Code)
	}
	return result.Token
}

func TestRemoteControlRoles(t *testing.T) {
	var hits atomic.Int32
	p, _, c := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		for _, key := range []string{adminHeader, controlHeader, controlWorker, "Cookie", "X-Codex-Token", "X-Api-Key", "Origin"} {
			if r.Header.Get(key) != "" {
				t.Errorf("internal header %s crossed control boundary", key)
			}
		}
		if strings.HasSuffix(r.URL.Path, "/pair") {
			if r.Header.Get("Authorization") != "Bearer "+fixtureControlToken || r.Header.Get("ChatGPT-Account-Id") != "" {
				t.Error("wrong pairing credential")
			}
			_, _ = io.WriteString(w, `{"manual_pairing_code":"demo"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+fixtureAccess || r.Header.Get("ChatGPT-Account-Id") != "account" {
			t.Error("wrong account credential")
		}
		_ = json.NewEncoder(w).Encode(testEnrollment())
	}), false)
	worker, err := p.IssueToken("guest", 30)
	if err != nil {
		t.Fatal(err)
	}
	original := enrollFixture(t, c, "enroll")
	relay := enrollFixture(t, c, "refresh")
	host := c.credentials.Token
	if original == relay || host == worker || c.credentials.IDToken == p.oauthCreds.IDToken {
		t.Fatal("missing role separation or rotation")
	}
	h := c.Handler(nil, nil)
	for _, path := range []string{controlServer, controlServer + "/pair", controlServer + "/enroll", controlServer + "/refresh", controlClients + "env-a/clients",
		"/chatgpt/wham%2fremote/control/server/enroll", "/chatgpt/wham/%2572emote/control/server", "/v1/%2e%2e/wham/remote/control/server/enroll", "/chatgpt/wham//remote/control/server"} {
		w := controlCall(p.server.Handler, "POST", path, worker)
		if w.Code < 300 {
			t.Errorf("worker reached host route %s", path)
		}
	}
	for _, tc := range []struct{ method, path, token string }{
		{"POST", controlServer + "/enroll", worker}, {"POST", controlServer + "/refresh", relay},
		{"POST", controlServer + "/pair", original}, {"POST", controlServer + "/pair", fixtureControlToken},
		{"POST", controlServer + "/pair", worker}, {"POST", controlServer + "/pair", host},
		{"GET", controlServer, host}, {"GET", controlServer, relay}, {"POST", "/v1/responses", relay},
		{"POST", "/v1/responses", host}, {"POST", controlServer + "/enroll?redirect=1", host},
		{"GET", controlClients + "env-b/clients", host}, {"DELETE", controlClients + "env-a/clients/../bad", host},
		{"GET", controlClients + "env-a/clients", relay}, {"GET", "/token", relay},
		{"POST", controlServer + "/pair/other", relay}, {"POST", controlServer + "/%70air", relay},
		{"GET", "/lease", host}, {"GET", "/admin/mode", host},
	} {
		if w := controlCall(h, tc.method, tc.path, tc.token); w.Code != 401 {
			t.Errorf("accepted invalid %s %s (HTTP %d)", tc.method, tc.path, w.Code)
		}
	}
	for _, token := range []string{relay, host, fixtureControlToken} {
		if controlCall(p.server.Handler, "POST", "/v1/responses", token).Code != 401 {
			t.Error("control credential accepted on data listener")
		}
	}
	for _, header := range []string{"Origin", "Authorization", "X-Api-Key", "X-Codex-Token", controlHeader, controlWorker, adminHeader, "Proxy-Authorization"} {
		r := httptest.NewRequest("POST", controlServer+"/pair", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+relay)
		r.Header.Add(header, "unexpected")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("unexpected %s accepted", header)
		}
	}
	if hits.Load() != 2 {
		t.Fatal("denied requests reached upstream")
	}
	if controlCall(h, "POST", controlServer+"/pair", relay).Code != 200 || hits.Load() != 3 {
		t.Fatal("valid grant refused")
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	if controlCall(h, "POST", controlServer+"/pair", relay).Code != 401 || hits.Load() != 3 {
		t.Fatal("stale grant accepted")
	}
}

func TestRemoteControlMalformedEnrollment(t *testing.T) {
	var variant atomic.Value
	_, _, c := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := testEnrollment()
		switch variant.Load() {
		case "expired":
			result.Expires = time.Now().Add(-time.Minute)
		case "empty":
			result.Token = ""
		case "oversize":
			result.Token = strings.Repeat("a", 17<<10)
		case "server":
			result.Server = "wrong"
		case "environment":
			result.Environment = "wrong"
		case "ambiguous":
			_, _ = fmt.Fprintf(w, `{"server_id":"bad","server_id":"server-a","remote_control_token":%q}`, fixtureControlToken)
			return
		case "error":
			http.Error(w, fixtureControlToken, http.StatusUnauthorized)
			return
		case "redirect":
			http.Redirect(w, r, "/token", http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}), false)
	variant.Store("valid")
	enrollFixture(t, c, "enroll")
	for _, v := range []string{"expired", "empty", "oversize", "server", "environment", "ambiguous", "error", "redirect"} {
		variant.Store(v)
		res := controlCall(c.Handler(nil, nil), "POST", controlServer+"/refresh", c.credentials.Token)
		if res.Code < 400 || strings.Contains(res.Body.String(), fixtureControlToken) {
			t.Errorf("unsafe %s enrollment", v)
		}
	}
}

func TestRemoteControlLateRefresh(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	p, _, c := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		_ = json.NewEncoder(w).Encode(testEnrollment())
	}), false)
	done := make(chan int, 1)
	go func() {
		done <- controlCall(c.Handler(nil, nil), "POST", controlServer+"/refresh", c.credentials.Token).Code
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("no refresh")
	}
	err := c.Close()
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-done:
		if status < 400 {
			t.Fatal("accepted late grant")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("refresh did not finish")
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.control != nil {
		t.Fatal("restored a revoked controller")
	}
}

func TestRemoteControlLeaseCancellation(t *testing.T) {
	for _, end := range []string{"revoke", "restore", "replace", "controller", "proxy", "expiry"} {
		t.Run(end, func(t *testing.T) {
			p, _, c := controlFixture(t, http.NotFoundHandler(), true)
			ttl := 60
			if end == "expiry" {
				ttl = 1
			}
			token, err := p.IssueToken("vm", ttl)
			if err != nil {
				t.Fatal(err)
			}
			if body, err := c.WatchWorker(t.Context(), "vm", token); err == nil {
				body.Close()
				t.Fatal("unbound mTLS token accepted")
			}
			if _, err = p.WorkerTransport(t.Context(), token, ttl); err != nil {
				t.Fatal(err)
			}
			if body, err := c.WatchWorker(t.Context(), "different", token); err == nil {
				body.Close()
				t.Fatal("token used for another VM")
			}
			body, err := c.WatchWorker(t.Context(), "vm", token)
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			done := make(chan struct{})
			go func() { _, _ = io.Copy(io.Discard, body); close(done) }()
			switch end {
			case "revoke":
				p.RevokeToken("vm")
			case "restore":
				err = p.RestoreToken("vm", token, ttl)
			case "replace":
				_, err = p.IssueToken("vm", ttl)
			case "controller":
				err = c.Close()
			case "proxy":
				p.Stop()
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("old worker lease stayed active")
			}
		})
	}
}

func TestRemoteControlHandshakeFailure(t *testing.T) {
	for _, tc := range []struct {
		status, want int
		retry, after string
	}{
		{401, 401, "10", ""}, {403, 403, "10", ""}, {429, 429, "12", "12"},
		{503, 503, "private", ""}, {307, 502, "10", ""}, {500, 502, "10", ""},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			_, _, c := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/enroll") {
					_ = json.NewEncoder(w).Encode(testEnrollment())
					return
				}
				w.Header().Set("Retry-After", tc.retry)
				w.Header().Set("Location", "https://example.invalid/")
				w.Header().Set("Set-Cookie", fixtureControlToken)
				http.Error(w, fixtureControlToken, tc.status)
			}), false)
			alias := enrollFixture(t, c, "enroll")
			h := c.Handler(nil, func(context.Context, *websocket.Conn, *websocket.Conn) {
				t.Fatal("unexpected upgrade")
			})
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", controlServer, nil)
			r.Header.Set("Authorization", "Bearer "+alias)
			r.Header.Set("X-Codex-Server-Id", "server-a")
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			h.ServeHTTP(w, r)
			if w.Code != tc.want || w.Header().Get("Retry-After") != tc.after ||
				w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), fixtureControlToken) {
				t.Fatalf("unsafe or unrecognized handshake error (%d)", w.Code)
			}
		})
	}
}

func TestRemoteControlWebSocket(t *testing.T) {
	for _, end := range []string{"rotate", "replace", "close", "expiry", "stop"} {
		t.Run(end, func(t *testing.T) {
			closed := make(chan struct{})
			p, remote, c := controlFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/wham/remote/control/server" {
					g := testEnrollment()
					if end == "expiry" {
						g.Expires = time.Now().Add(time.Second)
					}
					_ = json.NewEncoder(w).Encode(g)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+fixtureControlToken || r.Header.Get(adminHeader) != "" || r.Header.Get("Origin") != "" || r.Header.Get(controlHeader) != "" {
					t.Error("incorrect websocket injection")
				}
				if r.Header.Get("X-Codex-Subscribe-Cursor") != "offset-11" || r.Header.Get("X-Codex-Host-Device-Kind") != "linux" {
					t.Error("missing server reconnect headers")
				}
				upgrade := websocket.Upgrader{}
				ws, err := upgrade.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer close(closed)
				defer ws.Close()
				_ = ws.WriteMessage(websocket.TextMessage, []byte("connected"))
				_, _, _ = ws.ReadMessage()
			}), false)
			alias := enrollFixture(t, c, "enroll")
			header := make(http.Header)
			c.authorize(header)
			header.Set("X-Codex-Server-Id", "server-a")
			header.Set("X-Codex-Subscribe-Cursor", "offset-11")
			header.Set("X-Codex-Host-Device-Kind", "linux")
			header.Set("Authorization", "Bearer "+alias)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dialer := websocket.Dialer{}
			ws, resp, err := dialer.DialContext(ctx, "ws://"+p.adminAddr+controlPrefix+controlServer, header)
			if resp != nil {
				defer resp.Body.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			defer ws.Close()
			ws.SetReadDeadline(time.Now().Add(4 * time.Second))
			if _, got, err := ws.ReadMessage(); err != nil || string(got) != "connected" {
				t.Fatal("relay not active")
			}
			switch end {
			case "rotate":
				enrollFixture(t, c, "refresh")
			case "replace":
				_, err = remote.OpenRemoteControl(ctx, time.Minute)
			case "close":
				err = c.Close()
			case "stop":
				p.Stop()
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("WebSocket outlived relay grant")
			}
		})
	}
}
