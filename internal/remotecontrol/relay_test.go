package remotecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

func testSession(t *testing.T) *session {
	t.Helper()
	s := &session{ctx: t.Context(), routes: map[string]*route{}, revoked: map[string]bool{}}
	for _, name := range []string{"blue", "green"} {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		b := &bridge{ctx: ctx, cancel: cancel, token: "exec-secret-" + name, environment: "env-" + name, active: true,
			target: sandbox.RemoteTarget{Name: name, ID: strings.Repeat("1", 64), Boot: strings.Repeat("2", 36), Token: "vm-secret-" + name}}
		s.routes[name] = &route{bridge: b, summary: json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"old","path":"private","turns":[]}`, name))}
	}
	return s
}

func activeFilter(t *testing.T) *relayFilter {
	f := newFilter(testSession(t))
	f.streams[callKey{"phone", "one", ""}] = &streamState{admitted: true}
	return f
}

func clientFrame(method, args string) []byte {
	return fmt.Appendf(nil, `{"type":"client_message","client_id":"phone","stream_id":"one","message":{"id":7,"method":%q,"params":%s}}`, method, args)
}

func serverFrame(message string) []byte {
	return fmt.Appendf(nil, `{"type":"server_message","client_id":"phone","stream_id":"one","seq_id":4,"message":%s}`, message)
}

func TestRelayOnlyAllowsApprovedThreadActions(t *testing.T) {
	for _, test := range []struct{ method, args string }{
		{"thread/resume", `{"threadId":"blue"}`},
		{"thread/read", `{"threadId":"green","includeTurns":true}`},
		{"thread/turns/list", `{"threadId":"blue","limit":10}`},
		{"thread/items/list", `{"threadId":"green","turnId":"abc-123"}`},
		{"turn/start", `{"threadId":"blue","input":[{"type":"text","text":"check the tests"}]}`},
		{"turn/interrupt", `{"threadId":"blue","turnId":"abc-123"}`},
	} {
		f := activeFilter(t)
		out, err := f.incoming(t.Context(), clientFrame(test.method, test.args))
		if err != nil || !bytes.Contains(out, []byte(test.method)) {
			t.Errorf("expected %s, got %s (%v)", test.method, out, err)
		}
		if _, err = f.incoming(t.Context(), clientFrame(test.method, test.args)); err == nil {
			t.Error("accepted a duplicate outstanding request")
		}
	}
}

func TestMobileConversationOptions(t *testing.T) {
	for _, tc := range []struct{ method, args, want string }{
		{"turn/start", `{"threadId":"green","clientUserMessageId":"user-123","cwd":null,"input":[{"type":"text","text":"ok"}]}`, `"clientUserMessageId":"user-123"`},
		{"thread/resume", `{"threadId":"green","initialTurnsPage":{"limit":120,"itemsView":"summary"},"model":null}`, `"initialTurnsPage":{"itemsView":"summary","limit":100}`},
		{"thread/turns/list", `{"threadId":"blue","limit":45,"sortDirection":"desc","deferImages":true}`, `"deferImages":true`},
		{"thread/items/list", `{"threadId":"green","deferOutput":{"commandExecution":true}}`, `"deferOutput":{"commandExecution":true}`},
	} {
		out, err := activeFilter(t).incoming(t.Context(), clientFrame(tc.method, tc.args))
		if err != nil || !bytes.Contains(out, []byte(tc.want)) || bytes.Contains(out, []byte("null")) {
			t.Errorf("unexpected projection of %s: %s (%v)", tc.method, out, err)
		}
	}
}

func TestRelayDeniesControlAndOverrides(t *testing.T) {
	tests := map[string]string{
		"thread/start": `{"cwd":"/etc"}`, "thread/read": `{"threadId":"unknown"}`,
		"thread/settings/update": `{"threadId":"blue","environments":[]}`,
		"thread/resume":          `{"threadId":"blue","path":"/etc"}`,
		"environment/add":        `{"execServerUrl":"ws://127.0.0.1:1/"}`,
		"command/exec":           `{"command":["pwd"]}`, "fs/readFile": `{"path":"/etc"}`,
		"remoteControl/pairing/start": `{}`, "account/read": `{}`, "config/value/write": `{}`,
		"turn/start": `{"threadId":"blue","input":[{"type":"localImage","path":"/etc"}]}`,
	}
	check := func(method, args string) {
		t.Helper()
		f := activeFilter(t)
		out, err := f.incoming(t.Context(), clientFrame(method, args))
		if err != nil || !bytes.Contains(out, []byte(`"includedThreadIds":[]`)) || bytes.Contains(out, []byte(method)) {
			t.Errorf("unsafe command passed through %s (%v)", method, err)
		}
		out, _, err = f.outgoing(serverFrame(`{"id":7,"result":{"data":[{"id":"unknown"}]}}`))
		if err != nil || !bytes.Contains(out, []byte(`"error"`)) || bytes.Contains(out, []byte("unknown")) {
			t.Errorf("no private denial for %s", method)
		}
	}
	for method, args := range tests {
		check(method, args)
	}
	for _, field := range []string{"cwd", "environments", "sandboxPolicy", "permissions", "approvalPolicy", "model", "config", "history", "tools", "attachments"} {
		check("turn/start", fmt.Sprintf(`{"threadId":"green","input":[{"type":"text","text":"test"}],%q:"override"}`, field))
	}
	check("thread/resume", `{"threadId":"blue","initialTurnsPage":{"cwd":"/tmp"}}`)
	check("thread/turns/list", `{"threadId":"blue","itemsView":"unknown"}`)
	check("turn/start", `{"threadId":"blue","model":null,"cwd":"/tmp","input":[{"type":"text","text":"hi"}]}`)
}

func TestRelayRejectsAmbiguousFrames(t *testing.T) {
	request := string(clientFrame("thread/resume", `{"threadId":"blue"}`))
	for _, bad := range []string{
		request + request, strings.Replace(request, `"method"`, `"Method":"fs/readFile","method"`, 1),
		strings.Replace(request, `"threadId"`, `"threadId":"green","threadId"`, 1),
		strings.Replace(request, `"id":7`, `"id":[]`, 1),
		strings.Replace(request, "client_message", "client_message_chunk", 1),
		strings.Replace(request, "blue", strings.Repeat("x", 256<<10), 1),
		`{"type":"ack","client_id":"phone","stream_id":"one","seq_id":{"x":1}}`,
	} {
		if out, err := activeFilter(t).incoming(t.Context(), []byte(bad)); err == nil || out != nil {
			t.Error("accepted ambiguous or unsupported relay frame")
		}
	}
	f := newFilter(testSession(t))
	if out, _ := f.incoming(t.Context(), []byte(request)); out != nil {
		t.Error("accepted unauthenticated stream")
	}
}

func TestRequestIDsUseCanonicalIdentity(t *testing.T) {
	for _, ids := range [][2]string{{"-0", "0"}, {`"\u0061"`, `"a"`}} {
		f := activeFilter(t)
		first := bytes.Replace(clientFrame("thread/list", "{}"), []byte(`"id":7`), []byte(`"id":`+ids[0]), 1)
		second := bytes.Replace(clientFrame("thread/read", `{"threadId":"blue"}`), []byte(`"id":7`), []byte(`"id":`+ids[1]), 1)
		if _, err := f.incoming(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		if _, err := f.incoming(t.Context(), second); err == nil {
			t.Fatal("two permissions reserved for one app-server response")
		}
	}
}

func TestRelayProjectsOnlyLiveThreads(t *testing.T) {
	f := activeFilter(t)
	data, err := f.incoming(t.Context(), clientFrame("thread/list", `{"includedThreadIds":["foreign"]}`))
	if err != nil || !bytes.Contains(data, []byte("blue")) || !bytes.Contains(data, []byte("green")) || bytes.Contains(data, []byte("foreign")) {
		t.Fatal("list scope came from client")
	}
	out, _, err := f.outgoing(serverFrame(`{"id":7,"result":{"data":[{"id":"foreign","name":"hidden"},{"id":"green","path":"/private","extra":{"secret":1}}],"readStates":{"foreign":true},"futureField":"private"}}`))
	if err != nil || !bytes.Contains(out, []byte("[blue] Oaiso")) || !bytes.Contains(out, []byte("[green] Oaiso")) {
		t.Fatal("missing indexed or empty thread")
	}
	for _, hidden := range []string{"foreign", "private", "secret"} {
		if bytes.Contains(out, []byte(hidden)) {
			t.Errorf("leaked %s", hidden)
		}
	}
	_, _ = f.incoming(t.Context(), clientFrame("thread/read", `{"threadId":"blue"}`))
	f.host.routes["blue"].cancel()
	late := bytes.Replace(serverFrame(`{"id":7,"result":{"thread":{"id":"blue","preview":"private"}}}`), []byte(`"seq_id":4`), []byte(`"seq_id":5`), 1)
	out, _, err = f.outgoing(late)
	if err != nil || !bytes.Contains(out, []byte("error")) || bytes.Contains(out, []byte("private")) {
		t.Fatal("late data from detached thread")
	}
	if _, err := f.incoming(t.Context(), []byte(`{"type":"ack","client_id":"phone","stream_id":"one","seq_id":5}`)); err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{
		`{"method":"turn/completed","params":{"threadId":"blue"}}`,
		`{"method":"configWarning","params":{"summary":"private"}}`,
		`{"method":"item/started","params":{"threadId":"foreign"}}`,
		`{"method":"thread/settings/updated","params":{"threadId":"green","config":"private"}}`,
		`{"method":"thread/future","params":{"threadId":"green"}}`,
		`{"method":"item/started","id":8,"params":{"threadId":"green"}}`,
		`{"id":8,"result":{"name":"private"}}`,
	} {
		out, ack, err := f.outgoing(serverFrame(message))
		if out != nil || err != nil || !bytes.Contains(ack, []byte(`"type":"ack"`)) {
			t.Fatal("out of scope event or response forwarded")
		}
	}
	out, _, err = f.outgoing(serverFrame(`{"method":"turn/completed","params":{"threadId":"green"}}`))
	if err != nil || out == nil {
		t.Fatal("unrelated thread disabled")
	}
	f.host.revoked["phone"] = true
	if out, _ = f.incoming(t.Context(), clientFrame("thread/list", "{}")); out != nil {
		t.Fatal("revoked client granted access")
	}
}

func FuzzRemoteControlEnvelope(f *testing.F) {
	f.Add(clientFrame("turn/start", `{"threadId":"blue","input":[{"type":"text","text":"test"}]}`))
	f.Add(clientFrame("command/exec", `{"command":["pwd"]}`))
	f.Add(clientFrame("thread/read", `{"threadId":"foreign"}`))
	f.Add([]byte(`{"type":"ping","client_id":"phone","stream_id":"one","cursor":"resume+1="}`))
	f.Add([]byte(`{"type":"ack","client_id":"phone","stream_id":"one","seq_id":8,"segment_id":1}`))
	f.Add([]byte(`{"type":"client_closed","client_id":"phone","stream_id":"one"}`))
	chunk := clientPart(`{"id":3,"method":"thread/list","params":{}}`, 0)
	chunk.Count = 1
	chunk.Chunk = []byte(`{"id":3,"method":"thread/list","params":{}}`)
	seed, _ := json.Marshal(chunk)
	f.Add(seed)
	f.Fuzz(func(t *testing.T, raw []byte) {
		filter := activeFilter(t)
		// An unrecognized stream cannot be admitted by this offline fixture.
		var frame envelope
		if json.Unmarshal(raw, &frame) != nil || frame.Client != "phone" || frame.Stream != "one" {
			return
		}
		out, err := filter.incoming(t.Context(), raw)
		if err != nil || out == nil {
			return
		}
		var decoded envelope
		if json.Unmarshal(out, &decoded) != nil {
			t.Fatal("invalid relay output")
		}
		if decoded.Type == "ack" || decoded.Type == "ping" || decoded.Type == "client_closed" {
			if len(decoded.Message) != 0 {
				t.Fatal("RPC smuggled in a transport event")
			}
			return
		}
		var call request
		if json.Unmarshal(decoded.Message, &call) != nil || !slices.Contains([]string{"initialize", "initialized", "thread/list", "thread/read", "thread/resume", "thread/unsubscribe", "thread/turns/list", "thread/items/list", "turn/start", "turn/interrupt"}, call.Method) {
			t.Fatal("unexpected forwarded RPC")
		}
		var args map[string]json.RawMessage
		if len(call.Params) > 0 && json.Unmarshal(call.Params, &args) != nil {
			t.Fatal("invalid parameters")
		}
		for _, k := range []string{"cwd", "sandbox", "approvalPolicy", "path", "environments", "permissions", "model", "history"} {
			if _, ok := args[k]; ok {
				t.Fatalf("forwarded %s", k)
			}
		}
	})
}
