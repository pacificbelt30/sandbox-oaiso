package cmd

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/pacificbelt30/codex-dock/internal/proxysettings"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/pacificbelt30/codex-dock/internal/sandboxux"
	"github.com/pacificbelt30/codex-dock/internal/taskboard"
	"github.com/pacificbelt30/codex-dock/internal/ui"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var uiCmd = &cobra.Command{
	Use:   "ui",
	Short: "Launch the Oaiso TUI worker manager",
	Long:  "Manage workers in the terminal. Press F2 for actions or Y for experimental Remote Control. Opening the dashboard or checking status does not start a controller.",
	RunE: func(cmd *cobra.Command, args []string) error {
		path, err := proxyConfigPath()
		if err != nil {
			return err
		}
		store, err := agentPolicyStore()
		if err != nil {
			return err
		}
		tasks, err := taskService()
		if err != nil {
			return err
		}
		runtime, ok := tasks.Runtime.(*taskboard.CLIRuntime)
		if !ok {
			return fmt.Errorf("CLI launch configuration unavailable")
		}
		launcher := &sandboxux.CLILauncher{Executable: runtime.Executable, GlobalArgs: runtime.GlobalArgs, PassphraseFD: runtime.PassphraseFD, Config: managementConfig(), UserMode: viper.GetString("run.user")}
		return ui.RunWithSandboxOptions(managementConfig(), path, store.Path, viper.GetString("run.agent_policy"), tasks, launcher, remoteControlUI())
	},
}

func remoteControlUI() ui.RemoteControl {
	profile := selectedAuthProfile()
	return ui.RemoteControl{
		Profile:  profile,
		Defaults: remotecontrol.Config{Image: viper.GetString("default_image"), Model: defaultControlModel, TTL: defaultControlTTL},
		Start: func(ctx context.Context, cfg remotecontrol.Config) error {
			return startRemoteControl(ctx, cfg, profile, false, io.Discard)
		},
		Request: requestRemoteControl,
	}
}

func init() {
	rootCmd.AddCommand(uiCmd)
	agentPolicyCmd.AddCommand(&cobra.Command{Use: "configure", Short: "Edit and review host agent policies in the TUI", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if agentPolicyJSON {
			return fmt.Errorf("configure is interactive; use agent-policy show --json for structured output")
		}
		store, err := agentPolicyStore()
		if err != nil {
			return err
		}
		return ui.RunAgentPolicies(store.Path, viper.GetString("run.agent_policy"))
	}})
	proxyCmd.AddCommand(&cobra.Command{Use: "configure", Short: "Edit non-secret proxy policy settings in the TUI", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		path, err := proxyConfigPath()
		if err != nil {
			return err
		}
		return ui.RunProxySettings(path)
	}})
}

func proxyConfigPath() (string, error) {
	path := viper.ConfigFileUsed()
	if cfgFile != "" {
		path = cfgFile
	}
	if path == "" {
		return proxysettings.DefaultPath()
	}
	return filepath.Abs(path)
}
