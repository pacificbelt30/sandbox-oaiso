// Package remotecontrol manages an opt-in Codex Remote Control session for
// explicitly approved Kata workers. Management stays on a private Unix socket.
package remotecontrol

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"golang.org/x/sys/unix"
)

const (
	maxWorkers            = 32
	maxPendingRevocations = 128
)

type binding struct {
	sandbox.RemoteTarget
	Thread string `json:"thread_id"`
}

type state struct {
	Account            string    `json:"account"`
	Port               int       `json:"port"`
	Installation       string    `json:"installation_id"`
	Environment        string    `json:"environment_id"`
	Workers            []binding `json:"workers"`
	PendingRevocations []string  `json:"pending_revocations,omitempty"`
}

func (s state) blockedClients() map[string]bool {
	blocked := make(map[string]bool, len(s.PendingRevocations))
	for _, id := range s.PendingRevocations {
		blocked[id] = true
	}
	return blocked
}

func accountKey(profile, connection, account string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(profile+"\x00"+connection+"\x00"+account)))
}

func validID(s string) bool {
	if len(s) < 1 || len(s) > 160 {
		return false
	}
	for _, c := range s {
		allowed := c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c == '-' || c == '.'
		if !allowed {
			return false
		}
	}
	return !strings.HasPrefix(s, ".") && !strings.HasPrefix(s, "-")
}

func privateDir(dir string, create bool) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("expected an absolute private state directory")
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return errors.New("remote control state must not use symlinks")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0700 {
		return errors.New("remote control state needs a private directory owned by this user (0700)")
	}
	return nil
}

func lockDirectory(dir string) (*os.File, error) {
	if err := privateDir(dir, true); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errors.New("another remote control session owns this directory")
	}
	return f, nil
}

func loadState(dir string) (state, error) {
	var saved state
	err := readPrivateJSON(filepath.Join(dir, "state.json"), 64<<10, &saved)
	if os.IsNotExist(err) {
		return saved, nil
	}
	if err != nil {
		return state{}, err
	}
	invalid := errors.New("invalid or unsafe Remote Control state")
	if saved.Port < 1024 || saved.Port > 65535 || len(saved.Account) != 64 || len(saved.Workers) > maxWorkers {
		return state{}, invalid
	}
	names, threads := map[string]bool{}, map[string]bool{}
	if len(saved.PendingRevocations) > maxPendingRevocations || len(saved.blockedClients()) != len(saved.PendingRevocations) {
		return state{}, invalid
	}
	for _, id := range saved.PendingRevocations {
		if !validID(id) {
			return state{}, invalid
		}
	}
	for _, b := range saved.Workers {
		if !validID(b.Name) || !validID(b.Thread) || len(b.ID) != 64 || !validID(b.ID) || len(b.Boot) != 36 || !validID(b.Boot) || names[b.Name] || threads[b.Thread] {
			return state{}, invalid
		}
		names[b.Name], threads[b.Thread] = true, true
	}
	return saved, nil
}

func atomicWrite(name string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".oaiso-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func saveJSON(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWrite(name, data)
}
