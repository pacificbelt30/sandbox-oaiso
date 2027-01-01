package cmd

import (
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

func TestTerminalSelectionAfterAgentResolution(t *testing.T) {
	for _, tc := range []struct {
		name, mode                    string
		opts                          sandbox.RunOptions
		headless, task, want, invalid bool
	}{
		{name: "shell", mode: "auto", want: true},
		{name: "detached", mode: "auto", opts: sandbox.RunOptions{Detach: true}, want: true},
		{name: "claude", mode: "auto", opts: sandbox.RunOptions{Agent: sandbox.AgentClaude}, want: true},
		{name: "explicit codex wins", mode: "auto", opts: sandbox.RunOptions{Agent: sandbox.AgentCodex, ExecCmd: "ignored"}, want: true},
		{name: "one shot", mode: "auto", opts: sandbox.RunOptions{ExecCmd: "true"}},
		{name: "one shot opt in", mode: "on", opts: sandbox.RunOptions{ExecCmd: "true"}, invalid: true},
		{name: "task", mode: "auto", task: true},
		{name: "task opt in", mode: "on", task: true, want: true},
		{name: "headless", mode: "on", headless: true, invalid: true},
		{name: "runc", mode: "auto", opts: sandbox.RunOptions{Runtime: sandbox.RuntimeRunc}},
		{name: "runc opt in", mode: "on", opts: sandbox.RunOptions{Runtime: sandbox.RuntimeRunc}, invalid: true},
		{name: "legacy", mode: "off", opts: sandbox.RunOptions{Detach: true}},
		{name: "native flags", mode: "auto", opts: sandbox.RunOptions{DirectAgent: true}},
		{name: "invalid", mode: "yes", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := selectTerminal(tc.opts, tc.mode, tc.headless, tc.task)
			if (opts != nil) != tc.want || (err != nil) != tc.invalid {
				t.Fatal(opts, err)
			}
		})
	}
}
func TestTerminalCommandsAndCompletion(t *testing.T) {
	for _, name := range []string{"attach", "sessions", "shell"} {
		c, _, err := rootCmd.Find([]string{name})
		if err != nil || c.Name() != name || c.ValidArgsFunction == nil || c.Args(c, nil) == nil || c.Args(c, []string{"worker"}) != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
