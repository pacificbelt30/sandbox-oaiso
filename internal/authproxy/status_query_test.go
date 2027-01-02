package authproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

// Compare the two HTTP response paths on the same in-memory data. This
// includes query validation and JSON encoding, excluding CLI startup and I/O.
func BenchmarkProxyStatus(b *testing.B) {
	p, err := NewProxy(Config{TokenTTL: 3600, AdminSecret: strings.Repeat("s", 32), AdminListenAddr: "127.0.0.1:0"})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(p.Stop)
	for i := range 256 {
		if _, err := p.IssueToken(fmt.Sprintf("worker-%04d", i), 3600); err != nil {
			b.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, query string }{
		{"full", ""},
		{"summary", "?view=summary"},
		{"worker", "?view=traffic&container=worker-0000"},
		{"events", "?view=events&limit=20"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, "/admin/status"+tc.query, nil)
			r.Header.Set(consoleVersionHeader, "2")
			r.Header.Set("X-Proxy-Admin-Secret", p.cfg.AdminSecret)
			b.ReportAllocs()
			var n int
			for b.Loop() {
				w := httptest.NewRecorder()
				p.handleAdminStatus(w, r)
				if w.Code != http.StatusOK {
					b.Fatal(w.Code)
				}
				n = w.Body.Len()
			}
			b.ReportMetric(float64(n), "response-B/op")
		})
	}
}

func TestScopedStatusReadsOnlySelectedWorkerAndView(t *testing.T) {
	p := meteredProxy(t)
	client := testConsole(t, p)
	const name = "a+worker&part=2 日本語"
	for _, n := range []string{name, "peer"} {
		if _, err := p.IssueTokenWithUsage(n, 60, identity.Identity{CaseID: "case", RunID: "run", ConnectionVersion: "v1", Provider: "openai"}, nil, &identity.UsagePolicy{MaxRequests: 2}); err != nil {
			t.Fatal(err)
		}
	}
	changeSession(t, client, name, Pause)
	read := func(q StatusQuery) ProxyStatus {
		t.Helper()
		s, err := ReadStatus(t.Context(), client, q)
		if err != nil || s.Monitor == nil {
			t.Fatalf("%s: %v", q.View, err)
		}
		return s
	}
	for _, view := range []string{ViewTraffic, ViewAlerts, ViewDiagnose} {
		s := read(StatusQuery{View: view, Worker: name})
		if len(s.Sessions) != 1 || s.Sessions[0].Container != name || len(s.Monitor.Events) != 0 {
			t.Fatal("wrong worker or history in", view)
		}
		if view == ViewTraffic && (s.Sessions[0].Traffic == nil || len(s.Monitor.Alerts) > 0 || len(s.Monitor.Diagnostics) > 0) {
			t.Fatal("expected traffic only")
		}
		if view == ViewAlerts && (len(s.Monitor.Diagnostics) != 0 || !hasFinding(s.Monitor.Alerts, "session_expiring")) {
			t.Fatal("wrong alerts")
		}
		if view == ViewDiagnose && (!hasFinding(s.Monitor.Diagnostics, "paused") || !hasFinding(s.Monitor.Alerts, "session_expiring")) {
			t.Fatal("missing diagnostics")
		}
		raw, _ := json.Marshal(s)
		if strings.Contains(string(raw), "peer") {
			t.Fatal("peer in worker response", view)
		}
	}
	global := read(StatusQuery{View: ViewAlerts})
	if len(global.Sessions) != 0 || len(global.Monitor.Alerts) != 2 {
		t.Fatal("global alerts must not include the session list")
	}
	summary := read(StatusQuery{View: ViewSummary})
	if len(summary.Sessions) != 2 || summary.Sessions[0].Traffic != nil || len(summary.Monitor.Events) != 0 || len(summary.Monitor.Alerts) != 2 {
		t.Fatal("summary returned too much or lost alerts")
	}
	full, err := client.ProxyStatus(t.Context())
	if err != nil || full.Sessions[0].Traffic == nil || len(full.Monitor.Events) < 3 || full.Monitor.Window != nil {
		t.Fatal("full status changed", err)
	}
}

func TestScopedEventWindowTracksAllWorkersAndRestarts(t *testing.T) {
	p := meteredProxy(t)
	client := testConsole(t, p)
	q := StatusQuery{View: ViewEvents, Worker: "a", Limit: 1}
	read := func(first, last uint64, seqs ...uint64) {
		t.Helper()
		s, err := ReadStatus(t.Context(), client, q)
		if err != nil {
			t.Fatal(err)
		}
		w := s.Monitor.Window
		if w == nil || w.First != first || w.Last != last || len(s.Monitor.Events) != len(seqs) || len(s.Sessions) != 0 {
			t.Fatalf("window %+v, events %v", w, s.Monitor.Events)
		}
		for i, seq := range seqs {
			if e := s.Monitor.Events[i]; e.Sequence != seq || e.Container != "a" {
				t.Fatal(e)
			}
		}
		q.StartedAt, q.After = s.StartedAt, last
	}
	read(0, 0)
	p.monitor.event("issue", "a")
	p.monitor.event("pause", "a")
	p.monitor.event("issue", "b")
	read(1, 3, 1, 2)
	read(1, 3)
	p.monitor.event("resume", "a")
	p.monitor.event("pause", "a")
	p.monitor.event("pause", "b")
	read(1, 6, 4, 5)
	q.StartedAt = q.StartedAt.Add(-time.Hour)
	read(1, 6, 5)
	for range EventLimit + 2 {
		p.monitor.event("pause", "b")
	}
	read(9, EventLimit+8)
	p.monitor.event("revoke", "a")
	read(10, EventLimit+9, EventLimit+9)
}

