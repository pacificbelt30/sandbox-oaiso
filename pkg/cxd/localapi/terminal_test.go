package localapi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/pacificbelt30/codex-dock/internal/vterm"
	"github.com/pacificbelt30/codex-dock/pkg/cxd"
)

// Use the same VT and lease implementation as the node for the SDK fixture.
// The guest is a byte echo device, with no real VM or host access.
type echoDevice struct{ session *vterm.Session }

func (d *echoDevice) Input(_ context.Context, p []byte) error {
	if string(p) == "lost-input" {
		return errors.New(fixtureSecret)
	}
	_, err := d.session.Write(p)
	return err
}
func (*echoDevice) Resize(context.Context, terminal.Size) error { return nil }

type fixtureTerminals struct {
	mu       sync.Mutex
	sessions []*vterm.Session
	requests map[string]cxd.ShellSessionRequest
}

func (f *fixtureTerminals) add(info cxd.SessionInfo) *vterm.Session {
	d := new(echoDevice)
	d.session = vterm.New(info, d, true)
	f.sessions = append(f.sessions, d.session)
	return d.session
}

func (f *fixtureTerminals) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		s.Close()
	}
}
func (f *fixtureTerminals) ListSessions(_ context.Context, w string) ([]cxd.SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sessions) == 0 {
		f.add(cxd.SessionInfo{WorkerID: w, SessionID: "primary", Kind: "primary", State: "running", Cols: 80, Rows: 24})
		f.requests = map[string]cxd.ShellSessionRequest{}
	}
	infos := []cxd.SessionInfo{}
	for _, s := range f.sessions {
		if s.Info().WorkerID == w {
			infos = append(infos, s.Info())
		}
	}
	return infos, nil
}
func (f *fixtureTerminals) find(ref cxd.SessionRef) (*vterm.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		if s.Info().Ref() == ref {
			return s, nil
		}
	}
	return nil, cxd.ErrNotFound
}
func (f *fixtureTerminals) GetSession(_ context.Context, ref cxd.SessionRef) (cxd.SessionInfo, error) {
	s, err := f.find(ref)
	if err != nil {
		return cxd.SessionInfo{}, err
	}
	return s.Info(), nil
}
func (f *fixtureTerminals) CreateShellSession(_ context.Context, parent cxd.SessionRef, r cxd.ShellSessionRequest) (cxd.SessionInfo, error) {
	if parent.SessionID != "primary" {
		return cxd.SessionInfo{}, cxd.ErrInvalidArgument
	}
	if _, err := f.find(parent); err != nil {
		return cxd.SessionInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prior, ok := f.requests[r.ShellRequestID]; ok {
		if prior != r {
			return cxd.SessionInfo{}, cxd.ErrConflict
		}
		for _, s := range f.sessions {
			if s.Info().SessionID == r.ShellRequestID {
				return s.Info(), nil
			}
		}
	}
	f.requests[r.ShellRequestID] = r
	s := f.add(cxd.SessionInfo{WorkerID: parent.WorkerID, Kind: "shell", ParentSessionID: parent.SessionID, SessionID: r.ShellRequestID, State: "running", Cols: r.Cols, Rows: r.Rows})
	return s.Info(), nil
}
func (f *fixtureTerminals) TerminateSession(_ context.Context, ref cxd.SessionRef) (cxd.SessionInfo, error) {
	s, err := f.find(ref)
	if err != nil {
		return cxd.SessionInfo{}, err
	}
	if s.Info().Kind != "shell" {
		return cxd.SessionInfo{}, cxd.ErrInvalidArgument
	}
	code := 0
	s.End(&code)
	return s.Info(), nil
}

func (f *fixtureTerminals) Attach(ctx context.Context, ref cxd.SessionRef, opts cxd.AttachOptions) (TerminalHandle, cxd.Screen, error) {
	if ref.SessionID == "block" {
		<-ctx.Done()
		return nil, cxd.Screen{}, ctx.Err()
	}
	s, err := f.find(ref)
	if err != nil {
		return nil, cxd.Screen{}, err
	}
	l, screen, err := s.Attach(opts.Mode)
	if err != nil {
		return nil, cxd.Screen{}, err
	}
	return echoHandle{l}, screen, nil
}

type echoHandle struct{ *vterm.Lease }

func (h echoHandle) Close() error                                 { h.Lease.Detach(); return nil }
func (h echoHandle) Detach(context.Context) error                 { return h.Close() }
func (h echoHandle) Snapshot(context.Context) (cxd.Screen, error) { return h.Lease.Snapshot() }
func (h echoHandle) WriteInput(ctx context.Context, seq uint64, p []byte) (cxd.WriteResult, error) {
	w, err := h.Lease.WriteInput(ctx, seq, p)
	if err == terminal.Unknown {
		return w, cxd.ErrOutcomeUnknown
	}
	return w, err
}
func (h echoHandle) Resize(ctx context.Context, size cxd.Size) (cxd.Size, error) {
	return size, h.Lease.Resize(ctx, size)
}

func terminalRPC(t *testing.T, h *harness, method string, params any) Response {
	t.Helper()
	h.send(t, method, params)
	r := h.read(t)
	if r.Error != nil {
		t.Fatalf("%s: %+v", method, r.Error)
	}
	return r
}

func TestTerminalPipeOwnershipAndDetachByCallID(t *testing.T) {
	h := openHarness(t, newFake())
	terminalRPC(t, h, "list_sessions", WorkerParams{"w"})
	a := terminalRPC(t, h, "attach", AttachParams{"w", "primary", cxd.Control})
	id := a.Result.(map[string]any)["attachment_id"].(string)
	other := openHarness(t, newFake())
	other.send(t, "snapshot", AttachmentParams{id})
	if r := other.read(t); r.Error == nil || r.Error.Code != "not_found" {
		t.Fatal(r)
	}
	blocked := h.send(t, "attach", AttachParams{"w", "block", cxd.Control})
	h.send(t, "detach", DetachParams{AttachCallID: blocked})
	for range 2 {
		r := h.read(t)
		if r.ID == blocked && (r.Error == nil || r.Error.Code != "canceled") || r.ID != blocked && r.Error != nil {
			t.Fatal(r)
		}
	}
	terminalRPC(t, h, "snapshot", AttachmentParams{id})
	terminalRPC(t, h, "detach", DetachParams{AttachCallID: a.ID})
	next := terminalRPC(t, h, "attach", AttachParams{"w", "primary", cxd.Control})
	terminalRPC(t, h, "detach", DetachParams{AttachCallID: a.ID})
	h.send(t, "write_input", WriteInputParams{id, 1, []byte("stale")})
	if r := h.read(t); r.Error == nil {
		t.Fatal(r)
	}
	terminalRPC(t, h, "snapshot", AttachmentParams{next.Result.(map[string]any)["attachment_id"].(string)})
	for _, p := range []DetachParams{{}, {AttachmentID: id, AttachCallID: a.ID}, {AttachCallID: h.next + 100}} {
		h.send(t, "detach", p)
		if r := h.read(t); r.Error == nil || r.Error.Code != "invalid_argument" {
			t.Fatal(r)
		}
	}
}

func TestTerminalWireValidationBeforeMutation(t *testing.T) {
	h := openHarness(t, newFake())
	terminalRPC(t, h, "list_sessions", WorkerParams{"w"})
	a := terminalRPC(t, h, "attach", AttachParams{"w", "primary", cxd.Control})
	id := a.Result.(map[string]any)["attachment_id"].(string)
	invalid := func(method string, params any) {
		t.Helper()
		h.send(t, method, params)
		if r := h.read(t); r.Error == nil || r.Error.Code != "invalid_argument" || r.Error.Reconcile {
			t.Fatal(r)
		}
	}
	for _, data := range []any{nil, "", []int{1}, "abc", "Zh==", "Zg==\n", make([]byte, terminal.MaxInput+1)} {
		invalid("write_input", map[string]any{"attachment_id": id, "seq": 1, "data": data})
	}
	invalid("detach", map[string]any{"attachment_id": "", "attach_call_id": a.ID})
	invalid("detach", map[string]any{"attachment_id": id, "attach_call_id": 0})
	terminalRPC(t, h, "write_input", WriteInputParams{id, 1, []byte("ok")})
	obs := terminalRPC(t, h, "attach", AttachParams{"w", "primary", cxd.Observe})
	h.send(t, "write_input", WriteInputParams{obs.Result.(map[string]any)["attachment_id"].(string), 1, []byte("no")})
	if r := h.read(t); r.Error == nil || r.Error.Code != "permission_denied" || r.Error.Reconcile {
		t.Fatal(r)
	}
	if !needsReconciliation("write_input", errors.Join(cxd.ErrOutcomeUnknown, cxd.ErrNotFound)) {
		t.Fatal("lost outcome hidden by not_found")
	}
}

func TestWaitingFramesReserveControlCapacity(t *testing.T) {
	h := openHarness(t, newFake())
	terminalRPC(t, h, "list_sessions", WorkerParams{"w"})
	handles := make([]ReadFrameParams, MaxWaitingFrames+1)
	for i := range handles {
		sid := fmt.Sprint("shell", i)
		terminalRPC(t, h, "create_shell_session", CreateShellParams{WorkerID: "w", ParentSessionID: "primary", ShellRequestID: sid})
		result := terminalRPC(t, h, "attach", AttachParams{"w", sid, cxd.Control}).Result.(map[string]any)
		handles[i] = ReadFrameParams{result["attachment_id"].(string), result["screen"].(map[string]any)["cursor"].(string), 1000}
	}
	for _, p := range handles {
		h.send(t, "read_frame", p)
	}
	if r := h.read(t); r.Error == nil || r.Error.Code != "busy" {
		t.Fatal(r)
	}
	terminalRPC(t, h, "write_input", WriteInputParams{handles[0].AttachmentID, 1, []byte("x")})
}

func TestTerminalHandleCleanupOnEOF(t *testing.T) {
	b := newFake()
	h := openHarness(t, b)
	terminalRPC(t, h, "list_sessions", WorkerParams{"w"})
	terminalRPC(t, h, "attach", AttachParams{"w", "primary", cxd.Control})
	_ = h.c.Close()
	until := time.Now().Add(time.Second)
	for {
		s, _ := b.ListSessions(t.Context(), "w")
		if !s[0].HasController {
			break
		}
		if time.Now().After(until) {
			t.Fatal("controller survived EOF")
		}
		time.Sleep(time.Millisecond)
	}
}
