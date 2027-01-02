package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pacificbelt30/codex-dock/internal/agentpolicy"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

// LabelApprovalAgent marks a worker that can submit background requests.
const LabelApprovalAgent = labelPrefix + "approval-agent"

// ManualBackground reports whether the agent routes decisions to a person.
// Native command lines, shells and policies that automate decisions keep
// their original launch arguments.
func ManualBackground(agent Agent, mode ApprovalMode, policy agentpolicy.Effective) bool {
	if mode != "" && mode != ApprovalModeSuggest && mode != ApprovalModeAutoEdit {
		return false
	}
	switch agent {
	case AgentCodex:
		return policy.Codex.ApprovalsReviewer != "auto_review"
	case AgentClaude:
		switch policy.Claude.PermissionMode {
		case "auto", "dontAsk", "bypassPermissions":
			return false
		}
		return true
	}
	return false
}

func ValidateBackgroundTask(agent Agent, mode ApprovalMode, task string) error {
	if !ManualBackground(agent, mode, agentpolicy.Effective{}) || task == "" || len(task) > 32768 || !utf8.ValidString(task) || strings.ContainsRune(task, 0) {
		return fmt.Errorf("background approvals require a Codex or Claude task (UTF-8, up to 32 KiB) and suggest or auto-edit")
	}
	return nil
}

func (m *Manager) checkBackgroundTask(ctx context.Context, opts RunOptions) error {
	if err := ValidateBackgroundTask(opts.Agent, opts.ApprovalMode, opts.BackgroundTask); err != nil {
		return err
	}
	if !opts.Detach || (opts.Agent == AgentCodex && opts.AgentsMD != "") || opts.ShellMode || opts.DirectAgent || len(opts.AgentArgs) > 0 || opts.Task != "" || opts.ExecCmd != "" || opts.Runtime == RuntimeRunc || !ManualBackground(opts.Agent, opts.ApprovalMode, opts.AgentPolicy) {
		return errors.New("background approvals require a detached Kata agent task without additional commands or agent arguments")
	}
	proxy, ok := m.proxy.(authproxy.ApprovalBinder)
	if !ok || !proxy.SupportsBackgroundApprovals() {
		return errors.New("background approvals require an updated auth proxy with a separate, authenticated admin listener")
	}
	g, err := m.kataNode()
	if err != nil {
		return err
	}
	features, ok := g.(interface{ Capabilities() (string, []string) })
	if !ok {
		return errors.New("node does not advertise background approval capabilities")
	}
	_, caps := features.Capabilities()
	if !slices.Contains(caps, "background-approvals-v1") {
		return errors.New("background approvals require an updated node and worker guard")
	}
	image, err := m.cli.ImageInspect(ctx, opts.Image)
	if err != nil {
		return err
	}
	if image.Config == nil || image.Config.Labels["io.oaiso.background-approvals"] != "1" {
		return errors.New("background approvals require a rebuilt worker image with the current entrypoint")
	}
	return nil
}
