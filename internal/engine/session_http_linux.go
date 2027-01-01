//go:build linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	tasktype "github.com/containerd/containerd/api/types/task"
	cd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/errdefs"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/pacificbelt30/codex-dock/internal/vterm"
)

// The owner keeps the attach response open. Operations such as input and
// long polling use separate, bounded requests, scoped by a random lease.
// Socket loss releases control even when the client cannot send detach.
func (b *Backend) terminalHTTP(w http.ResponseWriter, r *http.Request, ctx context.Context) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req terminal.Request
	if strictjson.Decode(r.Body, 128<<10, &req) != nil {
		reply(w, terminal.Response{Error: terminal.Invalid})
		return
	}
	resp, lease, err := b.terminalCall(ctx, req)
	if err != nil {
		var code terminal.Code
		switch {
		case errors.As(err, &code):
		case errdefs.IsNotFound(err):
			code = terminal.Missing
		default:
			code = terminal.Unknown
		}
		reply(w, terminal.Response{Error: code})
		return
	}
	if lease == nil {
		reply(w, resp)
		return
	}
	defer lease.Detach()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if json.NewEncoder(w).Encode(resp) != nil || rc.Flush() != nil {
		return
	}
	_ = rc.SetWriteDeadline(time.Time{})
	// Do not retain a snapshot in a long-lived streaming handler.
	select {
	case <-ctx.Done():
	case <-lease.Done():
	}
}

// Terminal requests use full worker IDs. In particular a single keypress
// must not enumerate every container or resolve names to a new generation.
func (b *Backend) loadTerminalWorker(ctx context.Context, id string) (*record, cd.Container, error) {
	c, err := b.client.LoadContainer(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	labels, err := c.Labels(ctx)
	if err != nil {
		return nil, nil, err
	}
	if labels[owned] != "true" || c.ID() != id {
		return nil, nil, terminal.Denied
	}
	return b.loadOwned(ctx, c)
}

func (b *Backend) terminalCall(ctx context.Context, req terminal.Request) (resp terminal.Response, lease *vterm.Lease, err error) {
	if req.Action == "check" {
		return
	}
	if !hexID.MatchString(req.Ref.WorkerID) || req.Action != "list" && !hexID.MatchString(req.Ref.SessionID) {
		return resp, nil, terminal.Invalid
	}
	switch req.Action {
	case "snapshot", "read", "input", "resize", "detach":
		return b.leaseCall(ctx, req)
	case "shell":
		req.Shell, err = req.Shell.Normalize()
		if err != nil {
			return resp, nil, err
		}
		key := shellHash([]string{req.Ref.WorkerID, req.Ref.SessionID, req.Shell.ShellRequestID})
		fingerprint := shellHash(req.Shell)
		if previous, loaded := b.pendingShells.LoadOrStore(key, fingerprint); loaded {
			if previous != fingerprint {
				return resp, nil, terminal.Conflict
			}
			return resp, nil, terminal.Pending
		}
		defer b.pendingShells.Delete(key)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return resp, nil, terminal.Missing
	}
	r, c, err := b.loadTerminalWorker(ctx, req.Ref.WorkerID)
	if err != nil {
		return resp, nil, err
	}
	if r.ID != req.Ref.WorkerID || r.Config.Labels["codex-dock.managed"] != "true" || r.Config.Labels["codex-dock.authentication-session"] != "" {
		return resp, nil, terminal.Denied
	}
	if req.Action == "list" {
		for _, rec := range r.Terminals {
			resp.Sessions = append(resp.Sessions, b.terminalInfo(rec))
		}
		return resp, nil, nil
	}
	item := r.terminal(req.Ref.SessionID)
	if item == nil {
		return resp, nil, terminal.Missing
	}
	if req.Action == "get" {
		resp.Session = b.terminalInfo(*item)
		return resp, nil, nil
	}
	if executionAllowed(r) != nil {
		return resp, nil, terminal.Denied
	}
	if size, check := terminalSize(r); check != nil || !size.Valid() {
		return resp, nil, terminal.Denied
	}
	p := b.terminals[req.Ref.SessionID]
	switch req.Action {
	case "activate":
		err = b.activateTerminal(r, item)
	case "shell":
		resp.Session, err = b.createShell(ctx, r, c, item, req.Shell)
	case "terminate":
		if item.Info.Kind != "shell" {
			return resp, nil, terminal.Invalid
		}
		if item.Info.State == "exited" {
			resp.Session = item.Info
			return resp, nil, nil
		}
		if p == nil || p.Info().State != "running" {
			return resp, nil, terminal.Pending
		}
		b.mu.Unlock()
		err = b.terminateShell(ctx, p)
		b.mu.Lock()
		if err != nil {
			return resp, nil, err
		}
		if b.terminals[req.Ref.SessionID] != p {
			return resp, nil, terminal.Missing
		}
		resp.Session = p.Info()
		if resp.Session.State != "exited" {
			return resp, nil, terminal.Unknown
		}
	case "attach":
		if item.Info.State == "exited" {
			return resp, nil, terminal.Missing
		}
		if p == nil || p.Info().Ref() != req.Ref {
			return resp, nil, terminal.Pending
		}
		if err = ctx.Err(); err != nil {
			return resp, nil, err
		}
		status, checkErr := b.terminalStatus(ctx, item)
		if checkErr != nil {
			return resp, nil, checkErr
		}
		if status.Status != tasktype.Status_RUNNING {
			return resp, nil, terminal.Pending
		}
		lease, resp.Screen, err = p.Attach(req.Mode)
		if err == nil {
			resp.Lease = lease.ID()
		}
	default:
		err = terminal.Invalid
	}
	return
}

func (b *Backend) leaseCall(ctx context.Context, req terminal.Request) (resp terminal.Response, _ *vterm.Lease, err error) {
	b.mu.Lock()
	p := b.terminals[req.Ref.SessionID]
	var l *vterm.Lease
	if p != nil && p.Info().Ref() == req.Ref && !b.closed {
		l = p.Lease(req.Lease)
	}
	b.mu.Unlock()
	if l == nil {
		if req.Action == "detach" {
			return resp, nil, nil
		}
		return resp, nil, terminal.Missing
	}
	switch req.Action {
	case "snapshot":
		resp.Screen, err = l.Snapshot()
	case "read":
		resp.Frame, err = l.ReadFrame(ctx, req.After, req.Wait)
	case "input":
		resp.Written, err = l.WriteInput(ctx, req.Seq, req.Input)
	case "resize":
		err = l.Resize(ctx, req.Size)
		resp.Size = req.Size
	case "detach":
		l.Detach()
	}
	if err == nil && (req.Action == "resize" || req.Action == "input") {
		// A response lost after delivery must not invite a retry. Persist
		// activity and geometry only for this generation, even on disconnect.
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.terminals[req.Ref.SessionID] != p || b.closed {
			return resp, nil, terminal.Unknown
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		r, _, loadErr := b.loadTerminalWorker(saveCtx, req.Ref.WorkerID)
		if loadErr != nil {
			return resp, nil, terminal.Unknown
		}
		item := r.terminal(req.Ref.SessionID)
		if item == nil {
			return resp, nil, terminal.Unknown
		}
		if req.Action == "input" {
			r.LastActivity = time.Now().UTC()
		} else {
			info := p.Info()
			item.Info.Cols, item.Info.Rows = info.Cols, info.Rows
		}
		if b.save(r) != nil {
			return resp, nil, terminal.Unknown
		}
	}
	return resp, nil, err
}
