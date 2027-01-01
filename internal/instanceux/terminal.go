package instanceux

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"golang.org/x/term"
)

// ResolveTerminal pins both worker and session. A stale selection must never
// turn into another shell or the next generation of a worker with this name.
func ResolveTerminal(ctx context.Context, m *sandbox.Manager, worker, session string) (terminal.SessionInfo, error) {
	w, err := m.InspectContext(ctx, worker)
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	if session != "" {
		return m.GetSession(ctx, terminal.SessionRef{WorkerID: w.ID, SessionID: session})
	}
	sessions, err := m.ListSessions(ctx, w.ID)
	if err != nil {
		return terminal.SessionInfo{}, err
	}
	for _, s := range sessions {
		if s.Kind == "primary" {
			return s, nil
		}
	}
	return terminal.SessionInfo{}, fmt.Errorf("%s has no persistent terminal; use oaiso connect %s for a temporary shell", w.Name, w.Name)
}

type TerminalOptions struct {
	Input  *os.File
	Output io.Writer
	Mode   terminal.AttachMode
	// Tabs contains the selected VM's sessions or the primaries in a batch.
	Tabs []terminal.SessionInfo
}

type TerminalResult struct {
	Exited   bool
	ExitCode *int
	Session  terminal.SessionInfo
}

type terminalTab struct {
	info       terminal.SessionInfo
	attachment *sandbox.Attachment
	seq        uint64
}

func tabHeader(tabs []*terminalTab, active int, mode terminal.AttachMode) string {
	var b strings.Builder
	fmt.Fprintf(&b, " %s %d/%d ", mode, active+1, len(tabs))
	multiVM := slices.ContainsFunc(tabs, func(t *terminalTab) bool {
		return t.info.WorkerID != tabs[active].info.WorkerID
	})
	names := make([]string, len(tabs))
	n := 0
	for i, t := range tabs {
		name := "Main"
		if t.info.Kind == "shell" {
			n++
			name = fmt.Sprintf("Shell %d", n)
		}
		if multiVM {
			id := t.info.WorkerID
			name = id[:min(len(id), 8)] + " " + name
		}
		names[i] = name
	}
	// Keep the active destination visible even on a narrow host terminal.
	fmt.Fprintf(&b, "[%s] ", names[active])
	b.WriteString("^P [/] tabs  ")
	if mode == terminal.Control {
		b.WriteString("^P n + Shell  ")
	}
	b.WriteString("^P ^Q detach  ^P d back")
	for i, name := range names {
		if i != active {
			b.WriteString(" | " + name)
		}
	}
	return b.String()
}

