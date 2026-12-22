package authproxy

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/buildinfo"
	"github.com/pacificbelt30/codex-dock/internal/netquota"
	"github.com/pacificbelt30/codex-dock/internal/usage"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/identity"
)

// ConsoleService is the host operator's view. It cannot issue credentials,
// restore a retired placeholder, or execute commands inside the proxy.
type ConsoleService interface {
	ProxyStatus(context.Context) (ProxyStatus, error)
	InspectSession(context.Context, string) (SessionDetail, error)
	ControlSession(context.Context, SessionChange) error
}

// These projections are deliberately separate from Config, tokenRecord and
// Identity. Never serialize credentials, connection versions or broker targets.
type ProviderStatus struct {
	Mode        string    `json:"mode"`
	Refreshable bool      `json:"refreshable"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
}

type ProxyStatus struct {
	Version          string          `json:"version"`
	StartedAt        time.Time       `json:"started_at"`
	ObservedAt       time.Time       `json:"observed_at"`
	Source           string          `json:"source"`
	Profile          string          `json:"profile,omitempty"`
	Revoked          bool            `json:"revoked"`
	OpenAI           ProviderStatus  `json:"openai"`
	Anthropic        ProviderStatus  `json:"anthropic"`
	WorkerMTLS       bool            `json:"worker_mtls"`
	DefaultTTL       int             `json:"default_ttl_seconds"`
	AllowedModels    []string        `json:"allowed_models,omitempty"`
	BrokerRoutes     int             `json:"broker_routes"`
	UsageLedger      bool            `json:"usage_ledger"`
	Audit            bool            `json:"audit"`
	UpstreamProxy    bool            `json:"upstream_proxy"`
	BlockPrivate     bool            `json:"block_private"`
	NetworkResources netquota.Limits `json:"network_resources"`
	Sessions         []Session       `json:"sessions"`
}

type Session struct {
	Container     string    `json:"container"`
	Revision      string    `json:"revision"`
	Provider      string    `json:"provider"`
	State         string    `json:"state"`
	IssuedAt      time.Time `json:"issued_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	MTLSBound     bool      `json:"mtls_bound"`
	MTLSExpiresAt time.Time `json:"mtls_expires_at,omitzero"`
	Restricted    bool      `json:"model_policy_active"`
	Metered       bool      `json:"metered"`
	Requests      int64     `json:"requests"`
	InFlight      int64     `json:"in_flight"`
	LastRequestAt time.Time `json:"last_request_at,omitzero"`
}

type SessionDetail struct {
	Session
	ObservedAt  time.Time             `json:"observed_at"`
	Profile     string                `json:"profile,omitempty"`
	WorkerMTLS  bool                  `json:"worker_mtls"`
	ProxyModels []string              `json:"proxy_models,omitempty"`
	ModelPolicy *identity.ModelPolicy `json:"model_policy,omitempty"`
	Usage       *usage.Snapshot       `json:"usage,omitempty"`
}

type SessionChange struct {
	Container string `json:"container"`
	Revision  string `json:"revision"`
	Action    string `json:"action"`
}

const (
	SessionActive     = "active"
	SessionPaused     = "paused"
	SessionUnbound    = "unbound"
	SessionTLSExpired = "tls-expired"

	Pause      = "pause"
	Resume     = "resume"
	Disconnect = "disconnect"
	Revoke     = "revoke"
)

func (c SessionChange) valid() bool {
	return c.Container != "" && len(c.Container) <= 255 && c.Revision != "" &&
		(c.Action == Pause || c.Action == Resume || c.Action == Disconnect || c.Action == Revoke)
}

func oauthStatus(refresh bool, expires time.Time) ProviderStatus {
	if expires.Year() < 1970 || expires.Year() > 9999 || expires.UnixMilli() == 0 {
		expires = time.Time{}
	}
	return ProviderStatus{Mode: "oauth", Refreshable: refresh, ExpiresAt: expires.UTC()}
}

// state is called on unexpired records with p.mu held.
func (rec *tokenRecord) state(now time.Time, mtls bool) string {
	switch {
	case rec.paused:
		return SessionPaused
	case mtls && rec.transportKeyHash == "":
		return SessionUnbound
	case mtls && !now.Before(rec.transportExpiresAt):
		return SessionTLSExpired
	default:
		return SessionActive
	}
}

// session is called with p.mu held. Counters describe authenticated AI and
// broker requests, including policy denials, independently of durable usage.
func (rec *tokenRecord) session(now time.Time, mtls bool) Session {
	s := Session{
		Container: rec.ContainerName, Revision: rec.revision, Provider: rec.Identity.Provider,
		State: rec.state(now, mtls), IssuedAt: rec.IssuedAt.UTC(), ExpiresAt: rec.ExpiresAt.UTC(),
		MTLSExpiresAt: rec.transportExpiresAt,
		MTLSBound:     rec.transportKeyHash != "", Restricted: rec.ModelPolicy != nil,
		Metered: rec.UsagePolicy != nil, InFlight: rec.inFlight.Load(), Requests: rec.requests.Load(),
	}
	if s.Provider == "" {
		s.Provider = "any"
	}
	if last := rec.lastRequest.Load(); last != 0 {
		s.LastRequestAt = time.Unix(0, last).UTC()
	}
	return s
}

