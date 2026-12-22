package remotecontrol

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type watchedGuest struct {
	Workers
	started chan sandbox.RemoteTarget
	ended   chan struct{}
}

func (g *watchedGuest) ExecRemote(ctx context.Context, vm sandbox.RemoteTarget, _ io.Reader, out io.Writer) error {
	defer close(g.ended)
	g.started <- vm
	if _, err := io.WriteString(out, "{\"id\":4}\n"); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// Exercise the private WebSocket and the real streaming admin client together.
// Either removing the binding or a proxy-side revocation must cancel the exec
// without any further RPC from the phone.
func TestBridgeLeaseLifecycle(t *testing.T) {
	for _, end := range []string{"remove", "proxy"} {
		t.Run(end, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			vm := sandbox.RemoteTarget{Name: "backend", Token: "cdx-" + strings.Repeat("a", 64)}
			revoke := make(chan struct{})
			leaseDone := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/admin/mode":
					_, _ = io.WriteString(w, `{"worker_token_auth":true,"worker_mtls":true,"oauth_mode":true}`)
				case "/admin/remote-control":
					if r.Method == "DELETE" {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					_ = json.NewEncoder(w).Encode(authproxy.ControlCredentials{Token: "host-cdx-test", IDToken: "id", Account: "test", Expires: time.Now().Add(time.Minute)})
				case "/admin/remote-control/lease":
					defer close(leaseDone)
					if r.Header.Get("X-Oaiso-Worker") != vm.Token || r.Header.Get("X-Oaiso-Controller") != "host-cdx-test" {
						t.Error("unexpected lease credentials")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.WriteHeader(http.StatusOK)
					_ = http.NewResponseController(w).Flush()
					select {
					case <-revoke:
					case <-r.Context().Done():
					case <-ctx.Done():
					}
				default:
					t.Errorf("unexpected admin request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			p, err := authproxy.LocalControlProxy(ctx, srv.URL, strings.Repeat("p", 32), "")
			if err != nil {
				t.Fatal(err)
			}
			client, err := p.OpenRemoteControl(ctx, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			guest := &watchedGuest{started: make(chan sandbox.RemoteTarget, 1), ended: make(chan struct{})}
			s := &session{ctx: ctx, dir: t.TempDir(), workers: guest, proxy: client, routes: map[string]*route{}}
			server := httptest.NewServer(http.HandlerFunc(s.serveExec))
			defer server.Close()
			s.addr = server.Listener.Addr().String()
			// A stopped app-server must not prevent removal from closing the
			// bridge. Simulate its already closed request stream.
			input, output := io.Pipe()
			_ = input.Close()
			defer output.Close()
			s.codex = &rpc{in: output, waiting: make(map[int64]chan message)}
			b, err := s.newBridge(vm)
			if err != nil {
				t.Fatal(err)
			}
			defer b.close()
			// An actual app-server upgrade has a bearer grant and no browser Origin.
			req, err := http.NewRequestWithContext(ctx, "GET", "http://"+b.addr+"/exec/"+b.environment, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Version", "13")
			req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			req.Header.Set("Authorization", "Bearer "+b.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade failed (%d)", resp.StatusCode)
			}
			select {
			case got := <-guest.started:
				if got != vm || !b.ready() {
					t.Fatal("wrong target")
				}
			case <-ctx.Done():
				t.Fatal("no guest exec")
			}
			s.routes["thread"] = &route{bridge: b}
			s.state.Workers = []binding{{RemoteTarget: vm, Thread: "thread"}}
			if end == "remove" {
				if err = s.remove(ctx, Command{Name: vm.Name}); err != nil {
					t.Fatal(err)
				}
			} else {
				close(revoke)
			}
			for _, done := range []<-chan struct{}{leaseDone, guest.ended, b.done} {
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("lease or guest execution outlived the binding")
				}
			}
			if s.active("thread") {
				t.Fatal("detached route remains active")
			}
		})
	}
}
