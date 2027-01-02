package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/agentpolicy"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
	"github.com/spf13/cobra"
)

type operatorFixture struct {
	request approval.Request
	answer  approval.Decision
}

func (f *operatorFixture) ListApprovals(_ context.Context, worker string) ([]approval.Summary, error) {
	if worker != "" && f.request.Worker != worker || f.answer.ID != "" {
		return []approval.Summary{}, nil
	}
	return []approval.Summary{f.request.Summary}, nil
}
func (f *operatorFixture) GetApproval(_ context.Context, id string) (approval.Request, error) {
	if id != f.request.ID || f.answer.ID != "" {
		return approval.Request{}, approval.ErrStale
	}
	return f.request, nil
}
func (f *operatorFixture) DecideApproval(_ context.Context, d approval.Decision) (approval.Receipt, error) {
	if d.ID != f.request.ID || d.WorkerID != f.request.WorkerID || f.answer.ID != "" {
		return approval.Receipt{}, approval.ErrStale
	}
	f.answer = d
	return approval.Receipt{Decision: d, DecidedAt: time.Now()}, nil
}

func TestApprovalCommandsRequireExplicitDecision(t *testing.T) {
	for _, verb := range []string{"approve", "deny", "reject"} {
		id := strings.Repeat("a", 32)
		f := &operatorFixture{request: approval.Request{Summary: approval.Summary{ID: id, WorkerID: strings.Repeat("b", 64), Worker: "demo", Agent: "codex", Kind: "command", ExpiresAt: time.Now().Add(time.Minute)}, Tool: "exec", Details: json.RawMessage(`{"command":"echo 日本語 [red]x\u001b[2J` + "\u202e" + `"}`)}}
		execute := func(wantError bool, args ...string) string {
			t.Helper()
			cmd := newApprovalCommand(func(string, string) approval.Connect {
				return func(context.Context) (approval.Service, error) { return f, nil }
			})
			var output bytes.Buffer
			cmd.SetArgs(args)
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SilenceUsage = true
			if err := cmd.Execute(); (err != nil) != wantError {
				t.Fatalf("approval %v: %v", args, err)
			}
			return output.String()
		}
		if list := execute(false, "list", "--worker", "demo"); !strings.Contains(list, id) || strings.Contains(list, "echo") {
			t.Fatal("list should contain only actionable metadata")
		}
		if list := execute(false, "list", "--worker", "none", "--json"); list != "[]\n" {
			t.Fatal(list)
		}
		detail := execute(false, "show", id)
		if !strings.Contains(detail, "日本語") || !strings.Contains(detail, "[red]") || strings.ContainsAny(detail, "\x1b\u202e") {
			t.Fatal("unsafe or incomplete details")
		}
		execute(true, verb, id)
		execute(true, verb, id[:8], "--yes")
		execute(true, verb, strings.Repeat("1", 32), "--yes")
		if f.answer.ID != "" {
			t.Fatal("unconfirmed answer")
		}
		var receipt approval.Receipt
		if err := json.Unmarshal([]byte(execute(false, verb, id, "--yes", "--json")), &receipt); err != nil {
			t.Fatal(err)
		}
		want := verb
		if verb == "reject" {
			want = approval.Deny
		}
		if receipt.Decision != f.answer || receipt.ID != id || receipt.Choice != want {
			t.Fatal("not the confirmed request")
		}
		execute(true, verb, id, "--yes")
	}
}

func TestManualDetachedTaskRoutes(t *testing.T) {
	opts, agent, file, headless, mode, auto := runOpts, agentFlag, runTaskFile, runHeadless, approvalModeFlag, fullAutoFlag
	t.Cleanup(func() {
		runOpts, agentFlag, runTaskFile, runHeadless, approvalModeFlag, fullAutoFlag = opts, agent, file, headless, mode, auto
	})
	for _, tc := range []struct {
		agent, policy, mode, runtime string
		headless, legacyAuto, want   bool
	}{
		{"codex", "", "suggest", "kata", true, false, true},
		{"codex", "", "suggest", "kata", false, false, true},
		{"claude", "manual", "suggest", "kata", true, false, true},
		{"claude", "plan", "suggest", "kata", false, false, true},
		{"claude", "acceptEdits", "auto-edit", "kata", true, false, true},
		{"codex", "", "auto-edit", "kata", true, false, true},
		{"codex", "auto_review", "suggest", "kata", true, false, false},
		{"codex", "", "suggest", "kata", true, true, false},
		{"codex", "", "suggest", "runc", true, false, false},
		{"codex", "", "full-auto", "kata", true, false, false},
		{"claude", "auto", "suggest", "kata", true, false, false},
		{"claude", "dontAsk", "suggest", "kata", true, false, false},
		{"claude", "bypassPermissions", "danger", "kata", true, false, false},
		{"shell", "", "suggest", "kata", true, false, false},
	} {
		const task = "--dangerously-bypass-approvals-and-sandbox\nactual prompt"
		runOpts = sandbox.RunOptions{Detach: true, Runtime: tc.runtime, Task: task, AgentPolicy: agentpolicy.Effective{}}
		if tc.agent == "codex" {
			runOpts.AgentPolicy.Codex.ApprovalsReviewer = tc.policy
		} else {
			runOpts.AgentPolicy.Claude.PermissionMode = tc.policy
		}
		agentFlag, runTaskFile, runHeadless, approvalModeFlag, fullAutoFlag = tc.agent, "", tc.headless, tc.mode, tc.legacyAuto
		cmd := &cobra.Command{}
		if err := applyHeadlessTask(cmd); err != nil {
			t.Fatal(err)
		}
		if (runOpts.BackgroundTask == task) != tc.want || tc.want && (len(runOpts.AgentArgs) > 0 || runOpts.DirectAgent || runOpts.Task != "") {
			t.Fatalf("wrong task path %+v", tc)
		}
	}
}

func TestManualDetachedTaskInput(t *testing.T) {
	opts, agent, file, headless, mode, auto := runOpts, agentFlag, runTaskFile, runHeadless, approvalModeFlag, fullAutoFlag
	t.Cleanup(func() {
		runOpts, agentFlag, runTaskFile, runHeadless, approvalModeFlag, fullAutoFlag = opts, agent, file, headless, mode, auto
	})
	agentFlag, approvalModeFlag, fullAutoFlag = "codex", "suggest", false
	for _, tc := range []struct {
		name, stdin, task, agentsMD, exec string
		want                              bool
	}{
		{name: "stdin", stdin: "--help\n日本語\n", want: true},
		{name: "task", task: "check the build", want: true},
		{name: "oversized stdin", stdin: strings.Repeat("a", 32769)},
		{name: "bad utf8", task: "bad\xff"},
		{name: "extra instructions", task: "check", agentsMD: "/workspace/more.md"},
		{name: "command", task: "check", exec: "echo hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runOpts = sandbox.RunOptions{Detach: true, Task: tc.task, AgentsMD: tc.agentsMD, ExecCmd: tc.exec}
			runTaskFile, runHeadless = "", tc.stdin != ""
			cmd := &cobra.Command{}
			if tc.stdin != "" {
				runTaskFile = "-"
				cmd.SetIn(strings.NewReader(tc.stdin))
			}
			err := applyHeadlessTask(cmd)
			if (err == nil) != tc.want || tc.want && (runOpts.Task != "" || runOpts.BackgroundTask != tc.task+tc.stdin) ||
				!tc.want && runOpts.BackgroundTask != "" || runOpts.DirectAgent || len(runOpts.AgentArgs) != 0 {
				t.Fatalf("unexpected background command setup, err=%v", err)
			}
		})
	}
}
