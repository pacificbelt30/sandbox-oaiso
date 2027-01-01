package vterm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

type device struct {
	input chan string
	err   error
}

func (d *device) Input(ctx context.Context, p []byte) error {
	select {
	case d.input <- string(p):
		return d.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (d *device) Resize(context.Context, terminal.Size) error { return d.err }

func testSession(t *testing.T) (*Session, *device) {
	t.Helper()
	dev := &device{input: make(chan string, 32)}
	s := New(terminal.SessionInfo{WorkerID: "w", SessionID: "s", Kind: "primary", State: "starting", Cols: 12, Rows: 3}, dev, true)
	t.Cleanup(s.Close)
	if _, _, err := s.Attach(terminal.Control); err != terminal.Pending {
		t.Fatal(err)
	}
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	return s, dev
}

func text(lines []terminal.Line) string {
	var b strings.Builder
	for _, l := range lines {
		for _, r := range l.Runs {
			b.WriteString(r.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestScreenReconnectAndQueries(t *testing.T) {
	s, d := testSession(t)
	for _, b := range []byte("abc\r\x1b[2K\x1b[31m日本e\u0301\x1b[0m\x1b[6n\x1b[?1h\x1b[?2004h\x1b[?25l") {
		_, _ = s.Write([]byte{b})
	}
	select {
	case result := <-d.input:
		if result != "\x1b[1;6R" {
			t.Fatalf("reply = %q", result)
		}
	case <-time.After(time.Second):
		t.Fatal("no query response while detached")
	}
	l, screen, err := s.Attach(terminal.Control)
	if err != nil || !screen.Complete || len(screen.Lines) != 3 || text(screen.Lines) != "日本e\u0301\n\n\n" || screen.Lines[0].Runs[0].FG == "" || screen.Caret.Col != 5 || screen.Caret.Visible || !screen.Modes.BracketedPaste || !screen.Modes.ApplicationCursor {
		t.Fatalf("%+v %v", screen, err)
	}
	_, _ = s.Write([]byte("\r\nok"))
	f, err := l.ReadFrame(t.Context(), screen.Cursor, 0)
	if err != nil || f.Kind != "patch" || len(f.Lines) != 1 || f.Lines[0].Row != 1 || text(f.Lines) != "ok\n" {
		t.Fatalf("%+v %v", f, err)
	}
	l.Detach()
	_, _ = s.Write([]byte("\x1b[?1049hALT"))
	next, alt, err := s.Attach(terminal.Control)
	if err != nil || !alt.Alternate || !strings.Contains(text(alt.Lines), "ALT") {
		t.Fatalf("%+v %v", alt, err)
	}
	f, err = next.ReadFrame(t.Context(), f.Cursor, 0)
	if err != nil || f.Kind != "replace" || !f.Screen.Alternate {
		t.Fatal(f, err)
	}
	_, _ = s.Write([]byte("\x1b[?1049l"))
	f, err = next.ReadFrame(t.Context(), f.Cursor, 0)
	if err != nil || f.Kind != "replace" || f.Screen.Alternate || text(f.Screen.Lines) != "日本e\u0301\nok\n\n" {
		t.Fatal(f, err)
	}
	if err := next.Resize(t.Context(), terminal.Size{Cols: 20, Rows: 4}); err != nil {
		t.Fatal(err)
	}
	f, err = next.ReadFrame(t.Context(), f.Cursor, 0)
	if err != nil || f.Kind != "replace" || f.Screen.Rows != 4 || f.Screen.Cols != 20 {
		t.Fatal(f, err)
	}
	_, _ = s.Write(bytes.Repeat([]byte("x"), updateWindow+1))
	f, err = next.ReadFrame(t.Context(), f.Cursor, 0)
	if err != nil || f.Kind != "replace" {
		t.Fatal(f, err)
	}
	if f, err = next.ReadFrame(t.Context(), f.Cursor, 1*time.Millisecond); err != nil || f.Kind != "idle" {
		t.Fatal(f, err)
	}
	if _, err = next.ReadFrame(t.Context(), screen.Cursor+"junk", 0); err != terminal.Invalid {
		t.Fatal(err)
	}
	if _, err = next.ReadFrame(t.Context(), f.Cursor, time.Second+1); err != terminal.Invalid {
		t.Fatal(err)
	}
}

func TestLeaseInputAndExitOrder(t *testing.T) {
	s, dev := testSession(t)
	ctx := t.Context()
	ctl, _, err := s.Attach(terminal.Control)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Attach(terminal.Control); err != terminal.Busy {
		t.Fatal(err)
	}
	var observer *Lease
	for range terminal.MaxObservers {
		observer, _, err = s.Attach(terminal.Observe)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err = s.Attach(terminal.Observe); err != terminal.Capacity {
		t.Fatal(err)
	}
	if _, err = observer.WriteInput(ctx, 1, []byte("bad")); err != terminal.Denied {
		t.Fatal(err)
	}
	if err = observer.Resize(ctx, terminal.Size{Cols: 2, Rows: 2}); err != terminal.Denied {
		t.Fatal(err)
	}
	for _, p := range [][]byte{nil, make([]byte, terminal.MaxInput+1)} {
		if _, err = ctl.WriteInput(ctx, 1, p); err != terminal.Invalid {
			t.Fatal(err)
		}
	}
	if err = ctl.Resize(ctx, terminal.Size{Cols: 321, Rows: 1}); err != terminal.Invalid {
		t.Fatal(err)
	}
	result, err := ctl.WriteInput(ctx, 1, []byte("\x10\x11"))
	if err != nil || result.Accepted != 2 || <-dev.input != "\x10\x11" {
		t.Fatal(result, err)
	}
	for _, seq := range []uint64{0, 1, 3} {
		if _, err := ctl.WriteInput(ctx, seq, []byte("bad")); err != terminal.Invalid {
			t.Fatal(err)
		}
	}
	ctl.Detach()
	next, screen, err := s.Attach(terminal.Control)
	if err != nil {
		t.Fatal(err)
	}
	ctl.Detach()
	if !s.Info().HasController || len(dev.input) != 0 {
		t.Fatal(s.Info())
	}
	if _, err = ctl.WriteInput(ctx, 2, []byte("bad")); err != terminal.Missing {
		t.Fatal(err)
	}
	dev.err = io.ErrShortWrite
	if _, err = next.WriteInput(ctx, 1, []byte("partial")); err != terminal.Unknown {
		t.Fatal(err)
	}
	if _, err = next.WriteInput(ctx, 1, []byte("partial")); err != terminal.Invalid {
		t.Fatal(err)
	}
	_, _ = s.Write([]byte("last"))
	code := 17
	s.End(&code)
	f, err := next.ReadFrame(ctx, screen.Cursor, 0)
	if err != nil || f.Kind != "patch" || !strings.Contains(text(f.Lines), "last") {
		t.Fatal(f, err)
	}
	f, err = next.ReadFrame(ctx, f.Cursor, 0)
	if err != nil || f.Kind != "exit" || *f.ExitCode != 17 || s.Info().HasController {
		t.Fatal(f, err)
	}
	if _, err = next.Snapshot(); err != terminal.Missing {
		t.Fatal(err)
	}
	if _, _, err = s.Attach(terminal.Control); err != terminal.Missing {
		t.Fatal(err)
	}
}

func TestBlockedPTYInputDoesNotBlockOutputOrFollowNewController(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, dev := testSession(t)
		dev.input = make(chan string)
		ctl, _, err := s.Attach(terminal.Control)
		if err != nil {
			t.Fatal(err)
		}
		viewer, screen, err := s.Attach(terminal.Observe)
		if err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		written := make(chan error, 1)
		go func() {
			_, err := ctl.WriteInput(ctx, 1, []byte("first"))
			written <- err
		}()
		synctest.Wait() // The guest is not reading stdin yet.
		if _, err := ctl.WriteInput(ctx, 2, []byte("second")); err != terminal.Invalid {
			t.Fatalf("overlapping input: %v", err)
		}
		_, _ = s.Write([]byte("progress"))
		frame, err := viewer.ReadFrame(ctx, screen.Cursor, 0)
		if err != nil || frame.Kind != "patch" || text(frame.Lines) != "progress\n" {
			t.Fatalf("observer stalled during write: %+v %v", frame, err)
		}
		go ctl.Detach()
		if input := <-dev.input; input != "first" {
			t.Fatalf("unexpected input: %q", input)
		}
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		<-ctl.Done()
		next, _, err := s.Attach(terminal.Control)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ctl.WriteInput(ctx, 2, []byte("stale")); err != terminal.Missing {
			t.Fatalf("old controller: %v", err)
		}
		go func() {
			_, err := next.WriteInput(ctx, 1, []byte("new"))
			written <- err
		}()
		if input := <-dev.input; input != "new" {
			t.Fatalf("stale input crossed a detach: %q", input)
		}
		if err := <-written; err != nil {
			t.Fatal(err)
		}
	})
}

func TestReleaseAndCancelWait(t *testing.T) {
	s, _ := testSession(t)
	l, screen, _ := s.Attach(terminal.Control)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.ReadFrame(ctx, screen.Cursor, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { _, err := l.ReadFrame(t.Context(), screen.Cursor, time.Second); done <- err }()
	for !l.reading.Load() {
		time.Sleep(time.Millisecond)
	}
	if _, err := l.ReadFrame(t.Context(), screen.Cursor, time.Second); err != terminal.Busy {
		t.Fatal(err)
	}
	l.Detach()
	if err := <-done; err != terminal.Missing {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			l, _, err := s.Attach(terminal.Control)
			if err != nil && err != terminal.Busy {
				t.Error(err)
			}
			if l != nil {
				_, _ = l.Snapshot()
				l.Detach()
			}
		})
	}
	wg.Wait()
}

func TestNoHostControlStringsOrOversizedScreen(t *testing.T) {
	s, _ := testSession(t)
	l, _, _ := s.Attach(terminal.Control)
	for _, seq := range []string{"\x1b]52;c;secret\a", "\x1bPq" + strings.Repeat("x", 1024) + "\x1b\\", "\x1b_Gimage\x1b\\", "\x1b]8;;url\x1b\\", "\x1b[9999999999b"} {
		for _, b := range []byte(seq) {
			_, _ = s.Write([]byte{b})
		}
	}
	_, _ = s.Write([]byte("OK"))
	screen, _ := l.Snapshot()
	if text(screen.Lines) != "OK\n\n\n" {
		t.Fatalf("%+v", screen)
	}
	if err := l.Resize(t.Context(), terminal.Size{Cols: 320, Rows: 120}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write([]byte("\x1b[H"))
	for range 120 {
		_, _ = s.Write(bytes.Repeat([]byte("\x1b[31;44;1;2;3;4;7;9m<\u0301\u0301\u0301\u0301\u0301\u0301\x1b[32m>"), 160))
	}
	screen, _ = l.Snapshot()
	encoded, err := json.Marshal(screen)
	if err != nil || len(encoded) >= 4<<20-1024 || !screen.Complete {
		t.Fatal(err, len(encoded))
	}
}

func FuzzDisplay(f *testing.F) {
	f.Add([]byte("\x1b[?1049h漢e\u0301\x1b[?1049l"))
	f.Add([]byte("\x1b]52;c;ignore\a\x1b[6n"))
	f.Fuzz(func(t *testing.T, p []byte) {
		if len(p) > 32768 {
			return
		}
		d := newDisplay(terminal.Size{Cols: 12, Rows: 4}, true, nil)
		defer d.close()
		d.feed(p)
		for _, line := range d.snapshot().Lines {
			var cols uint16
			for _, r := range line.Runs {
				if strings.ContainsAny(r.Text, "\x1b\r\n\x00") {
					t.Fatal("control characters")
				}
				cols += r.Width
			}
			if cols > 12 {
				t.Fatal("row too wide")
			}
		}
	})
}
