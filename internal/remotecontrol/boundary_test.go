package remotecontrol

import (
	"bufio"
	"context"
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

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type fakeWorkers struct {
	Workers
	target sandbox.RemoteTarget
	model  func(context.Context, sandbox.RemoteTarget, io.Reader, io.Writer) error
}

func TestReviewedRemoteActionsRejectStaleSelections(t *testing.T) {
	s := testSession(t)
	s.proxy = &authproxy.ControlClient{}
	vm := s.routes["blue"].target
	s.workers = &fakeWorkers{target: vm}
	for _, c := range []Command{
		{Action: "add", Name: vm.Name, WorkerID: "different", Boot: vm.Boot},
		{Action: "add", Name: vm.Name, WorkerID: vm.ID, Boot: "another-boot"},
		{Action: "add", Name: vm.Name, WorkerID: vm.ID},
		{Action: "add", Name: vm.Name, Boot: vm.Boot},
		{Action: "stop", IfSessionEnds: time.Now()},
		{Action: "pair", IfSessionEnds: time.Now()},
		{Action: "stop", Thread: "blue"},
	} {
		if _, err := s.command(t.Context(), c); err == nil || len(s.state.Workers) != 0 {
			t.Fatalf("accepted stale or incomplete %s review", c.Action)
		}
	}
	s.state.Workers = []binding{{RemoteTarget: vm, Thread: "blue"}}
	if _, err := s.command(t.Context(), Command{Action: "remove", Name: vm.Name, Thread: "was-previously-shared"}); err == nil || !s.active("blue") || len(s.state.Workers) != 1 {
		t.Fatal("removed a replacement conversation")
	}
	if _, err := s.command(t.Context(), Command{Action: "add", Name: vm.Name, WorkerID: vm.ID, Boot: vm.Boot}); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeWorkers) RemoteTarget(context.Context, string) (sandbox.RemoteTarget, error) {
	return f.target, nil
}
func (f *fakeWorkers) ModelRemote(ctx context.Context, a sandbox.RemoteTarget, in io.Reader, out io.Writer) error {
	return f.model(ctx, a, in, out)
}

func TestModelRequestsUseOnlyTheOriginalGuest(t *testing.T) {
	s := testSession(t)
	var calls atomic.Int32
	s.workers = &fakeWorkers{model: func(_ context.Context, vm sandbox.RemoteTarget, in io.Reader, out io.Writer) error {
		calls.Add(1)
		r, err := http.ReadRequest(bufio.NewReader(in))
		if err != nil {
			t.Error(err)
			return err
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "model input" || vm.Name != "green" || r.Host != "127.0.0.1:18083" ||
			r.RequestURI != "/v1/responses" || r.Header.Get("Authorization") != "Bearer vm-secret-green" {
			t.Error("wrong guest or credential in model traffic")
		}
		_, err = io.WriteString(out, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\ndata: test\n\n")
		return err
	}}
	s.routes["blue"].cancel()
	for _, id := range []string{"green", "blue", "unknown", ""} {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader("model input"))
		r.Header.Set("Thread-Id", id)
		r.Header.Set("Authorization", "Bearer host-secret")
		w := httptest.NewRecorder()
		s.model(w, r)
		if id == "green" {
			if w.Code != 200 || w.Body.String() != "data: test\n\n" || !w.Flushed {
				t.Fatal("no SSE response")
			}
		} else if w.Code != 403 {
			t.Error("absent or revoked thread reached model")
		}
	}
	if calls.Load() != 1 {
		t.Errorf("unexpected guest connections %d", calls.Load())
	}
}

func TestGuestCannotRedirectHostModelTraffic(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   int
	}{{"307 Temporary Redirect", http.StatusBadGateway}, {"200 OK", http.StatusOK}} {
		s := testSession(t)
		s.workers = &fakeWorkers{model: func(_ context.Context, _ sandbox.RemoteTarget, in io.Reader, out io.Writer) error {
			req, err := http.ReadRequest(bufio.NewReader(in))
			if err != nil {
				t.Error(err)
				return err
			}
			defer req.Body.Close()
			_, err = io.WriteString(out, "HTTP/1.1 "+tc.status+"\r\nLocation: http://127.0.0.1:18081/admin/issue\r\nSet-Cookie: test=value\r\nContent-Length: 2\r\n\r\n{}")
			return err
		}}
		r := httptest.NewRequest("POST", "/v1/responses", nil)
		r.Header.Set("Thread-Id", "green")
		w := httptest.NewRecorder()
		s.model(w, r)
		if w.Code != tc.want || w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("untrusted response accepted (%s)", tc.status)
		}
	}
}

