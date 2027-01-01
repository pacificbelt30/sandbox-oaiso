package localapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/pacificbelt30/codex-dock/pkg/cxd"
)

const MaxWaitingFrames = 8

// TerminalBackend is an additive extension. Backends without this capability
// continue to serve all original operations.
type TerminalBackend interface {
	ListSessions(context.Context, string) ([]cxd.SessionInfo, error)
	GetSession(context.Context, cxd.SessionRef) (cxd.SessionInfo, error)
	CreateShellSession(context.Context, cxd.SessionRef, cxd.ShellSessionRequest) (cxd.SessionInfo, error)
	TerminateSession(context.Context, cxd.SessionRef) (cxd.SessionInfo, error)
	Attach(context.Context, cxd.SessionRef, cxd.AttachOptions) (TerminalHandle, cxd.Screen, error)
}

type clientTerminals struct{ *cxd.Client }

func (c clientTerminals) Attach(ctx context.Context, ref cxd.SessionRef, opts cxd.AttachOptions) (TerminalHandle, cxd.Screen, error) {
	return c.Client.Attach(ctx, ref, opts)
}

type CreateShellParams struct {
	WorkerID        string `json:"worker_id"`
	ParentSessionID string `json:"parent_session_id"`
	ShellRequestID  string `json:"shell_request_id"`
	Shell           string `json:"shell,omitempty"`
	WorkingDir      string `json:"working_dir,omitempty"`
	Cols            uint16 `json:"cols,omitempty"`
	Rows            uint16 `json:"rows,omitempty"`
}

type AttachParams struct {
	WorkerID  string         `json:"worker_id"`
	SessionID string         `json:"session_id"`
	Mode      cxd.AttachMode `json:"mode"`
}

type AttachResult struct {
	AttachmentID string     `json:"attachment_id"`
	Screen       cxd.Screen `json:"screen"`
}

type AttachmentParams struct {
	AttachmentID string `json:"attachment_id"`
}

type ReadFrameParams struct {
	AttachmentID string `json:"attachment_id"`
	After        string `json:"after"`
	WaitMS       int    `json:"wait_ms,omitempty"`
}

type WriteInputParams struct {
	AttachmentID string     `json:"attachment_id"`
	Seq          uint64     `json:"seq"`
	Data         inputBytes `json:"data"`
}

// encoding/json also accepts number arrays for []byte. Require exactly the
// SDK wire encoding before looking up a handle or consuming a sequence.
type inputBytes []byte

func (data *inputBytes) UnmarshalJSON(raw []byte) error {
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil || encoded == "" || len(encoded) > base64.StdEncoding.EncodedLen(terminal.MaxInput) || strings.ContainsAny(encoded, "\r\n") {
		return errInvalid
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(decoded) > terminal.MaxInput {
		return errInvalid
	}
	*data = decoded
	return nil
}

type ResizeParams struct {
	AttachmentID string `json:"attachment_id"`
	Cols         uint16 `json:"cols"`
	Rows         uint16 `json:"rows"`
}

type DetachParams struct {
	AttachmentID string `json:"attachment_id,omitempty"`
	AttachCallID uint64 `json:"attach_call_id,omitempty"`
}

type TerminalHandle interface {
	Close() error
	Snapshot(context.Context) (cxd.Screen, error)
	ReadFrame(context.Context, string, time.Duration) (cxd.Frame, error)
	WriteInput(context.Context, uint64, []byte) (cxd.WriteResult, error)
	Resize(context.Context, cxd.Size) (cxd.Size, error)
	Detach(context.Context) error
	Done() <-chan struct{}
}

type attachCall struct {
	cancel context.CancelFunc
	ready  chan struct{}
	handle TerminalHandle
	id     string
}

// One registry per pipe. IDs are local capabilities unrelated to the node's
// private lease. Registration happens on the scanner, before dispatch, so a
// later detach cannot miss an earlier attach that is still queued.
type terminalRegistry struct {
	mu      sync.Mutex
	calls   map[uint64]*attachCall
	handles map[string]*attachCall
}

func (t *terminalRegistry) begin(id uint64, cancel context.CancelFunc) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = make(map[uint64]*attachCall)
		t.handles = make(map[string]*attachCall)
	}
	t.calls[id] = &attachCall{cancel: cancel, ready: make(chan struct{})}
}

func (t *terminalRegistry) finish(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	call := t.calls[id]
	close(call.ready)
	if call.handle == nil {
		delete(t.calls, id)
		return
	}
	go func() {
		<-call.handle.Done()
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.calls, id)
		delete(t.handles, call.id)
	}()
}

func (t *terminalRegistry) bind(id uint64, a TerminalHandle) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	call := t.calls[id]
	call.id, call.handle = rand.Text(), a
	t.handles[call.id] = call
	return call.id
}

func (t *terminalRegistry) detach(ctx context.Context, p DetachParams) error {
	t.mu.Lock()
	call := t.handles[p.AttachmentID]
	if p.AttachCallID != 0 {
		call = t.calls[p.AttachCallID]
	}
	t.mu.Unlock()
	if call == nil {
		return nil
	}
	call.cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-call.ready:
	}
	if call.handle == nil {
		return nil
	}
	return call.handle.Detach(ctx)
}

