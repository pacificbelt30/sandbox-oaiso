package remotecontrol

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type Workers interface {
	RemoteEndpoint() string
	StartRemoteApp(context.Context, sandbox.RemoteApp) error
	StopRemoteApp(context.Context, sandbox.RemoteApp) error
	CheckRemoteShares(context.Context, string) error
	RemoteTarget(context.Context, string) (sandbox.RemoteTarget, error)
	ExecRemote(context.Context, sandbox.RemoteTarget, io.Reader, io.Writer) error
	ModelRemote(context.Context, sandbox.RemoteTarget, io.Reader, io.Writer) error
}

type bridge struct {
	target                   sandbox.RemoteTarget
	ctx                      context.Context
	cancel                   context.CancelFunc
	addr, token, environment string
	mu                       sync.Mutex
	active                   bool
	done                     chan struct{}
}

func (b *bridge) close() {
	b.cancel()
	b.mu.Lock()
	active := b.active
	b.mu.Unlock()
	if active {
		<-b.done
	}
}

func (b *bridge) ready() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active && b.ctx.Err() == nil
}

func (b *bridge) params() object {
	return object{"environmentId": b.environment, "execServerUrl": "ws://" + b.addr + "/exec/" + b.environment, "authBearerToken": b.token}
}

func (b *bridge) allowed(r *http.Request) bool {
	auth := r.Header.Values("Authorization")
	return b.ctx.Err() == nil && r.Method == "GET" && r.URL.RequestURI() == "/exec/"+b.environment &&
		r.Host == b.addr && !r.URL.IsAbs() && len(r.Header.Values("Upgrade")) == 1 && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		len(r.Header.Values("Connection")) == 1 && strings.EqualFold(r.Header.Get("Connection"), "upgrade") &&
		len(r.Header.Values("Origin")) == 0 && len(auth) == 1 &&
		subtle.ConstantTimeCompare([]byte(auth[0]), []byte("Bearer "+b.token)) == 1
}

func (s *session) newBridge(target sandbox.RemoteTarget) (*bridge, error) {
	ctx, cancel := context.WithCancel(s.ctx)
	lease, err := s.proxy.WatchWorker(ctx, target.Name, target.Token)
	if err != nil {
		cancel()
		return nil, err
	}
	b := &bridge{ctx: ctx, cancel: cancel, addr: s.addr, target: target, token: rand.Text() + rand.Text(), environment: "vm-" + rand.Text(), done: make(chan struct{})}
	// Register the one-time executor endpoint before environment/add. It
	// has its own grant and lease even though all HTTP/WS use one socket.
	s.mu.Lock()
	if s.bridges == nil {
		s.bridges = make(map[string]*bridge)
	}
	s.bridges[b.environment] = b
	s.mu.Unlock()
	context.AfterFunc(ctx, func() {
		s.mu.Lock()
		delete(s.bridges, b.environment)
		s.mu.Unlock()
	})
	go func() {
		defer cancel()
		defer func() { _ = lease.Close() }()
		_, _ = lease.Read(make([]byte, 1))
	}()
	return b, nil
}

func (s *session) serveExec(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	b := s.bridges[strings.TrimPrefix(r.URL.Path, "/exec/")]
	s.mu.RUnlock()
	if b == nil || !b.allowed(r) {
		http.Error(w, "executor unavailable", http.StatusForbidden)
		return
	}
	upgrade := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
	ws, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()
	b.run(s.workers, ws)
}

// One authenticated socket corresponds to one guest exec. Losing either the
// socket or its worker lease closes both sides of the stream and cancels exec.
func (b *bridge) run(workers Workers, ws *websocket.Conn) {
	b.mu.Lock()
	if b.active || b.ctx.Err() != nil {
		b.mu.Unlock()
		return
	}
	b.active = true
	b.mu.Unlock()
	defer close(b.done)
	defer b.cancel()
	in, send := io.Pipe()
	receive, out := io.Pipe()
	ws.SetReadLimit(frameLimit)
	stop := context.AfterFunc(b.ctx, func() {
		_ = ws.Close()
		_ = in.Close()
		_ = receive.Close()
	})
	defer stop()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer b.cancel()
		defer func() { _ = send.Close() }()
		for {
			msg, err := readFrame(ws)
			if err != nil || bytes.ContainsAny(msg, "\r\n") {
				return
			}
			if _, err = send.Write(append(msg, '\n')); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer func() { _ = out.Close() }()
		_ = workers.ExecRemote(b.ctx, b.target, in, out)
	}()
	sc := bufio.NewScanner(receive)
	sc.Buffer(nil, frameLimit)
	for sc.Scan() {
		if !json.Valid(sc.Bytes()) || sendFrame(ws, sc.Bytes()) != nil {
			break
		}
	}
	b.cancel()
	wg.Wait()
}

func readFrame(ws *websocket.Conn) ([]byte, error) {
	kind, data, err := ws.ReadMessage()
	if err != nil {
		return nil, err
	}
	if kind != websocket.TextMessage || !json.Valid(data) {
		return nil, errors.New("invalid control frame")
	}
	return data, nil
}

func sendFrame(ws *websocket.Conn, data []byte) error {
	if len(data) > frameLimit {
		return errors.New("control frame exceeds limit")
	}
	if err := ws.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	return ws.WriteMessage(websocket.TextMessage, data)
}
