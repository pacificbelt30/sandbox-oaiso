package sandbox_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/pkg/cxd"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/credentialstore"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

//go:embed testdata/terminal-sessions.py
var terminalSessionProbe string

func TestKataTerminalSessions(t *testing.T) {
	if os.Getenv("CODEX_DOCK_KATA_E2E") != "1" {
		t.Skip("set CODEX_DOCK_KATA_E2E=1 on a prepared Linux/KVM host")
	}
	t.Run("GoAPI", testTerminalAPI)
	t.Run("CLI", testTerminalCLI)
	for _, agent := range []sandbox.Agent{sandbox.AgentCodex, sandbox.AgentClaude} {
		t.Run(string(agent), func(t *testing.T) { testTerminalAgent(t, agent) })
	}
}

// Exercise the public API from a different client than the one that created
// the worker. Both clients talk to the real disposable node over its socket.
func testTerminalAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	state := t.TempDir()
	m, err := sandbox.NewManager(sandbox.ManagerConfig{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	api, err := cxd.Open(ctx, cxd.Options{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = api.Close() })
	primary := func(id string) cxd.SessionRef {
		t.Helper()
		list, err := api.ListSessions(ctx, id)
		if err != nil || len(list) != 1 || list[0].WorkerID != id || list[0].Kind != "primary" ||
			list[0].State != "running" || list[0].HasController || list[0].ObserverCount != 0 {
			t.Fatalf("expected one unattached primary: %+v, %v", list, err)
		}
		return list[0].Ref()
	}
	launch := func(create bool) cxd.SessionRef {
		t.Helper()
		id, err := m.RunContext(ctx, sandbox.RunOptions{
			Name: fmt.Sprintf("terminal-%d", time.Now().UnixNano()), Image: os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE"),
			ProjectDir: t.TempDir(), ResourceProfile: "compact", NoInternet: true, NoGitMetadata: true,
			ContainerUser: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), AgentStateSize: "off",
			Detach: true, Terminal: &cxd.TerminalOptions{}, CreateOnly: create,
		})
		if id != "" {
			t.Cleanup(func() {
				if err := m.Remove(id, true); err != nil {
					t.Error(err)
				}
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		if create {
			if list, err := api.ListSessions(ctx, id); err != nil || len(list) != 0 {
				t.Fatalf("session before start: %+v, %v", list, err)
			}
			if err := m.StartContext(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		return primary(id)
	}
	attach := func(ref cxd.SessionRef, complete bool) (*cxd.Attachment, cxd.Screen) {
		t.Helper()
		init, stop := context.WithTimeout(ctx, 10*time.Second)
		a, screen, err := api.Attach(init, ref, cxd.AttachOptions{Mode: cxd.Control})
		stop() // This context bounds only the handshake.
		if err != nil || screen.Complete != complete || screen.Cursor == "" {
			t.Fatalf("attach %s: complete=%t, %v", ref.SessionID, screen.Complete, err)
		}
		t.Cleanup(func() { _ = a.Close() })
		return a, screen
	}
	detach := func(a *cxd.Attachment) {
		t.Helper()
		if err := a.Detach(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := a.WriteInput(ctx, 1, []byte("invalid")); !errors.Is(err, cxd.ErrNotFound) {
			t.Fatalf("input after detach: %v", err)
		}
	}
	write := func(a *cxd.Attachment, seq uint64, input string) {
		t.Helper()
		result, err := a.WriteInput(ctx, seq, []byte(input))
		if err != nil || result.Seq != seq || result.Accepted != len(input) {
			t.Fatalf("write %d: %+v, %v", seq, result, err)
		}
	}
	closed := func(a *cxd.Attachment) {
		t.Helper()
		select {
		case <-a.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("stale connection not revoked")
		}
	}
	first, second := launch(false), launch(true)
	a, _ := attach(first, true)
	awaitTerminalText(t, ctx, a, "starting interactive shell")
	if _, _, err := api.Attach(ctx, first, cxd.AttachOptions{Mode: cxd.Control}); !errors.Is(err, cxd.ErrBusy) {
		t.Fatalf("second controller: %v", err)
	}
	watcher, _, err := api.Attach(ctx, first, cxd.AttachOptions{Mode: cxd.Observe})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watcher.WriteInput(ctx, 1, []byte("fail")); !errors.Is(err, cxd.ErrPermissionDenied) {
		t.Fatalf("observer write: %v", err)
	}
	if _, err := watcher.Resize(ctx, cxd.Size{Cols: 100, Rows: 30}); !errors.Is(err, cxd.ErrPermissionDenied) {
		t.Fatalf("observer resize: %v", err)
	}
	if _, err := a.Resize(ctx, cxd.Size{Cols: 112, Rows: 32}); err != nil {
		t.Fatal(err)
	}
	write(a, 1, "v=one; mkdir -p child; cd child; echo shared > fixture; stty size\r")
	awaitTerminalText(t, ctx, watcher, "32 112")
	write(a, 2, "printf 'RESUME-%s\\n' ")
	awaitTerminalText(t, ctx, watcher, "RESUME-%s")
	detach(a)
	b, _ := attach(second, true)
	awaitTerminalText(t, ctx, b, "starting interactive shell")
	write(b, 1, "v=two; printf 'OTHER-%s\\n' \"$v\"\r")
	awaitTerminalText(t, ctx, b, "OTHER-two")
	detach(b)
	a, screen := attach(first, true)
	if !strings.Contains(terminalLines(screen.Lines), "RESUME-%s") {
		t.Fatal("partial input was lost while switching VMs")
	}
	write(a, 1, "\"$v\"\r")
	awaitTerminalText(t, ctx, watcher, "RESUME-one")
	detach(watcher)
	t.Log("verified VM switching, exclusive control, observation, resize and partial input")

	req := cxd.ShellSessionRequest{ShellRequestID: "child-1", Shell: "bash", Cols: 90, Rows: 26}
	child, err := api.CreateShellSession(ctx, first, req)
	if err != nil || child.Kind != "shell" || child.ParentSessionID != first.SessionID || child.WorkerID != first.WorkerID {
		t.Fatalf("create related shell: %+v, %v", child, err)
	}
	if replay, err := api.CreateShellSession(ctx, first, req); err != nil || replay.Ref() != child.Ref() {
		t.Fatalf("idempotent replay: %+v, %v", replay, err)
	}
	different := req
	different.WorkingDir = "/tmp"
	if _, err := api.CreateShellSession(ctx, first, different); !errors.Is(err, cxd.ErrConflict) {
		t.Fatalf("conflicting replay: %v", err)
	}
	if _, err := api.CreateShellSession(ctx, child.Ref(), req); !errors.Is(err, cxd.ErrInvalidArgument) {
		t.Fatalf("child of child: %v", err)
	}
	if _, err := api.TerminateSession(ctx, first); !errors.Is(err, cxd.ErrInvalidArgument) {
		t.Fatalf("terminate primary: %v", err)
	}
	different.ShellRequestID = "child-2"
	other, err := api.CreateShellSession(ctx, first, different)
	if err != nil || other.Ref() == child.Ref() {
		t.Fatalf("second child: %+v, %v", other, err)
	}
	c, _ := attach(child.Ref(), true)
	write(c, 1, "v=child; printf 'CWD-%s-%s\\n' \"$PWD\" \"$(cat fixture)\"; stty size\r")
	awaitTerminalText(t, ctx, c, "CWD-/workspace/child-shared")
	awaitTerminalText(t, ctx, c, "26 90")
	d, _ := attach(other.Ref(), true)
	write(d, 1, "printf 'SECOND-%s\\n' \"$PWD\"\r")
	awaitTerminalText(t, ctx, d, "SECOND-/tmp")
	detach(a)
	detach(c)
	detach(d)
	d, _ = attach(other.Ref(), true)
	c, _ = attach(child.Ref(), true)
	a, _ = attach(first, true)
	if result, err := api.TerminateSession(ctx, other.Ref()); err != nil || result.State != "exited" {
		t.Fatalf("terminate second child: %+v, %v", result, err)
	}
	detach(d)
	if replay, err := api.CreateShellSession(ctx, first, different); err != nil || replay.Ref() != other.Ref() || replay.State != "exited" {
		t.Fatalf("replayed terminated shell: %+v, %v", replay, err)
	}
	t.Log("verified shared workspace, independent PTYs, request IDs and targeted termination")
	if os.Getenv("CODEX_DOCK_NODE_RESTART_REQUEST_DIR") != "" {
		restartNodeForCheckpoint(t, ctx)
		closed(a)
		closed(c)
		a, _ = attach(first, false)
		c, _ = attach(child.Ref(), false)
		t.Log("verified original terminal identities after node restart")
	}
	write(c, 1, "printf 'CHILD-%s\\n' \"$v\"\r")
	awaitTerminalText(t, ctx, c, "CHILD-child")
	write(a, 1, "printf 'PRIMARY-%s\\n' \"$v\"\r")
	awaitTerminalText(t, ctx, a, "PRIMARY-one")
	before, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	write(a, 2, "printf 'FINAL-%s\\n' \"$v\"; exit 7\r")
	after := before.Cursor
	var final bool
	for {
		f, err := a.ReadFrame(ctx, after, time.Second)
		if err != nil || f.After != after {
			t.Fatalf("reading final frame: %v", err)
		}
		if f.Kind == "exit" {
			if !final || f.ExitCode == nil || *f.ExitCode != 7 {
				t.Fatalf("exit without final output/status: final=%t code=%v", final, f.ExitCode)
			}
			break
		}
		lines := f.Lines
		if f.Screen != nil {
			lines = f.Screen.Lines
		}
		final = final || strings.Contains(terminalLines(lines), "FINAL-one")
		after = f.Cursor
	}
	closed(a)
	if info, err := api.GetSession(ctx, child.Ref()); err != nil || info.State != "exited" {
		t.Fatalf("child outlived VM: %+v, %v", info, err)
	}
	if err := m.StartContext(ctx, first.WorkerID); err != nil {
		t.Fatal(err)
	}
	closed(c)
	next := primary(first.WorkerID)
	if next == first {
		t.Fatal("VM restart reused terminal ID")
	}
	if err := m.FinishForegroundTerminal(ctx, first, false); err == nil {
		t.Fatal("late foreground cleanup accepted a new generation")
	}
	if _, _, err := api.Attach(ctx, first, cxd.AttachOptions{Mode: cxd.Control}); !errors.Is(err, cxd.ErrNotFound) {
		t.Fatalf("stale primary attachment: %v", err)
	}
	a, _ = attach(next, true)
	if err := m.StopContext(ctx, first.WorkerID, 1); err != nil {
		t.Fatal(err)
	}
	closed(a)
	t.Log("verified final output, main exit stops shells, new generation after Start, stop revokes control")
}

func terminalLines(lines []cxd.Line) string {
	var text strings.Builder
	for _, line := range lines {
		for _, run := range line.Runs {
			text.WriteString(run.Text)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func awaitTerminalText(t *testing.T, ctx context.Context, a *cxd.Attachment, expected string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for {
		view, err := a.Snapshot(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v", expected, err)
		}
		if strings.Contains(terminalLines(view.Lines), expected) {
			return
		}
		f, err := a.ReadFrame(ctx, view.Cursor, time.Second)
		if err != nil || f.Kind == "exit" {
			t.Fatalf("waiting for %q: frame=%q err=%v", expected, f.Kind, err)
		}
	}
}
func testTerminalCLI(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	binary, image := os.Getenv("CODEX_DOCK_KATA_TEST_BINARY"), os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE")
	if binary == "" || image == "" {
		t.Fatal("matching binary and worker image required")
	}
	name := fmt.Sprintf("pty-terminal-%d", time.Now().UnixNano())
	m, err := sandbox.NewManager(sandbox.ManagerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		defer func() { _ = m.Close() }()
		clean, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		w, err := m.InspectContext(clean, name)
		if errdefs.IsNotFound(err) {
			return
		}
		if err != nil || w.Name != name {
			t.Errorf("checking CLI worker: %v", err)
			return
		}
		if err = m.RemoveContext(clean, w.ID, true); err != nil {
			t.Error(err)
		}
	}()
	probe := exec.CommandContext(ctx, "python3", "-c", terminalScreenProbe+"\n"+terminalSessionProbe, binary, image, t.TempDir(), name)
	out, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("CLI session probe: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}

// Use the public launch path with an isolated case proxy and synthetic
// credentials. Never submit a prompt or accept a trust dialog.
func testTerminalAgent(t *testing.T, agent sandbox.Agent) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	kataAPINode(t, ctx)
	id := fmt.Sprintf("terminal-%s-%d", agent, time.Now().UnixNano())
	creds := credentialstore.Credentials{Version: "1", ConnectionVersion: "1"}
	provider := "openai"
	if agent == sandbox.AgentClaude {
		provider = "anthropic"
		creds.AnthropicAPIKey = id + "-fake-key"
	} else {
		creds.OpenAIAPIKey = id + "-fake-key"
	}
	opts := kataCaseOptions(t, ctx, os.Getenv("CODEX_DOCK_KATA_PROXY_IMAGE"), t.TempDir(),
		id+"-fixture-admin", &kataCaseStore{id: id, creds: creds})
	api, err := cxd.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = api.Close() })
	worker, err := api.Launch(ctx, cxd.LaunchRequest{
		RequestID: id, Image: os.Getenv("CODEX_DOCK_KATA_TEST_IMAGE"),
		ProjectDir: t.TempDir(), Profile: "small", NoInternet: true, NoGitMetadata: true,
		User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), Agent: string(agent),
		Identity: identity.Identity{CaseID: id, RunID: "interactive", ConnectionVersion: "1", Provider: provider},
		Terminal: &cxd.TerminalOptions{Cols: 110, Rows: 32},
	})
	if worker.ID != "" {
		t.Cleanup(func() {
			clean, stop := context.WithTimeout(context.Background(), 45*time.Second)
			defer stop()
			if err := api.Remove(clean, worker.ID, true); err != nil && !errors.Is(err, cxd.ErrNotFound) {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := api.ListSessions(ctx, worker.ID)
	if err != nil || len(sessions) != 1 || sessions[0].HasController {
		t.Fatalf("expected unattached %s: %+v, %v", agent, sessions, err)
	}
	ref := sessions[0].Ref()
	probe := func(stage string) string {
		t.Helper()
		var buf bytes.Buffer
		code, err := api.Exec(ctx, worker.ID, cxd.ExecRequest{Stdout: &buf, Argv: []string{"python3", "-c", `import pathlib, sys, time
for i in range(150):
    for proc in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            fields = (proc / "stat").read_text().split()
            if fields[1].strip("()") == sys.argv[1] and fields[2] != "Z":
                print(fields[0], fields[21])
                sys.exit(0)
        except OSError:
            pass
    time.sleep(.1)
sys.exit(1)`, string(agent)}})
		if err != nil || code != 0 || buf.Len() == 0 {
			current, getErr := api.GetSession(ctx, ref)
			t.Fatalf("%s process %s: %v (probe exit %d, state %s, lookup %v)", agent, stage, err, code, current.State, getErr)
		}
		return buf.String()
	}
	stamp := probe("before attach")
	a, view, err := api.Attach(ctx, ref, cxd.AttachOptions{Mode: cxd.Control})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(35 * time.Second)
	for !agentScreenReady(view, agent) {
		if time.Now().After(deadline) {
			t.Fatalf("%s UI did not render", agent)
		}
		frame, err := a.ReadFrame(ctx, view.Cursor, time.Second)
		if err != nil || frame.Kind == "exit" {
			t.Fatalf("%s UI stopped: %s, %v", agent, frame.Kind, err)
		}
		view, err = a.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	next, recovered, err := api.Attach(ctx, ref, cxd.AttachOptions{Mode: cxd.Control})
	if err != nil || !recovered.Complete || !agentScreenReady(recovered, agent) {
		t.Fatalf("lost %s UI: %v", agent, err)
	}
	if stamp != probe("after reattach") {
		t.Fatalf("%s process changed", agent)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("verified %s detached startup, reattach and guest PID/start time with a fixture proxy", agent)
}

func agentScreenReady(view cxd.Screen, agent sandbox.Agent) bool {
	// Bootstrap lines also contain agent names. Wait for the application
	// itself, including the first-run workspace trust screen.
	for _, line := range strings.Split(strings.ToLower(terminalLines(view.Lines)), "\n") {
		if strings.Contains(line, "[oaiso]") {
			continue
		}
		if strings.Contains(line, string(agent)) || strings.Contains(line, "trust") || strings.Contains(line, "folder access") {
			return true
		}
	}
	return false
}
