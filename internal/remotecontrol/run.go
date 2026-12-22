package remotecontrol

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

type Config struct {
	Dir    string
	Image  string
	Model  string
	TTL    time.Duration
	Output io.Writer `json:"-"`
	ready  func() error
}

func (cfg Config) Validate() error {
	if cfg.TTL < time.Minute || cfg.TTL > 24*time.Hour {
		return errors.New("choose a Remote Control lifetime from 1m through 24h")
	}
	if !validID(cfg.Model) {
		return errors.New("expected a model ID for --model")
	}
	if cfg.Image == "" || len(cfg.Image) > 1024 || strings.IndexFunc(cfg.Image, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return errors.New("supply a trusted local Codex image with --image")
	}
	return nil
}

func Run(parent context.Context, cfg Config, p *authproxy.RemoteProxy, workers Workers) (result error) {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := privateDir(cfg.Dir, true); err != nil {
		return err
	}
	profile := p.AuthProfile()
	operator := profileDir(cfg.Dir, profile)
	s := &session{profile: profile, workers: workers, notify: cfg.ready, ready: make(chan struct{}), routes: map[string]*route{}}
	// A successful stop acknowledges the completed cleanup, including the
	// release of the profile lock. An immediate restart is then safe.
	defer func() { s.reportStop(result) }()
	lock, err := lockDirectory(operator)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := workers.CheckRemoteShares(parent, cfg.Dir); err != nil {
		return err
	}
	if err := recoverApp(parent, workers, cfg.Dir, profile); err != nil && !errors.Is(err, ErrInactive) {
		return err
	}
	client, err := p.OpenRemoteControl(parent, cfg.TTL)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, client.Close()) }()
	creds := client.Credentials()
	key := accountKey(profile, p.ProfileConnectionVersion(), creds.Account)
	s.dir, s.proxy = filepath.Join(cfg.Dir, key), client
	if err = privateDir(s.dir, true); err != nil {
		return err
	}
	s.state, err = loadState(s.dir)
	if err != nil {
		return err
	}
	if s.state.Account != "" && s.state.Account != key {
		return errors.New("the Remote Control account changed")
	}
	// Codex keys registrations by origin. Preserve existing installations.
	// Each container has its own loopback, so new profiles can all reuse
	// the same origin without reserving any TCP port on the host.
	if s.state.Port == 0 {
		s.state.Port = 18084
	}
	s.state.Account = key
	s.revoked = s.state.blockedClients()
	s.addr = fmt.Sprintf("127.0.0.1:%d", s.state.Port)
	if err = s.persist(); err != nil {
		return err
	}
	app := sandbox.RemoteApp{Endpoint: workers.RemoteEndpoint(), Root: cfg.Dir, Profile: profile, Account: key, Image: cfg.Image, Port: s.state.Port}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	app.Owner = fmt.Sprintf("%x", nonce)
	if err = saveJSON(filepath.Join(operator, journalName), app); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, cleanupApp(context.WithoutCancel(parent), workers, app)) }()
	ctx, cancel := context.WithDeadline(parent, creds.Expires)
	s.ctx = ctx
	defer cancel()
	if err = os.Mkdir(app.IPC(), 0700); err != nil {
		return err
	}
	if err = prepareCodex(app.Home(), "http://"+s.addr, cfg.Model, creds); err != nil {
		return err
	}
	data, closeData, err := listenPrivate(filepath.Join(app.IPC(), workerpolicy.RemoteDataSocket))
	if err != nil {
		return err
	}
	defer closeData()
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler:     s.dataHandler(),
	}
	go func() {
		if err := server.Serve(data); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	}()
	defer func() { _ = server.Close() }()
	s.codex, err = startContainer(ctx, workers, app)
	if err != nil {
		return err
	}
	defer func() {
		cancel()
		for _, rt := range s.routes {
			rt.close()
		}
		s.codex.close()
	}()
	for _, item := range s.state.Workers {
		if _, err = s.attach(ctx, Command{Name: item.Name}, true); err != nil {
			_, _ = fmt.Fprintf(cfg.Output, "Paused %s (%v)\n", item.Name, err)
		}
	}
	startup, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	if err = s.connect(startup); err != nil {
		return err
	}
	return s.serve(operator, cfg.Output)
}

func (s *session) dataHandler() http.Handler {
	proxy := s.proxy.Handler(http.HandlerFunc(s.model), s.relay)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.addr {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/exec/") {
			s.serveExec(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

func startContainer(ctx context.Context, workers Workers, app sandbox.RemoteApp) (*rpc, error) {
	ln, closeListener, err := listenPrivate(filepath.Join(app.IPC(), workerpolicy.RemoteRPCSocket))
	if err != nil {
		return nil, err
	}
	defer closeListener()
	if err := workers.StartRemoteApp(ctx, app); err != nil {
		return nil, err
	}
	// Only PID 1 needs the stdio socket. Unlink it after the first accept.
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	_ = ln.SetDeadline(time.Now().Add(15 * time.Second))
	conn, err := ln.AcceptUnix()
	if err != nil {
		return nil, fmt.Errorf("no response from the Remote Control container, check the node, worker guard and Codex CLI %s image", CodexVersion)
	}
	_ = ln.Close()
	return startCodex(ctx, conn)
}
