package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/mount"
	"github.com/pacificbelt30/codex-dock/internal/agentpolicy"
)

// Called only by the opt-in TestKataWorkerMTLS suite on a disposable node.
// In particular, killing an npm launcher instead of its actual exec-server
// can leave an attached process and block subsequent Kata inspections.
func testKataRemoteControl(t *testing.T, parent context.Context, m *Manager, name string) {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	policy, err := agentpolicy.Resolve(agentpolicy.Empty(), "interactive")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	id, err := m.RunContext(ctx, RunOptions{
		Name: name, ProjectDir: project, Image: os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE"),
		Runtime: RuntimeKata, ContainerUser: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		AgentPolicy: policy, NoInternet: true, Detach: true, ExecCmd: "exec sleep infinity",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := m.RemoveContext(context.Background(), id, true); err != nil {
			t.Error(err)
		}
	}()
	if err := m.CheckRemoteShares(ctx, filepath.Join(project, "private")); err == nil || !strings.Contains(err.Error(), "private Remote Control") {
		t.Fatalf("expected a conflict with an existing workspace (%v)", err)
	}
	vm, err := m.RemoteTarget(ctx, name)
	if err != nil || vm.ID != id {
		t.Fatalf("target unavailable (%v)", err)
	}
	wrong := vm
	wrong.Boot = strings.Repeat("0", 36)
	if err = m.ExecRemote(ctx, wrong, nil, io.Discard); err == nil {
		t.Fatal("accepted a different boot")
	}
	// Keep the input open, like the app-server. Cancellation must close
	// the guest even while it is waiting for its first message.
	in, feed := io.Pipe()
	defer feed.Close()
	defer in.Close()
	execCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- m.ExecRemote(execCtx, vm, in, io.Discard) }()
	count := func() string {
		t.Helper()
		const script = `from pathlib import Path
n = 0
for file in Path("/proc").glob("[0-9]*/cmdline"):
    try: args = file.read_bytes().split(b"\0")
    except (FileNotFoundError, PermissionError, ProcessLookupError): continue
    if args[:4] == [b"codex", b"exec-server", b"--listen", b"stdio"]: n += 1
print(n)`
		var out bytes.Buffer
		code, err := m.Exec(ctx, id, []string{"python3", "-c", script}, nil, &out, nil)
		if err != nil || code != 0 {
			t.Fatalf("cannot inspect executors (%d, %v)", code, err)
		}
		return strings.TrimSpace(out.String())
	}
	for count() != "1" {
		select {
		case err = <-done:
			t.Fatalf("early exec-server exit (%v)", err)
		case <-ctx.Done():
			t.Fatal("guest executor never started")
		case <-time.After(100 * time.Millisecond):
		}
	}
	stop()
	_ = feed.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("guest exec cancellation timed out")
	}
	if count() != "0" {
		t.Fatal("orphaned guest exec-server")
	}
	if current, err := m.RemoteTarget(ctx, name); err != nil || current != vm {
		t.Fatalf("VM inspection after disconnect failed (%v)", err)
	}
}

func TestRemoteControlPolicy(t *testing.T) {
	for name := range agentpolicy.BuiltIns() {
		p, err := agentpolicy.Resolve(agentpolicy.Empty(), name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := p.Environment()
		if err != nil {
			t.Fatal(err)
		}
		if remotePolicyMatches(name, env) != (name == "interactive") {
			t.Errorf("wrong eligibility for %s", name)
		}
		if remotePolicyMatches("", env) || remotePolicyMatches("custom", env) ||
			remotePolicyMatches("interactive", env[:1]) {
			t.Errorf("accepted missing or incompatible policy for %s", name)
		}
	}
}

func TestRemoteControlShares(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, err := RemoteControlDirectory()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(dir)
	for _, readOnly := range []bool{true, false} {
		if checkRemoteMounts(dir, []mount.Mount{{Type: mount.TypeBind, Source: home, ReadOnly: readOnly}}) == nil {
			t.Fatal("existing home share accepted")
		}
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, "state-link")
	if err = os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{parent, dir, home, alias, filepath.Join(dir, "file")} {
		if protectRemoteState([]mount.Mount{{Type: mount.TypeBind, Source: src}}) == nil {
			t.Errorf("shared %s", src)
		}
	}
	if err := protectRemoteState([]mount.Mount{{Type: mount.TypeBind, Source: dir + "-other"}}); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteControlDirectoryAppearsDuringLaunch(t *testing.T) {
	for _, when := range []string{"create", "start"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			dir, err := RemoteControlDirectory()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
				t.Fatal(err)
			}
			f, m := newEngineFixture(t)
			reserve := func() {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Error(err)
				}
			}
			if when == "create" {
				f.afterCreate = reserve
			}
			id, err := m.RunContext(t.Context(), RunOptions{
				Name: "remote-race", ProjectDir: filepath.Dir(dir), Runtime: RuntimeKata, Detach: true, CreateOnly: when == "start",
			})
			if when == "start" {
				if err != nil {
					t.Fatal(err)
				}
				reserve()
				err = m.StartContext(t.Context(), id)
			}
			if err == nil || !strings.Contains(err.Error(), "private Remote Control") || f.starts != 0 {
				t.Fatalf("workspace admitted after controller reservation (%v, starts %d)", err, f.starts)
			}
			if when == "create" && f.removed != 1 {
				t.Fatal("rejected worker was not cleaned up")
			}
		})
	}
}
