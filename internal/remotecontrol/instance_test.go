package remotecontrol

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

type interruptedApp struct {
	Workers
	want  sandbox.RemoteApp
	calls int
	fail  bool
}

func (w *interruptedApp) StopRemoteApp(_ context.Context, app sandbox.RemoteApp) error {
	w.calls++
	if w.fail || app != w.want {
		return errors.New("node unavailable or wrong identity")
	}
	return nil
}

func TestRecoverOnlyOwnedController(t *testing.T) {
	root := filepath.Join(t.TempDir(), strings.Repeat("long-home-", 12), "control")
	a := sandbox.RemoteApp{Root: root, Profile: "work", Account: strings.Repeat("a", 64), Owner: strings.Repeat("f", 32), Endpoint: "test-node"}
	dir := profileDir(root, a.Profile)
	codex := filepath.Join(a.Home(), ".codex")
	for _, path := range []string{root, dir, codex, a.IPC()} {
		if err := privateDir(path, true); err != nil {
			t.Fatal(err)
		}
	}
	saved := filepath.Join(dir, journalName)
	auth := filepath.Join(codex, "auth.json")
	history := filepath.Join(codex, "history")
	for _, p := range []string{auth, history} {
		if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveJSON(saved, a); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{socketName(dir), filepath.Join(a.IPC(), workerpolicy.RemoteDataSocket)} {
		ln, closeListener, err := listenPrivate(path)
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		closeListener()
	}
	w := &interruptedApp{want: a, fail: true}
	lock, err := lockDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecoverStopped(t.Context(), root, a.Profile, w); err == nil || w.calls != 0 {
		t.Fatal("recovered an active instance")
	}
	_ = lock.Close()
	if err := RecoverStopped(t.Context(), root, "other", w); !errors.Is(err, ErrInactive) || w.calls != 0 {
		t.Fatal("touched another profile")
	}
	if err := RecoverStopped(t.Context(), root, a.Profile, w); err == nil || w.calls != 1 {
		t.Fatal("lost a pending deletion")
	}
	if _, err := os.Stat(saved); err != nil {
		t.Fatal("discarded journal while node unavailable")
	}
	w.fail = false
	if err := RecoverStopped(t.Context(), root, a.Profile, w); err != nil || w.calls != 2 {
		t.Fatalf("failed to recover: %v", err)
	}
	for _, path := range []string{socketName(dir), saved, a.IPC(), auth} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("retained %s", path)
		}
	}
	if _, err := os.Stat(history); err != nil {
		t.Fatal("lost conversation history")
	}
	if err := RecoverStopped(t.Context(), root, a.Profile, w); !errors.Is(err, ErrInactive) || w.calls != 2 {
		t.Fatal("repeated a completed removal")
	}
}

func TestRecoveryDoesNotTrustJournalPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	w := new(interruptedApp)
	journal := filepath.Join(root, journalName)
	for _, data := range []string{
		`{"owner":"../../other","account":"x","endpoint":"test-node"}`,
		`{"owner":"aaa","account":"aaa","root":"/tmp"}`,
		`{"Owner":"a","owner":"b"}`,
		`{}`,
	} {
		if err := os.WriteFile(journal, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := RecoverStopped(t.Context(), root, "", w); err == nil || w.calls != 0 {
			t.Fatal("invalid journal reached the node")
		}
	}
	if err := os.Rename(journal, journal+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(journal+".moved", journal); err != nil {
		t.Fatal(err)
	}
	if err := RecoverStopped(t.Context(), root, "", w); err == nil || w.calls != 0 {
		t.Fatal("followed journal link")
	}
}

func TestRecoveryKeepsUnexpectedFiles(t *testing.T) {
	a := sandbox.RemoteApp{Root: t.TempDir(), Account: strings.Repeat("1", 64), Owner: strings.Repeat("b", 32), Endpoint: "test-node"}
	if err := os.Chmod(a.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.IPC(), 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(a.IPC(), workerpolicy.RemoteRPCSocket)
	if err := os.WriteFile(p, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveJSON(filepath.Join(a.Root, journalName), a); err != nil {
		t.Fatal(err)
	}
	if err := RecoverStopped(t.Context(), a.Root, "", &interruptedApp{want: a}); err == nil {
		t.Fatal("removed unexpected socket replacement")
	}
	if data, err := os.ReadFile(p); err != nil || string(data) != "unrelated" {
		t.Fatal("changed unrelated file")
	}
}
