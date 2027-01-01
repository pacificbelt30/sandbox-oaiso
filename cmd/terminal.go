package cmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/instanceux"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/spf13/cobra"
)

func selectTerminal(opts sandbox.RunOptions, mode string, headless, withTask bool) (*terminal.TerminalOptions, error) {
	if mode != "auto" && mode != "on" && mode != "off" {
		return nil, fmt.Errorf("--terminal must be auto, on or off")
	}
	if mode == "off" {
		return nil, nil
	}
	oneShot := headless || opts.Agent == sandbox.AgentNone && opts.ExecCmd != ""
	if oneShot || opts.Runtime == sandbox.RuntimeRunc {
		if mode == "on" {
			return nil, fmt.Errorf("--terminal=on requires an interactive Kata worker; omit --headless and one-shot commands")
		}
		return nil, nil
	}
	if mode == "auto" && (withTask || opts.Task != "" || opts.DirectAgent) {
		return nil, nil
	}
	size := instanceux.TerminalSize(os.Stdin, false)
	return &terminal.TerminalOptions{Cols: size.Cols, Rows: size.Rows}, nil
}

func foregroundTerminal(ctx context.Context, m *sandbox.Manager, ids []string, keep bool) error {
	var sessions []terminal.SessionInfo
	for _, id := range ids {
		s, err := instanceux.ResolveTerminal(ctx, m, id, "")
		if err != nil {
			return fmt.Errorf("worker %s retained; check oaiso sessions %s: %w", id, id, err)
		}
		sessions = append(sessions, s)
	}
	opts := instanceux.TerminalOptions{}
	if len(sessions) > 1 {
		opts.Tabs = sessions
	}
	s := sessions[0]
	result, err := instanceux.Interact(ctx, m, s, opts)
	if err != nil {
		return fmt.Errorf("connection ended; check oaiso sessions %s before reconnecting: %w", s.WorkerID, err)
	}
	if !result.Exited {
		fmt.Fprintf(os.Stderr, "Detached. Reconnect with oaiso attach %s --session %s\n", result.Session.WorkerID, result.Session.SessionID)
		return nil
	}
	// Only clean up the exact primary generation whose exit we observed.
	// No connection error, terminal EOF or signal may trigger a force-remove.
	ended := result.Session
	if result.ExitCode == nil {
		err = fmt.Errorf("terminal exited without a confirmed status")
	} else if *result.ExitCode != 0 {
		err = workerExitError{*result.ExitCode}
	}
	if ended.Kind == "primary" {
		if finishErr := m.FinishForegroundTerminal(ctx, ended.Ref(), keep); finishErr != nil {
			err = errors.Join(err, fmt.Errorf("finishing worker %s: %w", ended.WorkerID, finishErr))
		}
	}
	for _, id := range ids {
		if ended.Kind != "primary" || id != ended.WorkerID {
			fmt.Fprintf(os.Stderr, "Reconnect with oaiso attach %s\n", id)
		}
	}
	return err
}

func completeSessionID(kind string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, prefix string) ([]cobra.Completion, cobra.ShellCompDirective) {
		directive := cobra.ShellCompDirectiveNoFileComp
		if len(args) != 1 {
			return nil, directive
		}
		m, err := sandbox.NewManager(managementConfig())
		if err != nil {
			return nil, directive
		}
		defer func() { _ = m.Close() }()
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		w, err := m.InspectContext(ctx, args[0])
		if err != nil {
			return nil, directive
		}
		sessions, err := m.ListSessions(ctx, w.ID)
		if err != nil {
			return nil, directive
		}
		var out []cobra.Completion
		for _, s := range sessions {
			if s.State == "running" && (kind == "" || kind == s.Kind) && strings.HasPrefix(s.SessionID, prefix) {
				out = append(out, cobra.CompletionWithDesc(s.SessionID, s.Kind))
			}
		}
		return out, directive
	}
}

