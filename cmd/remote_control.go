package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/engine"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

const (
	defaultControlModel = "gpt-5.4-mini"
	defaultControlTTL   = 8 * time.Hour
)

func init() { rootCmd.AddCommand(newRemoteControlCommand()) }

func newRemoteControlCommand() *cobra.Command {
	root := &cobra.Command{
		Use: "remote-control", Short: "Pair a host and share selected Kata VMs with Codex (experimental)",
		Long:    "Run an isolated controller with the active ChatGPT OAuth proxy. Pair once, then explicitly share each verified VM. Paired devices can send tasks to every shared workspace.",
		Example: "  oaiso remote-control start\n  oaiso remote-control pair\n  oaiso remote-control add backend\n  oaiso remote-control status",
	}
	var config remotecontrol.Config
	var foreground bool
	start := &cobra.Command{Use: "start", Args: cobra.NoArgs, Short: "Start a dedicated Remote Control container in the background",
		Long: "Start a loopback-only runc container using the trusted built-in image. Return after the local ChatGPT OAuth proxy connects and shared VMs from the same boot are restored. All paired devices can submit tasks to each restored VM. Use the same auth profile for every remote-control command.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("image") {
				config.Image = viper.GetString("default_image")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return startRemoteControl(ctx, config, selectedAuthProfile(), foreground, cmd.OutOrStdout())
		}}
	start.Flags().BoolVar(&foreground, "foreground", false, "Keep the host supervisor in this terminal until Ctrl-C or expiry")
	start.Flags().StringVar(&config.Image, "image", "", "Trusted local image with Codex CLI "+remotecontrol.CodexVersion+" (defaults to default_image)")
	start.Flags().StringVar(&config.Model, "model", defaultControlModel, "Model for new threads, subject to the VM's policy")
	start.Flags().DurationVar(&config.TTL, "ttl", defaultControlTTL, "Maximum session duration (1m to 24h)")
	root.AddCommand(start)
	root.AddCommand(&cobra.Command{
		Use: "_supervise", Hidden: true, Args: cobra.NoArgs,
		// All host settings came through the private launch pipe.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return remotecontrol.Supervise(ctx, os.Stdin, os.Stdout)
		},
	})
	for _, spec := range []struct {
		use, short string
		args       int
	}{
		{"pair", "Show a temporary pairing code or use --qr to scan it (keep it private)", 0},
		{"devices", "List paired devices", 0},
		{"revoke CLIENT_ID", "Unpair a device", 1},
		{"status", "Show connection, pairing and shared VM status", 0},
		{"add NAME", "Share a running Kata VM without starting a model turn", 1},
		{"remove NAME", "Stop sharing a VM and forget its binding", 1},
		{"stop", "Disconnect the host and preserve pairings and bindings", 0},
	} {
		sub := &cobra.Command{Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(spec.args), RunE: remoteControlRequest}
		sub.Flags().Bool("json", false, "Print a JSON result")
		if sub.Name() == "pair" {
			sub.Flags().Bool("qr", false, "Display a private QR code locally in an interactive terminal")
			sub.MarkFlagsMutuallyExclusive("qr", "json")
		}
		if sub.Name() == "add" {
			sub.ValidArgsFunction = completeWorkerArgument(func(w sandbox.Worker) bool { return w.Status == "running" })
		}
		root.AddCommand(sub)
	}
	return root
}

// Resolve the admin secret only for an explicit start, including from the TUI.
func startRemoteControl(ctx context.Context, config remotecontrol.Config, profile string, foreground bool, out io.Writer) error {
	if err := config.Validate(); err != nil {
		return err
	}
	admin := viper.GetString("proxy.admin_url")
	if admin == "" {
		admin = "http://127.0.0.1:18081"
	}
	value := viper.GetString("proxy.admin_secret")
	if v, ok := os.LookupEnv("CODEX_DOCK_PROXY_ADMIN_SECRET"); ok {
		value = v
	}
	secret, err := automaticProxyAdminSecret(admin, value, viper.GetString("proxy.admin_secret_file"))
	if err != nil {
		return err
	}
	node := viper.GetString("kata.node_socket")
	if node == "" {
		node = engine.Socket()
	}
	host := remotecontrol.Host{Config: config, Admin: admin, Secret: secret, Profile: profile, Node: node}
	return host.Start(ctx, foreground, out)
}

