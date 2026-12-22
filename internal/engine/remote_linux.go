//go:build linux

package engine

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// NetworkMode none is reserved for the Remote Control service. Give it
// only a fresh namespace with lo up. No bridge, published ports or peers.
func validateRemoteNetwork(c container.Config, h container.HostConfig) error {
	owner := c.Labels[workerpolicy.RemoteLabel]
	if owner == "" && h.NetworkMode != "none" {
		return nil
	}
	uid, gid, ok := strings.Cut(c.User, ":")
	user, uerr := strconv.ParseUint(uid, 10, 32)
	group, gerr := strconv.ParseUint(gid, 10, 32)
	if owner == "" || c.Labels["codex-dock.managed"] != "" || c.Labels["io.codex-dock.proxy-layout"] != "" ||
		!ok || uerr != nil || gerr != nil || user == 0 || group == 0 ||
		h.Runtime != "runc" || h.NetworkMode != "none" || !h.ReadonlyRootfs ||
		len(h.PortBindings) != 0 || len(c.ExposedPorts) != 0 || !slices.Equal(h.CapDrop, []string{"ALL"}) ||
		len(c.Entrypoint) != 3 || c.Entrypoint[0] != workerpolicy.GuardPath || c.Entrypoint[1] != "remote-app" ||
		len(c.Cmd) != 0 || len(c.Env) != 0 || c.WorkingDir != workerpolicy.RemoteHome || c.Labels["codex-dock.image-id"] == "" ||
		!validRemoteBinds(owner, h.Mounts) {
		return errors.New("expected an isolated, non-root Remote Control service")
	}
	if n, err := strconv.ParseUint(c.Entrypoint[2], 10, 16); err != nil || n < 1024 {
		return errors.New("invalid Remote Control loopback port")
	}
	return nil
}

// The node reserves the parent of the IPC directory against worker shares.
// Check that the only writable host path belongs to that same private root.
func validRemoteBinds(owner string, binds []mount.Mount) bool {
	if len(binds) != 3 {
		return false
	}
	var guard bool
	var ipc, state string
	for _, m := range binds {
		if m.Type != mount.TypeBind || !filepath.IsAbs(m.Source) || filepath.Clean(m.Source) != m.Source {
			return false
		}
		switch m.Target {
		case workerpolicy.GuardPath:
			guard = m.ReadOnly
		case workerpolicy.RemoteIPC:
			if m.ReadOnly {
				ipc = m.Source
			}
		case workerpolicy.RemoteHome + "/.codex":
			if !m.ReadOnly {
				state = m.Source
			}
		}
	}
	root := filepath.Dir(ipc)
	account := filepath.Base(filepath.Dir(filepath.Dir(state)))
	return guard && workerpolicy.ValidRemoteIdentity(owner, account) &&
		filepath.Base(ipc) == "ipc-"+owner && state == filepath.Join(root, account, "home", ".codex")
}