func (t *terminalRegistry) lookup(id string) (TerminalHandle, error) {
	if id == "" {
		return nil, errInvalid
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	call := t.handles[id]
	if call == nil {
		return nil, cxd.ErrNotFound
	}
	return call.handle, nil
}

func (s *server) terminalDispatch(ctx context.Context, backend Backend, r Request) (any, error) {
	b, ok := backend.(TerminalBackend)
	if c, isClient := backend.(*cxd.Client); isClient {
		b, ok = clientTerminals{c}, true
	}
	if !ok || !slices.Contains(backend.Capabilities().Features, cxd.TerminalFeature) {
		return nil, cxd.ErrVersionMismatch
	}
	switch r.Method {
	case "list_sessions":
		var p WorkerParams
		if decode(r.Params, &p) != nil || p.WorkerID == "" {
			return nil, errInvalid
		}
		items, err := b.ListSessions(ctx, p.WorkerID)
		if items == nil && err == nil {
			items = []cxd.SessionInfo{}
		}
		return items, err
	case "get_session", "terminate_session":
		var p cxd.SessionRef
		if decode(r.Params, &p) != nil || p.WorkerID == "" || p.SessionID == "" {
			return nil, errInvalid
		}
		if r.Method == "get_session" {
			return b.GetSession(ctx, p)
		}
		return b.TerminateSession(ctx, p)
	case "create_shell_session":
		var p CreateShellParams
		if decode(r.Params, &p) != nil || p.WorkerID == "" || p.ParentSessionID == "" {
			return nil, errInvalid
		}
		req, err := (cxd.ShellSessionRequest{ShellRequestID: p.ShellRequestID, Shell: p.Shell, WorkingDir: p.WorkingDir, Cols: p.Cols, Rows: p.Rows}).Normalize()
		if err != nil {
			return nil, errInvalid
		}
		return b.CreateShellSession(ctx, cxd.SessionRef{WorkerID: p.WorkerID, SessionID: p.ParentSessionID}, req)
	case "attach":
		var p AttachParams
		if decode(r.Params, &p) != nil || p.WorkerID == "" || p.SessionID == "" || p.Mode != cxd.Control && p.Mode != cxd.Observe {
			return nil, errInvalid
		}
		a, screen, err := b.Attach(ctx, cxd.SessionRef{WorkerID: p.WorkerID, SessionID: p.SessionID}, cxd.AttachOptions{Mode: p.Mode})
		if err != nil {
			return nil, err
		}
		if err = ctx.Err(); err != nil {
			_ = a.Close()
			return nil, err
		}
		return AttachResult{AttachmentID: s.terminals.bind(r.ID, a), Screen: screen}, nil
	case "detach":
		var p DetachParams
		var fields map[string]json.RawMessage
		if decode(r.Params, &p) != nil || json.Unmarshal(r.Params, &fields) != nil || len(fields) != 1 ||
			(p.AttachCallID == 0 && p.AttachmentID == "") || p.AttachCallID >= r.ID {
			return nil, errInvalid
		}
		return success(s.terminals.detach(ctx, p))
	case "snapshot":
		var p AttachmentParams
		if decode(r.Params, &p) != nil {
			return nil, errInvalid
		}
		a, err := s.terminals.lookup(p.AttachmentID)
		if err != nil {
			return nil, err
		}
		return a.Snapshot(ctx)
	case "read_frame":
		var p ReadFrameParams
		if decode(r.Params, &p) != nil || p.After == "" || p.WaitMS < 0 || p.WaitMS > 1000 {
			return nil, errInvalid
		}
		a, err := s.terminals.lookup(p.AttachmentID)
		if err != nil {
			return nil, err
		}
		if p.WaitMS > 0 {
			s.mu.Lock()
			if s.waitingFrames >= MaxWaitingFrames {
				s.mu.Unlock()
				return nil, errBusy
			}
			s.waitingFrames++
			s.mu.Unlock()
			defer func() { s.mu.Lock(); s.waitingFrames--; s.mu.Unlock() }()
		}
		return a.ReadFrame(ctx, p.After, time.Duration(p.WaitMS)*time.Millisecond)
	case "write_input":
		var p WriteInputParams
		if decode(r.Params, &p) != nil || p.Seq == 0 || p.Seq > 1<<53-1 || len(p.Data) == 0 {
			return nil, errInvalid
		}
		a, err := s.terminals.lookup(p.AttachmentID)
		if err != nil {
			return nil, err
		}
		return a.WriteInput(ctx, p.Seq, p.Data)
	case "resize":
		var p ResizeParams
		if decode(r.Params, &p) != nil || !(cxd.Size{Cols: p.Cols, Rows: p.Rows}).Valid() {
			return nil, errInvalid
		}
		a, err := s.terminals.lookup(p.AttachmentID)
		if err != nil {
			return nil, err
		}
		return a.Resize(ctx, cxd.Size{Cols: p.Cols, Rows: p.Rows})
	}
	return nil, errInvalid
}