func (p *Proxy) ProxyStatus(ctx context.Context) (ProxyStatus, error) {
	if err := ctx.Err(); err != nil {
		return ProxyStatus{}, err
	}
	p.mu.RLock()
	now := time.Now()
	s := ProxyStatus{
		Version: buildinfo.Version, StartedAt: p.startedAt, ObservedAt: now.UTC(),
		Source: "host", Profile: p.cfg.ProfileName, Revoked: p.caseRevoked,
		WorkerMTLS: p.WorkerTransportEnabled(), DefaultTTL: p.cfg.TokenTTL,
		AllowedModels: slices.Clone(p.cfg.AllowedModels), BrokerRoutes: len(p.cfg.CredentialRoutes),
		UsageLedger: p.usageLedger != nil, Audit: p.auditJournal() != nil,
		UpstreamProxy: p.upstreamProxy != nil, BlockPrivate: p.cfg.BlockPrivate,
		NetworkResources: p.cfg.NetworkResources, Sessions: make([]Session, 0, len(p.tokens)),
	}
	switch {
	case s.Profile != "":
		s.Source = "profile"
	case p.cfg.CaseID != "":
		s.Source = "case"
	case p.cfg.BrokerOnly:
		s.Source = "broker"
	}
	s.OpenAI.Mode, s.Anthropic.Mode = "unavailable", "unavailable"
	if oauth := p.oauthCreds; oauth != nil {
		s.OpenAI = oauthStatus(oauth.RefreshToken != "", time.Unix(oauth.ExpiresAt, 0))
	} else if p.apiKey != "" {
		s.OpenAI.Mode = "api-key"
	}
	if oauth := p.anthropicOAuth; oauth != nil {
		s.Anthropic = oauthStatus(oauth.RefreshToken != "", time.UnixMilli(oauth.ExpiresAt))
	} else if p.anthropicAPIKey != "" {
		s.Anthropic.Mode = "api-key"
	}
	for _, rec := range p.tokens {
		if now.Before(rec.ExpiresAt) {
			s.Sessions = append(s.Sessions, rec.session(now, s.WorkerMTLS))
		}
	}
	p.mu.RUnlock()
	slices.SortFunc(s.Sessions, func(a, b Session) int { return strings.Compare(a.Container, b.Container) })
	return s, nil
}

func (p *Proxy) InspectSession(ctx context.Context, name string) (SessionDetail, error) {
	if err := ctx.Err(); err != nil {
		return SessionDetail{}, err
	}
	p.mu.RLock()
	rec := p.tokens[name]
	now := time.Now()
	if rec == nil || !now.Before(rec.ExpiresAt) {
		p.mu.RUnlock()
		return SessionDetail{}, fmt.Errorf("session missing or expired")
	}
	d := SessionDetail{
		Session: rec.session(now, p.WorkerTransportEnabled()), ObservedAt: now.UTC(), Profile: p.cfg.ProfileName, WorkerMTLS: p.WorkerTransportEnabled(),
		ProxyModels: slices.Clone(p.cfg.AllowedModels), ModelPolicy: rec.ModelPolicy.Clone(),
	}
	key := rec.usageKey
	p.mu.RUnlock()

	// The ledger takes its own lock. Read by the captured execution key so a
	// concurrent replacement cannot make this display another worker's budget.
	if d.Metered {
		if snapshot, err := p.usageLedger.Inspect(key); err == nil {
			d.Usage = &snapshot
		}
	}
	return d, nil
}

// The caller holds p.mu. A revocation can always supersede a pending resume.
func (p *Proxy) reviewedSessionLocked(ctx context.Context, c SessionChange) (*tokenRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec := p.tokens[c.Container]
	if rec == nil || rec.revision != c.Revision || !time.Now().Before(rec.ExpiresAt) ||
		p.stopped || p.caseRevoked || p.revokedRuns[rec.Identity] {
		return nil, fmt.Errorf("session changed or expired")
	}
	if c.Action != Revoke && (rec.resuming || rec.paused != (c.Action == Resume)) {
		return nil, fmt.Errorf("action does not match current session state")
	}
	return rec, nil
}

func (p *Proxy) approveResume(ctx context.Context, name string) (err error) {
	finish, err := p.auditBegin("permission_change", name)
	if err != nil {
		return err
	}
	defer auditResult(finish, &err)
	if err := p.checkCaseGenerationContext(ctx); err != nil {
		return fmt.Errorf("cannot verify current proxy credentials")
	}
	return ctx.Err()
}

// ControlSession applies to exactly the reviewed lease and state. The original
// expiry, identity, TLS binding and usage key never change on pause/resume.
func (p *Proxy) ControlSession(ctx context.Context, c SessionChange) (err error) {
	if !c.valid() {
		return fmt.Errorf("invalid session change")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.Action == Resume {
		// Reserve this attempt, keeping the worker blocked until the credential
		// check and both audit writes finish. Never hold p.mu across store I/O.
		p.mu.Lock()
		rec, err := p.reviewedSessionLocked(ctx, c)
		if err != nil {
			p.mu.Unlock()
			return err
		}
		rec.resuming = true
		p.mu.Unlock()
		err = p.approveResume(ctx, c.Container)
		p.mu.Lock()
		rec.resuming = false
		if err != nil {
			p.mu.Unlock()
			return err
		}
	} else {
		action := "permission_change"
		if c.Action == Revoke {
			action = "revoke"
		}
		finish := p.auditRestrictive(action, c.Container)
		defer func() { finish(err) }()
		p.mu.Lock()
	}
	defer p.mu.Unlock()

	// Revocation, expiry or replacement may have won while doing I/O.
	rec, err := p.reviewedSessionLocked(ctx, c)
	if err != nil {
		return err
	}
	if c.Action == Revoke {
		p.removeTokenLocked(c.Container)
		return nil
	}
	rec.cancel()
	rec.paused = c.Action == Pause
	rec.revision = rand.Text()
	if !rec.paused {
		rec.context, rec.cancel = context.WithDeadline(context.Background(), rec.ExpiresAt)
	}
	return nil
}
