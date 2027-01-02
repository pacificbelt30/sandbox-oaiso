package agentbridge

import (
	"encoding/json"
	"errors"
	"fmt"
)

func (s *session) claude(line []byte) error {
	var msg struct {
		Type     string `json:"type"`
		ID       string `json:"request_id"`
		Response struct {
			ID      string `json:"request_id"`
			Subtype string `json:"subtype"`
		} `json:"response"`
		Request struct {
			Subtype     string          `json:"subtype"`
			Tool        string          `json:"tool_name"`
			Input       json.RawMessage `json:"input"`
			Description string          `json:"description"`
			Path        string          `json:"blocked_path"`
		} `json:"request"`
		Result  string `json:"result"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return errors.New("invalid Claude Code stream message")
	}
	switch msg.Type {
	case "control_response":
		if msg.Response.ID != "oaiso-init" || msg.Response.Subtype != "success" || s.ready {
			return errors.New("could not initialize Claude Code")
		}
		s.ready = true
		return s.send(object{"type": "user", "session_id": "", "parent_tool_use_id": nil, "message": object{"role": "user", "content": s.config.Task}})
	case "control_cancel_request":
		s.withdraw(msg.ID)
	case "control_request":
		if !s.ready || msg.ID == "" || len(msg.ID) > 512 || s.pending[msg.ID] != nil {
			return errors.New("invalid or duplicate Claude Code request")
		}
		if msg.Request.Subtype != "can_use_tool" {
			return s.send(object{"type": "control_response", "response": object{"subtype": "error", "request_id": msg.ID, "error": "Unsupported background request"}})
		}
		reply := func(allow bool) object {
			decision := object{"behavior": "deny", "message": "Permission denied for this action."}
			if allow {
				decision = object{"behavior": "allow", "updatedInput": msg.Request.Input}
			}
			return object{"type": "control_response", "response": object{"subtype": "success", "request_id": msg.ID, "response": decision}}
		}
		if len(msg.Request.Input) == 0 || msg.Request.Input[0] != '{' || msg.Request.Tool == "AskUserQuestion" {
			return s.send(reply(false))
		}
		details := object{"input": msg.Request.Input}
		if msg.Request.Description != "" {
			details["description"] = msg.Request.Description
		}
		if msg.Request.Path != "" {
			details["blocked_path"] = msg.Request.Path
		}
		return s.review(msg.ID, "tool", msg.Request.Tool, details, reply)
	case "result":
		if !s.ready || msg.IsError || msg.Subtype != "success" {
			return errors.New("incomplete Claude Code turn")
		}
		s.done = true
		_, err := fmt.Fprintln(s.stdout, msg.Result)
		return err
	}
	return nil
}