// Interact keeps input rights on tabs opened by this host only. Ctrl+P,
// Ctrl+Q releases the active tab, Ctrl+P d returns all tabs to the dashboard.
func Interact(ctx context.Context, m *sandbox.Manager, selected terminal.SessionInfo, opts TerminalOptions) (result TerminalResult, err error) {
	if selected.State != "running" {
		return result, fmt.Errorf("session %s is %s", selected.SessionID, selected.State)
	}
	if opts.Input == nil {
		opts.Input = os.Stdin
	}
	if opts.Output == nil {
		opts.Output = os.Stdout
	}
	if opts.Mode == "" {
		opts.Mode = terminal.Control
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	defer stop()
	tabs := []*terminalTab{}
	active := -1
	for _, s := range opts.Tabs {
		if s.State != "running" {
			continue
		}
		if s.Ref() == selected.Ref() {
			active = len(tabs)
		}
		tabs = append(tabs, &terminalTab{info: s})
	}
	if active < 0 {
		active = len(tabs)
		tabs = append(tabs, &terminalTab{info: selected})
	}
	defer func() {
		for _, t := range tabs {
			if t.attachment != nil {
				err = errors.Join(err, t.attachment.Close())
			}
		}
	}()
	fd := int(opts.Input.Fd())
	tty := term.IsTerminal(fd)
	out, ok := opts.Output.(*os.File)
	display := tty && ok && term.IsTerminal(int(out.Fd()))
	if tty {
		prior, e := term.MakeRaw(fd)
		if e != nil {
			return result, e
		}
		defer func() { err = errors.Join(err, term.Restore(fd, prior)) }()
	}
	if display {
		defer func() { _, _ = io.WriteString(opts.Output, "\x1b[0m\x1b[?1l\x1b[?2004l\x1b[?7h\x1b[?25h\x1b[?1049l") }()
		if _, err = io.WriteString(opts.Output, "\x1b[?1049h\x1b[?7l\x1b[?2004h"); err != nil {
			return result, err
		}
	}
	var notice string
	for {
		current := tabs[active]
		result = TerminalResult{Session: current.info}
		title := ""
		if len(opts.Tabs) > 0 {
			title = tabHeader(tabs, active, opts.Mode)
		}
		var screen terminal.Screen
		setup, cancel := context.WithTimeout(ctx, 10*time.Second)
		if current.attachment == nil {
			current.attachment, screen, err = m.Attach(setup, current.info.Ref(), terminal.AttachOptions{Mode: opts.Mode})
			current.seq = 0
		} else {
			screen, err = current.attachment.Snapshot(setup)
		}
		cancel()
		if err != nil {
			if current.attachment != nil {
				_ = current.attachment.Close()
				current.attachment = nil
			}
			// A tab that became unavailable must not steal input or close the
			// other tabs. Wait for explicit navigation on an empty screen.
			if len(opts.Tabs) > 0 && slices.ContainsFunc(tabs, func(t *terminalTab) bool { return t.attachment != nil }) && (errors.Is(err, terminal.Busy) || errors.Is(err, terminal.Missing)) {
				notice, err = "Unavailable. ^P [/] to switch. ", nil
				screen = terminal.Screen{Complete: true}
			}
		}
		if err != nil {
			if errors.Is(err, terminal.Busy) {
				err = fmt.Errorf("session is already controlled; detach the other client or use --observe: %w", err)
			}
			return result, err
		}
		if !screen.Complete {
			notice = "Partial screen after node restart. Request a redraw. " + notice
		}
		if notice != "" {
			title = notice + title
			notice = ""
		}
		view := renderer{out: opts.Output, tty: display, title: title}
		action, code, e := current.interact(ctx, opts, view, screen, tty)
		if e != nil {
			return result, e
		}
		switch action {
		case "new":
			if opts.Mode == terminal.Observe || current.attachment == nil {
				notice = "Read only. "
				continue
			}
			parent := current.info.Ref()
			if current.info.Kind == "shell" {
				parent.SessionID = current.info.ParentSessionID
			}
			size := TerminalSize(opts.Input, true)
			req := terminal.ShellSessionRequest{ShellRequestID: rand.Text(), Cols: size.Cols, Rows: size.Rows}
			create, cancel := context.WithTimeout(ctx, 30*time.Second)
			child, e := m.CreateShellSession(create, parent, req)
			cancel()
			if e != nil {
				notice = "Cannot add shell. Check sessions. "
				continue
			}
			tabs = append(tabs, &terminalTab{info: child})
			active = len(tabs) - 1
		case "previous":
			active = (active + len(tabs) - 1) % len(tabs)
		case "next":
			active = (active + 1) % len(tabs)
		case "exit", "detach":
			if current.attachment != nil {
				if e = current.attachment.Close(); e != nil {
					return result, e
				}
				current.attachment = nil
			}
			if action == "exit" {
				result.Exited, result.ExitCode = true, code
				tabs = slices.Delete(tabs, active, active+1)
				if current.info.Kind == "primary" {
					return result, nil
				}
			}
			active = slices.IndexFunc(tabs, func(tab *terminalTab) bool { return tab.attachment != nil })
			if active < 0 {
				return result, nil
			}
		default:
			return result, nil
		}
	}
}

type frameRead struct {
	frame terminal.Frame
	err   error
}

func readFrames(ctx context.Context, a *sandbox.Attachment, cursor string, frames chan<- frameRead) {
	retries := 0
	for ctx.Err() == nil {
		f, err := a.ReadFrame(ctx, cursor, time.Second)
		// The previous tab's canceled long poll can still be unwinding at
		// the node. Only a rejected, read-only wait may be retried here.
		if errors.Is(err, terminal.Busy) && retries < 10 {
			retries++
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
				continue
			}
		}
		retries = 0
		if err == nil && f.Kind == "idle" {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case frames <- frameRead{f, err}:
		}
		if err != nil || f.Kind == "exit" {
			return
		}
		cursor = f.Cursor
	}
}

