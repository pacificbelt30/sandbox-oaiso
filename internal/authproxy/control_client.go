package authproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

// ControlClient is the host-only adapter for the pinned app-server. It adds
// the proxy admin secret only on requests to the host admin endpoint.
type ControlClient struct {
	proxy       *RemoteProxy
	credentials ControlCredentials
	base        string
	transport   *http.Transport
}

// LocalControlProxy validates the destination before even probing /admin/mode.
func LocalControlProxy(ctx context.Context, endpoint, secret, profile string) (*RemoteProxy, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") ||
		endpoint != "http://"+u.Host || len(secret) < 32 {
		return nil, errors.New("remote control requires a protected loopback auth proxy admin endpoint")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, errors.New("invalid Remote Control admin port")
	}
	// Even an explicit localhost endpoint must never depend on DNS for
	// where to send the admin secret.
	p, err := NewRemoteProxyContext(ctx, "http://127.0.0.1:"+u.Port(), "http://codex-auth-proxy:18080", secret)
	if err != nil {
		return nil, err
	}
	if p.IsCaseProxy() || !p.IsOAuthMode() || p.AuthProfile() != profile {
		return nil, errors.New("remote control requires the selected ChatGPT OAuth profile on the running auth proxy")
	}
	return p, nil
}

func (p *RemoteProxy) OpenRemoteControl(ctx context.Context, ttl time.Duration) (*ControlClient, error) {
	body, _ := json.Marshal(controlOpen{TTL: int(ttl / time.Second), Profile: p.AuthProfile(), Connection: p.ProfileConnectionVersion()})
	c := &ControlClient{proxy: p, base: p.adminURL + controlPrefix, transport: &http.Transport{ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 30 * time.Second}}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set(adminHeader, p.adminSecret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("auth proxy unavailable")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("auth proxy refused Remote Control (HTTP %d), check login and proxy version", resp.StatusCode)
	}
	if strictjson.Decode(resp.Body, 32<<10, &c.credentials) != nil || !strings.HasPrefix(c.credentials.Token, "host-cdx-") ||
		c.credentials.Account == "" || c.credentials.IDToken == "" || !time.Now().Before(c.credentials.Expires) {
		return nil, errors.New("invalid controller lease")
	}
	return c, nil
}

func (c *ControlClient) Credentials() ControlCredentials { return c.credentials }

func (c *ControlClient) authorize(h http.Header) {
	h.Set(adminHeader, c.proxy.adminSecret)
	h.Set(controlHeader, c.credentials.Token)
}

func (c *ControlClient) Close() error {
	defer c.transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "DELETE", c.base, nil)
	if err != nil {
		return err
	}
	c.authorize(req.Header)
	resp, err := c.proxy.httpClient.Do(req)
	if err != nil {
		return errors.New("could not close controller lease")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 204 && resp.StatusCode != 401 {
		return errors.New("auth proxy refused to close controller lease")
	}
	return nil
}

// WatchWorker authenticates the exact worker name and placeholder. Closing
// the body unregisters the watch. EOF revokes the binding.
func (c *ControlClient) WatchWorker(ctx context.Context, name, token string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/lease", nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req.Header)
	req.Header.Set("Authorization", "Bearer "+c.credentials.Token)
	req.Header.Set(controlWorker, token)
	req.Header.Set(controlWorkerName, name)
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return nil, errors.New("worker lease unavailable")
	}
	if resp.StatusCode != 200 {
		_ = resp.Body.Close()
		return nil, errors.New("worker needs a live Codex token from this proxy")
	}
	return resp.Body, nil
}

// Handler is mounted only on the private data socket. Model
// calls carry the selected worker's original lease and therefore its policy,
// budget and revocation. Relay frames must pass the caller's RPC filter.
func (c *ControlClient) Handler(model http.Handler, relay func(context.Context, *websocket.Conn, *websocket.Conn)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deny := func() { http.Error(w, "unauthorized controller request", http.StatusUnauthorized) }
		if !controlPathOK(r) || len(r.Header.Values("Origin")) != 0 || len(r.Header.Values(adminHeader)) != 0 ||
			len(r.Header.Values(controlHeader)) != 0 || len(r.Header.Values(controlWorker)) != 0 ||
			len(r.Header.Values(controlWorkerName)) != 0 || len(r.Header.Values("Proxy-Authorization")) != 0 {
			deny()
			return
		}
		route := r.URL.Path
		switch route {
		case controlServer, controlServer + "/pair", controlServer + "/pair/status":
			if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer relay-cdx-") {
				deny()
				return
			}
		case "/oauth/token":
			if r.Method != "POST" || r.URL.RawQuery != "cdx="+c.credentials.Token || len(r.Header.Values("Authorization")) != 0 {
				deny()
				return
			}
			r.URL.RawQuery = ""
			r.Header.Set("Authorization", "Bearer "+c.credentials.Token)
		default:
			if !equalHeader(r.Header, "Authorization", "Bearer "+c.credentials.Token) || route == "/lease" {
				deny()
				return
			}
		}
		if route == controlServer {
			if r.Method != "GET" || r.URL.RawQuery != "" || !isWebSocketRequest(r) || relay == nil {
				deny()
				return
			}
			c.connectRelay(w, r, relay)
			return
		}
		if len(r.Header.Values("Upgrade")) != 0 {
			deny()
			return
		}
		if route == "/v1/responses" || route == "/v1/responses/compact" {
			if model == nil || r.Method != "POST" || r.URL.RawQuery != "" || len(r.Header.Values("Thread-Id")) != 1 {
				deny()
				return
			}
			r.Header.Del("Authorization")
			r.Header.Del("ChatGPT-Account-Id")
			model.ServeHTTP(w, r)
			return
		}
		target, err := url.Parse(c.base)
		if err != nil {
			deny()
			return
		}
		proxy := httputil.ReverseProxy{Transport: c.transport, Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			c.authorize(req.Out.Header)
		}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "auth proxy unavailable", http.StatusBadGateway)
		}}
		proxy.ServeHTTP(w, r)
	})
}

func (c *ControlClient) connectRelay(w http.ResponseWriter, r *http.Request, relay func(context.Context, *websocket.Conn, *websocket.Conn)) {
	h := controlHeaders(r.Header)
	h.Set("Authorization", r.Header.Get("Authorization"))
	c.authorize(h)
	// Protocol v3 already segments large RPCs. Keep each bounded envelope
	// in one WebSocket frame even for relays without continuation support.
	dialer := websocket.Dialer{HandshakeTimeout: 20 * time.Second, WriteBufferSize: ControlEnvelopeLimit}
	up, resp, err := dialer.DialContext(r.Context(), "ws"+strings.TrimPrefix(c.base, "http")+controlServer, h)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if resp != nil {
			controlUpgradeFailure(w, resp.StatusCode, resp.Header)
		} else {
			controlUpgradeFailure(w, http.StatusBadGateway, nil)
		}
		return
	}
	defer func() { _ = up.Close() }()
	upgrade := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
	local, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = local.Close() }()
	relay(r.Context(), local, up)
}
