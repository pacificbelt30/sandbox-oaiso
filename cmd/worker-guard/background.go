package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/pacificbelt30/codex-dock/internal/agentbridge"
)

// The entrypoint runs this only after authentication, startup hooks and the
// verified Kata release. Keep the operator's prompt off argv and child env.
func backgroundAgent() error {
	if os.Getenv("CODEX_DOCK_VERIFIED_KATA") != "1" {
		return errors.New("expected a verified Kata worker")
	}
	cfg := agentbridge.Config{
		Agent: os.Getenv("DOCK_AGENT"), Task: os.Getenv("OAISO_APPROVAL_TASK"),
		Token: os.Getenv("OAISO_APPROVAL_TOKEN"), Endpoint: os.Getenv("OAISO_APPROVAL_URL"),
		Model: os.Getenv("CODEX_MODEL"), ClaudeArgs: os.Args[2:],
	}
	for _, name := range []string{"OAISO_APPROVAL_TASK", "OAISO_APPROVAL_URL", "OAISO_APPROVAL_TOKEN"} {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	switch os.Getenv("CODEX_APPROVAL_MODE") {
	case "", "suggest":
		cfg.Policy = "untrusted"
	case "auto-edit":
		cfg.Policy = "on-request"
	default:
		return errors.New("unexpected approval mode")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	return agentbridge.Run(ctx, cfg)
}
