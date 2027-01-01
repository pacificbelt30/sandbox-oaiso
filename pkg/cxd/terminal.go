package cxd

import (
	"context"
	"slices"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

// TerminalOptions requests a reconnectable primary PTY. Zero dimensions
// select 80x24. A nil LaunchRequest.Terminal retains the legacy launch.
type TerminalOptions = terminal.TerminalOptions
type SessionRef = terminal.SessionRef
type SessionInfo = terminal.SessionInfo
type ShellSessionRequest = terminal.ShellSessionRequest
type Size = terminal.Size
type AttachMode = terminal.AttachMode
type AttachOptions = terminal.AttachOptions
type WriteResult = terminal.WriteResult
type Screen = terminal.Screen
type Frame = terminal.Frame
type Line = terminal.Line
type Run = terminal.Run
type Caret = terminal.Caret
type Modes = terminal.Modes

const (
	TerminalFeature = terminal.Feature
	Control         = terminal.Control
	Observe         = terminal.Observe
	AttrBold        = terminal.Bold
	AttrFaint       = terminal.Faint
	AttrItalic      = terminal.Italic
	AttrUnderline   = terminal.Underline
	AttrReverse     = terminal.Reverse
	AttrStrike      = terminal.Strike
)

func (c *Client) requireTerminals() error {
	if c.node == nil || !slices.Contains(c.Capabilities().Features, TerminalFeature) {
		return ErrVersionMismatch
	}
	return nil
}

func (c *Client) normalizeTerminal(req *LaunchRequest) error {
	if req.Terminal == nil {
		return nil
	}
	size, err := Size(*req.Terminal).Initial()
	if err != nil {
		return classify(err)
	}
	if req.Runtime != "" && req.Runtime != sandbox.RuntimeKata {
		return ErrInvalidArgument
	}
	req.Terminal = &TerminalOptions{Cols: size.Cols, Rows: size.Rows}
	return c.requireTerminals()
}

// ListSessions returns metadata for the current (or last) VM start. It does
// not create an exec or acquire input control. Use the full worker ID.
func (c *Client) ListSessions(ctx context.Context, workerID string) ([]SessionInfo, error) {
	if err := c.requireTerminals(); err != nil {
		return nil, err
	}
	sessions, err := c.manager.ListSessions(ctx, workerID)
	return sessions, classify(err)
}

func (c *Client) GetSession(ctx context.Context, ref SessionRef) (SessionInfo, error) {
	if err := c.requireTerminals(); err != nil {
		return SessionInfo{}, err
	}
	s, err := c.manager.GetSession(ctx, ref)
	return s, classify(err)
}

// CreateShellSession opens a separate PTY in the same VM. Reconcile a lost
// response with the same primary, ShellRequestID and options.
func (c *Client) CreateShellSession(ctx context.Context, parent SessionRef, req ShellSessionRequest) (SessionInfo, error) {
	if err := c.requireTerminals(); err != nil {
		return SessionInfo{}, err
	}
	s, err := c.manager.CreateShellSession(ctx, parent, req)
	return s, classify(err)
}

// TerminateSession stops only a related shell. Use Stop for the whole VM.
func (c *Client) TerminateSession(ctx context.Context, ref SessionRef) (SessionInfo, error) {
	if err := c.requireTerminals(); err != nil {
		return SessionInfo{}, err
	}
	s, err := c.manager.TerminateSession(ctx, ref)
	return s, classify(err)
}

// Attachment is one client's connection to an existing terminal. Its lifetime
// ends on Detach, Close, Client.Close, terminal exit or transport loss.
type Attachment struct{ handle *sandbox.Attachment }

// Done closes when the attachment is released. Transport loss alone does
// not establish that a process exited. Check ReadFrame or GetSession.
func (a *Attachment) Done() <-chan struct{} { return a.handle.Done() }

// Attach atomically acquires control or observation and returns the initial
// view. The context bounds this handshake only. Close never stops the guest.
func (c *Client) Attach(ctx context.Context, ref SessionRef, opts AttachOptions) (*Attachment, Screen, error) {
	if err := c.requireTerminals(); err != nil {
		return nil, Screen{}, err
	}
	a, screen, err := c.manager.Attach(ctx, ref, opts)
	if err != nil {
		return nil, Screen{}, classify(err)
	}
	return &Attachment{handle: a}, screen, nil
}

func (a *Attachment) Snapshot(ctx context.Context) (Screen, error) {
	screen, err := a.handle.Snapshot(ctx)
	return screen, classify(err)
}

// ReadFrame waits at most one second for the next patch, full replacement or
// exit. Pass the previous Screen.Cursor or Frame.Cursor unchanged.
func (a *Attachment) ReadFrame(ctx context.Context, after string, wait time.Duration) (Frame, error) {
	frame, err := a.handle.ReadFrame(ctx, after, wait)
	return frame, classify(err)
}

// WriteInput accepts 1..65536 bytes at a time. Serialize calls starting at
// seq=1. A lost response must be reconciled, never automatically replayed.
func (a *Attachment) WriteInput(ctx context.Context, seq uint64, data []byte) (WriteResult, error) {
	result, err := a.handle.WriteInput(ctx, seq, data)
	return result, classify(err)
}

func (a *Attachment) Resize(ctx context.Context, size Size) (Size, error) {
	actual, err := a.handle.Resize(ctx, size)
	return actual, classify(err)
}

func (a *Attachment) Detach(ctx context.Context) error { return classify(a.handle.Detach(ctx)) }
func (a *Attachment) Close() error                     { return classify(a.handle.Close()) }