func (t *terminalTab) interact(parent context.Context, opts TerminalOptions, r renderer, screen terminal.Screen, tty bool) (string, *int, error) {
	ctx, cancel := context.WithCancel(parent)
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	size := func() error {
		actual := TerminalSize(opts.Input, r.title != "")
		r.cols, r.rows = int(actual.Cols), int(actual.Rows)
		if !tty || opts.Mode == terminal.Observe || t.attachment == nil {
			return nil
		}
		_, err := t.attachment.Resize(ctx, actual)
		return err
	}
	if err := size(); err != nil {
		cancel()
		return "", nil, err
	}
	if err := r.paint(true, screen.Lines, screen.Caret, screen.Modes); err != nil {
		cancel()
		return "", nil, err
	}
	keys, frames := make(chan keyRead), make(chan frameRead)
	keysDone, framesDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(keysDone); readKeys(ctx, opts.Input, keys) }()
	go func() {
		defer close(framesDone)
		if t.attachment != nil {
			readFrames(ctx, t.attachment, screen.Cursor, frames)
		}
	}()
	defer func() { cancel(); <-keysDone; <-framesDone }()
	filter := keyFilter{tabs: len(opts.Tabs) > 0}
	modes := screen.Modes
	write := func(data []byte) error {
		if len(data) == 0 || opts.Mode == terminal.Observe || t.attachment == nil {
			return nil
		}
		t.seq++
		_, err := t.attachment.WriteInput(ctx, t.seq, data)
		return err
	}
	var flush <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return "dashboard", nil, ctx.Err()
		case <-resize:
			if err := size(); err != nil {
				return "", nil, err
			}
			if opts.Mode == terminal.Observe && t.attachment != nil {
				snapshot, err := t.attachment.Snapshot(ctx)
				if err != nil {
					return "", nil, err
				}
				if err = r.paint(true, snapshot.Lines, snapshot.Caret, snapshot.Modes); err != nil {
					return "", nil, err
				}
			}
		case <-flush:
			flush = nil
			if err := write(filter.flush()); err != nil {
				return "", nil, err
			}
		case key := <-keys:
			if key.err != nil {
				return "", nil, key.err
			}
			if key.eof {
				return "dashboard", nil, nil
			}
			data, action := filter.feed(key.data, modes.BracketedPaste)
			flush = escapeTimeout(&filter)
			if err := write(data); err != nil {
				return "", nil, err
			}
			if action != "" {
				return action, nil, nil
			}
		case update := <-frames:
			if update.err != nil {
				return "", nil, update.err
			}
			f := update.frame
			var err error
			switch {
			case f.Kind == "replace" && f.Screen != nil:
				modes = f.Screen.Modes
				err = r.paint(true, f.Screen.Lines, f.Screen.Caret, modes)
			case f.Kind == "patch" && f.Caret != nil && f.Modes != nil:
				modes = *f.Modes
				err = r.paint(false, f.Lines, *f.Caret, modes)
			case f.Kind == "exit":
				return "exit", f.ExitCode, nil
			default:
				err = fmt.Errorf("invalid terminal frame")
			}
			if err != nil {
				return "", nil, err
			}
		}
	}
}
