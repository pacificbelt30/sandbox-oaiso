package approvalwire

import (
	"encoding/json"
	"testing"
)

func TestReviewableAction(t *testing.T) {
	for _, tt := range []struct {
		agent, kind, tool, detail string
		want                      bool
	}{
		{"codex", "command", "exec", `{"command":"ls"}`, true},
		{"codex", "command", "exec", `{"networkApprovalContext":{"host":"example.com","protocol":"https"}}`, true},
		{"codex", "command", "exec", `{"command":"ls","kind":"unknown"}`, false},
		{"codex", "command", "exec", `{"networkApprovalContext":{}}`, false},
		{"codex", "command", "exec", `{"reason":"approve"}`, false},
		{"codex", "command", "apply_patch", `{"command":"ls"}`, false},
		{"codex", "file_change", "apply_patch", `{"changes":[{"path":"a","kind":{"type":"update"},"diff":"-old\n+new"}]}`, true},
		{"codex", "file_change", "apply_patch", `{"changes":[{"path":"a","kind":{"type":"delete"},"diff":""}],"grantRoot":"/"}`, false},
		{"codex", "file_change", "apply_patch", `{"changes":[{"path":"a","kind":{"type":"delete"}}]}`, false},
		{"codex", "file_change", "apply_patch", `{"changes":[]}`, false},
		{"codex", "permissions", "request_permissions", `{"scope":"turn","permissions":{"network":{"enabled":true}}}`, true},
		{"codex", "permissions", "request_permissions", `{"scope":"session","permissions":{"network":{"enabled":true}}}`, false},
		{"codex", "permissions", "request_permissions", `{"scope":"turn","permissions":{"other":{"enabled":true}}}`, false},
		{"claude", "tool", "Bash", `{"input":{"command":"ls"}}`, true},
		{"claude", "tool", "Bash", `{"input":null}`, false},
		{"claude", "tool", "AskUserQuestion", `{"input":{}}`, false},
		{"claude", "tool", "Bash", `{ }`, false},
		{"claude", "command", "exec", `{"command":"ls"}`, false},
		{"other", "tool", "Bash", `{"input":{}}`, false},
	} {
		action := Action{Kind: tt.kind, Tool: tt.tool, Details: json.RawMessage(tt.detail)}
		if action.Valid(tt.agent) != tt.want {
			t.Errorf("unexpected validation result for %s %s %s", tt.agent, tt.kind, tt.detail)
		}
	}
}
