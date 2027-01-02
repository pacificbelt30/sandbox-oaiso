package authproxy

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/usage"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

// Findings are computed from one observation. They are not external probes.
// A historical failure carries its own timestamp, never a raw provider body.
type Finding struct {
	Level            string    `json:"level"`
	Code             string    `json:"code"`
	Container        string    `json:"container,omitempty"`
	Provider         string    `json:"provider,omitempty"`
	Message          string    `json:"message"`
	At               time.Time `json:"at,omitzero"`
	ExpiresAt        time.Time `json:"expires_at,omitzero"`
	Used             int64     `json:"used,omitempty"`
	Limit            int64     `json:"limit,omitempty"`
	ThresholdPercent int       `json:"threshold_percent,omitempty"`
	Status           int       `json:"status,omitempty"`
	Route            string    `json:"route,omitempty"`
}

const (
	warning  = "warning"
	critical = "critical"
)

// expiry warnings stay visible until the lease changes or is removed.
func (m *Monitor) expiry(now, expires time.Time, name, provider, kind string) {
	if expires.IsZero() || expires.Sub(now) > 15*time.Minute {
		return
	}
	f := Finding{Container: name, Provider: provider, Level: warning, Code: kind + "_expiring", ExpiresAt: expires.UTC()}
	when := "expires"
	if expires.Sub(now) <= 5*time.Minute {
		f.Level = critical
	}
	if !now.Before(expires) {
		when = "expired"
		f.Code = kind + "_expired"
	}
	f.Message = fmt.Sprintf("%s %s at %s", kind, when, expires.UTC().Format(time.RFC3339))
	m.Alerts = append(m.Alerts, f)
}

func (m *Monitor) provider(now time.Time, provider string, status ProviderStatus) {
	if status.Mode != "oauth" {
		return
	}
	m.expiry(now, status.ExpiresAt, "", provider, "oauth")
	if status.ExpiresAt.IsZero() {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: "info", Provider: provider, Code: "oauth_expiry_unknown", Message: "Expiry is unknown. Check the configured profile."})
	} else if !now.Before(status.ExpiresAt) {
		hint := "Refresh is unavailable. Check the provider login."
		if status.Refreshable {
			hint = "Refresh credentials are loaded. A successful refresh has not been verified."
		}
		m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Provider: provider, Code: "oauth_refresh_needed", Message: hint})
	}
}

func (m *Monitor) checkModels(name string, proxy []string, worker *identity.ModelPolicy) {
	if worker == nil {
		return
	}
	for _, id := range worker.AllowedModels {
		if len(proxy) == 0 || slices.Contains(proxy, id) {
			return
		}
	}
	m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Container: name, Code: "no_allowed_models",
		Message: "No model satisfies both policies. Inspect the proxy and worker allowlists."})
}

func (s *ProxyStatus) checkProviders(now time.Time) {
	m := s.Monitor
	m.provider(now, "openai", s.OpenAI)
	m.provider(now, "anthropic", s.Anthropic)
	if s.Revoked {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: critical, Code: "credentials_revoked", Message: "Proxy credentials revoked. Check the selected credential source."})
		return
	}
	// A broker-only session can be useful without a default AI credential.
	if s.BrokerRoutes != 0 || s.Source == "broker" {
		return
	}
	if s.OpenAI.Mode == "unavailable" && s.Anthropic.Mode == "unavailable" {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: critical, Code: "no_credentials", Message: "No AI credentials are loaded. Check the selected profile or host login."})
		return
	}
	for _, w := range s.Sessions {
		if w.Provider == "openai" && s.OpenAI.Mode == "unavailable" || w.Provider == "anthropic" && s.Anthropic.Mode == "unavailable" {
			m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Code: "provider_unavailable", Container: w.Container,
				Message: "No credentials are loaded for this worker's provider. Check the selected profile."})
		}
	}
}

func (m *Monitor) checkBudget(name, resource string, used, limit int64) {
	if limit <= 0 {
		return
	}
	// ceil(limit * percent / 100), without overflowing an int64 limit.
	reached := func(percent int64) bool { return used >= limit/100*percent+(limit%100*percent+99)/100 }
	level, threshold := warning, 80
	switch {
	case used >= limit:
		level, threshold = critical, 100
	case reached(90):
		level, threshold = critical, 90
	case !reached(80):
		return
	}
	m.Alerts = append(m.Alerts, Finding{Container: name, Level: level, Code: fmt.Sprintf("budget_%s_%d", resource, threshold),
		Used: used, Limit: limit, ThresholdPercent: threshold,
		Message: fmt.Sprintf("%s at least %d%% (%d/%d)", resource, threshold, used, limit)})
}

