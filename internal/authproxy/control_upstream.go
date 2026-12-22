package authproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

type enrollment struct {
	Server      string    `json:"server_id"`
	Environment string    `json:"environment_id"`
	Expires     time.Time `json:"expires_at"`
	Token       string    `json:"remote_control_token"`
}

// Rebuild headers on the admin boundary. No admin, controller or guest
// credential, browser cookie or user-selected forwarding header may escape.
func controlHeaders(h http.Header) http.Header {
	dst := make(http.Header)
	for _, k := range []string{"Accept", "Content-Type", "User-Agent", "Originator", "Oai-Product-Sku", "X-Openai-Fedramp",
		"X-Codex-Installation-Id", "X-Codex-Server-Id", "X-Codex-Protocol-Version", "X-Codex-Name",
		"X-Codex-Host-Device-Kind", "X-Codex-Subscribe-Cursor"} {
		if len(h.Values(k)) == 1 {
			dst.Set(k, h.Get(k))
		}
	}
	return dst
}

// Codex refreshes the server token on 401/403 and backs off on 429/503.
// Preserve those signals across both hops without copying a response body,
// redirect, cookie, diagnostic or credentials onto the controller.
func controlUpgradeFailure(w http.ResponseWriter, status int, h http.Header) {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		if seconds, err := strconv.ParseUint(h.Get("Retry-After"), 10, 16); err == nil && seconds > 0 {
			w.Header().Set("Retry-After", strconv.FormatUint(seconds, 10))
		}
	default:
		status = http.StatusBadGateway
	}
	http.Error(w, "relay connection refused", status)
}

func (p *Proxy) controlSocket(w http.ResponseWriter, r *http.Request, g *controlGrant) {
	target, err := url.Parse(p.chatgptURL + strings.TrimPrefix(controlServer, "/chatgpt"))
	if err != nil {
		http.Error(w, "invalid relay endpoint", http.StatusBadGateway)
		return
	}
	transport := &http.Transport{
		DialContext:         p.guardedDialContext,
		TLSClientConfig:     &tls.Config{RootCAs: p.rootCAs, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second,
	}
	defer transport.CloseIdleConnections()
	var status int
	var headers http.Header
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.Host = target.Host
			h := controlHeaders(pr.In.Header)
			h.Set("Connection", "Upgrade")
			h.Set("Upgrade", "websocket")
			h.Set("Sec-WebSocket-Key", r.Header.Get("Sec-WebSocket-Key"))
			h.Set("Sec-WebSocket-Version", "13")
			h.Set("Authorization", "Bearer "+g.secret)
			pr.Out.Header = h
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode != 101 {
				status, headers = resp.StatusCode, resp.Header
				return errors.New("relay upgrade refused")
			}
			h := make(http.Header)
			for _, k := range []string{"Connection", "Upgrade", "Sec-WebSocket-Accept"} {
				h.Set(k, resp.Header.Get(k))
			}
			resp.Header = h
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			controlUpgradeFailure(w, status, headers)
		},
	}
	proxy.ServeHTTP(w, r)
}

func (p *Proxy) controlAPI(w http.ResponseWriter, r *http.Request, s *controlSession, previous *controlGrant, relay bool) {
	fail := func() { http.Error(w, "control service unavailable", http.StatusBadGateway) }
	route := r.URL.Path
	target := p.chatgptURL + strings.TrimPrefix(route, "/chatgpt")
	if route == "/v1/models" {
		target = p.chatgptURL + "/codex/models"
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var body io.Reader
	if r.Method == "POST" {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if err != nil || !json.Valid(data) {
			http.Error(w, "invalid control payload", http.StatusBadRequest)
			return
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil || ctx.Err() != nil {
		fail()
		return
	}
	req.Header = controlHeaders(r.Header)
	req.Header.Set("Accept-Encoding", "identity")
	if relay {
		req.Header.Set("Authorization", "Bearer "+previous.secret)
	} else {
		p.injectCredentials(req.Header)
	}
	client := *p.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Record issuance of a pairing code and device revocation without
	// recording either a pairing code or a request body. A journal failure
	// must never prevent an operator from revoking a device.
	var finish func(error) error
	switch {
	case route == controlServer+"/pair":
		finish, err = p.auditBegin("issue", "remote-control/pair")
		if err != nil {
			http.Error(w, "cannot record pairing", http.StatusServiceUnavailable)
			return
		}
	case r.Method == "DELETE":
		revoke := p.auditRestrictive("revoke", "remote-control/client/"+strings.TrimPrefix(route, controlClients))
		finish = func(e error) error { revoke(e); return nil }
	}
	resp, err := client.Do(req)
	if err != nil {
		if finish != nil {
			_ = finish(err)
		}
		fail()
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if finish != nil {
			_ = finish(errors.New("upstream rejected control request"))
		}
		status := resp.StatusCode
		if status < 400 {
			status = 502
		}
		http.Error(w, "control request rejected", status)
		return
	}
	if finish != nil && finish(nil) != nil {
		fail()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if route == controlServer+"/enroll" || route == controlServer+"/refresh" {
		var result enrollment
		if resp.StatusCode != 200 || strictjson.Decode(resp.Body, 16<<10, &result) != nil ||
			!p.rotateGrant(ctx, s, previous, &result) {
			fail()
			return
		}
		_ = json.NewEncoder(w).Encode(result)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 || (len(data) > 0 && !json.Valid(data)) || ctx.Err() != nil ||
		bytes.Contains(data, []byte(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))) {
		fail()
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

func (p *Proxy) rotateGrant(ctx context.Context, s *controlSession, previous *controlGrant, result *enrollment) bool {
	if !controlID(result.Server) || !controlID(result.Environment) || result.Token == "" ||
		strings.ContainsAny(result.Token, " \r\n\t\x00") || !result.Expires.After(time.Now()) ||
		previous != nil && (result.Server != previous.server || result.Environment != previous.environment) {
		return false
	}
	token, err := generateToken()
	if err != nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.control != s || s.grant != previous || ctx.Err() != nil || s.host.context.Err() != nil {
		return false
	}
	if previous != nil {
		previous.cancel()
	}
	if s.host.ExpiresAt.Before(result.Expires) {
		result.Expires = s.host.ExpiresAt
	}
	lease, cancel := context.WithDeadline(s.host.context, result.Expires)
	s.grant = &controlGrant{Context: lease, cancel: cancel, secret: result.Token, alias: "relay-" + token, server: result.Server, environment: result.Environment}
	result.Token = s.grant.alias
	return true
}
