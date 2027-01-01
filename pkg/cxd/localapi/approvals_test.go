package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

func demoApproval() approval.Summary {
	return approval.Summary{ID: strings.Repeat("a", 32), WorkerID: strings.Repeat("b", 64), Worker: "demo", Kind: "command", Agent: "codex", CreatedAt: time.Unix(100, 0), ExpiresAt: time.Unix(200, 0)}
}
func (b *fakeBackend) ListApprovals(_ context.Context, worker string) ([]approval.Summary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item := demoApproval()
	if b.answered || worker != "" && worker != item.Worker && worker != item.WorkerID {
		return []approval.Summary{}, nil
	}
	return []approval.Summary{item}, nil
}
func (b *fakeBackend) GetApproval(_ context.Context, id string) (approval.Request, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item := demoApproval()
	if b.answered || id != item.ID {
		return approval.Request{}, approval.ErrStale
	}
	return approval.Request{Summary: item, Tool: "exec", Details: json.RawMessage(`{"command":"echo hello"}`)}, nil
}
func (b *fakeBackend) DecideApproval(_ context.Context, d approval.Decision) (approval.Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item := demoApproval()
	if d.ID == strings.Repeat("e", 32) {
		return approval.Receipt{}, errors.Join(approval.ErrOutcomeUnknown, errors.New(fixtureSecret))
	}
	if b.answered || d.ID != item.ID || d.WorkerID != item.WorkerID {
		return approval.Receipt{}, approval.ErrStale
	}
	b.answered = true
	return approval.Receipt{Decision: d, DecidedAt: time.Now()}, nil
}

func TestApprovalProtocol(t *testing.T) {
	h := openHarness(t, newFake())
	item := demoApproval()
	if !mutating("decide_approval") || mutating("get_approval") || mutating("list_approvals") {
		t.Fatal("incorrect approval mutation classification")
	}
	call := func(method string, params any, code string, reconcile bool) []byte {
		t.Helper()
		h.send(t, method, params)
		r := h.read(t)
		if code == "" && r.Error != nil || code != "" && (r.Error == nil || r.Error.Code != code || r.Error.Reconcile != reconcile) {
			t.Fatalf("%s: %+v", method, r.Error)
		}
		if bytes.Contains(jsonValue(r), []byte(fixtureSecret)) {
			t.Fatal("raw error on the wire")
		}
		return jsonValue(r.Result)
	}
	if list := call("list_approvals", ListApprovalsParams{}, "", false); bytes.Contains(list, []byte("details")) || !bytes.Contains(list, []byte(item.ID)) {
		t.Fatal("wrong summary")
	}
	call("get_approval", GetApprovalParams{ID: item.ID[:10]}, "invalid_argument", false)
	var v approval.Request
	if err := json.Unmarshal(call("get_approval", GetApprovalParams{ID: item.ID}, "", false), &v); err != nil || v.ID != item.ID || !bytes.Contains(v.Details, []byte("echo hello")) {
		t.Fatal("missing review")
	}
	d := approval.Decision{ID: item.ID, WorkerID: item.WorkerID, Choice: "always"}
	call("decide_approval", d, "invalid_argument", false)
	d.Choice = approval.Approve
	d.ID = strings.Repeat("e", 32)
	call("decide_approval", d, "outcome_unknown", true)
	d.ID = item.ID
	var receipt approval.Receipt
	if json.Unmarshal(call("decide_approval", d, "", false), &receipt) != nil || receipt.Decision != d || receipt.DecidedAt.IsZero() {
		t.Fatal("wrong receipt")
	}
	call("decide_approval", d, "conflict", false)
	call("get_approval", GetApprovalParams{ID: d.ID}, "conflict", false)
}

// Embedded DTOs must have the same fields in the generated SDK and the
// actual reply. Go field promotion can otherwise hide a nested JSON field.
func TestApprovalSchemaMatchesJSON(t *testing.T) {
	var contract struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"$defs"`
	}
	data, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	for name, dto := range map[string]any{
		"ApprovalSummary":  approval.Summary{},
		"ApprovalRequest":  approval.Request{},
		"ApprovalDecision": approval.Decision{},
		"ApprovalReceipt":  approval.Receipt{},
	} {
		value, err := json.Marshal(dto)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(value, &fields); err != nil {
			t.Fatal(err)
		}
		spec := contract.Defs[name]
		if len(fields) != len(spec.Properties) || len(fields) != len(spec.Required) {
			t.Fatalf("%s: generated fields differ from %s", name, value)
		}
		for _, field := range spec.Required {
			if fields[field] == nil || spec.Properties[field] == nil {
				t.Errorf("%s: missing %s", name, field)
			}
		}
	}
}
