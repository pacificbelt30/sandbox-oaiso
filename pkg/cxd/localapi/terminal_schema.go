package localapi

import "github.com/pacificbelt30/codex-dock/internal/terminal"

// Express the wire limits in the machine-readable contract as well as in
// dispatch. Keep the two launch dimensions optional for the 80x24 default.
func (g *schemaGenerator) terminalSchema() {
	object := func(value any) map[string]any {
		m, ok := value.(map[string]any)
		if !ok {
			panic("missing generated terminal schema")
		}
		return m
	}
	definition := func(name string) map[string]any { return object(g.defs[name]) }
	property := func(name, key string) map[string]any {
		return object(object(definition(name)["properties"])[key])
	}
	for _, name := range []string{"APIResizeParams", "Screen", "Size", "SessionInfo"} {
		for field, maxValue := range map[string]int{"cols": terminal.MaxCols, "rows": terminal.MaxRows} {
			p := property(name, field)
			p["minimum"], p["maximum"] = 1, maxValue
		}
	}
	for name, keys := range map[string][2]string{"TerminalOptions": {"Cols", "Rows"}, "APICreateShellParams": {"cols", "rows"}} {
		cols, rows := keys[0], keys[1]
		property(name, cols)["maximum"] = terminal.MaxCols
		property(name, rows)["maximum"] = terminal.MaxRows
		definition(name)["oneOf"] = []any{
			map[string]any{"properties": map[string]any{cols: map[string]int{"const": 0}, rows: map[string]int{"const": 0}}},
			map[string]any{"required": []string{cols, rows}, "properties": map[string]any{cols: map[string]int{"minimum": 1}, rows: map[string]int{"minimum": 1}}},
		}
	}
	property("APIAttachParams", "mode")["enum"] = []string{"control", "observe"}
	property("APICreateShellParams", "shell")["enum"] = []string{"", "auto", "sh", "bash", "zsh"}
	id := property("APICreateShellParams", "shell_request_id")
	id["minLength"], id["maxLength"], id["x-max-utf8-bytes"] = 1, 256, 256
	property("SessionInfo", "state")["enum"] = []string{"starting", "running", "exited", "unknown"}
	property("SessionInfo", "kind")["enum"] = []string{"primary", "shell"}
	property("Frame", "kind")["enum"] = []string{"patch", "replace", "idle", "exit"}
	property("Frame", "lines")["type"] = "array"
	property("Line", "runs")["type"] = "array"
	property("Screen", "lines")["type"] = "array"
	wait := property("APIReadFrameParams", "wait_ms")
	wait["minimum"], wait["maximum"] = 0, 1000
	property("APIReadFrameParams", "after")["minLength"] = 1
	seq := property("APIWriteInputParams", "seq")
	seq["minimum"], seq["maximum"] = 1, 1<<53-1
	data := property("APIWriteInputParams", "data")
	data["type"], data["minLength"], data["maxLength"], data["x-max-decoded-bytes"] = "string", 4, ((terminal.MaxInput+2)/3)*4, terminal.MaxInput
	property("APIDetachParams", "attach_call_id")["minimum"] = 1
	property("APIDetachParams", "attachment_id")["minLength"] = 1
	definition("APIDetachParams")["oneOf"] = []any{
		map[string]any{"required": []string{"attachment_id"}},
		map[string]any{"required": []string{"attach_call_id"}},
	}
}
