package proxyconsole

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/usage"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

type sessionFixture struct {
	status  authproxy.ProxyStatus
	changes []authproxy.SessionChange
}

func (f *sessionFixture) ProxyStatus(context.Context) (authproxy.ProxyStatus, error) {
	return f.status, nil
}

func (f *sessionFixture) InspectSession(_ context.Context, name string) (authproxy.SessionDetail, error) {
	if len(f.status.Sessions) == 0 || name != f.status.Sessions[0].Container {
		return authproxy.SessionDetail{}, fmt.Errorf("missing worker")
	}
	return authproxy.SessionDetail{Session: f.status.Sessions[0], ObservedAt: f.status.ObservedAt}, nil
}

func (f *sessionFixture) ControlSession(_ context.Context, change authproxy.SessionChange) (authproxy.SessionResult, error) {
	f.changes = append(f.changes, change)
	s := &f.status.Sessions[0]
	if s.Revision != change.Revision || s.Container != change.Container {
		return authproxy.SessionResult{}, fmt.Errorf("wrong worker or revision")
	}
	s.Revision += "x"
	s.State = authproxy.SessionActive
	if change.Action == authproxy.Pause {
		s.State = authproxy.SessionPaused
	}
	if change.Action == authproxy.Revoke {
		f.status.Sessions = nil
		s.State, s.Revision = authproxy.SessionRevoked, ""
	}
	return authproxy.SessionResult{Container: change.Container, Action: change.Action, PreviousRevision: change.Revision, Revision: s.Revision, State: s.State}, nil
}

func TestInteractiveConsoleReviewsChangesAndNeverExecutesInput(t *testing.T) {
	client := &sessionFixture{status: authproxy.ProxyStatus{Sessions: []authproxy.Session{{Container: "worker", Revision: "r"}}}}
	input := strings.NewReader("help\nlist\ninspect worker\n!not-a-shell\npause worker\nno\nresume worker\npause worker\nyes\nlist\nresume worker\nyes\ndisconnect worker\nyes\nrevoke worker\nyes\nlist\nexit\n")
	var out strings.Builder
	if err := Run(t.Context(), client, input, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"unknown command", "Cancelled.", "action unavailable", "paused", "No unexpired worker sessions.", "Applied revoke"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in console output %s", want, out.String())
		}
	}
	if len(client.changes) != 4 {
		t.Fatal("unapproved change or missing action", client.changes)
	}
	for i, action := range []string{"pause", "resume", "disconnect", "revoke"} {
		if client.changes[i].Action != action || client.changes[i].Revision != "r"+strings.Repeat("x", i) {
			t.Fatal("wrong change", client.changes[i])
		}
	}
	client.status.Sessions = []authproxy.Session{{Container: "worker", Revision: "other"}}
	if err := Run(t.Context(), client, strings.NewReader("revoke worker\n"), &out); err != nil || len(client.changes) != 4 {
		t.Fatal("EOF confirmed a change")
	}
}

func TestConsoleReportsLimitsUnknownUsageAndSafeTerminalText(t *testing.T) {
	now := time.Now()
	d := authproxy.SessionDetail{Session: authproxy.Session{
		Container: "worker\x1b[31m\t", Revision: "r", Metered: true,
		Provider: "openai", ExpiresAt: now.Add(time.Minute), State: authproxy.SessionUnbound,
	}, ObservedAt: now, WorkerMTLS: true, ModelPolicy: &identity.ModelPolicy{}}
	s := authproxy.ProxyStatus{Sessions: []authproxy.Session{d.Session}, ObservedAt: now, WorkerMTLS: true}
	if strings.ContainsAny(Detail(d)+SessionTable(s), "\x1b\t") || !strings.Contains(Detail(d), "counters unavailable") || !strings.Contains(Detail(d), "deny all") || !strings.Contains(Summary(s), "1 unbound") {
		t.Fatal("control characters, missing policy or misleading usage report")
	}
	d.ModelPolicy = nil
	d.Usage = &usage.Snapshot{Requests: 2, Tokens: 12, Policy: identity.UsagePolicy{MaxRequests: 5, MaxTokens: 120}}
	for _, want := range []string{"1m0s left", "inherit proxy policy", "requests 2/5", "tokens 12/120", "concurrent 0/1 (token cap)"} {
		if !strings.Contains(Detail(d), want) {
			t.Errorf("missing %q in %s", want, Detail(d))
		}
	}
}
