// Package terminal defines the shared terminal API and private node protocol.
// No client receives a PTY file descriptor or untrusted terminal escape stream.
package terminal

import (
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	Feature      = "terminal-sessions-v1"
	Label        = "codex-dock.terminal"
	Endpoint     = "/v1/terminal"
	MaxCols      = 320
	MaxRows      = 120
	MaxInput     = 64 << 10
	MaxObservers = 8
	MaxWait      = time.Second
)

type Code string

const (
	Invalid     Code = "invalid_argument"
	Missing     Code = "not_found"
	Denied      Code = "permission_denied"
	Conflict    Code = "conflict"
	Pending     Code = "in_progress"
	Busy        Code = "busy"
	Capacity    Code = "capacity"
	Unknown     Code = "outcome_unknown"
	Unsupported Code = "version_mismatch"
)

func (c Code) Error() string { return "terminal: " + string(c) }

type SessionRef struct {
	WorkerID  string `json:"worker_id"`
	SessionID string `json:"session_id"`
}

type SessionInfo struct {
	WorkerID        string `json:"worker_id"`
	SessionID       string `json:"session_id"`
	Kind            string `json:"kind"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	State           string `json:"state"`
	Cols            uint16 `json:"cols"`
	Rows            uint16 `json:"rows"`
	HasController   bool   `json:"has_controller"`
	ObserverCount   int    `json:"observer_count"`
	ExitCode        *int   `json:"exit_code,omitempty"`
}

func (i SessionInfo) Ref() SessionRef { return SessionRef{i.WorkerID, i.SessionID} }

// TerminalOptions uses the public LaunchRequest field spelling.
type TerminalOptions struct{ Cols, Rows uint16 }

type Size struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s Size) Valid() bool {
	return s.Cols > 0 && s.Rows > 0 && s.Cols <= MaxCols && s.Rows <= MaxRows
}

func (s Size) Initial() (Size, error) {
	if s == (Size{}) {
		return Size{80, 24}, nil
	}
	if !s.Valid() {
		return Size{}, fmt.Errorf("%w: use 1..%d columns and 1..%d rows", Invalid, MaxCols, MaxRows)
	}
	return s, nil
}

type ShellSessionRequest struct {
	ShellRequestID string `json:"shell_request_id"`
	Shell          string `json:"shell,omitempty"`
	WorkingDir     string `json:"working_dir,omitempty"`
	Cols           uint16 `json:"cols,omitempty"`
	Rows           uint16 `json:"rows,omitempty"`
}

func (r ShellSessionRequest) Normalize() (ShellSessionRequest, error) {
	if len(r.ShellRequestID) > 256 || strings.TrimSpace(r.ShellRequestID) == "" || !utf8.ValidString(r.ShellRequestID) || strings.ContainsRune(r.ShellRequestID, 0) {
		return r, fmt.Errorf("%w: shell request ID must contain 1..256 UTF-8 bytes", Invalid)
	}
	if dir := r.WorkingDir; dir != "" && (len(dir) > 4096 || !path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsRune(dir, 0) || !utf8.ValidString(dir)) {
		return r, fmt.Errorf("%w: invalid guest working directory", Invalid)
	}
	switch r.Shell {
	case "", "auto":
		r.Shell = "sh"
	case "sh", "bash", "zsh":
	default:
		return r, fmt.Errorf("%w: use auto, sh, bash or zsh", Invalid)
	}
	size, err := (Size{r.Cols, r.Rows}).Initial()
	r.Cols, r.Rows = size.Cols, size.Rows
	return r, err
}

type AttachMode string

const (
	Control AttachMode = "control"
	Observe AttachMode = "observe"
)

type AttachOptions struct{ Mode AttachMode }

type WriteResult struct {
	Seq      uint64 `json:"seq"`
	Accepted int    `json:"accepted"`
}

type Caret struct {
	Col     uint16 `json:"col"`
	Row     uint16 `json:"row"`
	Visible bool   `json:"visible"`
}

type Modes struct {
	BracketedPaste    bool `json:"bracketed_paste"`
	ApplicationCursor bool `json:"application_cursor"`
}

const (
	Bold uint8 = 1 << iota
	Faint
	Italic
	Underline
	Reverse
	Strike
)

// Run is a range of adjacent cells with the same style. Colors are #rrggbb
// or the empty string for the default color. Width counts columns, not bytes.
type Run struct {
	Text  string `json:"text"`
	Width uint16 `json:"width"`
	FG    string `json:"fg,omitempty"`
	BG    string `json:"bg,omitempty"`
	Attrs uint8  `json:"attrs,omitempty"`
}

type Line struct {
	Row  uint16 `json:"row"`
	Runs []Run  `json:"runs"`
}

type Screen struct {
	Cursor    string `json:"cursor"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
	Alternate bool   `json:"alternate"`
	Complete  bool   `json:"complete"`
	Lines     []Line `json:"lines"`
	Caret     Caret  `json:"caret"`
	Modes     Modes  `json:"modes"`
}

type Frame struct {
	Kind     string  `json:"kind"`
	After    string  `json:"after"`
	Cursor   string  `json:"cursor"`
	Lines    []Line  `json:"lines,omitempty"`
	Caret    *Caret  `json:"caret,omitempty"`
	Modes    *Modes  `json:"modes,omitempty"`
	Screen   *Screen `json:"screen,omitempty"`
	ExitCode *int    `json:"exit_code,omitempty"`
}

// Request and Response are private to the trusted management socket. A lease
// exists only while the originating HTTP response is open and never crosses
// the public API or the SDK pipe.
type Request struct {
	Action string
	Ref    SessionRef
	Shell  ShellSessionRequest `json:",omitzero"`
	Mode   AttachMode          `json:",omitempty"`
	Lease  string              `json:",omitempty"`
	After  string              `json:",omitempty"`
	Wait   time.Duration       `json:",omitempty"`
	Seq    uint64              `json:",omitempty"`
	Input  []byte              `json:",omitempty"`
	Size   Size                `json:",omitzero"`
}

type Response struct {
	Error    Code          `json:",omitempty"`
	Sessions []SessionInfo `json:",omitempty"`
	Session  SessionInfo   `json:",omitzero"`
	Lease    string        `json:",omitempty"`
	Screen   Screen        `json:",omitzero"`
	Frame    Frame         `json:",omitzero"`
	Written  WriteResult   `json:",omitzero"`
	Size     Size          `json:",omitzero"`
}
