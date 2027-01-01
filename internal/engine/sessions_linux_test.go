//go:build linux

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/opencontainers/runtime-spec/specs-go"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

func terminalFixture(t *testing.T) (*Backend, *record) {
	t.Helper()
	b := &Backend{opts: Options{State: t.TempDir()}}
	t.Cleanup(func() { b.closeTerminals("") })
	r := &record{
		ID: strings.Repeat("b", 64), PrimaryOutputLimit: primaryOutputLimit,
		Config: container.Config{Tty: true, OpenStdin: true, Entrypoint: []string{"/run/codex-dock-guard", "wait", "alloc"}, Labels: map[string]string{
			"codex-dock.managed": "true", "codex-dock.isolation": "kata", "codex-dock.verified-profile": "profile",
			"codex-dock.allocation": "alloc", terminal.Label: "80x24",
		}},
		Host: container.HostConfig{Runtime: "io.containerd.kata.v2"},
	}
	return b, r
}

func TestTerminalRequiresManagedGatedKataWorker(t *testing.T) {
	for name, change := range map[string]func(*record){
		"auth":       func(r *record) { r.Config.Labels["codex-dock.authentication-session"] = "true" },
		"unmanaged":  func(r *record) { delete(r.Config.Labels, "codex-dock.managed") },
		"no-guard":   func(r *record) { r.Config.Entrypoint = nil },
		"allocation": func(r *record) { r.Config.Entrypoint[2] = "changed" },
		"metadata":   func(r *record) { delete(r.Config.Labels, "codex-dock.verified-profile") },
		"legacy":     func(r *record) { r.Host.Runtime = "runc" },
		"stdin":      func(r *record) { r.Config.OpenStdin = false },
		"oversized":  func(r *record) { r.Config.Labels[terminal.Label] = "80x121" },
		"invalid":    func(r *record) { r.Config.Labels[terminal.Label] = "80x24x1" },
	} {
		t.Run(name, func(t *testing.T) {
			b, r := terminalFixture(t)
			change(r)
			if err := b.beginTerminal(r); err == nil || len(r.Terminals) != 0 || len(b.terminals) != 0 {
				t.Fatal("accepted invalid terminal")
			}
		})
	}
	b, r := terminalFixture(t)
	delete(r.Config.Labels, terminal.Label)
	if err := b.beginTerminal(r); err != nil || len(r.Terminals) != 0 || b.primaryView(r) != nil {
		t.Fatal("changed legacy worker", err)
	}
}

func TestTerminalGenerationAndQuarantineRevokeAllLeases(t *testing.T) {
	b, r := terminalFixture(t)
	if err := b.beginTerminal(r); err != nil {
		t.Fatal(err)
	}
	primary := r.Terminals[0]
	p := b.terminals[primary.Info.SessionID]
	if _, _, err := p.Attach(terminal.Control); err != terminal.Pending {
		t.Fatalf("gate still closed: %v", err)
	}
	if err := b.activateTerminal(r, &r.Terminals[0]); err != nil {
		t.Fatal(err)
	}
	lease, _, err := p.Attach(terminal.Control)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Write([]byte("screen-secret"))
	ref := p.Info().Ref()
	bad := ref
	bad.WorkerID = strings.Repeat("f", 64)
	if _, _, err := b.terminalCall(t.Context(), terminal.Request{Action: "snapshot", Ref: bad, Lease: lease.ID()}); err != terminal.Missing {
		t.Fatal("cross-worker access", err)
	}
	if err := b.save(r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(b.path(r.ID), "record.json"))
	if err != nil || bytes.Contains(data, []byte("screen-secret")) || bytes.Contains(data, []byte(lease.ID())) || bytes.Contains(data, []byte(`"has_controller":true`)) {
		t.Fatal("retained attachment secrets", err)
	}
	if err := b.beginTerminal(r); err != nil {
		t.Fatal(err)
	}
	if ref == r.Terminals[0].Info.Ref() || r.terminal(ref.SessionID) != nil || b.terminals[ref.SessionID] != nil {
		t.Fatal("stale generation")
	}
	select {
	case <-lease.Done():
	default:
		t.Fatal("old controller still active")
	}
	if err := b.activateTerminal(r, &r.Terminals[0]); err != nil {
		t.Fatal(err)
	}
	main := b.terminals[r.Terminals[0].Info.SessionID]
	watch, _, err := main.Attach(terminal.Observe)
	if err != nil {
		t.Fatal(err)
	}
	child := b.newTerminal(terminal.SessionInfo{SessionID: strings.Repeat("c", 64), WorkerID: r.ID, ParentSessionID: main.Info().SessionID, Kind: "shell", State: "running", Cols: 80, Rows: 24}, nil, true)
	control, _, err := child.Attach(terminal.Control)
	if err != nil {
		t.Fatal(err)
	}
	// Even a failed runtime stop cannot extend a lease after quarantine.
	stopped := errors.New("runtime offline")
	err = b.quarantine(t.Context(), r, quarantineContainer{taskErr: stopped, beforeTask: func() {
		for _, done := range []<-chan struct{}{watch.Done(), control.Done()} {
			select {
			case <-done:
			default:
				t.Error("stop attempted before lease revocation")
			}
		}
	}})
	if !errors.Is(err, stopped) || !errdefs.IsConflict(executionAllowed(r)) || len(b.terminals) != 0 {
		t.Fatalf("quarantine: %v", err)
	}
}

