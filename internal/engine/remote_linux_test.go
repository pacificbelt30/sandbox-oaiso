//go:build linux

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/go-connections/nat"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

func TestLoopbackServiceCannotJoinOrPublish(t *testing.T) {
	config := func() (container.Config, container.HostConfig) {
		owner := strings.Repeat("a", 32)
		c := container.Config{User: "1000:1000", Labels: map[string]string{workerpolicy.RemoteLabel: owner, "codex-dock.image-id": "sha256:" + strings.Repeat("f", 64)},
			Entrypoint: []string{workerpolicy.GuardPath, "remote-app", "18084"}, WorkingDir: workerpolicy.RemoteHome}
		h := container.HostConfig{Runtime: "runc", NetworkMode: "none", ReadonlyRootfs: true, CapDrop: []string{"ALL"},
			Mounts: []mount.Mount{
				{Type: mount.TypeBind, Source: "/pinned/guard", Target: workerpolicy.GuardPath, ReadOnly: true},
				{Type: mount.TypeBind, Source: "/private/ipc-" + owner, Target: workerpolicy.RemoteIPC, ReadOnly: true},
				{Type: mount.TypeBind, Source: "/private/" + strings.Repeat("b", 64) + "/home/.codex", Target: workerpolicy.RemoteHome + "/.codex"},
			}}
		return c, h
	}
	c, h := config()
	if err := validateRemoteNetwork(c, h); err != nil {
		t.Fatal(err)
	}
	if err := (&Backend{}).connect(t.Context(), "unrelated-network", &record{Config: c, Host: h}); err == nil || !strings.Contains(err.Error(), "loopback-only") {
		t.Fatal("network attach did not fail closed")
	}
	for name, mutate := range map[string]func(*container.Config, *container.HostConfig){
		"root":        func(c *container.Config, _ *container.HostConfig) { c.User = "0:0" },
		"nonnumeric":  func(c *container.Config, _ *container.HostConfig) { c.User = "node" },
		"proxy":       func(c *container.Config, _ *container.HostConfig) { c.Labels["io.codex-dock.proxy-layout"] = "auth" },
		"worker":      func(c *container.Config, _ *container.HostConfig) { c.Labels["codex-dock.managed"] = "true" },
		"unmarked":    func(c *container.Config, _ *container.HostConfig) { c.Labels = nil },
		"owner":       func(c *container.Config, _ *container.HostConfig) { c.Labels[workerpolicy.RemoteLabel] = "x" },
		"digest":      func(c *container.Config, _ *container.HostConfig) { delete(c.Labels, "codex-dock.image-id") },
		"entrypoint":  func(c *container.Config, _ *container.HostConfig) { c.Entrypoint = []string{"sh"} },
		"arguments":   func(c *container.Config, _ *container.HostConfig) { c.Cmd = []string{"other"} },
		"environment": func(c *container.Config, _ *container.HostConfig) { c.Env = []string{"SECRET=test"} },
		"origin":      func(c *container.Config, _ *container.HostConfig) { c.Entrypoint[2] = "443" },
		"guard":       func(_ *container.Config, h *container.HostConfig) { h.Mounts[0].ReadOnly = false },
		"unsafe-ipc":  func(_ *container.Config, h *container.HostConfig) { h.Mounts[1].ReadOnly = false },
		"mount": func(_ *container.Config, h *container.HostConfig) {
			h.Mounts = append(h.Mounts, mount.Mount{Source: "/tmp"})
		},
		"state":        func(_ *container.Config, h *container.HostConfig) { h.Mounts[2].Source = "/home/user/.codex" },
		"separate":     func(_ *container.Config, h *container.HostConfig) { h.Mounts[2].Source = "/other" + h.Mounts[2].Source },
		"capabilities": func(_ *container.Config, h *container.HostConfig) { h.CapDrop = nil },
		"port": func(_ *container.Config, h *container.HostConfig) {
			h.PortBindings = nat.PortMap{"18081/tcp": {{HostIP: "127.0.0.1"}}}
		},
		"egress":   func(_ *container.Config, h *container.HostConfig) { h.NetworkMode = "default" },
		"writable": func(_ *container.Config, h *container.HostConfig) { h.ReadonlyRootfs = false },
		"runtime":  func(_ *container.Config, h *container.HostConfig) { h.Runtime = "io.containerd.kata.v2" },
	} {
		c, h := config()
		mutate(&c, &h)
		if validateRemoteNetwork(c, h) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := validateRemoteNetwork(container.Config{}, container.HostConfig{NetworkMode: "ordinary-worker"}); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteOperatorStateProtectedUnderNodeLock(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "remote-control")
	ipc := filepath.Join(root, "ipc-xyz")
	history := filepath.Join(root, "account", "home", ".codex")
	for _, p := range []string{ipc, history} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	app := &record{Config: container.Config{Labels: map[string]string{workerpolicy.RemoteLabel: "test"}}, Host: container.HostConfig{Mounts: []mount.Mount{
		{Type: mount.TypeBind, Source: ipc, Target: workerpolicy.RemoteIPC, ReadOnly: true},
	}}}
	for _, p := range []string{parent, root, history, ipc, t.TempDir()} {
		worker := &record{Config: container.Config{Labels: map[string]string{"codex-dock.managed": "true"}}, Host: container.HostConfig{Mounts: []mount.Mount{
			{Type: mount.TypeBind, Source: p, Target: "/workspace", ReadOnly: true},
		}}}
		conflict := p == parent || strings.HasPrefix(p, root)
		for _, err := range []error{checkUsageShares(app, []*record{worker}), checkUsageShares(worker, []*record{app})} {
			if (err != nil) != conflict {
				t.Fatalf("unexpected share decision for %s (%v)", p, err)
			}
		}
	}
}
