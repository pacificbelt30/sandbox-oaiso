package authproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

const approvalPath = "/admin/approvals"

func (p *Proxy) handleApprovalBind(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var b approvalBinding
	if r.URL.RawQuery != "" || strictjson.Decode(r.Body, 4096, &b) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if p.BindApprovals(r.Context(), b.Worker, b.Token, b.WorkerID, b.Agent) != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *Proxy) handleAdminApprovals(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.requireAdmin(w, r) {
		return
	}
	var out any
	var err error
	switch r.Method {
	case http.MethodGet:
		query, e := url.ParseQuery(r.URL.RawQuery)
		switch {
		case e != nil:
			w.WriteHeader(http.StatusBadRequest)
			return
		case len(query) == 0:
			out, err = p.ListApprovals(r.Context(), "")
		case len(query) == 1 && len(query["worker"]) == 1 && query.Get("worker") != "":
			out, err = p.ListApprovals(r.Context(), query.Get("worker"))
		case len(query) == 1 && len(query["id"]) == 1 && approval.ValidID(query.Get("id")):
			out, err = p.GetApproval(r.Context(), query.Get("id"))
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	case http.MethodPost:
		var d approval.Decision
		if r.URL.RawQuery != "" || strictjson.Decode(r.Body, 4096, &d) != nil || !d.Valid() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err = p.DecideApproval(r.Context(), d)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if errors.Is(err, approval.ErrStale) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (r *RemoteProxy) SupportsBackgroundApprovals() bool { return r.backgroundApprovals }

func (r *RemoteProxy) BindApprovals(ctx context.Context, name, token, workerID, agent string) error {
	return r.approvalRequest(ctx, "/bind", approvalBinding{Worker: name, Token: token, WorkerID: workerID, Agent: agent}, nil)
}

func (r *RemoteProxy) ListApprovals(ctx context.Context, worker string) ([]approval.Summary, error) {
	suffix := ""
	if worker != "" {
		suffix = "?worker=" + url.QueryEscape(worker)
	}
	var values []approval.Summary
	if err := r.approvalRequest(ctx, suffix, nil, &values); err != nil {
		return nil, err
	}
	if values == nil || len(values) > 256 {
		return nil, errors.New("invalid approval list")
	}
	for _, v := range values {
		if !validSummary(v) || worker != "" && v.WorkerID != worker && v.Worker != worker {
			return nil, errors.New("invalid approval summary")
		}
	}
	return values, nil
}

func validSummary(s approval.Summary) bool {
	return approval.ValidID(s.ID) && approval.ValidWorkerID(s.WorkerID) && s.Worker != "" && len(s.Worker) <= 255 &&
		(s.Agent == "codex" || s.Agent == "claude") && s.Kind != "" && !s.CreatedAt.IsZero() && s.CreatedAt.Before(s.ExpiresAt)
}

func (r *RemoteProxy) GetApproval(ctx context.Context, id string) (approval.Request, error) {
	var v approval.Request
	if !approval.ValidID(id) {
		return v, errors.New("expected a full approval request ID")
	}
	if err := r.approvalRequest(ctx, "?id="+id, nil, &v); err != nil {
		return approval.Request{}, err
	}
	a := approvalwire.Action{Kind: v.Kind, Tool: v.Tool, Details: v.Details}
	if id != v.ID || !validSummary(v.Summary) || !a.Valid(v.Agent) {
		return approval.Request{}, errors.New("invalid approval details")
	}
	return v, nil
}

func (r *RemoteProxy) DecideApproval(ctx context.Context, d approval.Decision) (approval.Receipt, error) {
	var v approval.Receipt
	if !d.Valid() {
		return v, errors.New("invalid approval decision")
	}
	if err := r.approvalRequest(ctx, "", d, &v); err != nil {
		return approval.Receipt{}, err
	}
	if v.Decision != d || v.DecidedAt.IsZero() {
		return approval.Receipt{}, approval.ErrOutcomeUnknown
	}
	return v, nil
}

func (r *RemoteProxy) approvalRequest(ctx context.Context, suffix string, body, out any) error {
	if !r.SupportsBackgroundApprovals() {
		return errors.New("background approvals require a matching auth proxy with a separate, authenticated admin listener")
	}
	method := http.MethodGet
	var data []byte
	if body != nil {
		method = http.MethodPost
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return errors.New("invalid approval request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, r.adminURL+approvalPath+suffix, bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid approval endpoint")
	}
	req.Header.Set(r.adminSecretHeader, r.adminSecret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		if body != nil {
			return approval.ErrOutcomeUnknown
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("cannot reach the approval API")
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusConflict:
		return approval.ErrStale
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("approval API denied access, check the proxy admin secret")
	case http.StatusNoContent:
		if out == nil {
			return nil
		}
	case http.StatusOK:
		if out != nil && strictjson.Decode(resp.Body, 1<<20, out) == nil {
			return nil
		}
	}
	if body != nil {
		return approval.ErrOutcomeUnknown
	}
	return fmt.Errorf("approval API returned an invalid response (HTTP %d)", resp.StatusCode)
}
