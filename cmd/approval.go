package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/approvalview"
	"github.com/pacificbelt30/codex-dock/internal/ui"
	"github.com/pacificbelt30/codex-dock/pkg/cxd"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
	"github.com/spf13/cobra"
)

func approvalConnector(adminURL, file string) approval.Connect {
	c, profile := operatorSettings(adminURL, file), selectedAuthProfile()
	return func(ctx context.Context) (approval.Service, error) {
		secret, err := automaticProxyAdminSecret(c.adminURL, c.secret, c.file)
		if err != nil {
			return nil, err
		}
		return cxd.OpenApprovals(ctx, cxd.Options{ProxyAdminURL: c.adminURL, ProxyContainerURL: c.containerURL, ProxyAdminSecret: secret}, profile)
	}
}

func init() {
	rootCmd.AddCommand(newApprovalCommand(approvalConnector))
}

func newApprovalCommand(connector func(string, string) approval.Connect) *cobra.Command {
	cmd := &cobra.Command{Use: "approval", Aliases: []string{"approvals"}, Short: "Review and answer live background agent requests"}
	var adminURL, file string
	cmd.PersistentFlags().StringVar(&adminURL, "admin-url", "", "Proxy admin URL (a different endpoint needs its own --admin-secret-file)")
	cmd.PersistentFlags().StringVar(&file, "admin-secret-file", "", "Owner-only admin secret file (0600)")
	for _, spec := range []struct{ use, short string }{
		{"list", "List pending requests without tool inputs"},
		{"show ID", "Review the complete action (may contain sensitive data)"},
		{"approve ID", "Approve this request once"},
		{"deny ID", "Deny this request"},
		{"ui", "Open the live approval queue"},
	} {
		c := &cobra.Command{Use: spec.use, Short: spec.short, Args: cobra.NoArgs}
		name := c.Name()
		var yes, asJSON, watch bool
		var worker string
		if name == "list" || name == "ui" {
			c.Flags().StringVar(&worker, "worker", "", "Exact worker name or full worker ID")
		} else {
			c.Args = cobra.ExactArgs(1)
		}
		if name == "list" {
			c.Flags().BoolVar(&watch, "watch", false, "Refresh every 2 seconds (one JSON array per update with --json)")
		}
		if name != "ui" {
			c.Flags().BoolVar(&asJSON, "json", false, "Print structured output")
		}
		if name == approval.Deny {
			c.Aliases = []string{"reject"}
		}
		mutation := name == approval.Approve || name == approval.Deny
		if mutation {
			c.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm after reviewing this exact request (required)")
		}
		c.RunE = func(c *cobra.Command, args []string) error {
			if c.Flags().Changed("admin-url") && adminURL == "" || c.Flags().Changed("admin-secret-file") && file == "" || c.Flags().Changed("worker") && worker == "" {
				return errors.New("explicit proxy connection and worker flags must have nonempty values")
			}
			if len(args) > 0 && !approval.ValidID(args[0]) {
				return errors.New("expected the full request ID from oaiso approval list")
			}
			if mutation && !yes {
				return fmt.Errorf("review with oaiso approval show %s, then confirm %s with --yes", args[0], name)
			}
			connect := connector(adminURL, file)
			ctx, out := c.Context(), c.OutOrStdout()
			if name == "ui" {
				return ui.RunApprovals(ctx, connect, worker)
			}
			svc, err := connect(ctx)
			if err != nil {
				return err
			}
			if name == "list" {
				return listApprovals(ctx, out, svc, worker, asJSON, watch)
			}
			request, err := svc.GetApproval(ctx, args[0])
			if err != nil {
				return err
			}
			if name == "show" {
				if asJSON {
					return json.NewEncoder(out).Encode(request)
				}
				_, err = fmt.Fprintln(out, approvalview.Detail(request))
				return err
			}
			receipt, err := svc.DecideApproval(ctx, approval.Decision{ID: args[0], WorkerID: request.WorkerID, Choice: name})
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(out).Encode(receipt)
			}
			_, err = fmt.Fprintf(out, "Recorded %s for %s (%s).\n", name, receipt.ID, approvalview.Text(request.Worker))
			return err
		}
		cmd.AddCommand(c)
	}
	return cmd
}

func listApprovals(ctx context.Context, out io.Writer, svc approval.Service, worker string, asJSON, watch bool) error {
	for {
		list, err := svc.ListApprovals(ctx, worker)
		if err != nil {
			return err
		}
		if asJSON {
			err = json.NewEncoder(out).Encode(list)
		} else {
			_, err = fmt.Fprintln(out, approvalview.List(list))
		}
		if err != nil || !watch {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
