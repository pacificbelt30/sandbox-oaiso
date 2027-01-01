package ui

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
	"github.com/rivo/tview"
)

type pendingFixture struct {
	mu        sync.Mutex
	item      approval.Request
	decision  approval.Decision
	calls     int
	uncertain bool
}

func (f *pendingFixture) connect(context.Context) (approval.Service, error) { return f, nil }
func (f *pendingFixture) ListApprovals(_ context.Context, worker string) ([]approval.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.decision.ID != "" || worker != "" && worker != f.item.WorkerID {
		return nil, nil
	}
	return []approval.Summary{f.item.Summary}, nil
}
func (f *pendingFixture) GetApproval(_ context.Context, id string) (approval.Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.item.ID != id {
		return approval.Request{}, approval.ErrStale
	}
	return f.item, nil
}
func (f *pendingFixture) DecideApproval(_ context.Context, d approval.Decision) (approval.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.uncertain {
		return approval.Receipt{}, approval.ErrOutcomeUnknown
	}
	if d.ID != f.item.ID || d.WorkerID != f.item.WorkerID || f.decision.ID != "" {
		return approval.Receipt{}, approval.ErrStale
	}
	f.decision = d
	return approval.Receipt{Decision: d, DecidedAt: time.Now()}, nil
}

func TestApprovalPageConfirmsOnlyReviewedRequest(t *testing.T) {
	for _, choice := range []string{approval.Approve, approval.Deny, "replaced", "uncertain"} {
		t.Run(choice, func(t *testing.T) {
			d, update, _ := runDesktop(t)
			id, worker := strings.Repeat("a", 32), strings.Repeat("b", 64)
			f := &pendingFixture{uncertain: choice == "uncertain", item: approval.Request{Summary: approval.Summary{ID: id, WorkerID: worker, Agent: "claude", Kind: "tool", Worker: "demo", ExpiresAt: time.Now().Add(time.Minute)}, Tool: "Bash",
				Details: json.RawMessage(`{"input":{"command":"echo [red]日本語\u001b[0m\nhello"}}`)}}
			var p *approvalPage
			update(func() {
				p = newApprovalPage(d.app, f.connect, worker, func() {})
				d.pages.AddAndSwitchToPage("approvals", p.pages, true)
				d.app.SetFocus(p.table)
				p.start(t.Context())
			})
			t.Cleanup(p.cancel)
			wait := func(want string) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for {
					var current string
					update(func() {
						if !p.busy {
							current, _ = p.pages.GetFrontPage()
						}
					})
					if current == want {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("wanted %s, got %s", want, current)
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			press := func(key tcell.Key, r rune) {
				t.Helper()
				update(func() {
					p.pages.InputHandler()(tcell.NewEventKey(key, r, 0), func(focus tview.Primitive) { d.app.SetFocus(focus) })
				})
			}
			wait("list")
			press(tcell.KeyEnter, 0)
			wait("detail")
			update(func() {
				text := p.detail.GetText(false)
				if !strings.Contains(text, "[red]日本語") || !strings.Contains(text, worker) || strings.ContainsRune(text, '\x1b') {
					t.Error("incomplete or unsafe tool review")
				}
			})
			press(tcell.KeyRune, 'a')
			wait("confirm")
			press(tcell.KeyEnter, 0) // default Cancel
			wait("detail")
			press(tcell.KeyRune, 'd')
			wait("confirm")
			press(tcell.KeyEscape, 0)
			wait("detail")
			if choice == "replaced" {
				f.mu.Lock()
				f.item.ID = strings.Repeat("c", 32)
				f.mu.Unlock()
			}
			key := 'a'
			if choice == approval.Deny {
				key = 'd'
			}
			press(tcell.KeyRune, key)
			wait("confirm")
			press(tcell.KeyTab, 0)
			press(tcell.KeyEnter, 0)
			wait("list")
			if choice == "uncertain" {
				press(tcell.KeyRune, 'r')
				wait("list")
				update(func() {
					if !strings.Contains(p.status.GetText(false), approval.ErrOutcomeUnknown.Error()) {
						t.Error("lost decision warning after refresh")
					}
				})
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.calls != 1 {
				t.Fatalf("%d calls", f.calls)
			}
			if choice == "replaced" || choice == "uncertain" {
				if f.decision.ID != "" {
					t.Fatal("answered an invalid request")
				}
			} else if f.decision != (approval.Decision{ID: id, WorkerID: worker, Choice: choice}) {
				t.Fatalf("decision %+v", f.decision)
			}
		})
	}
}

func TestDashboardShowsOnlyLiveAgentApprovals(t *testing.T) {
	f := &pendingFixture{item: approval.Request{Summary: approval.Summary{WorkerID: "w"}}}
	workers := []sandbox.Worker{{ID: "w", Status: "running", BackgroundAgent: "codex"}, {ID: "shell", Status: "running"}}
	counts := pendingByWorker(t.Context(), workers, f.connect)
	if counts["w"] != 1 || counts["shell"] != 0 {
		t.Fatal(counts)
	}
	workers[0].Status = "stopped"
	if got := pendingByWorker(t.Context(), workers, func(context.Context) (approval.Service, error) {
		t.Fatal("unneeded credential lookup")
		return nil, nil
	}); len(got) != 0 {
		t.Fatal(got)
	}
}
