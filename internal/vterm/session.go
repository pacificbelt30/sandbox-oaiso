package vterm

import (
	"context"
	"crypto/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

// IO methods are bounded by ctx and must not acquire the backend's lifecycle
// lock. Consequently a stop can revoke leases while holding that lock.
type IO interface {
	Input(context.Context, []byte) error
	Resize(context.Context, terminal.Size) error
}

type Session struct {
	actions  sync.Mutex // linearizes input, resize and lease changes, never reads
	mu       sync.Mutex
	info     terminal.SessionInfo
	io       IO
	view     *display
	leases   map[string]*Lease
	changed  chan struct{}
	closed   chan struct{}
	ready    chan struct{}
	endTimer *time.Timer
}

type Lease struct {
	id               string
	session          *Session
	mode             terminal.AttachMode
	done             chan struct{}
	seq              uint64
	reading, writing atomic.Bool
}

func New(info terminal.SessionInfo, dev IO, complete bool) *Session {
	replies := make(chan []byte, 32)
	s := &Session{
		info: info, io: dev, leases: make(map[string]*Lease),
		changed: make(chan struct{}), closed: make(chan struct{}), ready: make(chan struct{}),
		view: newDisplay(terminal.Size{Cols: info.Cols, Rows: info.Rows}, complete, replies),
	}
	if info.State == "running" {
		close(s.ready)
	}
	go s.answer(replies)
	return s
}

func (s *Session) answer(replies <-chan []byte) {
	select {
	case <-s.ready:
	case <-s.closed:
		return
	}
	for {
		select {
		case <-s.closed:
			return
		case data := <-replies:
			s.actions.Lock()
			if s.Info().State == "running" {
				ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
				_ = s.io.Input(ctx, data)
				cancel()
			}
			s.actions.Unlock()
		}
	}
}

func (s *Session) signal() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Session) Info() terminal.SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info
}

func (s *Session) Activate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.view == nil {
		return terminal.Missing
	}
	switch s.info.State {
	case "starting":
		s.info.State = "running"
		close(s.ready)
	case "running":
	default:
		return terminal.Pending
	}
	return nil
}

func (s *Session) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.view != nil && len(p) > 0 {
		s.view.feed(p)
		s.signal()
	}
	return len(p), nil
}

func (s *Session) Attach(mode terminal.AttachMode) (*Lease, terminal.Screen, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var zero terminal.Screen
	if s.view == nil || s.info.State == "exited" {
		return nil, zero, terminal.Missing
	}
	if s.info.State != "running" {
		return nil, zero, terminal.Pending
	}
	switch mode {
	case terminal.Control:
		if s.info.HasController {
			return nil, zero, terminal.Busy
		}
		s.info.HasController = true
	case terminal.Observe:
		if s.info.ObserverCount >= terminal.MaxObservers {
			return nil, zero, terminal.Capacity
		}
		s.info.ObserverCount++
	default:
		return nil, zero, terminal.Invalid
	}
	l := &Lease{id: rand.Text(), session: s, mode: mode, done: make(chan struct{})}
	s.leases[l.id] = l
	return l, s.view.snapshot(), nil
}

func (s *Session) Lease(id string) *Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leases[id]
}

// End is called only after the final FIFO drain. A missing exit code is not a
// successful exit. A node shutdown/revocation calls Close, never End.
func (s *Session) End(code *int) {
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.view == nil || s.info.State == "exited" {
		return
	}
	s.info.State, s.info.ExitCode = "exited", code
	s.signal()
	if len(s.leases) == 0 {
		s.closeLocked()
	} else {
		s.endTimer = time.AfterFunc(30*time.Second, s.Close)
	}
}

func (s *Session) Close() {
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}

