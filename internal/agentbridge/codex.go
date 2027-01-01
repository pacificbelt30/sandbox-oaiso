package agentbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/pacificbelt30/codex-dock/internal/approvalwire"
)

// Keep the original JSON ID for the response (numeric zero is valid).
func codexID(id json.RawMessage) string {
	if len(id) == 0 || len(id) > 512 {
		return ""
	}
	if id[0] == '"' {
		var str string
		if json.Unmarshal(id, &str) == nil && str != "" {
			return "s:" + str
		}
	} else if n, err := strconv.ParseInt(string(id), 10, 64); err == nil {
		return "n:" + strconv.FormatInt(n, 10)
	}
	return ""
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
	Params json.RawMessage `json:"params"`
}

func (s *session) codex(line []byte) error {
	var msg rpcMessage
	if json.Unmarshal(line, &msg) != nil {
		return errors.New("invalid Codex app-server message")
	}
	if msg.Method == "" {
		return s.codexResult(msg)
	}
	if len(msg.ID) > 0 {
		return s.codexRequest(msg)
	}
	var p struct {
		ThreadID  string          `json:"threadId"`
		TurnID    string          `json:"turnId"`
		RequestID json.RawMessage `json:"requestId"`
		ItemID    string          `json:"itemId"`
		Changes   json.RawMessage `json:"changes"`
		Item      struct {
			Type, ID, Text string
			Changes        json.RawMessage `json:"changes"`
		} `json:"item"`
		Turn struct{ ID, Status string } `json:"turn"`
	}
	switch msg.Method {
	case "item/started", "item/completed", "turn/completed", "serverRequest/resolved", "item/fileChange/patchUpdated":
	default:
		return nil
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return errors.New("invalid Codex notification")
	}
	if s.thread == "" || p.ThreadID != s.thread {
		return nil
	}
	if msg.Method == "serverRequest/resolved" {
		s.withdraw(codexID(p.RequestID))
		return nil
	}
	if msg.Method == "turn/completed" {
		if !s.ready || p.Turn.ID != s.turn {
			return nil
		}
		if p.Turn.Status != "completed" {
			return errors.New("incomplete Codex turn")
		}
		s.done = true
		return nil
	}
	if !s.ready || p.TurnID != s.turn {
		return nil
	}
	if msg.Method == "item/fileChange/patchUpdated" {
		return s.updatePatch(p.ItemID, p.Changes, false)
	}
	if p.Item.Type == "fileChange" {
		return s.updatePatch(p.Item.ID, p.Item.Changes, msg.Method == "item/completed")
	}
	if msg.Method == "item/completed" && p.Item.Type == "agentMessage" {
		_, err := fmt.Fprintln(s.stdout, p.Item.Text)
		return err
	}
	return nil
}

// A preview must never authorize a later version of a patch. Withdraw
// existing reviews on change and require a fresh native request.
func (s *session) updatePatch(id string, changes json.RawMessage, complete bool) error {
	if id == "" || len(id) > 512 {
		return errors.New("invalid Codex file change")
	}
	if !complete && bytes.Equal(s.files[id], changes) {
		return nil
	}
	for key, q := range s.pending {
		if q.fileID != id {
			continue
		}
		s.withdraw(key)
		if !complete {
			if err := s.send(q.reply(false)); err != nil {
				return err
			}
		}
	}
	delete(s.files, id)
	if !complete && len(s.files) < approvalwire.MaxParallel && len(changes) > 0 && len(changes) <= approvalwire.MaxBytes {
		s.files[id] = changes
	}
	return nil
}

