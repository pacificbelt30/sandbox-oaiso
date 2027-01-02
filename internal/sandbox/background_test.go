package sandbox

import (
	"strings"
	"testing"
)

func TestBackgroundTaskValidation(t *testing.T) {
	for _, tc := range []struct {
		agent  Agent
		mode   ApprovalMode
		prompt string
		want   bool
	}{
		{AgentCodex, "", "check", true},
		{AgentClaude, ApprovalModeAutoEdit, strings.Repeat("a", 32768), true},
		{AgentCodex, ApprovalModeSuggest, strings.Repeat("界", 10923), false},
		{AgentClaude, ApprovalModeSuggest, "", false},
		{AgentClaude, ApprovalModeSuggest, "a\x00b", false},
		{AgentCodex, ApprovalModeSuggest, "\xff", false},
		{AgentNone, ApprovalModeSuggest, "check", false},
		{AgentCodex, ApprovalModeFullAuto, "check", false},
		{AgentClaude, "other", "check", false},
	} {
		if err := ValidateBackgroundTask(tc.agent, tc.mode, tc.prompt); (err == nil) != tc.want {
			t.Errorf("agent=%s mode=%s bytes=%d err=%v", tc.agent, tc.mode, len(tc.prompt), err)
		}
	}
}

func TestBackgroundTaskRequiresDetachedKataAndAdmin(t *testing.T) {
	m := new(Manager)
	manual := RunOptions{Agent: AgentCodex, BackgroundTask: "check", Detach: true}
	for _, modify := range []func(*RunOptions){
		func(o *RunOptions) { o.Detach = false },
		func(o *RunOptions) { o.Runtime = RuntimeRunc },
		func(o *RunOptions) { o.Task = "other" },
		func(o *RunOptions) { o.AgentsMD = "more.md" },
		func(o *RunOptions) { o.ShellMode = true },
		func(o *RunOptions) { o.DirectAgent = true },
		func(o *RunOptions) { o.AgentArgs = []string{"--help"} },
		func(o *RunOptions) { o.ExecCmd = "echo hi" },
		func(o *RunOptions) { o.AgentPolicy.Codex.ApprovalsReviewer = "auto_review" },
	} {
		o := manual
		modify(&o)
		if err := m.checkBackgroundTask(t.Context(), o); err == nil || !strings.Contains(err.Error(), "detached Kata") {
			t.Errorf("expected conflicting arguments to fail before proxy setup, got %v", err)
		}
	}
	if err := m.checkBackgroundTask(t.Context(), manual); err == nil || !strings.Contains(err.Error(), "auth proxy") {
		t.Errorf("expected missing admin support to stop launch, got %v", err)
	}
}
