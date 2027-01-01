package proxyconsole

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

func TestMonitorReportsFilterWithoutChangingSnapshot(t *testing.T) {
	now := time.Now().UTC()
	const worker = "test\x1b[31m\nworker"
	m := &authproxy.Monitor{
		Traffic: authproxy.Traffic{Requests: 12, InFlight: 2},
		Flights: []authproxy.Flight{
			{Container: worker, StartedAt: now.Add(-time.Second), SessionIssuedAt: now.Add(-time.Hour), Route: "old"},
			{Container: worker, StartedAt: now.Add(-5 * time.Second), SessionIssuedAt: now.Add(-time.Minute), Route: "openai-ws"},
			{Container: "peer", StartedAt: now, Route: "broker"},
		},
		Alerts: []authproxy.Finding{
			{Container: worker, Level: "warning", Code: "budget_requests_80"},
			{Container: "peer", Level: "critical", Code: "mtls_expired"},
			{Provider: "openai", Level: "warning", Code: "oauth_expiring"},
			{Provider: "anthropic", Level: "warning", Code: "oauth_expiring"},
		},
		Diagnostics: []authproxy.Finding{
			{Code: "worker_auth"},
			{Container: worker, Code: "upstream_auth", Message: "check credentials"},
		},
		Events: []authproxy.ConsoleEvent{
			{Container: worker, Sequence: 1, Action: "issue"},
			{Container: worker, Sequence: 2, Action: "pause"},
			{Container: "peer", Sequence: 3, Action: "pause"},
			{Container: worker, Sequence: 4, Action: "resume"},
			{Container: "retired", Sequence: 5, Action: "revoke"},
		},
	}
	s := authproxy.ProxyStatus{StartedAt: now.Add(-2 * time.Hour), ObservedAt: now, Monitor: m, Sessions: []authproxy.Session{
		{Container: worker, Provider: "openai", IssuedAt: now.Add(-time.Minute), Traffic: &authproxy.Traffic{Requests: 3, InFlight: 1}},
		{Container: "peer", Traffic: &authproxy.Traffic{Requests: 9, InFlight: 1}},
	}}
	for _, check := range []struct{ view, want string }{
		{Traffic, "open 5s"}, {Events, "resume"}, {Diagnose, "check credentials"}, {Alerts, "budget_requests_80"},
	} {
		r, err := NewReport(s, check.view, worker, 2)
		if err != nil {
			t.Fatal(err)
		}
		text := r.String()
		if !strings.Contains(text, check.want) || strings.Contains(text, "\x1b") || strings.Contains(text, "peer") || strings.Contains(text, "old") || strings.Contains(text, "anthropic") || strings.Contains(text, "worker_auth") {
			t.Errorf("bad scope or escaped output %q", text)
		}
		if check.view == Traffic && (r.Traffic.Requests != 3 || len(r.Flights) != 1) {
			t.Error("included a previous session or other workers")
		}
		if check.view == Events && (len(r.Events) != 2 || r.Events[0].Sequence != 2 || r.Events[1].Sequence != 4) {
			t.Error("limit applied before filtering")
		}
		if check.view == Diagnose && (len(r.Diagnostics) != 1 || len(r.Alerts) != 2) {
			t.Error("diagnostic scope incorrect")
		}
	}
	if len(s.Monitor.Flights) != 3 || len(s.Monitor.Events) != 5 || len(s.Monitor.Alerts) != 4 {
		t.Fatal("mutated dashboard")
	}
	if r, err := NewReport(s, Events, "retired", 1); err != nil || len(r.Events) != 1 || r.Events[0].Action != "revoke" {
		t.Fatal("lost history on revoke", err)
	}
	if _, err := NewReport(s, Traffic, "retired", 0); err == nil {
		t.Fatal("fabricated retired worker counters")
	}
	if _, err := NewReport(authproxy.ProxyStatus{}, Traffic, "", 0); err == nil {
		t.Fatal("fabricated traffic for an old proxy")
	}
}

func TestEventCursorNoDuplicatesAndExplicitGaps(t *testing.T) {
	s := authproxy.ProxyStatus{StartedAt: time.Now(), Monitor: &authproxy.Monitor{}}
	var cursor eventCursor
	check := func(sequences []uint64, emit, reset bool, missed uint64, want ...uint64) {
		t.Helper()
		s.Monitor.Events = nil
		for _, seq := range sequences {
			name := "worker"
			if seq%2 == 0 {
				name = "other"
			}
			s.Monitor.Events = append(s.Monitor.Events, authproxy.ConsoleEvent{Sequence: seq, Container: name})
		}
		r, ok, err := cursor.read(s, "worker", 1)
		if err != nil || ok != emit || r.Restarted != reset || r.Missed != missed || len(r.Events) != len(want) {
			t.Fatalf("wrong batch %+v %t %v", r, ok, err)
		}
		for i, seq := range want {
			if r.Events[i].Sequence != seq {
				t.Fatal("duplicate, reordered or lost event")
			}
		}
	}
	check([]uint64{1, 2, 3}, true, false, 0, 3)
	check([]uint64{1, 2, 3, 4}, false, false, 0)
	check([]uint64{4, 5, 6, 7}, true, false, 0, 5, 7)
	check([]uint64{10, 11, 12}, true, false, 2, 11)
	s.StartedAt = s.StartedAt.Add(time.Hour)
	check(nil, true, true, 0)
	check([]uint64{1}, true, false, 0, 1)
}

type cancelOutput struct {
	strings.Builder
	cancel context.CancelFunc
}

func (out *cancelOutput) Write(data []byte) (int, error) {
	out.cancel()
	return out.Builder.Write(data)
}

func TestMonitorWatchStopsAndInteractiveViewsStayReadOnly(t *testing.T) {
	client := &sessionFixture{status: authproxy.ProxyStatus{Monitor: &authproxy.Monitor{}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &cancelOutput{cancel: cancel}
	err := (Query{View: Events, Limit: 20, JSON: true, Watch: true}).Run(ctx, client, out)
	var batch Report
	if !errors.Is(err, context.Canceled) || json.Unmarshal([]byte(out.String()), &batch) != nil || batch.Events == nil || batch.Diagnostics != nil {
		t.Fatalf("initial event stream %q %v", out.String(), err)
	}
	var text strings.Builder
	if err := Run(t.Context(), client, strings.NewReader("traffic\ndiagnose\nalerts\nevents\nexit\n"), &text); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0 requests", "No issues detected", "No active alerts", "No matching events"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("missing %q in %s", want, text.String())
		}
	}
	if len(client.changes) != 0 {
		t.Fatal("monitor submitted a session operation")
	}
}