func TestScopedStatusRejectsInvalidQueries(t *testing.T) {
	p := meteredProxy(t)
	for _, raw := range []string{
		"view=not-a-view", "view=traffic&container=", "view=events", "view=alerts&limit=1",
		"view=events&limit=0", "view=events&limit=257", "view=events&limit=1&after=1",
		"view=events&limit=1&started_at=bad&after=1", "view=events&limit=1&started_at=2027-01-01T01:00:00Z",
		"view=alerts&view=traffic", "view=alerts&container=x&container=y", "view=summary&container=x",
		"view=summary&foo=1", "view=traffic&container=%0A", "view=traffic&container=" + strings.Repeat("x", 256), "view=traffic&container=%ff",
	} {
		req := httptest.NewRequest("GET", "/admin/status?"+raw, nil)
		req.Header.Set(consoleVersionHeader, "2")
		req.Header.Set("X-Proxy-Admin-Secret", p.cfg.AdminSecret)
		w := httptest.NewRecorder()
		p.handleAdminStatus(w, req)
		if w.Code != 400 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%q: %d", raw, w.Code)
		}
	}
}

func TestScopedStatusRemoteRejectsWrongScopeAndMalformedResponses(t *testing.T) {
	q := StatusQuery{View: ViewTraffic, Worker: "target"}
	now := time.Now().UTC()
	good := scopedStatus{Query: q, Status: ProxyStatus{StartedAt: now, ObservedAt: now, Sessions: []Session{{Container: "target", Traffic: &Traffic{}}}, Monitor: &Monitor{Flights: []Flight{}}}}
	body, _ := json.Marshal(good)
	for _, test := range []struct{ label, reply string }{
		{"wrong profile", strings.Replace(string(body), `"version":`, `"profile":"another","version":`, 1)},
		{"query", strings.Replace(string(body), "target", "other", 1)},
		{"missing flights", strings.Replace(string(body), `"flights":[]`, `"flights":null`, 1)},
		{"session", strings.Replace(string(body), `"container":"target","revision"`, `"container":"another","revision"`, 1)},
		{"duplicate", `{"Query":{},` + string(body[1:])},
		{"unknown", `{"extra":true,` + string(body[1:])},
		{"incomplete", `{}`},
	} {
		t.Run(test.label, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/admin/mode" {
					fmt.Fprint(w, `{"worker_token_auth":true,"session_control":true,"scoped_status":true}`)
					return
				}
				if r.URL.RawQuery == "" {
					t.Error("retried malformed response with a full read")
				}
				fmt.Fprint(w, test.reply)
			}))
			defer server.Close()
			client, err := OpenConsole(t.Context(), server.URL, "", "fake", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ReadStatus(t.Context(), client, q); err == nil {
				t.Fatal("invalid response accepted")
			}
		})
	}
}

func TestScopedStatusRequiresCompleteReports(t *testing.T) {
	now := time.Now().UTC()
	s := ProxyStatus{StartedAt: now, Sessions: []Session{}, Monitor: &Monitor{}}
	for _, view := range []string{ViewSummary, ViewAlerts, ViewDiagnose, ViewTraffic} {
		q := StatusQuery{View: view}
		if q.matches(s) {
			t.Fatalf("missing arrays accepted for %s", view)
		}
	}
	s.Monitor.Alerts = []Finding{}
	if (StatusQuery{View: ViewDiagnose}).matches(s) {
		t.Fatal("missing diagnostics treated as no findings")
	}
	q := StatusQuery{View: ViewEvents, Limit: 1}
	s.Monitor.Window = &EventWindow{First: 1, Last: 3}
	s.Monitor.Events = []ConsoleEvent{{Sequence: 2}}
	if q.matches(s) {
		t.Fatal("stale initial event")
	}
	s.Monitor.Events[0].Sequence = 3
	if !q.matches(s) {
		t.Fatal("latest event rejected")
	}
	q.StartedAt, q.After = now, 1
	if q.matches(s) {
		t.Fatal("incomplete event delta")
	}
	s.Monitor.Events = []ConsoleEvent{{Sequence: 2}, {Sequence: 3}}
	if !q.matches(s) {
		t.Fatal("complete event delta rejected")
	}
}

func TestScopedStatusNegotiatesLegacyProxy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/mode" {
			fmt.Fprint(w, `{"worker_token_auth":true,"session_control":true}`)
			return
		}
		if r.URL.RequestURI() != "/admin/status" || r.Header.Get(consoleVersionHeader) != "2" {
			t.Error("unsupported request", r.URL)
		}
		_ = json.NewEncoder(w).Encode(ProxyStatus{ObservedAt: time.Now(), Sessions: []Session{{Container: "a"}, {Container: "b"}}, Monitor: &Monitor{}})
	}))
	defer server.Close()
	client, err := OpenConsole(t.Context(), server.URL, "", "fake", "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := ReadStatus(t.Context(), client, StatusQuery{View: ViewTraffic, Worker: "a"})
	if err != nil || len(s.Sessions) != 2 {
		t.Fatal("legacy status unavailable", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadStatus(ctx, client, StatusQuery{View: ViewAlerts}); err != context.Canceled {
		t.Fatal(err)
	}
}
