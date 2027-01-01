package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

// Terminal requests always use the configured local node client. The one
// open response per attachment is also its liveness signal to the node.
func (m *Manager) terminalRequest(ctx context.Context, r terminal.Request) (out terminal.Response, owner io.ReadCloser, err error) {
	data, err := json.Marshal(r)
	if err != nil {
		return out, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+terminal.Endpoint, bytes.NewReader(data))
	if err != nil {
		return out, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.cli.HTTPClient().Do(req)
	if err != nil {
		return out, nil, terminalTransportError(r.Action, err)
	}
	defer func() {
		if owner == nil {
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return out, nil, fmt.Errorf("%w: node requires %s", terminal.Unsupported, terminal.Feature)
	}
	if resp.StatusCode != http.StatusOK {
		return out, nil, terminalTransportError(r.Action, fmt.Errorf("terminal request failed (HTTP %d)", resp.StatusCode))
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return out, nil, terminalTransportError(r.Action, err)
	}
	if out.Error != "" {
		return out, nil, out.Error
	}
	if r.Action == "attach" {
		if out.Lease == "" || out.Screen.Cursor == "" {
			return out, nil, terminal.Unknown
		}
		owner = resp.Body
	}
	return out, owner, nil
}

func terminalTransportError(action string, err error) error {
	switch action {
	case "input", "resize", "shell", "terminate", "activate", "detach":
		return errors.Join(terminal.Unknown, err)
	}
	return err
}

func (m *Manager) terminalCall(ctx context.Context, r terminal.Request) (terminal.Response, error) {
	resp, _, err := m.terminalRequest(ctx, r)
	return resp, err
}

func (m *Manager) checkTerminal(ctx context.Context) error {
	_, err := m.terminalCall(ctx, terminal.Request{Action: "check"})
	return err
}

func (m *Manager) pendingTerminal(ctx context.Context, worker string) (terminal.SessionRef, error) {
	sessions, err := m.ListSessions(ctx, worker)
	if err != nil {
		return terminal.SessionRef{}, err
	}
	if len(sessions) != 1 || sessions[0].Kind != "primary" || sessions[0].State != "starting" {
		return terminal.SessionRef{}, fmt.Errorf("missing starting primary terminal")
	}
	return sessions[0].Ref(), nil
}

func (m *Manager) activateTerminal(ctx context.Context, ref terminal.SessionRef) error {
	_, err := m.terminalCall(ctx, terminal.Request{Action: "activate", Ref: ref})
	return err
}

func (m *Manager) ListSessions(ctx context.Context, workerID string) ([]terminal.SessionInfo, error) {
	r, err := m.terminalCall(ctx, terminal.Request{Action: "list", Ref: terminal.SessionRef{WorkerID: workerID}})
	if r.Sessions == nil && err == nil {
		r.Sessions = []terminal.SessionInfo{}
	}
	return r.Sessions, err
}

func (m *Manager) GetSession(ctx context.Context, ref terminal.SessionRef) (terminal.SessionInfo, error) {
	r, err := m.terminalCall(ctx, terminal.Request{Action: "get", Ref: ref})
	return r.Session, err
}

func (m *Manager) CreateShellSession(ctx context.Context, parent terminal.SessionRef, req terminal.ShellSessionRequest) (terminal.SessionInfo, error) {
	req, err := req.Normalize()
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	info, err := m.GetSession(ctx, parent)
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	if info.Kind != "primary" {
		return terminal.SessionInfo{}, terminal.Invalid
	}
	if info.State != "running" && info.State != "exited" {
		return terminal.SessionInfo{}, terminal.Pending
	}
	if info.State == "running" {
		worker, err := m.verifyExecWorker(ctx, parent.WorkerID)
		if err != nil {
			return terminal.SessionInfo{}, err
		}
		if worker != parent.WorkerID {
			return terminal.SessionInfo{}, terminal.Missing
		}
	}
	// An exited primary may still have a retained result for this request.
	// The node requires a running primary for any new process.
	out, err := m.terminalCall(ctx, terminal.Request{Action: "shell", Ref: parent, Shell: req})
	return out.Session, err
}

func (m *Manager) TerminateSession(ctx context.Context, ref terminal.SessionRef) (terminal.SessionInfo, error) {
	info, err := m.GetSession(ctx, ref)
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	if info.Kind != "shell" {
		return terminal.SessionInfo{}, terminal.Invalid
	}
	if info.State == "exited" {
		return info, nil
	}
	if info.State != "running" {
		return terminal.SessionInfo{}, terminal.Pending
	}
	worker, err := m.verifyExecWorker(ctx, ref.WorkerID)
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	if worker != ref.WorkerID {
		return terminal.SessionInfo{}, terminal.Missing
	}
	out, err := m.terminalCall(ctx, terminal.Request{Action: "terminate", Ref: ref})
	return out.Session, err
}

type Attachment struct {
	done    chan struct{}
	manager *Manager
	ref     terminal.SessionRef
	lease   string
	body    io.ReadCloser
	cancel  context.CancelFunc
	closed  atomic.Bool
	writing atomic.Bool
	once    sync.Once
	err     error
}

func (m *Manager) Attach(ctx context.Context, ref terminal.SessionRef, opts terminal.AttachOptions) (*Attachment, terminal.Screen, error) {
	var zero terminal.Screen
	if opts.Mode != terminal.Control && opts.Mode != terminal.Observe {
		return nil, zero, terminal.Invalid
	}
	if err := ctx.Err(); err != nil {
		return nil, zero, err
	}
	owner, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	out, body, err := m.terminalRequest(owner, terminal.Request{Action: "attach", Ref: ref, Mode: opts.Mode})
	if !stop() || ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		if body != nil {
			_ = body.Close()
		}
		return nil, zero, err
	}
	a := &Attachment{manager: m, ref: ref, lease: out.Lease, body: body, cancel: cancel, done: make(chan struct{})}
	m.attachMu.Lock()
	if m.terminalsClosed {
		m.attachMu.Unlock()
		_ = a.Close()
		return nil, zero, terminal.Missing
	}
	if m.terminals == nil {
		m.terminals = make(map[*Attachment]struct{})
	}
	m.terminals[a] = struct{}{}
	m.attachMu.Unlock()
	// Release local resources after a remote stop, node restart or exit
	// even when the caller has no outstanding ReadFrame.
	go func() {
		_, _ = io.Copy(io.Discard, body)
		a.release()
	}()
	return a, out.Screen, nil
}

func (m *Manager) closeTerminals() error {
	m.attachMu.Lock()
	m.terminalsClosed = true
	attached := make([]*Attachment, 0, len(m.terminals))
	for a := range m.terminals {
		attached = append(attached, a)
	}
	m.attachMu.Unlock()
	var err error
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, a := range attached {
		err = errors.Join(err, a.Detach(ctx))
	}
	return err
}

func (a *Attachment) release() {
	if a.closed.Swap(true) {
		return
	}
	close(a.done)
	a.cancel()
	_ = a.body.Close()
	a.manager.attachMu.Lock()
	delete(a.manager.terminals, a)
	a.manager.attachMu.Unlock()
}

func (a *Attachment) Done() <-chan struct{} { return a.done }

func (a *Attachment) call(ctx context.Context, r terminal.Request) (terminal.Response, error) {
	if a.closed.Load() {
		return terminal.Response{}, terminal.Missing
	}
	r.Ref, r.Lease = a.ref, a.lease
	return a.manager.terminalCall(ctx, r)
}

func (a *Attachment) Snapshot(ctx context.Context) (terminal.Screen, error) {
	r, err := a.call(ctx, terminal.Request{Action: "snapshot"})
	return r.Screen, err
}

func (a *Attachment) ReadFrame(ctx context.Context, after string, wait time.Duration) (terminal.Frame, error) {
	if len(after) == 0 || len(after) > 80 || wait < 0 || wait > terminal.MaxWait {
		return terminal.Frame{}, terminal.Invalid
	}
	r, err := a.call(ctx, terminal.Request{Action: "read", After: after, Wait: wait})
	return r.Frame, err
}

func (a *Attachment) WriteInput(ctx context.Context, seq uint64, data []byte) (terminal.WriteResult, error) {
	if seq == 0 || len(data) == 0 || len(data) > terminal.MaxInput || !a.writing.CompareAndSwap(false, true) {
		return terminal.WriteResult{}, terminal.Invalid
	}
	defer a.writing.Store(false)
	r, err := a.call(ctx, terminal.Request{Action: "input", Seq: seq, Input: data})
	return r.Written, err
}

func (a *Attachment) Resize(ctx context.Context, size terminal.Size) (terminal.Size, error) {
	if !size.Valid() {
		return terminal.Size{}, terminal.Invalid
	}
	r, err := a.call(ctx, terminal.Request{Action: "resize", Size: size})
	return r.Size, err
}

func (a *Attachment) Detach(ctx context.Context) error {
	a.once.Do(func() {
		if !a.closed.Load() {
			_, a.err = a.manager.terminalCall(ctx, terminal.Request{Action: "detach", Ref: a.ref, Lease: a.lease})
		}
		a.release()
	})
	return a.err
}

func (a *Attachment) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.Detach(ctx)
}

// FinishForegroundTerminal checks the generation while holding the same lock
// as Start. A delayed exit frame must never revoke a restarted worker's token
// or leave a cleanup intent for the new generation.
func (m *Manager) FinishForegroundTerminal(parent context.Context, ref terminal.SessionRef, keep bool) error {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	unlock, err := m.lockCleanup(ctx, ref.WorkerID)
	if err != nil {
		return err
	}
	defer unlock()
	info, err := m.GetSession(ctx, ref)
	if err != nil {
		return err
	}
	if info.Kind != "primary" || info.State != "exited" || info.Ref() != ref {
		return terminal.Invalid
	}
	v, err := m.cli.ContainerInspect(ctx, ref.WorkerID)
	if err != nil {
		return err
	}
	if v.ContainerJSONBase == nil || v.ID != ref.WorkerID || v.State == nil || v.State.Running {
		return terminal.Pending
	}
	if keep {
		return m.revokeWorkerTokenChecked(v)
	}
	record, err := m.cleanupForWorker(v, false)
	if err != nil {
		return err
	}
	if err = m.removeLocked(ctx, record); err != nil {
		return errors.Join(err, m.revokeWorkerTokenChecked(v))
	}
	return nil
}