func (s *Session) closeLocked() {
	if s.view == nil {
		return
	}
	if s.endTimer != nil {
		s.endTimer.Stop()
	}
	for id, l := range s.leases {
		delete(s.leases, id)
		close(l.done)
	}
	s.info.HasController, s.info.ObserverCount = false, 0
	if s.info.State != "exited" {
		s.info.State = "unknown"
	}
	close(s.closed)
	s.view.close()
	s.view = nil
	s.io = nil
}

func (l *Lease) ID() string            { return l.id }
func (l *Lease) Done() <-chan struct{} { return l.done }

func (l *Lease) Detach() {
	s := l.session
	s.actions.Lock()
	defer s.actions.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[l.id] != l {
		return
	}
	close(l.done)
	delete(s.leases, l.id)
	if l.mode == terminal.Control {
		s.info.HasController = false
	} else {
		s.info.ObserverCount--
	}
	if s.info.State == "exited" && len(s.leases) == 0 {
		s.closeLocked()
	}
}

func (l *Lease) Snapshot() (terminal.Screen, error) {
	s := l.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[l.id] != l {
		return terminal.Screen{}, terminal.Missing
	}
	return s.view.snapshot(), nil
}

func (l *Lease) ReadFrame(ctx context.Context, after string, wait time.Duration) (terminal.Frame, error) {
	if wait < 0 || wait > terminal.MaxWait || len(after) > 80 {
		return terminal.Frame{}, terminal.Invalid
	}
	if !l.reading.CompareAndSwap(false, true) {
		return terminal.Frame{}, terminal.Busy
	}
	defer l.reading.Store(false)
	s := l.session
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.leases[l.id] != l {
			s.mu.Unlock()
			return terminal.Frame{}, terminal.Missing
		}
		frame, err := s.view.frame(after)
		if err == nil && frame.Kind == "idle" && s.info.State == "exited" {
			frame.Kind, frame.ExitCode = "exit", s.info.ExitCode
		}
		changed := s.changed
		s.mu.Unlock()
		if frame.Kind == "exit" {
			l.Detach()
		}
		if err != nil || frame.Kind != "idle" || wait == 0 {
			return frame, err
		}
		select {
		case <-l.done:
			return terminal.Frame{}, terminal.Missing
		case <-changed:
		case <-ctx.Done():
			return terminal.Frame{}, ctx.Err()
		case <-timer.C:
			wait = 0
		}
	}
}

// Called with actions held. Do not hold mu across FIFO or runtime calls:
// collecting output must remain possible even if the PTY input queue is full.
func (l *Lease) writable() error {
	s := l.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[l.id] != l || s.info.State != "running" {
		return terminal.Missing
	}
	if l.mode != terminal.Control {
		return terminal.Denied
	}
	return nil
}

func (l *Lease) WriteInput(ctx context.Context, seq uint64, input []byte) (terminal.WriteResult, error) {
	var zero terminal.WriteResult
	if len(input) == 0 || len(input) > terminal.MaxInput || seq == 0 || !l.writing.CompareAndSwap(false, true) {
		return zero, terminal.Invalid
	}
	defer l.writing.Store(false)
	s := l.session
	s.actions.Lock()
	defer s.actions.Unlock()
	if err := l.writable(); err != nil {
		return zero, err
	}
	if seq != l.seq+1 {
		return zero, terminal.Invalid
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	l.seq = seq // A partial PTY write must never be replayed.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.io.Input(ctx, input); err != nil {
		return zero, terminal.Unknown
	}
	return terminal.WriteResult{Seq: seq, Accepted: len(input)}, nil
}

func (l *Lease) Resize(ctx context.Context, size terminal.Size) error {
	if !size.Valid() {
		return terminal.Invalid
	}
	s := l.session
	s.actions.Lock()
	defer s.actions.Unlock()
	if err := l.writable(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.io.Resize(ctx, size); err != nil {
		return terminal.Unknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info.Cols != size.Cols || s.info.Rows != size.Rows {
		s.info.Cols, s.info.Rows = size.Cols, size.Rows
		s.view.resize(size)
		s.signal()
	}
	return nil
}
