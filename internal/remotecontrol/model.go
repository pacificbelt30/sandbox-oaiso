package remotecontrol

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/workertransport"
)

// Keep model traffic on the selected VM's existing TLS transport. The only
// dial here is a duplex pipe to an attested exec, never a client-supplied URL.
// The host has neither the worker's client key nor a privileged inference API.
func (s *session) model(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	rt := s.routes[r.Header.Get("Thread-Id")]
	s.mu.RUnlock()
	if rt == nil || !rt.ready() {
		http.Error(w, "no active worker for this thread", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(rt.ctx, cancel)
	defer func() { stop(); cancel() }()
	transport := &http.Transport{
		DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10, ResponseHeaderTimeout: 2 * time.Minute,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			host, guest := net.Pipe()
			go func() {
				defer func() { _ = guest.Close() }()
				_ = s.workers.ModelRemote(ctx, rt.target, guest, guest)
			}()
			return host, nil
		},
	}
	defer transport.CloseIdleConnections()
	forward := httputil.ReverseProxy{
		Transport: transport, FlushInterval: -1,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Scheme = "http"
			req.Out.URL.Host = workertransport.LocalAddr
			req.Out.Host = req.Out.URL.Host
			req.Out.Header.Set("Authorization", "Bearer "+rt.target.Token)
		},
		ModifyResponse: func(resp *http.Response) error {
			// Treat the guest endpoint as untrusted even after attestation.
			// Never let it redirect the host or set cookies for loopback.
			if resp.StatusCode < 200 || resp.StatusCode >= 300 && resp.StatusCode < 400 {
				return errors.New("unexpected model transport response")
			}
			resp.Header.Del("Location")
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "worker transport unavailable", http.StatusBadGateway)
		},
	}
	forward.ServeHTTP(w, r.WithContext(ctx))
}