func terminalCommand(cmd *cobra.Command, args []string) error {
	m, err := sandbox.NewManager(managementConfig())
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()
	ctx := cmd.Context()
	flags := cmd.Flags()
	if cmd.Name() == "sessions" {
		w, err := m.InspectContext(ctx, args[0])
		if err != nil {
			return err
		}
		stop, _ := flags.GetString("terminate")
		if stop != "" {
			_, err = m.TerminateSession(ctx, terminal.SessionRef{WorkerID: w.ID, SessionID: stop})
			if err != nil {
				return err
			}
		}
		sessions, err := m.ListSessions(ctx, w.ID)
		if err != nil {
			return err
		}
		asJSON, _ := flags.GetBool("json")
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(sessions)
		}
		out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(out, "SESSION\tKIND\tSTATE\tSIZE\tCONTROL\tOBSERVERS\tEXIT\tPARENT"); err != nil {
			return err
		}
		for _, s := range sessions {
			exit := "-"
			if s.ExitCode != nil {
				exit = fmt.Sprint(*s.ExitCode)
			}
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%dx%d\t%t\t%d\t%s\t%s\n", s.SessionID, s.Kind, s.State, s.Cols, s.Rows, s.HasController, s.ObserverCount, exit, s.ParentSessionID); err != nil {
				return err
			}
		}
		return out.Flush()
	}
	sessionFlag := "session"
	if cmd.Name() == "shell" {
		sessionFlag = "parent"
	}
	session, _ := flags.GetString(sessionFlag)
	info, err := instanceux.ResolveTerminal(ctx, m, args[0], session)
	if err != nil {
		return err
	}
	opts := instanceux.TerminalOptions{Mode: terminal.Control, Output: cmd.OutOrStdout()}
	if in, ok := cmd.InOrStdin().(*os.File); ok {
		opts.Input = in
	}
	if cmd.Name() == "shell" {
		size := instanceux.TerminalSize(os.Stdin, false)
		requestID, _ := flags.GetString("request-id")
		if requestID == "" {
			requestID = rand.Text()
		}
		shell, _ := flags.GetString("shell")
		cwd, _ := flags.GetString("workdir")
		info, err = m.CreateShellSession(ctx, info.Ref(), terminal.ShellSessionRequest{ShellRequestID: requestID, Shell: shell, WorkingDir: cwd, Cols: size.Cols, Rows: size.Rows})
		if err != nil {
			return fmt.Errorf("creating related shell; check oaiso sessions %s before retrying: %w", args[0], err)
		}
		if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Shell session %s\n", info.SessionID); err != nil {
			return err
		}
	} else if observe, _ := flags.GetBool("observe"); observe {
		opts.Mode = terminal.Observe
	}
	result, err := instanceux.Interact(ctx, m, info, opts)
	if err != nil {
		return err
	}
	if !result.Exited {
		return nil
	}
	if result.ExitCode == nil {
		return fmt.Errorf("terminal exited without a confirmed status")
	}
	if *result.ExitCode != 0 {
		return workerExitError{*result.ExitCode}
	}
	return nil
}

func init() {
	active := completeWorkerArgument(func(w sandbox.Worker) bool { return w.Status == "running" })
	attach := &cobra.Command{
		Use: "attach NAME", Short: "Reconnect to a running primary or related shell terminal",
		Long: "Show the current screen and follow updates. Press Ctrl+P then Ctrl+Q to detach. Ctrl+C goes to the guest. By default attach selects the primary session.",
		Args: cobra.ExactArgs(1), RunE: terminalCommand, ValidArgsFunction: active,
	}
	attach.Flags().String("session", "", "Full session ID from oaiso sessions NAME")
	attach.Flags().Bool("observe", false, "View without acquiring control, resizing or sending input")
	registerCompletion(attach, "session", completeSessionID(""))
	shell := &cobra.Command{
		Use: "shell NAME", Short: "Create and attach to a persistent login shell related to the primary terminal",
		Long: "Create a new shell inside this VM. Press Ctrl+P then Ctrl+Q to detach. Use attach --session to return. Exiting the primary process ends all related shells.",
		Args: cobra.ExactArgs(1), RunE: terminalCommand, ValidArgsFunction: active,
	}
	shell.Flags().String("parent", "", "Full primary session ID (default: current primary)")
	shell.Flags().String("request-id", "", "Creation request ID for reconciliation (default: generated)")
	shell.Flags().String("shell", "auto", "Guest login shell: auto, bash, zsh or sh")
	shell.Flags().StringP("workdir", "w", "", "Absolute guest directory (default: primary cwd, falling back to /workspace)")
	registerCompletion(shell, "parent", completeSessionID("primary"))
	registerCompletion(shell, "shell", cobra.FixedCompletions([]cobra.Completion{"auto", "bash", "zsh", "sh"}, cobra.ShellCompDirectiveNoFileComp))
	sessions := &cobra.Command{
		Use: "sessions NAME", Short: "List primary and related terminal sessions",
		Args: cobra.ExactArgs(1), RunE: terminalCommand, ValidArgsFunction: completeWorkerArgument(func(sandbox.Worker) bool { return true }),
	}
	sessions.Flags().Bool("json", false, "Print session metadata as JSON")
	sessions.Flags().String("terminate", "", "Stop only the related shell with this full session ID")
	registerCompletion(sessions, "terminate", completeSessionID("shell"))
	rootCmd.AddCommand(attach, shell, sessions)
}