func remoteControlRequest(cmd *cobra.Command, args []string) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	out := cmd.OutOrStdout()
	useQR, _ := cmd.Flags().GetBool("qr")
	var columns, rows int
	var err error
	if useQR {
		f, ok := out.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			return errors.New("use a private interactive terminal for --qr, or omit --qr for a manual code")
		}
		columns, rows, err = term.GetSize(int(f.Fd()))
		if err != nil {
			return errors.New("cannot check terminal size for the pairing QR code")
		}
	}
	res, err := requestRemoteControl(cmd.Context(), remotecontrol.Command{
		Profile: selectedAuthProfile(), Action: cmd.Name(), Name: name, QR: useQR,
	})
	if err != nil {
		return err
	}
	if useQR {
		display, err := pairingQR(res.QR, columns, rows)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Private QR code expires %s\n%s", res.Expires.Format(time.RFC3339), display)
		return err
	}
	if res.QR != "" {
		return errors.New("unexpected QR pairing response")
	}
	if machine, _ := cmd.Flags().GetBool("json"); machine {
		return json.NewEncoder(out).Encode(res)
	}
	if res.Code != "" {
		_, _ = fmt.Fprintf(out, "Pairing code %s (private, expires %s)\n", res.Code, res.Expires.Format(time.RFC3339))
	}
	if res.Status != "" {
		_, _ = fmt.Fprintln(out, res.Status)
	}
	if res.Pairing != "" {
		_, _ = fmt.Fprintln(out, "Pairing", res.Pairing)
	}
	if cmd.Name() == "devices" && len(res.Devices) == 0 {
		_, _ = fmt.Fprintln(out, "No paired devices. Run oaiso remote-control pair.")
	}
	for _, d := range res.Devices {
		_, _ = fmt.Fprintf(out, "%s  %q\n", d.ID, d.Name)
	}
	if cmd.Name() == "status" {
		if res.Runtime != "" {
			_, _ = fmt.Fprintf(out, "Controller %s (%s)\n", res.Runtime, res.Mode)
		}
		_, _ = fmt.Fprintln(out, "Session ends", res.Expires.Format(time.RFC3339))
		for _, id := range res.PendingRevocations {
			_, _ = fmt.Fprintf(out, "Blocked locally. Retry oaiso remote-control revoke %s to confirm removal.\n", id)
		}
		if len(res.Workers) == 0 {
			_, _ = fmt.Fprintln(out, "No shared VMs. Run oaiso remote-control add NAME.")
		}
	}
	for _, w := range res.Workers {
		state := "ready"
		if !w.Ready {
			state = "paused"
		}
		_, _ = fmt.Fprintf(out, "%s  [%s] Oaiso  %s\n", state, w.Name, w.Thread)
	}
	return nil
}

func requestRemoteControl(ctx context.Context, command remotecontrol.Command) (remotecontrol.Result, error) {
	dir, err := sandbox.RemoteControlDirectory()
	if err != nil {
		return remotecontrol.Result{}, err
	}
	// A reviewed cleanup must never send "stop" to a new live supervisor.
	if command.Action != "cleanup" {
		res, err := remotecontrol.Request(ctx, dir, command)
		if command.Action != "stop" || !command.IfSessionEnds.IsZero() || !errors.Is(err, remotecontrol.ErrInactive) {
			return res, err
		}
	}
	cfg := managementConfig()
	cfg.Socket = cfg.KataConfig.Socket
	mgr, err := sandbox.NewManager(cfg)
	if err != nil {
		return remotecontrol.Result{}, err
	}
	defer func() { _ = mgr.Close() }()
	if err := remotecontrol.RecoverStopped(ctx, dir, command.Profile, mgr); err != nil {
		return remotecontrol.Result{}, err
	}
	return remotecontrol.Result{Status: "stopped"}, nil
}
