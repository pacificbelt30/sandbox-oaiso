package agentbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

type reviewCall struct {
	approvalwire.Action
	answer chan string
	ctx    context.Context
}
type protocolFixture struct {
	send     *json.Encoder
	received chan string
	requests chan reviewCall
	ended    chan error
}
type replies chan string

func (ch replies) Write(data []byte) (int, error) {
	ch <- string(data)
	return len(data), nil
}

func testProtocol(t *testing.T, agent string) *protocolFixture {
	t.Helper()
	reader, writer := io.Pipe()
	f := &protocolFixture{send: json.NewEncoder(writer), received: make(chan string, 20), requests: make(chan reviewCall, 8), ended: make(chan error, 1)}
	const token = "cdx-private"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != approvalwire.Path || r.Header.Get("X-Codex-Token") != token || r.Method != "POST" {
			t.Error("incorrect guest route")
			w.WriteHeader(403)
			return
		}
		q := reviewCall{ctx: r.Context(), answer: make(chan string, 1)}
		if err := json.NewDecoder(r.Body).Decode(&q.Action); err != nil {
			t.Error(err)
			return
		}
		f.requests <- q
		select {
		case answer := <-q.answer:
			_ = json.NewEncoder(w).Encode(approvalwire.Answer{Decision: answer})
		case <-r.Context().Done():
		}
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	s := &session{config: Config{Agent: agent, Token: token, Endpoint: server.URL, Policy: "untrusted", Task: "--prompt-as-data"}, stdin: json.NewEncoder(replies(f.received)), stdout: io.Discard, http: server.Client()}
	go func() { f.ended <- s.drive(ctx, reader); _ = reader.Close() }()
	t.Cleanup(func() { cancel(); _ = writer.Close(); server.Close() })
	return f
}
func (f *protocolFixture) write(t *testing.T, line string) {
	t.Helper()
	if err := f.send.Encode(json.RawMessage(line)); err != nil {
		t.Fatal(err)
	}
}
func (f *protocolFixture) want(t *testing.T, parts ...string) string {
	t.Helper()
	select {
	case got := <-f.received:
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Fatalf("wanted %s in %s", part, got)
			}
		}
		return got
	case err := <-f.ended:
		t.Fatalf("unexpected end %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("missing reply")
	}
	return ""
}
func (f *protocolFixture) request(t *testing.T, kind string) reviewCall {
	t.Helper()
	select {
	case call := <-f.requests:
		if call.Kind != kind {
			t.Fatalf("wanted %s, got %s", kind, call.Kind)
		}
		return call
	case err := <-f.ended:
		t.Fatalf("early exit: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("missing request")
	}
	return reviewCall{}
}
func (f *protocolFixture) finish(t *testing.T) {
	t.Helper()
	select {
	case err := <-f.ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not complete")
	}
	if len(f.received) != 0 || len(f.requests) != 0 {
		t.Fatal("unexpected response or approval")
	}
}
func startCodex(t *testing.T) *protocolFixture {
	t.Helper()
	f := testProtocol(t, "codex")
	f.want(t, `"initialize"`)
	f.write(t, `{"id":1,"result":{}}`)
	f.want(t, `"initialized"`)
	f.want(t, `"thread/start"`, `"approvalPolicy":"untrusted"`, `"approvalsReviewer":"user"`)
	f.write(t, `{"id":2,"result":{"thread":{"id":"t"},"approvalPolicy":"untrusted","approvalsReviewer":"user"}}`)
	f.want(t, `"turn/start"`, `"text":"--prompt-as-data"`)
	f.write(t, `{"id":3,"result":{"turn":{"id":"v"}}}`)
	return f
}

func TestCodexParallelAndWithdrawnRequests(t *testing.T) {
	f := startCodex(t)
	const command = `{"id":%s,"method":"item/commandExecution/requestApproval","params":{"command":"echo hello","cwd":"/workspace","threadId":"t","turnId":"v","itemId":"c","proposedExecpolicyAmendment":["echo"]}}`
	f.write(t, fmt.Sprintf(command, "0"))
	first := f.request(t, "command")
	if bytes.Contains(first.Details, []byte("Amendment")) || !bytes.Contains(first.Details, []byte("echo hello")) {
		t.Fatal("wrong preview")
	}
	f.write(t, fmt.Sprintf(command, `"0"`))
	second := f.request(t, "command")
	second.answer <- approval.Approve
	f.want(t, `"id":"0"`, `"decision":"accept"`)
	first.answer <- approval.Deny
	f.want(t, `"id":0`, `"decision":"decline"`)
	f.write(t, fmt.Sprintf(command, "19"))
	cancel := f.request(t, "command")
	f.write(t, `{"method":"serverRequest/resolved","params":{"threadId":"t","requestId":19}}`)
	select {
	case <-cancel.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("withdrawal left a request")
	}
	f.write(t, fmt.Sprintf(command, "19"))
	retry := f.request(t, "command")
	cancel.answer <- approval.Approve
	retry.answer <- approval.Deny
	f.want(t, `"id":19`, `"decline"`)
	f.write(t, `{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"wrong","itemId":"c","command":"wrong"}}`)
	f.want(t, `"error"`)
	f.write(t, `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"completed"}}}`)
	f.finish(t)
}

func TestCodexPatchAndPermissionScope(t *testing.T) {
	f := startCodex(t)
	const change = `{"id":6,"method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"v","itemId":"patch"}}`
	f.write(t, change)
	f.want(t, `"decline"`)
	f.write(t, `{"method":"item/started","params":{"threadId":"t","turnId":"v","item":{"id":"patch","type":"fileChange","changes":[{"path":"original","diff":"first","kind":{"type":"add"}}]}}}`)
	f.write(t, strings.Replace(change, `"itemId":"patch"`, `"itemId":"patch","grantRoot":"/tmp"`, 1))
	f.want(t, `"decline"`)
	f.write(t, change)
	review := f.request(t, "file_change")
	if !bytes.Contains(review.Details, []byte("first")) {
		t.Fatal("missing preview")
	}
	f.write(t, `{"method":"item/fileChange/patchUpdated","params":{"threadId":"t","turnId":"v","itemId":"patch","changes":[{"path":"new","diff":"second","kind":{"type":"update"}}]}}`)
	f.want(t, `"id":6`, `"decline"`)
	review.answer <- approval.Approve
	f.write(t, change)
	update := f.request(t, "file_change")
	if !bytes.Contains(update.Details, []byte("second")) {
		t.Fatal("stale preview")
	}
	update.answer <- approval.Approve
	f.want(t, `"id":6`, `"accept"`)
	for _, decision := range []string{approval.Approve, approval.Deny} {
		f.write(t, `{"id":7,"method":"item/permissions/requestApproval","params":{"threadId":"t","turnId":"v","itemId":"p","permissions":{"network":{"enabled":true}}}}`)
		q := f.request(t, "permissions")
		q.answer <- decision
		reply := f.want(t, `"scope":"turn"`)
		if strings.Contains(reply, `"enabled":true`) != (decision == approval.Approve) {
			t.Fatal("incorrect permission grant")
		}
	}
	f.write(t, `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"completed"}}}`)
	f.finish(t)
}

func TestClaudeControlApprovalAndUnsupportedInput(t *testing.T) {
	f := testProtocol(t, "claude")
	f.want(t, `"initialize"`)
	f.write(t, `{"type":"control_response","response":{"subtype":"success","request_id":"oaiso-init"}}`)
	f.want(t, `"type":"user"`, `"--prompt-as-data"`)
	const tool = `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"echo ok"},"permission_suggestions":[{"type":"addRules"}]}}`
	f.write(t, tool)
	q := f.request(t, "tool")
	if bytes.Contains(q.Details, []byte("addRules")) {
		t.Fatal("presented automatic permission suggestion")
	}
	q.answer <- approval.Approve
	reply := f.want(t, `"behavior":"allow"`, `"updatedInput":{"command":"echo ok"}`, `"request_id":"r"`)
	if strings.Contains(reply, "Permissions") || strings.Contains(reply, "addRules") {
		t.Fatal("persistent grant")
	}
	f.write(t, tool)
	q = f.request(t, "tool")
	f.write(t, `{"type":"control_cancel_request","request_id":"r"}`)
	select {
	case <-q.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("Claude request did not cancel")
	}
	for _, bad := range []string{strings.Replace(tool, "Bash", "AskUserQuestion", 1), strings.Replace(tool, "echo ok", "cdx-private", 1), strings.Replace(tool, "echo ok", strings.Repeat("x", approvalwire.MaxBytes), 1)} {
		f.write(t, bad)
		f.want(t, `"behavior":"deny"`)
	}
	f.write(t, `{"type":"result","subtype":"success","result":"done"}`)
	f.finish(t)
}
