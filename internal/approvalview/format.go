// Package approvalview renders the same untrusted action in the CLI and TUI.
package approvalview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
)

// Text renders controls and format characters (including bidi overrides)
// visibly. UI callers also disable tview markup for the detail pane.
func Text(text string) string {
	var out strings.Builder
	for _, r := range text {
		if !unicode.IsPrint(r) {
			if r > 0xffff {
				fmt.Fprintf(&out, "\\U%08x", r)
			} else {
				fmt.Fprintf(&out, "\\u%04x", r)
			}
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func List(items []approval.Summary) string {
	if len(items) == 0 {
		return "No pending approvals."
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "REQUEST\tWORKER\tAGENT\tACTION\tEXPIRES (UTC)")
	for _, item := range items {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", item.ID, Text(item.Worker), item.Agent, Text(item.Kind), item.ExpiresAt.UTC().Format(time.RFC3339))
	}
	_ = w.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

func Detail(v approval.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Request  %s\nWorker   %s\nID       %s\nAgent    %s\nAction   %s / %s\nExpires  %s\n",
		v.ID, Text(v.Worker), v.WorkerID, v.Agent, Text(v.Kind), Text(v.Tool), v.ExpiresAt.UTC().Format(time.RFC3339))
	if v.Kind == "permissions" {
		b.WriteString("Scope    Requested permissions for the rest of this turn\n")
	}
	b.WriteString("\nUntrusted tool input (may contain secrets)\n")
	// Escape controls before indenting so only our own newlines reach the terminal.
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(Text(string(v.Details))), "", "  "); err != nil {
		b.WriteString(Text(string(v.Details)))
	} else {
		b.Write(pretty.Bytes())
	}
	return b.String()
}
