package remotecontrol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// CodexVersion pins the app-server protocol accepted by the relay filter.
const CodexVersion = workerpolicy.RemoteCodexVersion
const frameLimit = 8 << 20

type object = map[string]any

type message struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type rpc struct {
	mu      sync.Mutex
	writeMu sync.Mutex
	next    int64
	waiting map[int64]chan message
	in      io.WriteCloser
	done    chan struct{}
	cancel  context.CancelFunc
}

func (c *rpc) send(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if conn, ok := c.in.(net.Conn); ok {
		if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
	}
	return json.NewEncoder(c.in).Encode(v)
}

func (c *rpc) read(out io.Reader) {
	defer c.cancel()
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, frameLimit)
	for sc.Scan() {
		var msg message
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			return
		}
		if msg.Method != "" {
			if msg.ID != 0 {
				if c.send(object{"id": msg.ID, "error": object{"code": -32601, "message": "unsupported host request"}}) != nil {
					return
				}
			}
			continue
		}
		c.mu.Lock()
		ch := c.waiting[msg.ID]
		delete(c.waiting, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- msg
		}
	}
}

func (c *rpc) call(ctx context.Context, method string, params object, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	ch := make(chan message, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.waiting[id] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.waiting, id); c.mu.Unlock() }()
	if params == nil {
		params = object{}
	}
	if err := c.send(object{"id": id, "method": method, "params": params}); err != nil {
		return errors.New("the Codex app-server stopped")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("calling Codex %s: %w", method, ctx.Err())
	case <-c.done:
		return errors.New("the Codex app-server stopped")
	case msg := <-ch:
		// Upstream diagnostics can contain request data and credentials.
		if len(msg.Error) > 0 || len(msg.Result) == 0 {
			return fmt.Errorf("request rejected by Codex (%s)", method)
		}
		if result != nil && json.Unmarshal(msg.Result, result) != nil {
			return fmt.Errorf("unexpected Codex response for %s", method)
		}
		return nil
	}
}

func (c *rpc) close() {
	_ = c.in.Close()
	c.cancel()
	<-c.done
}

func prepareCodex(home, base, model string, creds authproxy.ControlCredentials) error {
	if err := privateDir(home, true); err != nil {
		return err
	}
	dir := filepath.Join(home, ".codex")
	if err := privateDir(dir, true); err != nil {
		return err
	}
	if !validID(model) {
		return errors.New("expected a model ID")
	}
	config := fmt.Sprintf(`chatgpt_base_url = "%s/chatgpt/"
openai_base_url = "%s/v1"
model = "%s"
model_provider = "oaiso"
check_for_update_on_startup = false
analytics.enabled = false
otel.metrics_exporter = "none"
features.apps = false
[model_providers.oaiso]
name = "Oaiso"
base_url = "%s/v1"
wire_api = "responses"
requires_openai_auth = true
supports_websockets = false
`, base, base, model, base)
	if err := atomicWrite(filepath.Join(dir, "config.toml"), []byte(config)); err != nil {
		return err
	}
	return saveJSON(filepath.Join(dir, "auth.json"), object{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "last_refresh": creds.LastRefresh,
		"tokens": object{"access_token": creds.Token, "refresh_token": "", "id_token": creds.IDToken, "account_id": creds.Account},
	})
}

// The private app socket carries only JSON-RPC stdio. Closing it also
// terminates PID 1 if the host supervisor exits unexpectedly.
func startCodex(parent context.Context, conn net.Conn) (*rpc, error) {
	ctx, cancel := context.WithCancel(parent)
	c := &rpc{in: conn, waiting: make(map[int64]chan message), cancel: cancel, done: make(chan struct{})}
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	go func() { c.read(conn); close(c.done) }()
	err := c.call(ctx, "initialize", object{"clientInfo": object{"name": "oaiso", "version": "1"}, "capabilities": object{"experimentalApi": true}}, nil)
	if err == nil {
		err = c.send(object{"method": "initialized"})
	}
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}
