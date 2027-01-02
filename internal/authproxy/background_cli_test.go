package authproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/agentbridge"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

// Both host and VM tests use the pinned official clients and a local
// Responses/Messages server. Never send a real prompt or a real credential.
func serveApprovalFixture(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/messages" || r.URL.Path == "/v1/messages/count_tokens" {
		serveClaudeTool(w, r, false, true)
		return
	}
	serveCodexApproval(w, r, false)
}

func serveCodexApproval(w http.ResponseWriter, r *http.Request, patch bool) {
	// Advertise the fixture's SSE-only transport to the pinned Codex
	// client. A generic 404 makes it retry the WebSocket handshake.
	if isWebSocketRequest(r) {
		w.WriteHeader(http.StatusUpgradeRequired)
		return
	}
	if r.URL.Path != "/v1/responses" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer sk-network-fixture-invalid" {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Input []struct {
			Type string `json:"type"`
		} `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "expected JSON input", 400)
		return
	}
	type obj = map[string]any
	command := "printf CXD_CODEX_TOOL_OK > cxd-codex-tool.txt"
	if patch {
		// The pinned CLI recognizes apply_patch inside exec_command and
		// sends the actual diff on item/started before requesting approval.
		command = "apply_patch <<'PATCH'\n*** Begin Patch\n*** Add File: cxd-codex-tool.txt\n+CXD_CODEX_TOOL_OK\n*** End Patch\nPATCH"
	}
	args, _ := json.Marshal(obj{"cmd": command})
	item := obj{"type": "function_call", "id": "fc_1", "call_id": "call_1", "status": "completed", "name": "exec_command", "arguments": string(args)}
	for _, block := range in.Input {
		if block.Type == "function_call_output" {
			item = obj{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": []obj{{"type": "output_text", "text": "CXD_CODEX_SSE_OK", "annotations": []any{}}}}
		}
	}
	response := obj{"id": "resp_1", "object": "response", "status": "completed", "output": []obj{item}, "usage": obj{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}
	events := []obj{
		{"type": "response.created", "response": obj{"id": "resp_1", "object": "response", "status": "in_progress", "output": []any{}}},
		{"type": "response.output_item.added", "output_index": 0, "item": item},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": response},
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		data, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
		w.(http.Flusher).Flush()
	}
}

func TestApprovalCLIHelper(t *testing.T) {
	agent := os.Getenv("OAISO_FIXTURE_AGENT")
	if agent == "" {
		t.Skip("child of TestApprovalCLIs")
	}
	cfg := agentbridge.Config{Agent: agent, Task: "Run the test command.", Policy: "untrusted", Model: "gpt-5.4", Endpoint: os.Getenv("OAISO_FIXTURE_ENDPOINT"), Token: os.Getenv("OAISO_FIXTURE_TOKEN")}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// TestMain clears developer credentials in every test process, including
	// this helper. Install only the synthetic credential for this child.
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
	if agent == "codex" {
		t.Setenv("OPENAI_API_KEY", cfg.Token)
	}
	if agent == "claude" {
		t.Setenv("ANTHROPIC_API_KEY", cfg.Token)
		cfg.ClaudeArgs = []string{"--setting-sources", "", "--model", "claude-sonnet-4-6", "--max-turns", "3", "--no-session-persistence"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if err := agentbridge.Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalCLIs(t *testing.T) {
	for _, test := range []struct{ name, agent, kind string }{
		{"codex", "codex", "command"},
		{"codex-patch", "codex", "file_change"},
		{"claude", "claude", "tool"},
	} {
		for _, decision := range []string{approval.Deny, approval.Approve} {
			t.Run(test.name+"/"+decision, func(t *testing.T) {
				agent := test.agent
				binary := os.Getenv("CXD_TEST_" + strings.ToUpper(agent) + "_BINARY")
				if binary == "" {
					t.Skip("requires the pinned official CLI binary")
				}
				dir := t.TempDir()
				if err := os.Symlink(binary, filepath.Join(dir, agent)); err != nil {
					t.Fatal(err)
				}
				handler := serveApprovalFixture
				if test.kind == "file_change" {
					handler = func(w http.ResponseWriter, r *http.Request) { serveCodexApproval(w, r, true) }
				}
				upstream := httptest.NewServer(http.HandlerFunc(handler))
				defer upstream.Close()
				p := meteredProxy(t)
				p.apiKey, p.anthropicAPIKey = "sk-network-fixture-invalid", "fixture-anthropic-key"
				p.apiUpstreamURL, p.anthropicUpstreamURL = upstream.URL+"/v1", upstream.URL
				client := testConsole(t, p).(*RemoteProxy)
				token, err := p.IssueToken("guest", 90)
				if err != nil {
					t.Fatal(err)
				}
				id := strings.Repeat("a", 64)
				if err = client.BindApprovals(t.Context(), "guest", token, id, agent); err != nil {
					t.Fatal(err)
				}
				app, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, app, "-test.run=^TestApprovalCLIHelper$")
				cmd.Dir = dir
				cmd.Env = []string{"HOME=" + dir, "PATH=" + dir + ":/usr/bin:/bin", "LANG=C.UTF-8", "NO_PROXY=localhost,127.0.0.1", "HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1",
					"OAISO_FIXTURE_AGENT=" + agent, "OAISO_FIXTURE_ENDPOINT=" + p.Endpoint(), "OAISO_FIXTURE_TOKEN=" + token}
				if agent == "codex" {
					home := filepath.Join(dir, ".codex")
					if err = os.Mkdir(home, 0700); err != nil {
						t.Fatal(err)
					}
					config := fmt.Sprintf(`openai_base_url = "%s/v1"