func (s *session) codexResult(msg rpcMessage) error {
	if s.waitingID == "" || s.waitingID != string(msg.ID) {
		return errors.New("unexpected Codex response")
	}
	s.waitingID = ""
	if len(msg.Error) > 0 && !bytes.Equal(msg.Error, []byte("null")) || len(msg.Result) == 0 {
		return errors.New("request rejected by Codex app-server")
	}
	switch string(msg.ID) {
	case "1":
		if s.thread != "" {
			return errors.New("duplicate Codex initialization")
		}
		if err := s.send(object{"method": "initialized"}); err != nil {
			return err
		}
		// app-server does not use OPENAI_API_KEY as automatically as exec.
		// Authenticate only with the worker's existing placeholder. In OAuth
		// mode the verified entrypoint has already prepared auth.json.
		if s.config.Token != "" && os.Getenv("OPENAI_API_KEY") == s.config.Token {
			s.waitingID = "4"
			return s.send(object{"id": 4, "method": "account/login/start", "params": object{"type": "apiKey", "apiKey": s.config.Token}})
		}
		return s.startCodexThread()
	case "4":
		var account struct{ Type string }
		if s.thread != "" || json.Unmarshal(msg.Result, &account) != nil || account.Type != "apiKey" {
			return errors.New("worker credential rejected by Codex")
		}
		return s.startCodexThread()
	case "2":
		var v struct {
			Thread   struct{ ID string } `json:"thread"`
			Policy   string              `json:"approvalPolicy"`
			Reviewer string              `json:"approvalsReviewer"`
		}
		if s.thread != "" || json.Unmarshal(msg.Result, &v) != nil || v.Thread.ID == "" || v.Policy != s.config.Policy || v.Reviewer != "user" {
			return errors.New("unexpected approval policy returned by Codex")
		}
		s.thread = v.Thread.ID
		s.waitingID = "3"
		return s.send(object{"id": 3, "method": "turn/start", "params": object{"threadId": s.thread, "input": []object{{"type": "text", "text": s.config.Task}}}})
	case "3":
		var v struct {
			Turn struct{ ID string } `json:"turn"`
		}
		if s.thread == "" || s.ready || json.Unmarshal(msg.Result, &v) != nil || v.Turn.ID == "" {
			return errors.New("invalid Codex turn")
		}
		s.turn = v.Turn.ID
		s.ready = true
		return nil
	}
	return errors.New("unexpected Codex response")
}

func (s *session) startCodexThread() error {
	cwd, err := os.Getwd()
	if err != nil {
		return errors.New("cannot determine the working directory")
	}
	opts := object{"cwd": cwd, "approvalPolicy": s.config.Policy, "approvalsReviewer": "user"}
	if s.config.Model != "" {
		opts["model"] = s.config.Model
	}
	// The verified entrypoint supplies Kata's existing sandbox configuration.
	s.waitingID = "2"
	return s.send(object{"id": 2, "method": "thread/start", "params": opts})
}

func (s *session) codexRequest(msg rpcMessage) error {
	key := codexID(msg.ID)
	if key == "" || s.pending[key] != nil {
		return errors.New("invalid or duplicate Codex request ID")
	}
	var p struct {
		ThreadID    string          `json:"threadId"`
		TurnID      string          `json:"turnId"`
		ItemID      string          `json:"itemId"`
		Permissions json.RawMessage `json:"permissions"`
	}
	unsupported := func() error {
		return s.send(object{"id": msg.ID, "error": object{"code": -32601, "message": "Unsupported background request"}})
	}
	if !s.ready || json.Unmarshal(msg.Params, &p) != nil || p.ThreadID != s.thread || p.TurnID != s.turn || p.ItemID == "" {
		return unsupported()
	}
	// Project the action, never a proposed persistent rule or unrelated history.
	var fields map[string]json.RawMessage
	if json.Unmarshal(msg.Params, &fields) != nil {
		return unsupported()
	}
	details := object{}
	for _, k := range []string{"cwd", "reason", "kind", "environmentId", "networkApprovalContext", "command", "grantRoot", "permissions", "additionalPermissions"} {
		if v := fields[k]; len(v) > 0 && string(v) != "null" {
			details[k] = v
		}
	}
	reply := func(allow bool) object {
		decision := "decline"
		if allow {
			decision = "accept"
		}
		return object{"id": msg.ID, "result": object{"decision": decision}}
	}
	switch msg.Method {
	case "item/commandExecution/requestApproval":
		return s.review(key, "command", "exec", details, reply)
	case "item/fileChange/requestApproval":
		changes := s.files[p.ItemID]
		details["changes"] = changes
		if err := s.review(key, "file_change", "apply_patch", details, reply); err != nil {
			return err
		}
		if q := s.pending[key]; q != nil {
			q.fileID = p.ItemID
		}
		return nil
	case "item/permissions/requestApproval":
		// A permission grant lasts at most the current turn. Never grant
		// unrequested permissions or copy a grant to a subsequent turn.
		details["scope"] = "turn"
		return s.review(key, "permissions", "request_permissions", details, func(allow bool) object {
			result := object{"scope": "turn", "permissions": object{}}
			if allow {
				result["permissions"] = p.Permissions
			}
			return object{"id": msg.ID, "result": result}
		})
	default:
		return unsupported()
	}
}
