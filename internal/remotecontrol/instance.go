package remotecontrol

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

const journalName = "container.json"

func profileDir(root, profile string) string {
	if profile == "" {
		return root
	}
	id := sha256.Sum256([]byte(profile))
	return filepath.Join(root, fmt.Sprintf("p-%x", id[:16]))
}

func readPrivateJSON(path string, maxBytes int64, target any) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) ||
		strictjson.Decode(f, maxBytes, target) != nil {
		return errors.New("invalid or unsafe Remote Control state")
	}
	return nil
}

func removeSocket(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("unexpected file in place of a Remote Control socket")
	}
	return os.Remove(path)
}

// Called with the profile lock held, including after a supervisor crash.
// Never trust a PID, a supplied path, or a container name alone for cleanup.
func recoverApp(ctx context.Context, workers Workers, root, profile string) error {
	app := sandbox.RemoteApp{Root: root, Profile: profile}
	journal := filepath.Join(profileDir(root, profile), journalName)
	if err := readPrivateJSON(journal, 1024, &app); err != nil {
		if os.IsNotExist(err) {
			return ErrInactive
		}
		return err
	}
	if !app.ValidIdentity() || app.Endpoint == "" {
		return errors.New("invalid Remote Control container journal")
	}
	return cleanupApp(ctx, workers, app)
}

func cleanupApp(parent context.Context, workers Workers, app sandbox.RemoteApp) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if err := workers.StopRemoteApp(ctx, app); err != nil {
		return fmt.Errorf("cleanup pending, retry oaiso remote-control stop: %w", err)
	}
	// Never recursively remove an IPC directory or follow a substituted
	// state directory, even when the controller exited abnormally.
	if _, err := os.Lstat(app.IPC()); !os.IsNotExist(err) {
		if err := privateDir(app.IPC(), false); err != nil {
			return err
		}
		for _, name := range []string{workerpolicy.RemoteRPCSocket, workerpolicy.RemoteDataSocket} {
			if err := removeSocket(filepath.Join(app.IPC(), name)); err != nil {
				return err
			}
		}
		if err := os.Remove(app.IPC()); err != nil {
			return err
		}
	}
	codex := filepath.Join(app.Home(), ".codex")
	if _, err := os.Lstat(codex); !os.IsNotExist(err) {
		if err := privateDir(codex, false); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(codex, "auth.json")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	dir := profileDir(app.Root, app.Profile)
	if err := removeSocket(socketName(dir)); err != nil {
		return err
	}
	return os.Remove(filepath.Join(dir, journalName))
}

// RecoverStopped retries a pending cleanup without needing a live proxy or
// issuing a new controller lease. A live supervisor holds the profile lock.
func RecoverStopped(ctx context.Context, root, profile string, workers Workers) error {
	dir := profileDir(root, profile)
	if privateDir(root, false) != nil || privateDir(dir, false) != nil {
		return ErrInactive
	}
	lock, err := lockDirectory(dir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return recoverApp(ctx, workers, root, profile)
}
