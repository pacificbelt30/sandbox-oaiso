package remotecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

// Never give the phone an unrestricted app-server transport. Decode a
// complete frame and construct a new RPC from the accepted fields. In
// particular no client may select a path, executor, tool, model or policy.
type envelope struct {
	Type    string          `json:"type"`
	Client  string          `json:"client_id"`
	Stream  string          `json:"stream_id"`
	Seq     *uint64         `json:"seq_id,omitempty"`
	Cursor  string          `json:"cursor,omitempty"`
	Status  string          `json:"status,omitempty"`
	Message json.RawMessage `json:"message,omitempty"`
}

type request struct {
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
	JSONRPC string          `json:"jsonrpc,omitempty"`
}

type callKey struct{ client, stream, id string }
type permitted struct{ method, thread string }

// Compare RPC IDs as the app-server will serialize them. Different spellings
// of one string (or -0 and 0) must not create separate pending permissions.
func canonicalID(id json.RawMessage) string {
	if len(id) == 0 || len(id) > 164 || string(id) == "null" {
		return ""
	}
	var n int64
	var s string
	if json.Unmarshal(id, &n) == nil {
		return strconv.FormatInt(n, 10)
	}
	if json.Unmarshal(id, &s) == nil && validID(s) {
		return strconv.Quote(s)
	}
	return ""
}

type textInput struct {
	Type     string            `json:"type"`
	Text     string            `json:"text"`
	Elements []json.RawMessage `json:"text_elements,omitempty"`
}

type historyPage struct {
	Limit     uint32 `json:"limit,omitempty"`
	Direction string `json:"sortDirection,omitempty"`
	View      string `json:"itemsView,omitempty"`
}

func (p historyPage) apply(out object, turns bool) bool {
	if p.Limit > 0 {
		out["limit"] = min(p.Limit, 100)
	}
	if p.Direction != "" {
		if p.Direction != "asc" && p.Direction != "desc" {
			return false
		}
		out["sortDirection"] = p.Direction
	}
	if p.View != "" {
		if !turns || !slices.Contains([]string{"notLoaded", "summary", "full"}, p.View) {
			return false
		}
		out["itemsView"] = p.View
	}
	return true
}

type params struct {
	historyPage
	Thread        string       `json:"threadId"`
	Turn          string       `json:"turnId,omitempty"`
	Input         []textInput  `json:"input,omitempty"`
	ClientMessage string       `json:"clientUserMessageId,omitempty"`
	Include       bool         `json:"includeTurns,omitempty"`
	Exclude       bool         `json:"excludeTurns,omitempty"`
	Initial       *historyPage `json:"initialTurnsPage,omitempty"`
	Cursor        string       `json:"cursor,omitempty"`
	DeferImages   bool         `json:"deferImages,omitempty"`
	DeferOutput   *struct {
		Command bool `json:"commandExecution,omitempty"`
		Tool    bool `json:"mcpToolCall,omitempty"`
	} `json:"deferOutput,omitempty"`
}

// Clients may serialize unset optional fields as null. Drop them before
// validation and never pass a null override through to the app-server.
func decodeParams(raw json.RawMessage, dst *params) bool {
	const limit = 128 << 10
	if len(raw) > limit {
		return false
	}
	if bytes.Contains(raw, []byte("null")) {
		var fields map[string]json.RawMessage
		if strictjson.Decode(bytes.NewReader(raw), limit, &fields) != nil {
			return false
		}
		for k, v := range fields {
			if string(v) == "null" {
				delete(fields, k)
			}
		}
		raw, _ = json.Marshal(fields)
	}
	return strictjson.Decode(bytes.NewReader(raw), limit, dst) == nil
}

