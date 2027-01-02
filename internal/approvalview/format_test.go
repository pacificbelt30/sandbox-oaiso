package approvalview

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

func TestApprovalViewShowsWholeActionWithoutTerminalControls(t *testing.T) {
	item := approval.Summary{
		ID: strings.Repeat("a", 32), WorkerID: strings.Repeat("b", 64),
		Worker: "worker\x1b[0m\nother", Kind: "command", Agent: "codex",
		ExpiresAt: time.Date(2030, 1, 1, 9, 0, 0, 0, time.FixedZone("JST", 9*60*60)),
	}
	list := List([]approval.Summary{item})
	if strings.Count(list, "\n") != 1 || !strings.Contains(list, item.ID) || !strings.Contains(list, "2030-01-01T00:00:00Z") || strings.ContainsRune(list, '\x1b') {
		t.Fatal("invalid summary")
	}
	input := "日本語\u202e" + strings.Repeat("a", 80<<10) + " tail"
	details, err := json.Marshal(map[string]string{"command": input})
	if err != nil {
		t.Fatal(err)
	}
	view := Detail(approval.Request{Summary: item, Tool: "exec", Details: details})
	if strings.ContainsAny(view, "\x1b\u202e") || !strings.Contains(view, "日本語\\u202e") || !strings.Contains(view, " tail") ||
		!strings.Contains(view, item.ID) || !strings.Contains(view, item.WorkerID) {
		t.Fatal("unsafe or truncated review")
	}
	item.Kind = "permissions"
	if !strings.Contains(Detail(approval.Request{Summary: item, Tool: "request_permissions", Details: json.RawMessage(`{"scope":"turn"}`)}), "rest of this turn") {
		t.Fatal("missing grant duration")
	}
}
