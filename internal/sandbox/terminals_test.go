package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/pacificbelt30/codex-dock/internal/vterm"
)

func terminalTestManager(t *testing.T, handler http.HandlerFunc) *Manager {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "test.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() { _ = s.Serve(listener) }()
	t.Cleanup(func() { _ = s.Close() })
	m, err := NewManager(ManagerConfig{Socket: socket, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// Exercise the real HTTP transport. The open response is the only liveness
// signal, independent of the handshake deadline and individual frame calls.
func TestTerminalConnectionLifetime(t *testing.T) {
	session := vterm.New(terminal.SessionInfo{
		WorkerID: strings.Repeat("1", 64), SessionID: strings.Repeat("2", 64),
		Kind: "primary", State: "running", Cols: 80, Rows: 24,
	}, nil, true)
	t.Cleanup(session.Close)
	ref := session.Info().Ref()
	blocked := make(chan struct{}, 1)
	disconnect := make(chan struct{})
	m := terminalTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		var p terminal.Request
		if r.URL.Path != terminal.Endpoint || r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&p) != nil || p.Ref != ref {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		write := func(out terminal.Response, err error) {
			if err != nil && !errors.As(err, &out.Error) {
				out.Error = terminal.Unknown
			}
			_ = json.NewEncoder(w).Encode(out)
		}
		if p.Action == "attach" {
			lease, view, err := session.Attach(p.Mode)
			if err != nil {
				write(terminal.Response{}, err)
				return
			}
			defer lease.Detach()
			write(terminal.Response{Lease: lease.ID(), Screen: view}, nil)
			if http.NewResponseController(w).Flush() != nil {
				return
			}
			select {
			case <-lease.Done():
			case <-r.Context().Done():
			case <-disconnect:
			}
			return
		}
		l := session.Lease(p.Lease)
		if l == nil {
			write(terminal.Response{}, terminal.Missing)
			return
		}
		switch p.Action {
		case "read":
			select {
			case blocked <- struct{}{}:
			default:
			}
			f, err := l.ReadFrame(r.Context(), p.After, p.Wait)
			write(terminal.Response{Frame: f}, err)
		case "snapshot":
			view, err := l.Snapshot()
			write(terminal.Response{Screen: view}, err)
		case "detach":
			l.Detach()
			write(terminal.Response{}, nil)
		default:
			t.Errorf("unexpected %s", p.Action)
			w.WriteHeader(400)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	attach := func(mode terminal.AttachMode) (*Attachment, terminal.Screen) {
		t.Helper()
		init, stop := context.WithCancel(ctx)
		a, screen, err := m.Attach(init, ref, terminal.AttachOptions{Mode: mode})
		stop()
		if err != nil || screen.Cursor == "" {
			t.Fatalf("handshake: %v", err)
		}
		return a, screen
	}
	closed := func(a *Attachment) {
		t.Helper()
		select {
		case <-a.Done():
		case <-ctx.Done():
			t.Fatal("stale attachment")
		}
	}
	a, screen := attach(terminal.Control)
	if _, _, err := m.Attach(ctx, ref, terminal.AttachOptions{Mode: terminal.Control}); !errors.Is(err, terminal.Busy) {
		t.Fatalf("other controller: %v", err)
	}
	observer, _ := attach(terminal.Observe)
	read, stopRead := context.WithCancel(ctx)
	errch := make(chan error, 1)
	go func() { _, err := a.ReadFrame(read, screen.Cursor, time.Second); errch <- err }()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stopRead()
	if err := <-errch; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled frame: %v", err)
	}
	if _, err := a.Snapshot(ctx); err != nil {
		t.Fatalf("frame cancellation closed attachment: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	closed(a)
	replacement, _ := attach(terminal.Control)
	if err := a.Detach(ctx); err != nil || !session.Info().HasController || session.Info().ObserverCount != 1 {
		t.Fatal("old detach affected a new connection", err)
	}
	close(disconnect)
	closed(replacement)
	closed(observer)
	if _, err := replacement.Snapshot(ctx); !errors.Is(err, terminal.Missing) {
		t.Fatal("transport loss did not invalidate handle", err)
	}
	if s := session.Info(); s.State != "running" || s.HasController || s.ObserverCount != 0 {
		t.Fatal(s)
	}
}

func TestTerminalClientCloseReleasesWithoutStopping(t *testing.T) {
	released := make(chan struct{})
	m := terminalTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		var p terminal.Request
		_ = json.NewDecoder(r.Body).Decode(&p)
		switch p.Action {
		case "attach":
			_ = json.NewEncoder(w).Encode(terminal.Response{Lease: "private-lease", Screen: terminal.Screen{Cursor: "start"}})
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			close(released)
		case "detach":
			if p.Lease != "private-lease" {
				t.Error("wrong lease")
			}
			_ = json.NewEncoder(w).Encode(terminal.Response{})
		default:
			t.Errorf("unexpected %s", p.Action)
			w.WriteHeader(400)
		}
	})
	a, _, err := m.Attach(t.Context(), terminal.SessionRef{WorkerID: "worker", SessionID: "terminal"}, terminal.AttachOptions{Mode: terminal.Control})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []<-chan struct{}{a.Done(), released} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("close left a connection open")
		}
	}
}

func TestTerminalOldNodeAndBadOptionsBeforeCreation(t *testing.T) {
	m := terminalTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		var p terminal.Request
		if r.URL.Path != terminal.Endpoint || json.NewDecoder(r.Body).Decode(&p) != nil || p.Action != "check" {
			t.Error("worker creation attempted before feature check")
		}
		http.NotFound(w, r)
	})
	for _, opts := range []RunOptions{
		{Terminal: &terminal.TerminalOptions{Cols: 90}},
		{Terminal: &terminal.TerminalOptions{}, Runtime: RuntimeRunc},
		{Terminal: &terminal.TerminalOptions{}, authenticationSession: true},
		{Terminal: &terminal.TerminalOptions{}, ExecCmd: "echo hello"},
	} {
		if _, err := m.RunContext(t.Context(), opts); !errors.Is(err, terminal.Invalid) {
			t.Fatal("accepted unsupported options", err)
		}
	}
	if _, err := m.RunContext(t.Context(), RunOptions{Terminal: &terminal.TerminalOptions{}}); !errors.Is(err, terminal.Unsupported) {
		t.Fatal("old node fallback", err)
	}
}
