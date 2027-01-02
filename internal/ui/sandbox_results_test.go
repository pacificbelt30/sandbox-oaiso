package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/managedworkspace"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/sandboxux"
	"github.com/rivo/tview"
)

func TestChangeSummaryOnlyReadsSelectedComparison(t *testing.T) {
	for _, which := range []string{"launch", "current", "managed"} {
		t.Run(which, func(t *testing.T) {
			d, update, wait := runDesktop(t)
			var calls []string
			update(func() {
				d.backend.Artifacts = pickerPlanRecorder{}
				d.backend.ManagedInfo = func(context.Context, string) (*managedworkspace.Info, error) {
					if which == "managed" {
						return &managedworkspace.Info{}, nil
					}
					return nil, nil
				}
				d.backend.ManagedDiff = func(context.Context, string) (string, error) {
					calls = append(calls, "managed")
					return "managed", nil
				}
				d.backend.Changes = func(context.Context, string) (string, error) {
					calls = append(calls, "current")
					return "current", nil
				}
				d.backend.Compare = func(_ context.Context, _ string, launch bool) (sandboxux.Comparison, error) {
					if !launch {
						t.Error("missing launch base")
					}
					calls = append(calls, "launch")
					return sandboxux.Comparison{Base: "launch", Files: []sandboxux.FileChange{{Path: "changed", Status: "M"}}}, nil
				}
				d.changeSummary(sandbox.Worker{ID: "worker"}, which == "launch")
			})
			wait()
			update(func() {
				_, page := d.pages.GetFrontPage()
				got := page.(*tview.Flex).GetItem(0).(*tview.TextView).GetText(false)
				if len(calls) != 1 || calls[0] != which || !strings.Contains(got, which) {
					t.Error("comparison mismatch", which, calls, got)
				}
			})
		})
	}
}
