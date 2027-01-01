package authproxy

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/usage"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

func hasFinding(findings []Finding, code string) bool {
	return slices.ContainsFunc(findings, func(f Finding) bool { return f.Code == code })
}

func TestConsoleTrafficAttributionAndRedaction(t *testing.T) {
	p := meteredProxy(t)
	responses := make(chan int, 3)
	responses <- 200
	responses <- 401
	responses <- 429
	close(responses)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Cxd-Policy-Reason", "secret-from-header")
		w.Header().Set("Content-Type", "application/json")
		status := <-responses
		if status == 0 {
			t.Error("unexpected upstream request")
			status = 500
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"message":"secret-from-body","usage":{"total_tokens":1}}`)
	}))
	defer up.Close()
	p.apiUpstreamURL = up.URL
	client := testConsole(t, p)
	token, err := p.IssueTokenWithUsage("alpha", 3600, identity.Identity{}, &identity.ModelPolicy{AllowedModels: []string{"ok"}}, &identity.UsagePolicy{MaxRequests: 3})
	if err != nil {
		t.Fatal(err)
	}
	send := func(key, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		if key != token {
			r.URL.RawQuery = "private=secret-from-url"
		}
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("X-Cxd-Policy-Reason", "secret-from-client")
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		p.handleAPIProxy(rec, r)
		if rec.Code != want {
			t.Fatalf("status %d, want %d", rec.Code, want)
		}
	}
	const good = `{"model":"ok","input":"secret-from-input"}`
	send("secret-bad-key", good, 401)
	send(token, `{"model":"secret-from-model"}`, 403)
	send(token, good, 200)
	send(token, good, 401)
	send(token, good, 429)
	send(token, good, 429)
	s, err := client.ProxyStatus(t.Context())
	if err != nil || s.Monitor == nil {
		t.Fatal("no monitoring response", err)
	}
	m := s.Monitor
	total := m.Traffic
	if total.Requests != 6 || total.Completed != 6 || total.Responses != 5 || total.Errors != 5 || total.Denied != 5 || total.InFlight != 0 || total.MeanHeaderMS <= 0 || math.Abs(total.ErrorPercent-500.0/6) > 0.001 {
		t.Fatalf("bad proxy totals %+v", total)
	}
	d, err := client.InspectSession(t.Context(), "alpha")
	if err != nil || d.Traffic == nil || d.Traffic.Requests != 5 || d.Traffic.Completed != 5 || d.Traffic.ErrorPercent != 80 || d.Traffic.LastFailure.Reason != "usage_limit" || d.Usage.Requests != 3 {
		t.Fatal("worker counted rejected credentials, or confused traffic with durable usage", err)
	}
	if !hasFinding(m.Diagnostics, "worker_auth") || hasFinding(d.Diagnostics, "worker_auth") || !hasFinding(d.Diagnostics, "usage_limit") || !hasFinding(d.Alerts, "budget_requests_100") {
		t.Fatal("wrong scope for diagnostics or budget alerts", m.Diagnostics, d.Diagnostics, d.Alerts)
	}
	want := []string{"", "worker_auth", "model_not_allowed", "upstream_auth", "upstream_rate_limit", "usage_limit"}
	if len(m.Events) != len(want) {
		t.Fatal(m.Events)
	}
	for i, e := range m.Events {
		if e.Sequence != uint64(i+1) || e.Reason != want[i] || (i == 1) != (e.Container == "") {
			t.Fatal("wrong event reason or attribution", e)
		}
	}
	data, err := json.Marshal([]any{s, d})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"secret-", token, p.apiKey, p.cfg.AdminSecret, up.URL, "/v1/responses"} {
		if strings.Contains(string(data), private) {
			t.Fatal("console retained private request, response or credential data")
		}
	}
}

func TestConsoleStreamShowsHeadersBeforeCompletion(t *testing.T) {
	p := meteredProxy(t)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: event\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer up.Close()
	defer close(release)
	p.apiUpstreamURL = up.URL
	client := testConsole(t, p)
	token, err := p.IssueToken("stream", 3600)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", p.Endpoint()+"/v1/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err = io.ReadFull(resp.Body, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	s, err := client.ProxyStatus(t.Context())
	if err != nil || s.Monitor == nil {
		t.Fatal(err)
	}
	m := s.Monitor
	if len(m.Flights) != 1 || m.Flights[0].Container != "stream" || m.Flights[0].Route != "openai" || m.Traffic.InFlight != 1 || m.Traffic.Completed != 0 || m.Traffic.Responses != 1 || m.Traffic.MeanHeaderMS <= 0 {
		t.Fatalf("missing active SSE request %+v", m)
	}
	changeSession(t, client, "stream", Disconnect)
	_, _ = io.ReadAll(resp.Body)
	for deadline := time.Now().Add(3 * time.Second); ; {
		s, err = client.ProxyStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if s.Monitor.Traffic.InFlight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("canceled request remained in flight")
		}
		time.Sleep(time.Millisecond)
	}
	final := s.Monitor.Traffic
	if len(s.Monitor.Flights) != 0 || final.Canceled != 1 || final.Completed != 1 || final.Errors != 0 || final.Responses != 1 || final.MeanHeaderMS != m.Traffic.MeanHeaderMS {
		t.Fatalf("disconnect changed response time or became an error %+v", final)
	}
}

func TestConsoleHistoryAndFlightLimits(t *testing.T) {
	p := meteredProxy(t)
	token, err := p.IssueToken("worker", 3600)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	var releases []func()
	for range flightLimit + 5 {
		_, done, ok := p.workerRequest(r, false)
		if !ok {
			t.Fatal("request rejected")
		}
		releases = append(releases, done)
	}
	first, err := p.ProxyStatus(t.Context())
	if err != nil || len(first.Monitor.Flights) != flightLimit || first.Monitor.Traffic.InFlight != flightLimit+5 {
		t.Fatal("lost the exact count while sampling active requests", err)
	}
	// Exercise snapshots while other goroutines append rejections and close
	// requests. An earlier snapshot must remain immutable after ring wrap.
	var wg sync.WaitGroup
	for _, done := range releases {
		wg.Go(done)
	}
	for range 4 {
		wg.Go(func() {
			for range EventLimit / 2 {
				p.monitor.reject(r)
			}
		})
	}
	for range 10 {
		s, err := p.ProxyStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		totals := s.Monitor.Traffic
		if totals.Completed+totals.InFlight != totals.Requests {
			t.Fatal("torn traffic snapshot")
		}
	}
	wg.Wait()
	s, err := p.ProxyStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Monitor.Events) != 1 || first.Monitor.Events[0].Action != "issue" || len(s.Monitor.Events) != EventLimit || len(s.Monitor.Flights) != 0 || s.Monitor.Traffic.InFlight != 0 {
		t.Fatal("incorrect history or current requests")
	}
	for i, e := range s.Monitor.Events {
		if e.Sequence != uint64(EventLimit+2+i) || e.Action != "denied" || e.Container != "" {
			t.Fatal("out of order or attributed an unauthenticated request", e)
		}
	}
}

func TestConsoleFindingsAtBoundaries(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		used, limit int64
		code        string
	}{
		{9, 0, ""}, {79, 100, ""}, {80, 100, "budget_requests_80"}, {89, 100, "budget_requests_80"},
		{90, 100, "budget_requests_90"}, {100, 100, "budget_requests_100"}, {101, 100, "budget_requests_100"},
		{4, 6, ""}, {5, 6, "budget_requests_80"}, {math.MaxInt64 - 1, math.MaxInt64, "budget_requests_90"},
	} {
		m := Monitor{}
		m.checkBudget("worker", "requests", test.used, test.limit)
		if test.code == "" && len(m.Alerts) != 0 || test.code != "" && (len(m.Alerts) != 1 || m.Alerts[0].Code != test.code) {
			t.Fatal(test, m.Alerts)
		}
	}
	m := Monitor{}
	m.provider(now, "openai", ProviderStatus{Mode: "oauth", ExpiresAt: now.Add(15 * time.Minute)})
	m.provider(now, "anthropic", ProviderStatus{Mode: "oauth", ExpiresAt: now, Refreshable: true})
	m.checkSession(now, Session{Container: "test", State: SessionPaused, ExpiresAt: now.Add(16 * time.Minute), MTLSBound: true, MTLSExpiresAt: now.Add(5 * time.Minute), Metered: true}, true, &usage.Snapshot{
		Policy: identity.UsagePolicy{MaxTokens: 100, MaxBytes: 100}, Tokens: 90, Bytes: 80, Indeterminate: true, Active: 1,
	})
	m.lastFailure(now, &ConsoleEvent{Reason: "upstream_http", At: now.Add(-5*time.Minute - time.Nanosecond)})
	m.sortFindings()
	if len(m.Alerts) != 6 || m.Alerts[0].Code != "oauth_expired" || m.Alerts[1].Code != "mtls_expiring" || m.Alerts[1].Level != critical || m.Alerts[4].Level != warning || !hasFinding(m.Alerts, "budget_bytes_80") || !hasFinding(m.Alerts, "budget_tokens_90") || !hasFinding(m.Alerts, "usage_unavailable") {
		t.Fatal("unexpected expiry/budget alerts", m.Alerts)
	}
	if len(m.Diagnostics) != 3 || !hasFinding(m.Diagnostics, "paused") || !hasFinding(m.Diagnostics, "concurrent_limit") || !hasFinding(m.Diagnostics, "oauth_refresh_needed") {
		t.Fatal("missed state or reported a stale failure", m.Diagnostics)
	}
}

func TestConsoleSessionReceiptTLSAndAudit(t *testing.T) {
	p, err := NewProxy(Config{WorkerMTLS: true, AdminSecret: strings.Repeat("a", 32), AdminListenAddr: "127.0.0.1:0", ListenAddr: "127.0.0.1:0", AuditDirectory: t.TempDir() + "/audit", TokenTTL: 3600})
	if err != nil {
		t.Fatal(err)
	}
	client := testConsole(t, p)
	token, err := p.IssueToken("bound", 3600)
	if err != nil {
		t.Fatal(err)
	}
	inspect := func() SessionDetail {
		d, err := client.InspectSession(t.Context(), "bound")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := inspect(); !hasFinding(d.Diagnostics, "mtls_unbound") {
		t.Fatal("missing unbound diagnosis")
	}
	if _, err = p.WorkerTransport(t.Context(), token, 3600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{Pause, Resume, Disconnect, Pause} {
		before := inspect()
		c := SessionChange{Container: "bound", Revision: before.Revision, Action: action}
		result, err := client.ControlSession(t.Context(), c)
		after := inspect()
		if err != nil || !result.matches(c) || result.Revision != after.Revision || result.State != after.State {
			t.Fatalf("receipt for %s does not match the applied change %v", action, err)
		}
	}
	paused := inspect()
	p.mu.Lock()
	p.tokens["bound"].transportExpiresAt = time.Now().Add(-time.Minute)
	p.mu.Unlock()
	_, err = client.ControlSession(t.Context(), SessionChange{"bound", paused.Revision, Resume})
	if !errors.Is(err, errSessionTLS) {
		t.Fatal("accepted an expired binding", err)
	}
	d := inspect()
	if d.State != SessionPaused || d.Revision != paused.Revision || !hasFinding(d.Alerts, "mtls_expired") || !hasFinding(d.Diagnostics, "mtls_renewal_required") {
		t.Fatal("rejected resume changed the session or concealed TLS expiry")
	}
	result, err := client.ControlSession(t.Context(), SessionChange{"bound", paused.Revision, Revoke})
	if err != nil || result.Revision != "" || result.State != SessionRevoked || result.PreviousRevision != paused.Revision {
		t.Fatal("incorrect revoke receipt", err)
	}
	s, err := client.ProxyStatus(t.Context())
	if err != nil || len(s.Sessions) != 0 {
		t.Fatal(err)
	}
	var got []string
	for _, e := range s.Monitor.Events {
		got = append(got, e.Action)
	}
	if !slices.Equal(got, []string{"issue", "bind", Pause, Resume, Disconnect, Pause, Revoke}) {
		t.Fatal("wrong applied history", got)
	}
	audit, err := p.auditJournal().Read()
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, r := range audit.Records {
		if r.Result == "ok" {
			actions = append(actions, r.Action)
		}
	}
	if !slices.Equal(actions, []string{"issue", Pause, Resume, Disconnect, Pause, Revoke}) {
		t.Fatal("audit actions indistinguishable", actions)
	}
}

func TestConsoleLocalChecksAndLifecycleHistory(t *testing.T) {
	p := meteredProxy(t)
	p.apiKey = ""
	p.anthropicAPIKey = ""
	p.oauthCreds = nil
	p.anthropicOAuth = nil
	p.cfg.AllowedModels = []string{"base"}
	client := testConsole(t, p)
	token, err := p.IssueTokenWithPolicy("worker", 3600, identity.Identity{}, &identity.ModelPolicy{AllowedModels: []string{"other"}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := client.ProxyStatus(t.Context())
	if err != nil || !hasFinding(s.Monitor.Diagnostics, "no_credentials") || !hasFinding(s.Monitor.Diagnostics, "no_allowed_models") {
		t.Fatal("missing local configuration diagnoses", err)
	}
	d, err := client.InspectSession(t.Context(), "worker")
	if err != nil || !hasFinding(d.Diagnostics, "no_allowed_models") {
		t.Fatal("no diagnosis for an empty effective allowlist", err)
	}
	if _, err = p.IssueToken("worker", 3600); err != nil {
		t.Fatal(err)
	}
	if err = p.RestoreToken("worker", token, 3600); err != nil {
		t.Fatal(err)
	}
	p.expireTokens(time.Now().Add(2 * time.Hour))
	s, err = client.ProxyStatus(t.Context())
	if err != nil || len(s.Sessions) != 0 {
		t.Fatal(err)
	}
	var got []string
	for _, e := range s.Monitor.Events {
		got = append(got, e.Action)
	}
	if !slices.Equal(got, []string{"issue", "replace", "issue", "replace", "restore", "expire"}) {
		t.Fatal("wrong replacement, restore or expiry history", got)
	}
}

func TestConsoleLegacyResponsesRemainStrictlyCompatible(t *testing.T) {
	p := meteredProxy(t)
	client := testConsole(t, p)
	if _, err := p.IssueToken("worker", 60); err != nil {
		t.Fatal(err)
	}
	d, err := client.InspectSession(t.Context(), "worker")
	if err != nil || d.Traffic == nil || len(d.Alerts) == 0 {
		t.Fatal("missing extended session", err)
	}
	send := func(method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+p.adminAddr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Proxy-Admin-Secret", p.cfg.AdminSecret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("legacy %s status %d %v", path, resp.StatusCode, err)
		}
		return string(data)
	}
	for _, path := range []string{"/admin/status", "/admin/session?container=worker"} {
		data := send("GET", path, "", 200)
		for _, field := range []string{`"monitor"`, `"traffic"`, `"alerts"`, `"diagnostics"`} {
			if strings.Contains(data, field) {
				t.Fatal("legacy decoder would reject added fields", field)
			}
		}
	}
	data, err := json.Marshal(SessionChange{"worker", d.Revision, Pause})
	if err != nil {
		t.Fatal(err)
	}
	if send("POST", "/admin/session", string(data), 204) != "" {
		t.Fatal("legacy POST must have an empty response")
	}
}

func TestConsoleRefreshRejectionsStayOutsideTraffic(t *testing.T) {
	p := meteredProxy(t)
	p.oauthCreds = &OAuthCredentials{AccessToken: "private-access", RefreshToken: "private-refresh"}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private-provider-rejection", http.StatusUnauthorized)
	}))
	defer up.Close()
	p.oauthTokenURL = up.URL
	token, err := p.IssueToken("worker", 3600)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"private-invalid", token} {
		r := httptest.NewRequest("POST", "/oauth/token?cdx="+key, strings.NewReader(`{"refresh_token":"private-input"}`))
		w := httptest.NewRecorder()
		p.handleOAuthTokenRefresh(w, r)
		if w.Code != 401 {
			t.Fatal("refresh response changed", w.Code)
		}
	}
	s, err := p.ProxyStatus(t.Context())
	if err != nil || s.Monitor.Traffic.Requests != 0 || !hasFinding(s.Monitor.Diagnostics, "worker_auth") || !hasFinding(s.Monitor.Diagnostics, "oauth_refresh") {
		t.Fatal("missing refresh diagnoses or miscounted traffic", err)
	}
	data, err := json.Marshal(s.Monitor)
	if err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), token) {
		t.Fatal("refresh rejection exposed private inputs", err)
	}
}

func TestConsoleFailedUpgradePreservesHTTPResult(t *testing.T) {
	p := meteredProxy(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A non-upgrading endpoint can return success to HTTP clients.
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	p.apiUpstreamURL = up.URL
	token, err := p.IssueToken("worker", 3600)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/v1/responses", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	w := httptest.NewRecorder()
	p.handleAPIProxy(w, r)
	d, err := p.InspectSession(t.Context(), "worker")
	if err != nil || w.Code != 200 || d.Traffic == nil || d.Traffic.Errors != 1 || d.Traffic.LastFailure == nil || d.Traffic.LastFailure.Status != 200 || !hasFinding(d.Diagnostics, "websocket_handshake") {
		t.Fatal("non-upgrading endpoint did not appear as a failed WebSocket handshake", err)
	}
}
