package authproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

// Only the verified launch path can bind a worker to a lease. Requests on
// the data listener cannot choose the worker name, ID, agent or request ID.
type ApprovalBinder interface {
	SupportsBackgroundApprovals() bool
	BindApprovals(ctx context.Context, name, token, workerID, agent string) error
}

type approvalBinding struct {
	Worker   string `json:"worker"`
	Token    string `json:"token"`
	WorkerID string `json:"worker_id"`
	Agent    string `json:"agent"`
}

func (p *Proxy) SupportsBackgroundApprovals() bool {
	return !p.cfg.isEgress() && !p.cfg.BrokerOnly && p.cfg.AdminListenAddr != "" && p.cfg.AdminSecret != ""
}

func (p *Proxy) BindApprovals(ctx context.Context, name, token, workerID, agent string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	rec := p.tokens[name]
	if !p.SupportsBackgroundApprovals() || !approval.ValidWorkerID(workerID) || !rec.live(time.Now()) || token == "" || rec.Token != token || rec.approvalWorker != "" {
		return fmt.Errorf("invalid or inactive worker approval binding")
	}
	switch agent {
	case "codex":
		if !providerRouteAllowed(rec.Identity.Provider, "/v1/responses") {
			return errors.New("wrong worker provider")
		}
	case "claude":
		if !providerRouteAllowed(rec.Identity.Provider, "/anthropic/v1/messages") {
			return errors.New("wrong worker provider")
		}
	default:
		return errors.New("invalid agent")
	}
	rec.approvalWorker, rec.approvalAgent = workerID, agent
	return nil
}

// pendingApproval lives only while the originating HTTP call and the exact
// authenticated lease are both live. All state is protected by Proxy.mu.
type pendingApproval struct {
	request  approval.Request
	lease    context.Context
	caller   context.Context
	answer   chan string
	deciding bool
}

func (p *Proxy) activeApprovalLocked(q *pendingApproval, now time.Time) bool {
	if q == nil || p.stopped || q.caller.Err() != nil || q.lease.Err() != nil || !now.Before(q.request.ExpiresAt) {
		return false
	}
	rec := p.tokens[q.request.Worker]
	return rec.live(now) && rec.context == q.lease && rec.approvalWorker == q.request.WorkerID
}

func (p *Proxy) enqueueApproval(r *http.Request, rec *tokenRecord, lease context.Context, token string, action approvalwire.Action) (*pendingApproval, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now().UTC()
	if p.liveWorkerLocked(r, token, now) != rec || rec.context != lease || rec.approvalWorker == "" || r.Context().Err() != nil || p.stopped {
		return nil, http.StatusUnauthorized
	}
	// Bound outstanding data even for a buggy or malicious client.
	if len(p.approvals) >= 256 {
		return nil, http.StatusTooManyRequests
	}
	count := 0
	for _, q := range p.approvals {
		if q.lease == lease {
			count++
		}
	}
	if count >= approvalwire.MaxParallel {
		return nil, http.StatusTooManyRequests
	}
	expires := now.Add(approvalwire.Timeout)
	if rec.ExpiresAt.Before(expires) {
		expires = rec.ExpiresAt.UTC()
	}
	if !rec.transportExpiresAt.IsZero() && rec.transportExpiresAt.Before(expires) {
		expires = rec.transportExpiresAt.UTC()
	}
	if deadline, ok := r.Context().Deadline(); ok && deadline.Before(expires) {
		expires = deadline.UTC()
	}
	var key [16]byte
	_, _ = rand.Read(key[:])
	summary := approval.Summary{ID: hex.EncodeToString(key[:]), WorkerID: rec.approvalWorker, Worker: rec.ContainerName, Agent: rec.approvalAgent, Kind: action.Kind, CreatedAt: now, ExpiresAt: expires}
	q := &pendingApproval{request: approval.Request{Summary: summary, Tool: action.Tool, Details: action.Details}, lease: lease, caller: r.Context(), answer: make(chan string, 1)}
	if p.approvals == nil {
		p.approvals = make(map[string]*pendingApproval)
	}
	p.approvals[summary.ID] = q
	return q, 0
}

