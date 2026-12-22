package remotecontrol

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

// Optional pinned-CLI contract test. Exercise the actual app-server with a
// throwaway HOME, a loopback admin fixture, one synthetic device and no VM.
func TestCodexCLIRemoteControl(t *testing.T) {
	bin := os.Getenv("CXD_TEST_CODEX_BINARY")
	if bin == "" {
		t.Skip("set CXD_TEST_CODEX_BINARY to the pinned official CLI")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	const admin = "/admin/remote-control"
	const server = admin + "/chatgpt/wham/remote/control/server"
	const clients = admin + "/chatgpt/wham/remote/control/environments/demo/clients"
	connected := make(chan *websocket.Conn, 1)
	var refreshed, claimed atomic.Bool
	expires := time.Now().UTC().Add(10 * time.Minute)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(data any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(data)
		}
		switch r.URL.Path {
		case "/admin/mode":
			reply(object{"worker_token_auth": true, "worker_mtls": true, "oauth_mode": true})
		case admin:
			if r.Method == "DELETE" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			payload := `{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture","chatgpt_plan_type":"plus"}}`
			reply(authproxy.ControlCredentials{Account: "fixture", Token: "host-cdx-fixture", Expires: expires,
				IDToken: "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".placeholder", LastRefresh: time.Now().UTC().Format(time.RFC3339)})
		case server + "/enroll", server + "/refresh":
			value := "relay-cdx-initial"
			if strings.HasSuffix(r.URL.Path, "/refresh") {
				value = "relay-cdx-renewed"
				refreshed.Store(true)
			}
			reply(object{"server_id": "host", "environment_id": "demo", "expires_at": expires, "remote_control_token": value})
		case server:
			if r.Header.Get("Authorization") == "Bearer relay-cdx-initial" {
				http.Error(w, "renew", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer relay-cdx-renewed" || r.Header.Get("X-Codex-Protocol-Version") != "3" {
				t.Error("unexpected relay credentials or protocol")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			up := websocket.Upgrader{WriteBufferSize: 64}
			ws, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.Close()
			select {
			case connected <- ws:
				<-ctx.Done()
			case <-ctx.Done():
			}
		case server + "/pair":
			var request struct {
				Manual bool `json:"manual_code"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error("invalid CLI pairing request")
			}
			response := object{"server_id": "host", "environment_id": "demo", "expires_at": expires, "pairing_code": "fixture-code"}
			if request.Manual {
				response["manual_pairing_code"] = "DEMO-123"
			}
			reply(response)
		case server + "/pair/status":
			reply(object{"claimed": claimed.Load()})
		case clients:
			reply(object{"items": []object{{"client_id": "phone", "display_name": "Test device"}}})
		default:
			if r.Method != "GET" {
				t.Error("unexpected request to the admin fixture")
				http.NotFound(w, r)
				return
			}
			reply(object{"models": []any{}})
		}
	}))
	defer fixture.Close()
	defer cancel()
	p, err := authproxy.LocalControlProxy(ctx, fixture.URL, strings.Repeat("a", 32), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: filepath.Join(root, "rc"), Image: bin, Model: "test", TTL: 10 * time.Minute, Output: io.Discard}
	fixtureOrigin(t, cfg.Dir)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := Run(ctx, cfg, p, &emptyWorkers{}); err != nil {
			t.Error(err)
		}
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-done:
		t.Fatal("controller exited before registration")
	case <-ctx.Done():
		t.Fatal("no CLI connection")
	case ws := <-connected:
		for {
			if _, err := os.Stat(socketName(cfg.Dir)); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("no management socket")
			case <-done:
				t.Fatal("controller exited before opening the management socket")
			case <-time.After(25 * time.Millisecond):
			}
		}
		pair, err := Request(ctx, cfg.Dir, Command{Action: "pair", QR: true})
		if err != nil || !refreshed.Load() || pair.QR != "fixture-code" {
			t.Fatalf("could not pair after renewal (%v)", err)
		}
		claimed.Store(true)
		status, err := Request(ctx, cfg.Dir, Command{Action: "status"})
		if err != nil || status.Status != "connected" || status.Pairing != "claimed" || len(status.Workers) != 0 {
			t.Fatalf("unexpected pairing state (%v)", err)
		}
		claimed.Store(false)
		manual, err := Request(ctx, cfg.Dir, Command{Action: "pair", IfSessionEnds: status.Expires})
		if err != nil || manual.Code != "DEMO-123" || manual.QR != "" {
			t.Fatalf("manual pairing failed (%v)", err)
		}
		pending, err := Request(ctx, cfg.Dir, Command{Action: "status"})
		if err != nil || pending.Pairing != "pending" || pending.Code != "" || pending.QR != "" {
			t.Fatalf("invalid or sensitive pending status (%v)", err)
		}
		claimed.Store(true)
		checkPhoneRPC(t, ws)
	}
}

func checkPhoneRPC(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	for i, method := range []string{"initialize", "initialized", "thread/list", "command/exec"} {
		q := object{"method": method, "params": object{}}
		if method != "initialized" {
			q["id"] = i + 1
		}
		if err := ws.WriteJSON(object{"type": "client_message", "client_id": "phone", "stream_id": "one", "seq_id": i + 1, "message": q}); err != nil {
			t.Fatal(err)
		}
		if method == "initialized" {
			continue
		}
		for {
			var e envelope
			if err := ws.ReadJSON(&e); err != nil {
				t.Fatal(err)
			}
			if e.Type != "server_message" {
				continue
			}
			var msg message
			if err := json.Unmarshal(e.Message, &msg); err != nil || msg.ID != int64(i+1) || (method == "command/exec") != (len(msg.Error) != 0) {
				t.Fatalf("unexpected phone response for %s", method)
			}
			if method == "thread/list" && !strings.Contains(string(msg.Result), `"data":[]`) {
				t.Fatal("unexpected thread in a fresh installation")
			}
			break
		}
	}
}
