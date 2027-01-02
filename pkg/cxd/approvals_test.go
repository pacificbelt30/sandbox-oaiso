package cxd_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pacificbelt30/codex-dock/pkg/cxd"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

func TestOpenApprovalsChecksAuthorityWithoutNode(t *testing.T) {
	const secret = "fixture-private-proxy-admin-secret"
	var reads atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Proxy-Admin-Secret") != secret {
			http.Error(w, "secret-from-upstream", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/admin/mode":
			w.Header().Set("X-Cxd-Auth-Profile", "test-profile")
			w.Header().Set("X-Cxd-Connection-Version", "1")
			_, _ = w.Write([]byte(`{"worker_token_auth":true,"independent_profile":true,"session_control":true,"background_approvals":true,"worker_mtls":true}`))
		case "/admin/approvals":
			reads.Add(1)
			if r.Method != http.MethodGet || r.URL.Query().Get("worker") != "demo" {
				t.Error("unexpected action")
			}
			_, _ = w.Write([]byte("[]"))
		default:
			t.Error("unexpected route")
		}
	}))
	defer s.Close()
	opts := cxd.Options{NodeSocket: "/nonexistent", ProxyAdminURL: s.URL, ProxyAdminSecret: "incorrect"}
	if _, err := cxd.OpenApprovals(t.Context(), opts, "test-profile"); err == nil || strings.Contains(err.Error(), "secret-from-upstream") {
		t.Fatal("invalid authority or unsafe remote error")
	}
	opts.ProxyAdminSecret = secret
	if _, err := cxd.OpenApprovals(t.Context(), opts, "other"); err == nil {
		t.Fatal("accepted a different profile")
	}
	svc, err := cxd.OpenApprovals(t.Context(), opts, "test-profile")
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListApprovals(t.Context(), "demo")
	if err != nil || len(list) != 0 || reads.Load() != 1 {
		t.Fatal("unexpected list or unauthorized read", err)
	}
}

func TestApprovalUncertainResponsesAreNeverRetried(t *testing.T) {
	d := approval.Decision{ID: strings.Repeat("a", 32), WorkerID: strings.Repeat("b", 64), Choice: approval.Approve}
	for _, tc := range []string{"redirect", "lost", "invalid", "wrong-worker", "stale"} {
		t.Run(tc, func(t *testing.T) {
			var posts atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/admin/mode" {
					_, _ = w.Write([]byte(`{"worker_token_auth":true,"session_control":true,"background_approvals":true}`))
					return
				}
				posts.Add(1)
				var got approval.Decision
				if r.Method != http.MethodPost || r.URL.Path != "/admin/approvals" || json.NewDecoder(r.Body).Decode(&got) != nil || got != d {
					t.Error("unexpected submission")
				}
				switch tc {
				case "redirect":
					http.Redirect(w, r, "/another-endpoint", http.StatusTemporaryRedirect)
				case "lost":
					panic(http.ErrAbortHandler)
				case "invalid":
					_, _ = w.Write([]byte("private response body"))
				case "wrong-worker":
					_, _ = w.Write([]byte(`{"id":"` + d.ID + `","worker_id":"` + strings.Repeat("c", 64) + `","decision":"approve","decided_at":"2026-12-30T00:00:00Z"}`))
				case "stale":
					w.WriteHeader(http.StatusConflict)
				}
			}))
			defer s.Close()
			svc, err := cxd.OpenApprovals(t.Context(), cxd.Options{ProxyAdminURL: s.URL, ProxyAdminSecret: "fixture-only"}, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.DecideApproval(t.Context(), d)
			want := approval.ErrOutcomeUnknown
			if tc == "stale" {
				want = approval.ErrStale
			}
			if !errors.Is(err, want) || posts.Load() != 1 || strings.Contains(err.Error(), "private response body") {
				t.Fatalf("got %v after %d submissions", err, posts.Load())
			}
		})
	}
}