func TestLiveScreenSurvivesLogCapAndNoShellTranscript(t *testing.T) {
	for _, limit := range []int64{0, 3} {
		b, r := terminalFixture(t)
		p := b.newTerminal(terminal.SessionInfo{WorkerID: r.ID, SessionID: strings.Repeat("d", 64), Kind: "shell", State: "running", Cols: 80, Rows: 24}, nil, true)
		creator, err := b.logIOAt(p.dir, p.Info().SessionID, true, true, limit)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := creator(p.Info().SessionID)
		if err != nil {
			t.Fatal(err)
		}
		owned, ok := stream.(*loggingIO)
		if !ok {
			t.Fatal("missing FIFO keeper")
		}
		ioState, err := openSessionIO(p.dir, owned, limit, p.Session)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ioState.Cancel)
		if err := verifyTerminalFIFOs(p.dir); err != nil {
			t.Fatal(err)
		}
		if err := p.Input(t.Context(), []byte("input")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 5)
		if _, err := io.ReadFull(owned.eof, buf); err != nil || string(buf) != "input" {
			t.Fatalf("stdin: %q %v", buf, err)
		}
		out, err := os.OpenFile(ioState.Config().Stdout, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := out.WriteString("abcafter-cap"); err != nil {
			t.Fatal(err)
		}
		_ = out.Close()
		ioState.Wait()
		_, screen, err := p.Attach(terminal.Control)
		if err != nil || len(screen.Lines[0].Runs) != 1 || screen.Lines[0].Runs[0].Text != "abcafter-cap" {
			t.Fatal("live output truncated", err)
		}
		log, err := os.ReadFile(filepath.Join(p.dir, "console.log"))
		if limit == 0 && !os.IsNotExist(err) || limit == 3 && (err != nil || string(log) != "abc") {
			t.Fatalf("diagnostic log %q: %v", log, err)
		}
	}
}

func TestShellIdentityBoundsAndCreationReplay(t *testing.T) {
	req, err := (terminal.ShellSessionRequest{ShellRequestID: "first", Shell: "auto"}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	base := &specs.Process{Cwd: "/workspace", Args: []string{"/run/codex-dock-guard"}, NoNewPrivileges: true, User: specs.User{UID: 12003, GID: 12004}, Env: []string{"TERM=xterm-256color"}}
	command := shellSpec(base, req)
	if !command.NoNewPrivileges || command.User.UID != 12003 || command.User.GID != 12004 || command.Env[0] != base.Env[0] || !command.Terminal || command.ConsoleSize.Width != 80 || command.ConsoleSize.Height != 24 || !strings.Contains(command.Args[2], "/proc/1/cwd") {
		t.Fatalf("guest identity/cwd lost: %+v", command)
	}
	bad := req
	bad.WorkingDir = "/tmp/$(echo special)"
	command = shellSpec(base, bad)
	if command.Cwd != bad.WorkingDir || strings.Join(command.Args, " ") != "/bin/sh -l" || base.Cwd != "/workspace" || base.Terminal {
		t.Fatal("working directory was interpreted as code or parent modified")
	}
	r := new(record)
	for range maxRunningShells {
		r.Terminals = append(r.Terminals, terminalRecord{Info: terminal.SessionInfo{ParentSessionID: "parent", State: "running"}})
	}
	if _, err := previousShell(r, "parent", req); err != terminal.Capacity {
		t.Fatal("running shell cap", err)
	}
	r.Terminals[0].RequestKey = shellHash(req.ShellRequestID)
	r.Terminals[0].Fingerprint = shellHash(req)
	if item, err := previousShell(r, "parent", req); err != nil || item != &r.Terminals[0] {
		t.Fatal("replay at capacity", err)
	}
	if _, err := previousShell(r, "parent", bad); err != terminal.Conflict {
		t.Fatal("accepted changed request", err)
	}
	r.Terminals[0].Info.State = "starting"
	if _, err := previousShell(r, "parent", req); err != terminal.Pending {
		t.Fatal("did not reject concurrent creation", err)
	}
	r.Terminals[0].Info.State = "unknown"
	if _, err := previousShell(r, "parent", req); err != terminal.Unknown {
		t.Fatal("uncertain creation was reported as successful", err)
	}
}

func TestTerminalEndpointRejectsAmbiguousMessagesAndOldLeases(t *testing.T) {
	b, _ := terminalFixture(t)
	for _, body := range []string{`{"Action":"check","action":"attach"}`, `{"Action":"check","admin":true}`, `{"Action":"attach"}`} {
		response := httptest.NewRecorder()
		b.ServeHTTP(response, httptest.NewRequest(http.MethodPost, terminal.Endpoint, strings.NewReader(body)))
		var out terminal.Response
		if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil || out.Error != terminal.Invalid {
			t.Fatalf("accepted invalid request: %s, %v", body, err)
		}
	}
	ref := terminal.SessionRef{WorkerID: strings.Repeat("1", 64), SessionID: strings.Repeat("2", 64)}
	for _, action := range []string{"read", "snapshot", "input", "resize", "detach"} {
		_, _, err := b.terminalCall(context.Background(), terminal.Request{Action: action, Ref: ref, Lease: "stale"})
		if action == "detach" && err != nil || action != "detach" && err != terminal.Missing {
			t.Fatalf("stale %s: %v", action, err)
		}
	}
}
