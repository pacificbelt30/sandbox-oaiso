package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/pacificbelt30/codex-dock/internal/agentpolicy"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// RemoteTarget identifies a single boot. Keep the worker placeholder in
// memory only, even when the controller saves its approved bindings.
type RemoteTarget struct {
	Name  string `json:"name"`
	ID    string `json:"container_id"`
	Boot  string `json:"boot_id"`
	Token string `json:"-"`
}

// The controller's app-server uses the built-in interactive profile. In particular,
// it must not persist threads for a VM whose policy disables history.
func remotePolicyMatches(name string, env []string) bool {
	if name != "interactive" {
		return false
	}
	policy, err := agentpolicy.Resolve(agentpolicy.Empty(), name)
	if err != nil {
		return false
	}
	settings, err := policy.Environment()
	if err != nil {
		return false
	}
	for _, entry := range settings {
		if !slices.Contains(env, entry) {
			return false
		}
	}
	return true
}

func (m *Manager) RemoteTarget(ctx context.Context, name string) (RemoteTarget, error) {
	vm, err := m.VMInspect(ctx, name)
	if err != nil || vm.Name != name || vm.State != "running" || !vm.HostVerified || !vm.ContainerPresent ||
		len(vm.Problems) != 0 || len(vm.ContainerID) != 64 {
		return RemoteTarget{}, errors.New("expected the exact name of a running, verified Kata VM")
	}
	v, err := m.cli.ContainerInspect(ctx, vm.ContainerID)
	if err != nil || v.ContainerJSONBase == nil || v.ID != vm.ContainerID || strings.TrimPrefix(v.Name, "/") != name ||
		v.State == nil || !v.State.Running || v.Config == nil || v.Config.Labels[labelManaged] != "true" ||
		v.Config.Labels[labelIsolation] != RuntimeKata || v.Config.Labels[workerpolicy.QuarantinedLabel] == "true" ||
		v.Config.Labels[labelAuthenticationSession] != "" {
		return RemoteTarget{}, errors.New("expected a running, managed Kata worker outside authentication and quarantine")
	}
	if !remotePolicyMatches(v.Config.Labels[labelPrefix+"agent-policy"], v.Config.Env) {
		return RemoteTarget{}, errors.New("use a VM with the built-in interactive agent policy for Remote Control")
	}
	target := RemoteTarget{Name: name, ID: v.ID}
	for _, entry := range v.Config.Env {
		if token, ok := strings.CutPrefix(entry, "CODEX_TOKEN=cdx-"); ok && len(token) == 64 {
			target.Token = "cdx-" + token
		}
	}
	if !slices.Contains(v.Config.Env, "CODEX_DOCK_WORKER_MTLS=1") {
		return RemoteTarget{}, errors.New("use a worker with mutual TLS enabled for Remote Control")
	}
	if target.Token == "" {
		return RemoteTarget{}, errors.New("worker has no Codex lease")
	}
	// Only run the pinned guard here. ExecRemote runs the full exec checks
	// again immediately before attaching to this immutable container ID.
	probe, err := m.execTrusted(ctx, v.ID, []string{guestGuard, "probe"})
	var data struct {
		Boot string `json:"boot_id"`
	}
	if err != nil || json.Unmarshal(probe, &data) != nil || len(data.Boot) != 36 {
		return RemoteTarget{}, errors.New("could not verify the guest boot identity")
	}
	target.Boot = data.Boot
	return target, nil
}

func (m *Manager) ExecRemote(ctx context.Context, approved RemoteTarget, in io.Reader, out io.Writer) error {
	return m.execForControl(ctx, approved, "remote-exec", in, out)
}

func (m *Manager) ModelRemote(ctx context.Context, approved RemoteTarget, in io.Reader, out io.Writer) error {
	return m.execForControl(ctx, approved, "remote-model", in, out)
}

func (m *Manager) execForControl(ctx context.Context, approved RemoteTarget, operation string, in io.Reader, out io.Writer) error {
	current, err := m.RemoteTarget(ctx, approved.Name)
	if err != nil || current != approved {
		return errors.New("remote worker no longer matches the approved VM")
	}
	code, err := m.ExecWithOptions(ctx, approved.ID, ExecOptions{
		expectedID: approved.ID, Argv: []string{guestGuard, operation, approved.Boot},
		Stdin: in, Stdout: out, WorkingDir: "/workspace",
	})
	if err != nil || code != 0 {
		return errors.New("guest exec-server stopped")
	}
	return nil
}
