package authproxy

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

const (
	// ControlEnvelopeLimit is the wire limit in Codex Remote Control v3.
	ControlEnvelopeLimit = 150 << 10

	controlPrefix     = "/admin/remote-control"
	controlServer     = "/chatgpt/wham/remote/control/server"
	controlClients    = "/chatgpt/wham/remote/control/environments/"
	controlHeader     = "X-Oaiso-Controller"
	controlWorker     = "X-Oaiso-Worker"
	controlWorkerName = "X-Oaiso-Worker-Name"
	adminHeader       = "X-Proxy-Admin-Secret"
)

// Never let a worker enroll the host, even through encoded path components.
// The reverse proxy otherwise deliberately preserves the upstream's escaping.
func reservedControlPath(value string) bool {
	for i := 0; strings.Contains(value, "%"); i++ {
		next, err := url.PathUnescape(value)
		if err != nil {
			break
		}
		if i >= 3 {
			return true
		}
		value = next
	}
	value = strings.ReplaceAll(strings.ToLower(value), "\\", "/")
	return strings.Contains(path.Clean(value)+"/", "/wham/remote/") ||
		strings.Contains(value, "/wham/remote")
}

// A controller and its rotating relay grant form a separate namespace. Both
// are held only by the protected admin listener, never the worker token index.
// All changes to these fields are protected by p.mu.
type controlSession struct {
	host  *tokenRecord
	grant *controlGrant
}

type controlGrant struct {
	context.Context
	cancel                             context.CancelFunc
	alias, secret, environment, server string
}

type controlOpen struct {
	TTL        int    `json:"ttl"`
	Profile    string `json:"profile"`
	Connection string `json:"connection"`
}

type ControlCredentials struct {
	Token       string    `json:"token"`
	IDToken     string    `json:"id_token"`
	Account     string    `json:"account_id"`
	LastRefresh string    `json:"last_refresh"`
	Expires     time.Time `json:"expires_at"`
}

func (p *Proxy) closeControlLocked() {
	if p.control != nil {
		p.control.host.cancel()
		p.control = nil
	}
}