func (s *session) allow(q request) (object, permitted) {
	p := permitted{method: q.Method}
	switch q.Method {
	case "initialize":
		return object{"clientInfo": object{"name": "oaiso_mobile", "version": "1"}, "capabilities": object{"experimentalApi": true}}, p
	case "initialized":
		return object{}, p
	case "thread/list":
		ids := []string{}
		s.mu.RLock()
		for tid, rt := range s.routes {
			if rt.ready() {
				ids = append(ids, tid)
			}
		}
		s.mu.RUnlock()
		return object{"limit": maxWorkers, "includedThreadIds": ids}, p
	}
	var in params
	if !decodeParams(q.Params, &in) || !validID(in.Thread) || !s.active(in.Thread) {
		return nil, permitted{}
	}
	p.thread = in.Thread
	out := object{"threadId": in.Thread}
	switch q.Method {
	case "thread/unsubscribe":
	case "thread/resume":
		if in.Exclude {
			out["excludeTurns"] = true
		}
		if in.Initial != nil {
			page := object{}
			if !in.Initial.apply(page, true) {
				return nil, permitted{}
			}
			out["initialTurnsPage"] = page
		}
	case "thread/read":
		out["includeTurns"] = in.Include
	case "thread/turns/list", "thread/items/list":
		if !in.apply(out, q.Method == "thread/turns/list") || len(in.Cursor) > 1024 {
			return nil, permitted{}
		}
		if in.Cursor != "" {
			out["cursor"] = in.Cursor
		}
		if in.DeferImages {
			out["deferImages"] = true
		}
		if q.Method == "thread/items/list" {
			if in.Turn != "" {
				if !validID(in.Turn) {
					return nil, permitted{}
				}
				out["turnId"] = in.Turn
			}
			if in.DeferOutput != nil {
				out["deferOutput"] = in.DeferOutput
			}
		}
	case "turn/interrupt":
		if !validID(in.Turn) {
			return nil, permitted{}
		}
		out["turnId"] = in.Turn
	case "turn/start":
		if len(in.Input) < 1 || len(in.Input) > 16 {
			return nil, permitted{}
		}
		for _, v := range in.Input {
			if v.Type != "text" || v.Text == "" || len(v.Elements) != 0 {
				return nil, permitted{}
			}
		}
		out["input"] = in.Input
		if in.ClientMessage != "" {
			if !validID(in.ClientMessage) {
				return nil, permitted{}
			}
			out["clientUserMessageId"] = in.ClientMessage
		}
	default:
		return nil, permitted{}
	}
	return out, p
}

func (f *relayFilter) incoming(ctx context.Context, data []byte) ([]byte, error) {
	wire, err := f.decodeClient(data)
	if err != nil || wire == nil {
		return nil, err
	}
	frame := wire.envelope
	invalid := errors.New("invalid client frame")
	if f.host.revokedClient(frame.Client) {
		return nil, nil
	}
	if frame.Type != "client_message" {
		return f.control(ctx, *wire)
	}
	var q request
	if strictjson.Decode(bytes.NewReader(frame.Message), 256<<10, &q) != nil ||
		q.Method == "" || q.JSONRPC != "" && q.JSONRPC != "2.0" {
		return nil, invalid
	}
	if !f.accept(ctx, &frame, q.Method == "initialize") {
		return nil, nil
	}
	if q.Method == "initialized" {
		if len(q.ID) != 0 {
			return nil, invalid
		}
		frame.Message = json.RawMessage(`{"method":"initialized"}`)
		return json.Marshal(frame)
	}
	id := canonicalID(q.ID)
	if id == "" {
		return nil, invalid
	}
	q.ID = json.RawMessage(id)
	args, permission := f.host.allow(q)
	if args == nil {
		// Let Codex allocate the stream sequence number for the denial.
		// This side-effect-free query unconditionally matches zero threads.
		q.Method = "thread/list"
		args = object{"includedThreadIds": []string{}}
	}
	key := callKey{frame.Client, frame.Stream, id}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.pending[key]; exists || len(f.pending) >= 128 {
		return nil, invalid
	}
	f.pending[key] = permission
	q.Params, _ = json.Marshal(args)
	frame.Message, _ = json.Marshal(q)
	return json.Marshal(frame)
}

func (s *session) projectThread(thread object) bool {
	tid, _ := thread["id"].(string)
	rt := s.routes[tid]
	if rt == nil || !rt.ready() {
		return false
	}
	thread["name"], thread["path"], thread["cwd"] = title(rt.target.Name), nil, "/workspace"
	delete(thread, "extra")
	thread["environments"] = environments(rt.bridge)
	return true
}

// Codex doesn't index empty threads. Include the summary returned by
// thread/start until the first real user turn lands, with no paid seed turn.
func (s *session) projectList(result object) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]bool)
	list := []object{}
	rows, _ := result["data"].([]any)
	for _, item := range rows {
		if row, ok := item.(object); ok && s.projectThread(row) {
			id, _ := row["id"].(string)
			seen[id] = true
			list = append(list, row)
		}
	}
	for tid, rt := range s.routes {
		if seen[tid] {
			continue
		}
		var row object
		if json.Unmarshal(rt.summary, &row) == nil && s.projectThread(row) {
			row["turns"] = []object{}
			list = append(list, row)
		}
	}
	slices.SortFunc(list, func(a, b object) int {
		x, _ := a["name"].(string)
		y, _ := b["name"].(string)
		return strings.Compare(x, y)
	})
	clear(result)
	result["data"], result["readStates"], result["nextCursor"], result["backwardsCursor"] = list, object{}, nil, nil
}

