package proxyconsole

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

type Connect func(context.Context) (authproxy.ConsoleService, error)

// Review uses the revision the operator actually saw. Never look up the
// container by name again between confirmation and submission.
func Review(s authproxy.Session, action string) (authproxy.SessionChange, string, error) {
	var effect string
	switch action {
	case authproxy.Pause:
		effect = "Cancel current requests and block new ones until resumed or expired."
	case authproxy.Resume:
		effect = "Allow requests again with the original expiry, permissions and budget."
	case authproxy.Disconnect:
		effect = "Cancel current requests. New requests can start immediately."
	case authproxy.Revoke:
		effect = "Cancel current requests and retire this session. Resume will no longer work."
	default:
		return authproxy.SessionChange{}, "", fmt.Errorf("unknown session action")
	}
	if action != authproxy.Revoke && (s.State == authproxy.SessionTLSExpired || s.State == authproxy.SessionUnbound) {
		return authproxy.SessionChange{}, "", fmt.Errorf("action requires a bound, unexpired mTLS certificate, inspect the session first")
	}
	if action != authproxy.Revoke && (s.State == authproxy.SessionPaused) != (action == authproxy.Resume) {
		return authproxy.SessionChange{}, "", fmt.Errorf("action unavailable in the current state, inspect the session first")
	}
	change := authproxy.SessionChange{Container: s.Container, Revision: s.Revision, Action: action}
	prompt := fmt.Sprintf("%s session for %q?\n%s\nOnly this session changes. The VM and general egress stay running.", action, s.Container, effect)
	return change, prompt, nil
}

const help = `status              Proxy details and worker sessions
list                Worker sessions
inspect WORKER      Expiry, activity, model policy and budget
traffic [WORKER]    Requests, latency, errors and live connections
diagnose [WORKER]   Local checks and recent failures
events [WORKER]     Last 20 matching events
alerts [WORKER]     Current expiry and budget alerts
pause WORKER        Cancel and block authenticated requests
resume WORKER       Resume a paused session without extending it
disconnect WORKER   Cancel current requests and allow retries
revoke WORKER       Retire this session
help / exit         Show commands or leave the console`

// Run reads a small fixed command set. Input is never passed to a shell.
func Run(ctx context.Context, client authproxy.ConsoleService, in io.Reader, out io.Writer) error {
	status, err := authproxy.ReadStatus(ctx, client, authproxy.StatusQuery{View: authproxy.ViewSummary})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "%s\n\n%s\n\n%s\n", Overview(status), SessionTable(status), help); err != nil {
		return err
	}
	scanner := bufio.NewScanner(in)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := fmt.Fprint(out, "auth-proxy> "); err != nil {
			return err
		}
		if !scanner.Scan() {
			return scanner.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		switch line {
		case "exit", "quit":
			return nil
		case "":
			continue
		case "help", "?":
			_, err = fmt.Fprintln(out, help)
		case "status", "list":
			status, err = authproxy.ReadStatus(ctx, client, authproxy.StatusQuery{View: authproxy.ViewSummary})
			if err == nil {
				if line == "status" {
					_, err = fmt.Fprintln(out, Overview(status))
				}
				if err == nil {
					_, err = fmt.Fprintln(out, SessionTable(status))
				}
			}
		default:
			err = runSessionCommand(ctx, client, line, scanner, out)
		}
		if err != nil {
			if _, writeErr := fmt.Fprintln(out, "Error:", err); writeErr != nil {
				return writeErr
			}
		}
	}
}

func runSessionCommand(ctx context.Context, client authproxy.ConsoleService, line string, scanner *bufio.Scanner, out io.Writer) error {
	action, name, _ := strings.Cut(line, " ")
	name = strings.TrimSpace(name)
	if IsReport(action) {
		return (Query{View: action, Worker: name, Limit: DefaultEventLimit}).Run(ctx, client, out)
	}
	switch action {
	case "inspect", authproxy.Pause, authproxy.Resume, authproxy.Disconnect, authproxy.Revoke:
		if name == "" {
			return fmt.Errorf("provide the exact worker name from list")
		}
	default:
		return fmt.Errorf("unknown command, type help")
	}
	d, err := client.InspectSession(ctx, name)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, Detail(d)); err != nil || action == "inspect" {
		return err
	}
	change, prompt, err := Review(d.Session, action)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "%s\nType yes to confirm: ", prompt); err != nil {
		return err
	}
	if !scanner.Scan() || scanner.Text() != "yes" {
		_, err = fmt.Fprintln(out, "Cancelled.")
		return err
	}
	result, err := client.ControlSession(ctx, change)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, Applied(result))
	return err
}

func Applied(result authproxy.SessionResult) string {
	text := fmt.Sprintf("Applied %s to %q.", result.Action, result.Container)
	if result.State == "" {
		return text + " Inspect the session to get the new state."
	}
	return text + " State " + Text(result.State) + "."
}
