package authproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

const approvalBody = `{"kind":"command","tool":"exec","details":{"command":"echo confidential-action","cwd":"/workspace"}}`

type approvalHTTPResult struct {
	status int
	body   string
	err    error
}

func postAction(ctx context.Context, client *http.Client, endpoint, token, body string) <-chan approvalHTTPResult {
	result := make(chan approvalHTTPResult, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+approvalwire.Path, strings.NewReader(body))
		req.Header.Set("X-Codex-Token", token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			result <- approvalHTTPResult{err: err}
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		result <- approvalHTTPResult{status: resp.StatusCode, body: string(data), err: err}
	}()
	return result
}

func waitForApprovals(t *testing.T, svc approval.Service, worker string, count int) []approval.Summary {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for {
		reqs, err := svc.ListApprovals(ctx, worker)
		if err != nil {
			t.Fatalf("listing approvals for %q: %v", worker, err)
		}
		if len(reqs) == count {
			return reqs
		}
		select {
		case <-ctx.Done():
			t.Fatalf("expected %d approvals, got %d", count, len(reqs))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func checkAnswer(t *testing.T, ch <-chan approvalHTTPResult, want string) {
	t.Helper()
	select {
	case res := <-ch:
		var actual approvalwire.Answer
		if res.status != 200 || res.err != nil || json.Unmarshal([]byte(res.body), &actual) != nil || actual.Decision != want {
			t.Fatalf("worker response %d %v (expected %s)", res.status, res.err, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive a decision")
	}
}

func bindWorker(t *testing.T, p *Proxy, c *RemoteProxy, name, id string) string {
	t.Helper()
	token, err := p.IssueToken(name, 90)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.BindApprovals(t.Context(), name, token, id, "codex"); err != nil {
		t.Fatal(err)
	}
	return token
}

func TestApprovalBoundaryAndConcurrentDecision(t *testing.T) {
	p := meteredProxy(t)
	c := testConsole(t, p).(*RemoteProxy)
	ctx := t.Context()
	id, otherID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	token := bindWorker(t, p, c, "first", id)
	other := bindWorker(t, p, c, "second", otherID)
	if err := c.BindApprovals(ctx, "first", token, otherID, "codex"); err == nil {
		t.Fatal("existing binding changed")
	}
	unbound, err := p.IssueToken("unbound", 60)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"", p.cfg.AdminSecret, unbound} {
		if res := <-postAction(ctx, http.DefaultClient, p.Endpoint(), tok, approvalBody); res.status != 401 {
			t.Fatal("unbound credential submitted a request", res.status)
		}
	}
	for _, bad := range []string{`{}`, approvalBody + `{}`, strings.Replace(approvalBody, "command", "tool", 1), strings.Replace(approvalBody, `"tool"`, `"Worker":"second","tool"`, 1),
		strings.Replace(approvalBody, "confidential-action", token, 1), strings.Replace(approvalBody, "confidential-action", strings.Repeat("x", approvalwire.MaxBytes), 1),
		`{"kind":"command","tool":"exec","details":{"command":"echo","Command":"other"}}`} {
		if res := <-postAction(ctx, http.DefaultClient, p.Endpoint(), token, bad); res.status != 400 {
			t.Fatal("invalid guest action", res.status)
		}
	}
	first := postAction(ctx, http.DefaultClient, p.Endpoint(), token, approvalBody)
	second := postAction(ctx, http.DefaultClient, p.Endpoint(), other, approvalBody)
	all := waitForApprovals(t, c, "", 2)
	encoded, _ := json.Marshal(all)
	if bytes.Contains(encoded, []byte("confidential-action")) || bytes.Contains(encoded, []byte(token)) {
		t.Fatal("sensitive list data")
	}
	// The same admin client can monitor one worker while requests are pending.
	status, err := ReadStatus(ctx, c, StatusQuery{View: ViewTraffic, Worker: "first"})
	if err != nil || len(status.Sessions) != 1 || status.Sessions[0].Container != "first" {
		t.Fatal("worker-scoped status unavailable during approval", err)
	}
	statusJSON, err := json.Marshal(status)
	if err != nil || bytes.Contains(statusJSON, []byte("confidential-action")) || bytes.Contains(statusJSON, []byte(token)) {
		t.Fatal("sensitive status data", err)
	}
	a := waitForApprovals(t, c, "first", 1)[0]
	b := waitForApprovals(t, c, otherID, 1)[0]
	if a.ID == b.ID || a.WorkerID != id || b.WorkerID != otherID || a.Worker != "first" || a.Agent != "codex" || a.ExpiresAt.Sub(a.CreatedAt) > 90*time.Second {
		t.Fatal("approval binding or expiry")
	}
	view, err := c.GetApproval(ctx, a.ID)
	if err != nil || !bytes.Contains(view.Details, []byte("confidential-action")) {
		t.Fatal("missing action", err)
	}
	view.Details[1] = '!'
	if _, err = c.GetApproval(ctx, a.ID); err != nil {
		t.Fatal("guest action mutated")
	}
	for _, bad := range []struct {
		target, secret string
		status         int
	}{
		{p.Endpoint(), p.cfg.AdminSecret, 404}, {"http://" + p.adminAddr, token, 401}, {"http://" + p.adminAddr, "", 401},
	} {
		req, _ := http.NewRequestWithContext(ctx, "GET", bad.target+approvalPath+"?id="+a.ID, nil)
		req.Header.Set("X-Proxy-Admin-Secret", bad.secret)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		_ = res.Body.Close()
		if res.StatusCode != bad.status {
			t.Fatalf("admin/data boundary status=%d want=%d", res.StatusCode, bad.status)
		}
	}
	if _, err = c.DecideApproval(ctx, approval.Decision{ID: a.ID, WorkerID: b.WorkerID, Choice: approval.Approve}); !errors.Is(err, approval.ErrStale) {
		t.Fatal("accepted a mismatched worker")
	}
	decisions := make(chan string, 2)
	for _, action := range []string{approval.Deny, approval.Approve} {
		go func() {
			d := approval.Decision{ID: a.ID, WorkerID: a.WorkerID, Choice: action}
			rec, e := c.DecideApproval(ctx, d)
			switch {
			case errors.Is(e, approval.ErrStale):
				decisions <- "stale"
			case e == nil && rec.Decision == d:
				decisions <- action
			default:
				decisions <- "error"
			}
		}()
	}
	one, two := <-decisions, <-decisions
	if two == "stale" {
		one, two = two, one
	}
	if one != "stale" || two != approval.Deny && two != approval.Approve {
		t.Fatal("must record exactly one response", one, two)
	}
	checkAnswer(t, first, two)
	if _, err = c.GetApproval(ctx, a.ID); !errors.Is(err, approval.ErrStale) {
		t.Fatal("old action still readable")
	}
	if _, err = c.DecideApproval(ctx, approval.Decision{ID: b.ID, WorkerID: b.WorkerID, Choice: approval.Deny}); err != nil {
		t.Fatal(err)
	}
	checkAnswer(t, second, approval.Deny)
	waitForApprovals(t, c, "", 0)
	report, err := p.auditJournal().Read()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(report)
	if bytes.Contains(data, []byte("confidential-action")) || bytes.Contains(data, []byte(token)) || !bytes.Contains(data, []byte("agent_"+two)) {
		t.Fatal("missing or sensitive audit event")
	}
}

func TestApprovalWithdrawalAndExpiry(t *testing.T) {
	for _, cause := range []string{"cancel", Pause, Disconnect, Revoke, "replace", "expire"} {
		t.Run(cause, func(t *testing.T) {
			p := meteredProxy(t)
			c := testConsole(t, p).(*RemoteProxy)
			id := strings.Repeat("a", 64)
			token := bindWorker(t, p, c, "worker", id)
			if cause == "expire" {
				p.mu.Lock()
				p.tokens["worker"].ExpiresAt = time.Now().Add(500 * time.Millisecond)
				p.mu.Unlock()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := postAction(ctx, http.DefaultClient, p.Endpoint(), token, approvalBody)
			item := waitForApprovals(t, c, id, 1)[0]
			switch cause {
			case "cancel":
				cancel()
			case "replace":
				bindWorker(t, p, c, "worker", id)
			case "expire":
			default:
				changeSession(t, c, "worker", cause)
			}
			if cause != "cancel" {
				checkAnswer(t, result, approval.Deny)
			}
			waitForApprovals(t, c, id, 0)
			if _, err := c.DecideApproval(t.Context(), approval.Decision{ID: item.ID, WorkerID: id, Choice: approval.Approve}); !errors.Is(err, approval.ErrStale) {
				t.Fatalf("%s left an answerable request: %v", cause, err)
			}
		})
	}
}

func TestApprovalFailClosedAndBounded(t *testing.T) {
	p := meteredProxy(t)
	c := testConsole(t, p).(*RemoteProxy)
	ctx := t.Context()
	id := strings.Repeat("a", 64)
	token := bindWorker(t, p, c, "worker", id)
	var results []<-chan approvalHTTPResult
	for range approvalwire.MaxParallel {
		results = append(results, postAction(ctx, http.DefaultClient, p.Endpoint(), token, approvalBody))
	}
	item := waitForApprovals(t, c, id, len(results))[0]
	if r := <-postAction(ctx, http.DefaultClient, p.Endpoint(), token, approvalBody); r.status != 429 {
		t.Fatal("queue limit", r.status)
	}
	if err := os.WriteFile(filepath.Join(p.auditJournal().Directory, "head"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	d := approval.Decision{ID: item.ID, WorkerID: id, Choice: approval.Approve}
	if _, err := p.DecideApproval(ctx, d); err == nil {
		t.Fatal("allowed despite audit failure")
	}
	d.Choice = approval.Deny
	if _, err := c.DecideApproval(ctx, d); err != nil {
		t.Fatal("could not deny after audit failure", err)
	}
	p.RevokeToken("worker")
	for _, ch := range results {
		checkAnswer(t, ch, approval.Deny)
	}
}

func TestApprovalAdminProtocolRejectsAmbiguousDecisions(t *testing.T) {
	p := meteredProxy(t)
	c := testConsole(t, p).(*RemoteProxy)
	id := strings.Repeat("a", 64)
	token := bindWorker(t, p, c, "worker", id)
	result := postAction(t.Context(), http.DefaultClient, p.Endpoint(), token, approvalBody)
	req := waitForApprovals(t, c, id, 1)[0]
	d := approval.Decision{ID: req.ID, WorkerID: id, Choice: approval.Approve}
	data, _ := json.Marshal(d)
	for _, bad := range []string{strings.Replace(string(data), "approve", "always", 1), string(data) + "{}", strings.Replace(string(data), `"decision":`, `"Decision":"deny","decision":`, 1), strings.Replace(string(data), `"decision":`, `"ttl":200,"decision":`, 1)} {
		r := httptest.NewRequest("POST", approvalPath, strings.NewReader(bad))
		r.Header.Set(c.adminSecretHeader, p.cfg.AdminSecret)
		out := httptest.NewRecorder()
		p.handleAdminApprovals(out, r)
		if out.Code != 400 {
			t.Fatal("ambiguous decision accepted", out.Code)
		}
	}
	p.RevokeToken("worker")
	checkAnswer(t, result, approval.Deny)
}