func scopedNotification(method string) bool {
	switch method {
	case "thread/status/changed", "thread/name/updated", "thread/tokenUsage/updated", "thread/compacted", "thread/closed",
		"turn/started", "turn/completed", "turn/diff/updated", "turn/plan/updated",
		"item/started", "item/completed", "item/agentMessage/delta", "item/plan/delta",
		"item/commandExecution/outputDelta", "item/fileChange/outputDelta", "item/fileChange/patchUpdated",
		"item/reasoning/summaryPartAdded", "item/reasoning/summaryTextDelta":
		return true
	}
	return false
}

func (f *relayFilter) outgoing(data []byte) ([]byte, []byte, error) {
	var frame envelope
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result object          `json:"result"`
		Error  json.RawMessage `json:"error"`
		Params struct {
			Thread string `json:"threadId"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &frame) != nil || frame.Seq == nil || !validID(frame.Client) || !validID(frame.Stream) {
		return nil, nil, errors.New("invalid server frame")
	}
	if frame.Type != "server_message" {
		return f.serverControl(frame)
	}
	if frame.Status != "" || frame.Cursor != "" || json.Unmarshal(frame.Message, &msg) != nil {
		return nil, nil, errors.New("invalid server message")
	}
	s := f.host
	admitted, p, ok := f.permission(frame, msg.Method, canonicalID(msg.ID))
	if !admitted || s.revokedClient(frame.Client) {
		return f.deliver(frame, false)
	}
	if msg.Method != "" {
		if len(msg.ID) != 0 || !s.active(msg.Params.Thread) || !scopedNotification(msg.Method) {
			return f.deliver(frame, false)
		}
	} else {
		if !ok {
			return f.deliver(frame, false)
		}
		denied := p.method == "" || p.thread != "" && !s.active(p.thread)
		if !denied && len(msg.Error) == 0 {
			switch p.method {
			case "initialize":
				msg.Result = object{"userAgent": "oaiso", "codexHome": "/workspace", "platformFamily": "unix", "platformOs": "linux"}
			case "thread/list":
				if msg.Result == nil {
					msg.Result = object{}
				}
				s.projectList(msg.Result)
			case "thread/read", "thread/resume":
				thread, _ := msg.Result["thread"].(object)
				s.mu.RLock()
				denied = thread["id"] != p.thread || !s.projectThread(thread)
				s.mu.RUnlock()
				delete(msg.Result, "instructionSources")
				delete(msg.Result, "runtimeWorkspaceRoots")
				if !denied && p.method == "thread/resume" {
					msg.Result["cwd"] = "/workspace"
				}
			}
		}
		if denied || len(msg.Error) > 0 {
			frame.Message, _ = json.Marshal(object{"id": msg.ID, "error": object{"code": -32601, "message": "Operation unavailable for this shared VM"}})
		} else {
			frame.Message, _ = json.Marshal(object{"id": msg.ID, "result": msg.Result})
		}
	}
	return f.deliver(frame, true)
}

func (s *session) relay(_ context.Context, local, up *websocket.Conn) {
	select {
	case <-s.ready:
	case <-s.ctx.Done():
		return
	}
	// Codex retains streams and replays unacknowledged replies after an
	// upstream reconnect. Keep the matching permissions for that process.
	if !s.relayMu.TryLock() {
		return
	}
	defer s.relayMu.Unlock()
	if s.filter == nil {
		s.filter = newFilter(s)
	} else if !s.filter.revalidate(s.ctx) {
		return
	}
	filter := s.filter
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	local.SetReadLimit(frameLimit)
	up.SetReadLimit(clientLimit)
	stop := context.AfterFunc(ctx, func() { _ = local.Close(); _ = up.Close() })
	defer stop()
	// Both peer messages and locally generated acknowledgements go to
	// Codex. Serialize writes and their deadlines on that socket.
	var localMu sync.Mutex
	sendLocal := func(data []byte) error {
		localMu.Lock()
		defer localMu.Unlock()
		return sendFrame(local, data)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			data, err := readFrame(up)
			if err != nil {
				return
			}
			send, err := filter.incoming(ctx, data)
			if err != nil || send != nil && sendLocal(send) != nil {
				return
			}
		}
	}()
	for {
		data, err := readServerFrame(local)
		if err != nil {
			break
		}
		send, ack, err := filter.outgoing(data)
		if err != nil || send != nil && filter.sendServerFrame(up, send) != nil || ack != nil && sendLocal(ack) != nil {
			break
		}
	}
	cancel()
	<-done
}
