// Package approvalwire defines the worker-facing half of the protocol. It
// cannot select a worker, issue a grant or access the admin API.
package approvalwire

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	Path        = "/approval"
	MaxBytes    = 128 << 10
	Timeout     = 10 * time.Minute
	MaxParallel = 8
)

type Action struct {
	Kind    string          `json:"kind"`
	Tool    string          `json:"tool"`
	Details json.RawMessage `json:"details"`
}

// Valid checks that an action has a reviewable payload. This is shared by
// the guest adapter and both sides of the proxy admin protocol. In particular,
// never turn a session-wide grant into a button labelled "approve once".
func (a Action) Valid(agent string) bool {
	if len(a.Details) == 0 || len(a.Details) > MaxBytes || !utf8.Valid(a.Details) ||
		strings.TrimSpace(a.Tool) == "" || len(a.Tool) > 256 || !utf8.ValidString(a.Tool) {
		return false
	}
	if agent == "claude" {
		var d struct {
			Input json.RawMessage `json:"input"`
		}
		return a.Kind == "tool" && a.Tool != "AskUserQuestion" &&
			json.Unmarshal(a.Details, &d) == nil && len(d.Input) > 0 && d.Input[0] == '{'
	}
	if agent != "codex" {
		return false
	}
	switch a.Kind {
	case "command":
		var d struct {
			Kind    string                           `json:"kind"`
			Command string                           `json:"command"`
			Network *struct{ Host, Protocol string } `json:"networkApprovalContext"`
		}
		if a.Tool != "exec" || json.Unmarshal(a.Details, &d) != nil || d.Kind != "" && d.Kind != "command" && d.Kind != "humanCommand" {
			return false
		}
		if d.Network != nil {
			return d.Network.Host != "" && d.Network.Protocol != ""
		}
		return strings.TrimSpace(d.Command) != ""
	case "file_change":
		var d struct {
			GrantRoot *string `json:"grantRoot"`
			Changes   []struct {
				Path string  `json:"path"`
				Diff *string `json:"diff"`
				Kind struct {
					Type string `json:"type"`
				} `json:"kind"`
			} `json:"changes"`
		}
		if a.Tool != "apply_patch" || json.Unmarshal(a.Details, &d) != nil || d.GrantRoot != nil || len(d.Changes) == 0 {
			return false
		}
		for _, change := range d.Changes {
			if change.Path == "" || change.Diff == nil {
				return false
			}
			switch change.Kind.Type {
			case "add", "update", "delete":
			default:
				return false
			}
		}
		return true
	case "permissions":
		var d struct {
			Scope       string                                `json:"scope"`
			Permissions map[string]map[string]json.RawMessage `json:"permissions"`
		}
		if a.Tool != "request_permissions" || json.Unmarshal(a.Details, &d) != nil || d.Scope != "turn" {
			return false
		}
		for name := range d.Permissions {
			if name != "network" && name != "fileSystem" {
				return false
			}
		}
		return len(d.Permissions["network"])+len(d.Permissions["fileSystem"]) > 0
	}
	return false
}

// The answer is returned on the originating request only.
type Answer struct {
	Decision string `json:"decision"`
}
