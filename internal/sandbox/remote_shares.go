package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/docker/docker/api/types/mount"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

func RemoteControlDirectory() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "oaiso", "remote-control"), nil
}

// The controller's home, session metadata and socket are private even from
// guest code with the same numeric UID. Check read-only shares too.
func checkRemoteMounts(dir string, binds []mount.Mount) error {
	for _, b := range binds {
		if b.Type != mount.TypeBind || b.Source == "" {
			continue
		}
		src, err := filepath.Abs(b.Source)
		if err != nil {
			return err
		}
		if real, err := filepath.EvalSymlinks(src); err == nil {
			src = real
		} else if !os.IsNotExist(err) {
			return err
		}
		if workerpolicy.PathsOverlap(dir, src) {
			return errors.New("worker files must be outside the private Remote Control directory")
		}
	}
	return nil
}

func protectRemoteState(binds []mount.Mount) error {
	dir, err := RemoteControlDirectory()
	if err != nil {
		return nil
	}
	if _, err = os.Lstat(dir); os.IsNotExist(err) {
		return nil
	}
	return checkRemoteMounts(dir, binds)
}

// CheckRemoteShares rejects a pre-existing share of a parent directory before
// even the first host registration. Retained workers can be restarted later.
func (m *Manager) CheckRemoteShares(ctx context.Context, dir string) error {
	workers, err := m.ListContext(ctx, true)
	if err != nil {
		return err
	}
	for _, worker := range workers {
		v, err := m.cli.ContainerInspect(ctx, worker.ID)
		if err != nil {
			return err
		}
		if v.ContainerJSONBase == nil || v.HostConfig == nil {
			return errors.New("cannot verify worker mounts")
		}
		if err := checkRemoteMounts(dir, v.HostConfig.Mounts); err != nil {
			return fmt.Errorf("worker %s: %w", worker.Name, err)
		}
	}
	return nil
}