// handleApproval is deliberately one-way. No admin operations are registered
// on this listener. It never forwards an approval payload to the provider.
func (p *Proxy) handleApproval(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(r.Header.Values("X-Codex-Token")) != 1 || r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	token := r.Header.Get("X-Codex-Token")
	p.mu.RLock()
	rec := p.liveWorkerLocked(r, token, time.Now())
	if rec == nil || rec.approvalWorker == "" {
		p.mu.RUnlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	lease, agent := rec.context, rec.approvalAgent
	p.mu.RUnlock()
	var action approvalwire.Action
	if strictjson.Decode(r.Body, approvalwire.MaxBytes, &action) != nil ||
		!action.Valid(agent) || strings.Contains(action.Tool, token) || bytes.Contains(action.Details, []byte(token)) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	q, status := p.enqueueApproval(r, rec, lease, token, action)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	defer func() { p.mu.Lock(); delete(p.approvals, q.request.ID); p.mu.Unlock() }()
	timer := time.NewTimer(time.Until(q.request.ExpiresAt))
	defer timer.Stop()
	answer := approval.Deny
	select {
	case <-timer.C:
	case <-lease.Done():
	case <-r.Context().Done():
		return
	case value := <-q.answer:
		p.mu.RLock()
		if p.activeApprovalLocked(q, time.Now()) {
			answer = value
		}
		p.mu.RUnlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(approvalwire.Answer{Decision: answer})
}

func (p *Proxy) ListApprovals(ctx context.Context, worker string) ([]approval.Summary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(worker) > 255 || !utf8.ValidString(worker) {
		return nil, errors.New("invalid worker filter")
	}
	list := []approval.Summary{}
	p.mu.RLock()
	now := time.Now()
	for _, q := range p.approvals {
		if !q.deciding && p.activeApprovalLocked(q, now) && (worker == "" || worker == q.request.Worker || worker == q.request.WorkerID) {
			list = append(list, q.request.Summary)
		}
	}
	p.mu.RUnlock()
	slices.SortFunc(list, func(a, b approval.Summary) int {
		if cmp := a.CreatedAt.Compare(b.CreatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return list, nil
}

func (p *Proxy) GetApproval(ctx context.Context, id string) (approval.Request, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return approval.Request{}, err
	}
	q := p.approvals[id]
	if !p.activeApprovalLocked(q, time.Now()) || q.deciding {
		return approval.Request{}, approval.ErrStale
	}
	v := q.request
	v.Details = bytes.Clone(v.Details)
	return v, nil
}

// Serialize answers to a single ID, never credentials I/O under p.mu.
// A pause, replacement or cancellation can still win during the checks.
func (p *Proxy) DecideApproval(ctx context.Context, d approval.Decision) (approval.Receipt, error) {
	if !d.Valid() {
		return approval.Receipt{}, errors.New("invalid approval decision")
	}
	p.mu.Lock()
	q := p.approvals[d.ID]
	if !p.activeApprovalLocked(q, time.Now()) || q.deciding || q.request.WorkerID != d.WorkerID {
		p.mu.Unlock()
		return approval.Receipt{}, approval.ErrStale
	}
	q.deciding = true
	p.mu.Unlock()
	err := p.checkDecision(ctx, d)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		q.deciding = false
		return approval.Receipt{}, err
	}
	if err = ctx.Err(); err != nil {
		q.deciding = false
		return approval.Receipt{}, err
	}
	now := time.Now().UTC()
	if p.approvals[d.ID] != q || !p.activeApprovalLocked(q, now) {
		return approval.Receipt{}, approval.ErrStale
	}
	delete(p.approvals, d.ID)
	q.answer <- d.Choice
	return approval.Receipt{Decision: d, DecidedAt: now}, nil
}

func (p *Proxy) checkDecision(ctx context.Context, d approval.Decision) (err error) {
	subject := d.WorkerID + "/" + d.ID
	if d.Choice == approval.Deny {
		finish := p.auditRestrictive("agent_deny", subject)
		defer func() { finish(err) }()
		return ctx.Err()
	}
	finish, err := p.auditBegin("agent_approve", subject)
	if err != nil {
		return err
	}
	defer auditResult(finish, &err)
	if err = p.checkCaseGenerationContext(ctx); err != nil {
		return errors.New("cannot verify current proxy credentials")
	}
	return ctx.Err()
}