sandbox_mode = "danger-full-access"
check_for_update_on_startup = false
analytics.enabled = false
[features]
apps = false
`, p.Endpoint())
					if err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					cmd.Env = append(cmd.Env, "ANTHROPIC_BASE_URL="+p.Endpoint()+"/anthropic", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1")
				}
				var out bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &out
				ended := make(chan error, 1)
				if err = cmd.Start(); err != nil {
					t.Fatal(err)
				}
				go func() { ended <- cmd.Wait() }()
				marker := filepath.Join(dir, "cxd-"+agent+"-tool.txt")
				var receipt approval.Receipt
			loop:
				for {
					select {
					case err = <-ended:
						if err != nil || receipt.ID == "" || !strings.Contains(out.String(), "CXD_"+strings.ToUpper(agent)+"_SSE_OK") {
							t.Fatalf("agent exit %v, answered=%t, output: %.3600s", err, receipt.ID != "", strings.ReplaceAll(out.String(), token, "[token]"))
						}
						break loop
					case <-time.After(50 * time.Millisecond):
						list, e := client.ListApprovals(ctx, id)
						if e != nil {
							t.Fatal(e)
						}
						if len(list) == 0 {
							continue
						}
						if receipt.ID != "" || len(list) != 1 {
							t.Fatal("unexpected second request")
						}
						req, e := client.GetApproval(ctx, list[0].ID)
						if e != nil || req.Kind != test.kind || !bytes.Contains(req.Details, []byte(filepath.Base(marker))) ||
							test.kind == "file_change" && (req.Tool != "apply_patch" || !bytes.Contains(req.Details, []byte("CXD_CODEX_TOOL_OK"))) {
							t.Fatalf("missing tool details: %v", e)
						}
						if _, e = os.Stat(marker); !errors.Is(e, os.ErrNotExist) {
							t.Fatal("action ran before approval")
						}
						receipt, e = client.DecideApproval(ctx, approval.Decision{ID: req.ID, WorkerID: id, Choice: decision})
						if e != nil {
							t.Fatal(e)
						}
					}
				}
				data, err := os.ReadFile(marker)
				want := "CXD_" + strings.ToUpper(agent) + "_TOOL_OK"
				if test.kind == "file_change" {
					want += "\n"
				}
				if decision == approval.Approve && (err != nil || string(data) != want) || decision == approval.Deny && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wrong tool outcome: %v", err)
				}
			})
		}
	}
}