func (p *Proxy) openControl(w http.ResponseWriter, r *http.Request) {
	var in controlOpen
	if strictjson.Decode(r.Body, 4096, &in) != nil || in.TTL < 1 || in.TTL > 86400 ||
		in.Profile != p.AuthProfile() || in.Connection != p.ProfileConnectionVersion() ||
		p.checkCaseGeneration() != nil {
		http.Error(w, "invalid controller request", http.StatusBadRequest)
		return
	}
	token, err := generateToken()
	if err != nil {
		http.Error(w, "controller unavailable", http.StatusServiceUnavailable)
		return
	}
	finish, err := p.auditBegin("issue", "remote-control")
	if err != nil {
		http.Error(w, "audit unavailable", http.StatusServiceUnavailable)
		return
	}
	p.mu.Lock()
	if p.stopped || p.caseRevoked || p.oauthCreds == nil || p.oauthCreds.AccountID == "" || p.oauthCreds.AccessToken == "" {
		p.mu.Unlock()
		_ = finish(context.Canceled)
		http.Error(w, "ChatGPT login required", http.StatusForbidden)
		return
	}
	creds := *p.oauthCreds
	p.closeControlLocked()
	s := &controlSession{host: newTokenRecord("remote-control", "host-"+token, in.TTL)}
	p.control = s
	p.mu.Unlock()
	context.AfterFunc(s.host.context, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.control == s {
			p.control = nil
		}
	})
	if finish(nil) != nil {
		p.mu.Lock()
		if p.control == s {
			p.closeControlLocked()
		}
		p.mu.Unlock()
		http.Error(w, "audit unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ControlCredentials{Token: s.host.Token, IDToken: workerIDToken(creds), Account: creds.AccountID, LastRefresh: creds.LastRefresh, Expires: s.host.ExpiresAt})
}

func equalHeader(h http.Header, key, value string) bool {
	v := h.Values(key)
	return value != "" && len(v) == 1 && subtle.ConstantTimeCompare([]byte(v[0]), []byte(value)) == 1
}

func controlID(s string) bool {
	if s == "" || len(s) > 160 {
		return false
	}
	for _, c := range s {
		allowed := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_'
		if !allowed {
			return false
		}
	}
	return true
}

func controlPathOK(r *http.Request) bool {
	return !r.URL.IsAbs() && r.URL.Path == r.URL.EscapedPath() && r.URL.Path == path.Clean(r.URL.Path) &&
		len(r.Header.Values("X-Api-Key")) == 0 && len(r.Header.Values("X-Codex-Token")) == 0
}

func (p *Proxy) handleControl(w http.ResponseWriter, r *http.Request) {
	deny := func() { http.Error(w, "controller unavailable", http.StatusUnauthorized) }
	w.Header().Set("Cache-Control", "no-store")
	if p.cfg.AdminListenAddr == "" || len(p.cfg.AdminSecret) < 32 || !equalHeader(r.Header, adminHeader, p.cfg.AdminSecret) ||
		p.cfg.CaseID != "" || !p.IsOAuthMode() || !controlPathOK(r) {
		deny()
		return
	}
	route := strings.TrimPrefix(r.URL.Path, controlPrefix)
	ws := isWebSocketRequest(r)
	if !ws && (len(r.Header.Values("Upgrade")) > 0 || len(r.Header.Values("Origin")) > 0) {
		deny()
		return
	}
	if route == "" && r.Method == "POST" && !ws && r.URL.RawQuery == "" && len(r.Header.Values("Authorization")) == 0 {
		p.openControl(w, r)
		return
	}
	p.mu.Lock()
	s := p.control
	if s == nil || s.host.context.Err() != nil || !time.Now().Before(s.host.ExpiresAt) || !equalHeader(r.Header, controlHeader, s.host.Token) {
		p.mu.Unlock()
		deny()
		return
	}
	grant := s.grant
	if route == "" && r.Method == "DELETE" && !ws && r.URL.RawQuery == "" {
		p.closeControlLocked()
		p.mu.Unlock()
		p.auditRestrictive("revoke", "remote-control")(nil)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p.mu.Unlock()

	relay := route == controlServer || route == controlServer+"/pair" || route == controlServer+"/pair/status"
	lease := s.host.context
	if relay {
		if grant == nil || grant.Err() != nil || !equalHeader(r.Header, "Authorization", "Bearer "+grant.alias) ||
			r.URL.RawQuery != "" || (route == controlServer && (!ws || r.Method != "GET" || !equalHeader(r.Header, "X-Codex-Server-Id", grant.server))) ||
			(route != controlServer && (ws || r.Method != "POST")) {
			deny()
			return
		}
		lease = grant
	} else if ws || !equalHeader(r.Header, "Authorization", "Bearer "+s.host.Token) {
		deny()
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(lease, cancel)
	defer func() { stop(); cancel() }()
	r = r.Clone(ctx)
	r.URL.Path = route
	worker := r.Header.Values(controlWorker)
	names := r.Header.Values(controlWorkerName)
	r.Header.Del(controlWorker)
	r.Header.Del(controlWorkerName)
	r.Header.Del(controlHeader)
	r.Header.Del(adminHeader)
	r.Header.Del("Origin")
	r.Header.Del("ChatGPT-Account-Id")
	r.Header.Del("Proxy-Authorization")
	if lease.Err() != nil {
		deny()
		return
	}

	switch {
	case relay && ws:
		p.controlSocket(w, r, grant)
	case route == "/oauth/token" && r.Method == "POST" && r.URL.RawQuery == "":
		p.refreshOAuth(w, r, s.host)
	case route == "/lease" && r.Method == "GET" && r.URL.RawQuery == "" && len(worker) == 1 && len(names) == 1:
		// Observation only. No API traffic or credentials are forwarded here.
		// Model traffic crosses the guest's own mutually authenticated relay.
		p.mu.RLock()
		rec := p.tokensByValue[worker[0]]
		valid := rec != nil && rec.ContainerName == names[0] && rec.context != nil && rec.context.Err() == nil && time.Now().Before(rec.ExpiresAt) &&
			(!p.WorkerTransportEnabled() || rec.transportKeyHash != "") && p.brokerProviderAllowed(rec.Identity.Provider, "/v1/responses")
		p.mu.RUnlock()
		if !valid {
			deny()
			return
		}
		subject := "remote-control/worker/" + rec.ContainerName
		finish, err := p.auditBegin("permission_change", subject)
		if err != nil || finish(nil) != nil {
			http.Error(w, "cannot record worker authorization", http.StatusServiceUnavailable)
			return
		}
		defer func() { p.auditRestrictive("revoke", subject)(nil) }()
		if rec.context.Err() != nil || ctx.Err() != nil {
			deny()
			return
		}
		w.WriteHeader(http.StatusOK)
		if http.NewResponseController(w).Flush() == nil {
			select {
			case <-r.Context().Done():
			case <-rec.context.Done():
			}
		}
	case relay, r.Method == "POST" && (route == controlServer+"/enroll" || route == controlServer+"/refresh") && r.URL.RawQuery == "":
		p.controlAPI(w, r, s, grant, relay)
	case controlRead(r, grant):
		p.controlAPI(w, r, s, grant, false)
	default:
		deny()
	}
}

func controlRead(r *http.Request, g *controlGrant) bool {
	if r.Method == "GET" {
		switch r.URL.Path {
		case "/chatgpt/api/codex/config/bundle", "/chatgpt/api/codex/accounts/check", "/chatgpt/ps/plugins/installed", "/chatgpt/api/codex/settings/user", "/v1/models":
			return true
		}
	}
	if g == nil || g.Err() != nil {
		return false
	}
	base := controlClients + g.environment + "/clients"
	return r.Method == "GET" && r.URL.Path == base ||
		r.Method == "DELETE" && r.URL.RawQuery == "" && strings.HasPrefix(r.URL.Path, base+"/") && controlID(strings.TrimPrefix(r.URL.Path, base+"/"))
}
