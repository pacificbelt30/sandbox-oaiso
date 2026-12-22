package cmd

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/proxyconsole"
	"github.com/pacificbelt30/codex-dock/internal/ui"
	"github.com/spf13/cobra"
)

// Resolve the private file only when opening the console. A different endpoint
// supplied on the command line must not inherit the configured authority.
func proxyConsoleConnector(adminURL, file string) proxyconsole.Connect {
	c, profile := configuredProxyClient(), selectedAuthProfile()
	if adminURL != "" && adminURL != c.adminURL {
		c.adminURL, c.secret, c.file = adminURL, "", ""
	}
	if file != "" {
		c.secret, c.file = "", file
	}
	return func(ctx context.Context) (authproxy.ConsoleService, error) {
		secret, err := automaticProxyAdminSecret(c.adminURL, c.secret, c.file)
		if err != nil {
			return nil, err
		}
		return authproxy.OpenConsole(ctx, c.adminURL, c.containerURL, secret, profile)
	}
}

func init() {
	for _, spec := range []struct{ use, short string }{
		{"status", "Show live auth proxy capabilities and unexpired worker sessions"},
		{"inspect WORKER", "Inspect a session's expiry, activity, model policy and usage budget"},
		{"console", "Enter the interactive auth proxy command console"},
		{"ui", "Open the auth proxy TUI without a worker node"},
		{"pause WORKER", "Cancel requests and pause a worker's auth session"},
		{"resume WORKER", "Resume a paused session with its original expiry and limits"},
		{"disconnect WORKER", "Cancel current requests and allow new ones immediately"},
		{"revoke WORKER", "Retire a worker's current auth session and cancel its requests"},
	} {
		proxyCmd.AddCommand(newProxyConsoleCommand(spec.use, spec.short))
	}
}

func newProxyConsoleCommand(use, short string) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs}
	var adminURL, file, revision string
	var asJSON, yes bool
	name := cmd.Name()
	interactive := name == "ui" || name == "console"
	mutation := !interactive && name != "status" && name != "inspect"
	if mutation || name == "inspect" {
		cmd.Args = cobra.ExactArgs(1)
	}
	f := cmd.Flags()
	f.StringVar(&adminURL, "admin-url", "", "Admin URL (a different endpoint needs its own --admin-secret-file)")
	f.StringVar(&file, "admin-secret-file", "", "Owner-only admin secret file (0600)")
	if !interactive {
		f.BoolVar(&asJSON, "json", false, "Print structured output")
	}
	if mutation {
		f.BoolVarP(&yes, "yes", "y", false, "Confirm this session change (required)")
		f.StringVar(&revision, "revision", "", "Require the revision previously returned by inspect")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if mutation && !yes {
			return fmt.Errorf("inspect the session with oaiso proxy inspect WORKER, then confirm %s with --yes", name)
		}
		if f.Changed("admin-url") && adminURL == "" || f.Changed("admin-secret-file") && file == "" || f.Changed("revision") && revision == "" {
			return fmt.Errorf("explicit proxy connection and revision flags must have nonempty values")
		}
		ctx, out := cmd.Context(), cmd.OutOrStdout()
		connect := proxyConsoleConnector(adminURL, file)
		if name == "ui" {
			return ui.RunAuthProxy(ctx, connect)
		}
		client, err := connect(ctx)
		if err != nil {
			return err
		}
		switch name {
		case "console":
			return proxyconsole.Run(ctx, client, cmd.InOrStdin(), out)
		case "status":
			status, err := client.ProxyStatus(ctx)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(out).Encode(status)
			}
			_, err = fmt.Fprintf(out, "%s\n\n%s\n", proxyconsole.Overview(status), proxyconsole.SessionTable(status))
			return err
		}

		detail, err := client.InspectSession(ctx, args[0])
		if err != nil {
			return err
		}
		if name == "inspect" {
			if asJSON {
				return json.NewEncoder(out).Encode(detail)
			}
			_, err = fmt.Fprintln(out, proxyconsole.Detail(detail))
			return err
		}
		if revision != "" && revision != detail.Revision {
			return fmt.Errorf("session revision changed, inspect it again")
		}
		change, _, err := proxyconsole.Review(detail.Session, name)
		if err != nil {
			return err
		}
		if err := client.ControlSession(ctx, change); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(change)
		}
		_, err = fmt.Fprintf(out, "Applied %s to %q.\n", name, change.Container)
		return err
	}
	return cmd
}
