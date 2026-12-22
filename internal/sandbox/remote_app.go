package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// RemoteApp describes an isolated service, never a managed worker or proxy.
// The journal binds a random owner and account to the original node.
// Reconstruct all paths from the operator's trusted state root on recovery.
type RemoteApp struct {
	Endpoint string `json:"endpoint"`
	Owner    string `json:"owner"`
	Account  string `json:"account"`
	Root     string `json:"-"`
	Profile  string `json:"-"`
	Image    string `json:"-"`
	Port     int    `json:"-"`
}

func (m *Manager) RemoteEndpoint() string { return m.cli.DaemonHost() }

func (a RemoteApp) Home() string { return filepath.Join(a.Root, a.Account, "home") }
func (a RemoteApp) IPC() string  { return filepath.Join(a.Root, "ipc-"+a.Owner) }

func (a RemoteApp) name() string {
	sum := sha256.Sum256([]byte(a.Profile))
	return fmt.Sprintf("oaiso-rc-%d-%x", os.Geteuid(), sum[:8])
}

func (a RemoteApp) ValidIdentity() bool {
	return workerpolicy.ValidRemoteIdentity(a.Owner, a.Account)
}

func (a RemoteApp) config(launcher, digest string) (*container.Config, *container.HostConfig, error) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		return nil, nil, errors.New("start Remote Control as a non-root node operator")
	}
	if !a.ValidIdentity() || a.Port < 1024 || a.Port > 65535 || !filepath.IsAbs(launcher) ||
		len(digest) != 71 || !strings.HasPrefix(digest, "sha256:") || strings.Trim(digest[7:], "0123456789abcdef") != "" {
		return nil, nil, errors.New("invalid Remote Control launch identity")
	}
	cfg := &container.Config{
		Image: a.Image, WorkingDir: workerpolicy.RemoteHome,
		User:       fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid()),
		Entrypoint: []string{guestGuard, "remote-app", strconv.Itoa(a.Port)},
		Labels:     map[string]string{workerpolicy.RemoteLabel: a.Owner, labelPrefix + "image-id": digest},
		StopSignal: "SIGTERM",
	}
	pids := int64(256)
	host := &container.HostConfig{
		Runtime: RuntimeRunc, NetworkMode: "none", DNS: []string{"127.0.0.1"},
		CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"},
		ReadonlyRootfs: true,
		Resources:      container.Resources{PidsLimit: &pids, Memory: 1 << 30, MemorySwap: 1 << 30, NanoCPUs: 2e9},
		Tmpfs:          map[string]string{"/tmp": "rw,nosuid,nodev,noexec,size=64m,mode=1777"},
		Mounts: []mount.Mount{
			{Type: mount.TypeBind, Source: launcher, Target: guestGuard, ReadOnly: true},
			{Type: mount.TypeBind, Source: a.IPC(), Target: workerpolicy.RemoteIPC, ReadOnly: true},
			{Type: mount.TypeBind, Source: filepath.Join(a.Home(), ".codex"), Target: workerpolicy.RemoteHome + "/.codex"},
		},
	}
	return cfg, host, nil
}

// StartRemoteApp uses a fresh read-only snapshot of the selected local
// image. Validate the node bootstrap, pin the inspected digest through
// create and have PID 1 check the actual native CLI before accepting RPC.
func (m *Manager) StartRemoteApp(ctx context.Context, a RemoteApp) error {
	root, err := RemoteControlDirectory()
	if err != nil || root != a.Root || a.Endpoint != m.RemoteEndpoint() {
		return errors.New("unexpected Remote Control state root")
	}
	g, err := m.kataNode()
	if err != nil {
		return err
	}
	if err = g.Validate(ctx, DefaultKataRuntime); err != nil {
		return err
	}
	image, err := m.cli.ImageInspect(ctx, a.Image)
	if err != nil {
		return fmt.Errorf("inspect Remote Control image %s (build the built-in image first): %w", a.Image, err)
	}
	if image.Config == nil || image.Config.Labels["org.codex-dock.codex-cli-version"] != workerpolicy.RemoteCodexVersion {
		return fmt.Errorf("use a trusted built-in image with Codex CLI %s for Remote Control", workerpolicy.RemoteCodexVersion)
	}
	cfg, host, err := a.config(g.Launcher(), image.ID)
	if err != nil {
		return err
	}
	created, err := m.cli.ContainerCreate(ctx, cfg, host, nil, nil, a.name())
	if err != nil {
		return fmt.Errorf("creating the Remote Control container: %w", err)
	}
	if err := m.cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting the Remote Control container: %w", err)
	}
	return nil
}

func (a RemoteApp) owns(v container.InspectResponse) bool {
	if !a.ValidIdentity() || v.ContainerJSONBase == nil || v.HostConfig == nil || v.Config == nil ||
		strings.TrimPrefix(v.Name, "/") != a.name() || len(v.ID) != 64 || strings.Trim(v.ID, "0123456789abcdef") != "" ||
		v.HostConfig.Runtime != RuntimeRunc || v.HostConfig.NetworkMode != "none" ||
		v.Config.User != fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid()) ||
		v.Config.Labels[workerpolicy.RemoteLabel] != a.Owner || v.Config.Labels[labelManaged] != "" ||
		v.Config.Labels["io.codex-dock.proxy-layout"] != "" {
		return false
	}
	var ipc, home bool
	for _, bind := range v.HostConfig.Mounts {
		if bind.Type == mount.TypeBind && bind.Target == workerpolicy.RemoteIPC && bind.Source == a.IPC() && bind.ReadOnly {
			ipc = true
		}
		if bind.Type == mount.TypeBind && bind.Target == workerpolicy.RemoteHome+"/.codex" && bind.Source == filepath.Join(a.Home(), ".codex") {
			home = true
		}
	}
	return ipc && home
}

// StopRemoteApp also reconciles a lost create response. Resolve the exact
// authorization before deleting by full ID. A transport error is not proof
// of absence and leaves the journal intact.
func (m *Manager) StopRemoteApp(ctx context.Context, a RemoteApp) error {
	if a.Endpoint != m.RemoteEndpoint() {
		return errors.New("use the original node socket to remove this Remote Control container")
	}
	v, err := m.cli.ContainerInspect(ctx, a.name())
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspecting the Remote Control container: %w", err)
	}
	if !a.owns(v) {
		return errors.New("cannot remove the Remote Control container because its ownership changed")
	}
	if err := m.cli.ContainerRemove(ctx, v.ID, container.RemoveOptions{Force: true}); err != nil {
		// A nested task can disappear before the container is deleted.
		// Keep the journal until a separate lookup confirms absence.
		if _, inspectErr := m.cli.ContainerInspect(ctx, v.ID); !errdefs.IsNotFound(inspectErr) {
			return fmt.Errorf("removing the Remote Control container: %w", errors.Join(err, inspectErr))
		}
	}
	return nil
}