func (m *Monitor) checkSession(now time.Time, s Session, mtls bool, budget *usage.Snapshot) {
	name := s.Container
	m.expiry(now, s.ExpiresAt, name, "", "session")
	m.expiry(now, s.MTLSExpiresAt, name, "", "mtls")
	if s.State == SessionPaused {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: "info", Code: "paused", Container: name, Message: "Paused. Review the session before resuming."})
	}
	if mtls && !s.MTLSBound {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Code: "mtls_unbound", Container: name, Message: "No worker certificate. Check worker startup and binding."})
	}
	if mtls && s.MTLSBound && !now.Before(s.MTLSExpiresAt) {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: critical, Code: "mtls_renewal_required", Container: name, Message: "The bound certificate expired. Restart the worker to obtain a new binding."})
	}
	if s.Traffic != nil {
		m.lastFailure(now, s.Traffic.LastFailure)
	}
	if !s.Metered {
		return
	}
	if budget == nil || budget.Indeterminate {
		m.Alerts = append(m.Alerts, Finding{Level: critical, Code: "usage_unavailable", Container: name, Message: "Usage unavailable or indeterminate. Check the ledger before retrying."})
		if budget == nil {
			return
		}
	}
	p := budget.Policy
	m.checkBudget(name, "requests", budget.Requests, p.MaxRequests)
	m.checkBudget(name, "tokens", budget.Tokens, p.MaxTokens)
	m.checkBudget(name, "bytes", budget.Bytes, p.MaxBytes)
	concurrency := p.MaxConcurrent
	if concurrency == 0 && p.MaxTokens > 0 {
		concurrency = 1
	}
	if concurrency > 0 && budget.Active >= concurrency {
		m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Container: name, Code: "concurrent_limit", Message: "All concurrent slots are in use. Wait for an active request to finish."})
	}
}

// Keep an unauthenticated rejection visible after an unrelated worker fails.
// Only report the latest occurrence of each fixed reason in retained history.
func (m *Monitor) anonymousFailures(now time.Time) {
	seen := make(map[string]bool)
	for i := len(m.Events) - 1; i >= 0; i-- {
		e := &m.Events[i]
		if e.Container != "" || e.Reason == "" || seen[e.Reason] {
			continue
		}
		seen[e.Reason] = true
		m.lastFailure(now, e)
	}
}

func (m *Monitor) lastFailure(now time.Time, e *ConsoleEvent) {
	if e == nil || now.Sub(e.At) > 5*time.Minute {
		return
	}
	hint := "Check upstream availability."
	switch e.Reason {
	case "worker_auth":
		hint = "A worker credential was rejected. Check session expiry, pause state and mTLS binding."
	case "usage_limit":
		hint = "Check the execution budget and concurrent requests."
	case "usage_byte_limit":
		hint = "The combined request and response byte limit interrupted this transfer."
	case "usage_state_unavailable":
		hint = "Check the usage ledger."
	case "upstream_auth", "oauth_refresh", "broker_credentials":
		hint = "Check provider credentials and refresh state."
	case "upstream_rate_limit":
		hint = "The upstream limited requests. Check the provider quota and retry delay."
	case "broker_scope":
		hint = "Check broker route permissions."
	case "model_not_allowed":
		hint = "Compare the selected model with the proxy and worker allowlists."
	case "request_error":
		hint = "Check the request format and route."
	case "websocket_handshake":
		hint = "Check the upstream connection and WebSocket upgrade."
	case "stream_error":
		hint = "Check the connection and execution byte limit."
	default:
		if strings.HasPrefix(e.Reason, "model_policy_") {
			hint = "Check the model, route and request format against the model policy."
		}
		if strings.HasPrefix(e.Reason, "usage_policy_") {
			hint = "Check whether this endpoint supports the execution budget."
		}
	}
	m.Diagnostics = append(m.Diagnostics, Finding{Level: warning, Container: e.Container, At: e.At, Code: e.Reason, Status: e.Status, Route: e.Route,
		Message: fmt.Sprintf("Recent %s request (HTTP %d). %s", e.Route, e.Status, hint)})
}

func (m *Monitor) sortFindings() {
	// Keep critical conditions visible first. Session iteration order is stable.
	slices.SortStableFunc(m.Alerts, func(a, b Finding) int { return strings.Compare(a.Level, b.Level) })
}

// FilterFindings selects worker and applicable provider findings without changing the observation.
func FilterFindings(findings []Finding, name, provider string) []Finding {
	results := []Finding{}
	for _, f := range findings {
		// Unattributed failures are deliberately never assigned to a worker.
		if name == "" || f.Container == name || f.Provider != "" && (provider == "any" || provider == f.Provider) || f.Code == "credentials_revoked" || f.Code == "no_credentials" {
			results = append(results, f)
		}
	}
	return results
}