func TestWorkerRevocationCancelsModelRequest(t *testing.T) {
	s := testSession(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	s.workers = &fakeWorkers{model: func(ctx context.Context, _ sandbox.RemoteTarget, _ io.Reader, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}}
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	r.Header.Set("Thread-Id", "blue")
	done := make(chan struct{})
	go func() { defer close(done); s.model(httptest.NewRecorder(), r) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("request not started")
	}
	s.routes["blue"].cancel()
	for _, event := range []chan struct{}{stopped, done} {
		select {
		case <-event:
		case <-time.After(3 * time.Second):
			t.Fatal("guest model request outlived revocation")
		}
	}
}

func TestBridgeRequiresExactGrantAndEndpoint(t *testing.T) {
	b := testSession(t).routes["green"].bridge
	b.addr = "127.0.0.1:45678"
	request := func() *http.Request {
		r := httptest.NewRequest("GET", "/exec/"+b.environment, nil)
		r.Host = b.addr
		r.Header.Set("Authorization", "Bearer "+b.token)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		return r
	}
	if !b.allowed(request()) {
		t.Fatal("valid request denied")
	}
	for _, alter := range []func(*http.Request){
		func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+b.token) },
		func(r *http.Request) { r.Header.Add("Upgrade", "websocket") },
		func(r *http.Request) { r.Header.Add("Connection", "Upgrade") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer exec-secret-blue") },
		func(r *http.Request) { r.Header.Set("Origin", "http://localhost") },
		func(r *http.Request) { r.URL.RawQuery = "debug" },
		func(r *http.Request) { r.Host = "foreign.example" },
		func(r *http.Request) { r.Method = "POST" },
		func(r *http.Request) { r.Header.Del("Upgrade") },
		func(r *http.Request) { r.URL.Path = "/other" },
	} {
		r := request()
		alter(r)
		if b.allowed(r) {
			t.Fatal("out of scope executor connection")
		}
	}
	b.cancel()
	if b.allowed(request()) {
		t.Fatal("reused canceled grant")
	}
}

func TestContainerDataSocketSeparatesGrants(t *testing.T) {
	s := testSession(t)
	s.addr = "127.0.0.1:18084"
	s.proxy = &authproxy.ControlClient{}
	s.bridges = map[string]*bridge{}
	for _, rt := range s.routes {
		rt.addr = s.addr
		s.bridges[rt.environment] = rt.bridge
	}
	h := s.dataHandler()
	for _, tc := range []struct{ path, token, host string }{
		{"/exec/env-green", "exec-secret-blue", s.addr},
		{"/exec/env-blue", "host-cdx-controller", s.addr},
		{"/exec/env-green", "relay-cdx-device", s.addr},
		{"/exec/env-green", "vm-secret-green", s.addr},
		{"/exec/env-green", "exec-secret-green", "localhost:18084"},
		{"/exec/env-%67reen", "exec-secret-green", s.addr},
		{"/exec/env-green?", "exec-secret-green", s.addr},
		{"/exec/unknown", "exec-secret-green", s.addr},
		{"/admin/issue", "exec-secret-green", s.addr},
		{"/v1/responses", "exec-secret-green", s.addr},
		{"/lease", "exec-secret-green", s.addr},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Host = tc.host
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Errorf("unexpected status for %s: %d", tc.path, w.Code)
		}
	}
}

func TestPrivateStateAndReplacement(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "control")
	lock, err := lockDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if again, err := lockDirectory(dir); err == nil {
		again.Close()
		t.Fatal("concurrent host session")
	}
	s := testSession(t)
	s.dir = dir
	vm := s.routes["blue"].target
	s.state = state{Account: accountKey("work", "1", "account"), Port: 23456, Workers: []binding{{RemoteTarget: vm, Thread: "blue"}}}
	if err := s.persist(); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "state.json")
	bytes, err := os.ReadFile(f)
	if err != nil || strings.Contains(string(bytes), "secret") || strings.Contains(string(bytes), "token") {
		t.Fatal("worker token persisted")
	}
	if s.state, err = loadState(dir); err != nil || len(s.state.Workers) != 1 {
		t.Fatal("valid state not restored")
	}
	for _, change := range []string{"boot", "container"} {
		changed := vm
		if change == "boot" {
			changed.Boot = strings.Repeat("9", 36)
		} else {
			changed.ID = strings.Repeat("8", 64)
		}
		s.workers = &fakeWorkers{target: changed}
		if _, err := s.attach(t.Context(), Command{Name: vm.Name}, true); err == nil || !strings.Contains(err.Error(), "identity changed") {
			t.Error("restored a different " + change)
		}
	}
	s.state.Workers = append(s.state.Workers, s.state.Workers[0])
	if err := s.persist(); err != nil {
		t.Fatal(err)
	}
	if _, err = loadState(dir); err == nil {
		t.Error("duplicate binding accepted")
	}
	if err = os.Chmod(f, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = loadState(dir); err == nil {
		t.Fatal("unsafe state file permissions")
	}
	if err = os.Rename(f, f+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(f+".old", f); err != nil {
		t.Fatal(err)
	}
	if _, err = loadState(dir); err == nil {
		t.Fatal("followed state symlink")
	}
	if err = os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err = privateDir(dir, false); err == nil {
		t.Fatal("public controller directory")
	}
}

func TestDedicatedCodexHome(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "home")
	if err := prepareCodex(dir, "http://127.0.0.1:23456", "unsafe\n", authproxy.ControlCredentials{}); err == nil {
		t.Fatal("model injection accepted")
	}
	err := prepareCodex(dir, "http://127.0.0.1:23456", "gpt-5.4-mini", authproxy.ControlCredentials{Token: "placeholder", IDToken: "dummy", Account: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.toml", "auth.json"} {
		path := filepath.Join(dir, ".codex", name)
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe Codex settings")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if name == "auth.json" {
			var auth struct {
				Tokens map[string]string `json:"tokens"`
			}
			if json.Unmarshal(data, &auth) != nil || auth.Tokens["access_token"] != "placeholder" || auth.Tokens["refresh_token"] != "" {
				t.Fatal("bad scoped login")
			}
		} else if !strings.Contains(string(data), "127.0.0.1:23456/chatgpt/") || !strings.Contains(string(data), "supports_websockets = false") {
			t.Fatal("unrestricted model provider")
		}
	}
}
