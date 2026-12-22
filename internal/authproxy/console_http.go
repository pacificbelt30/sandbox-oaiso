package authproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

func (p *Proxy) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	status, err := p.ProxyStatus(r.Context())
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (p *Proxy) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query) != 1 || len(query["container"]) != 1 || query.Get("container") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		detail, err := p.InspectSession(r.Context(), query.Get("container"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(detail)
	case http.MethodPost:
		var change SessionChange
		if r.URL.RawQuery != "" || strictjson.Decode(r.Body, 4<<10, &change) != nil || !change.valid() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := p.ControlSession(r.Context(), change); err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// OpenConsole connects only to the configured admin origin. Do not forward
// authority to redirects or include URLs, credentials or HTTP bodies in errors.
func OpenConsole(ctx context.Context, adminURL, containerURL, secret, profile string) (ConsoleService, error) {
	u, err := url.Parse(adminURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid proxy admin URL, check [proxy] admin_url")
	}
	if secret == "" {
		return nil, fmt.Errorf("auth proxy console requires an admin secret, check [proxy] admin_secret_file")
	}
	remote, err := NewRemoteProxyContext(ctx, strings.TrimRight(adminURL, "/"), containerURL, secret)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var status modeHTTPError
		if errors.As(err, &status) {
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				return nil, fmt.Errorf("auth proxy denied access, check the admin secret")
			}
			return nil, fmt.Errorf("auth proxy mode unavailable (HTTP %d), check the admin URL and proxy version", int(status))
		}
		return nil, fmt.Errorf("cannot reach a compatible auth proxy, check the admin URL and whether the proxy is running")
	}
	if profile != "" && remote.AuthProfile() != profile {
		return nil, fmt.Errorf("auth proxy profile differs from the selected profile, check --auth-profile and [proxy] admin_url")
	}
	if !remote.sessionControl {
		return nil, fmt.Errorf("auth proxy console unavailable, use a matching proxy with a separate protected admin listener")
	}
	return remote, nil
}

func (r *RemoteProxy) ProxyStatus(ctx context.Context) (ProxyStatus, error) {
	var status ProxyStatus
	err := r.consoleRequest(ctx, "/admin/status", nil, &status)
	if err == nil && (status.Profile != r.profileName || status.ObservedAt.IsZero() || status.Sessions == nil) {
		return ProxyStatus{}, fmt.Errorf("auth proxy changed or sent an incomplete status, reconnect")
	}
	return status, err
}

func (r *RemoteProxy) InspectSession(ctx context.Context, name string) (SessionDetail, error) {
	var d SessionDetail
	err := r.consoleRequest(ctx, "/admin/session?container="+url.QueryEscape(name), nil, &d)
	if err == nil && (d.Container != name || d.Revision == "" || d.ObservedAt.IsZero() || d.Profile != r.profileName) {
		return SessionDetail{}, fmt.Errorf("invalid auth proxy session response")
	}
	return d, err
}

func (r *RemoteProxy) ControlSession(ctx context.Context, change SessionChange) error {
	if !change.valid() {
		return fmt.Errorf("invalid session change")
	}
	return r.consoleRequest(ctx, "/admin/session", &change, nil)
}

func (r *RemoteProxy) consoleRequest(ctx context.Context, path string, change *SessionChange, out any) error {
	method := http.MethodGet
	var data []byte
	if change != nil {
		data, _ = json.Marshal(change)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, r.adminURL+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("invalid auth proxy admin request")
	}
	req.Header.Set(r.adminSecretHeader, r.adminSecret)
	if change != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		if change != nil {
			return fmt.Errorf("auth proxy change outcome unknown, inspect the session before retrying")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("auth proxy is unavailable, check the admin listener")
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("auth proxy denied access, check the admin secret")
	case http.StatusNotFound:
		return fmt.Errorf("session missing or expired, refresh proxy status")
	case http.StatusConflict:
		return fmt.Errorf("session changed or action rejected, refresh and check the session, credentials and audit storage")
	}
	if change != nil && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if change == nil && resp.StatusCode == http.StatusOK {
		if err := strictjson.Decode(resp.Body, 16<<20, out); err != nil {
			return fmt.Errorf("invalid or oversized auth proxy response")
		}
		return nil
	}
	return fmt.Errorf("auth proxy console failed (HTTP %d)", resp.StatusCode)
}
