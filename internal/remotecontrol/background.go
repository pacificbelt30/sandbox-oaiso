package remotecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/kataguard"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

// Host is sent only from the CLI to its own detached supervisor via a
// private pipe. None of the operator settings are passed to the container.
type Host struct {
	Config                       Config
	Admin, Secret, Profile, Node string
}

func (h Host) Start(ctx context.Context, foreground bool, out io.Writer) error {
	if err := h.Config.Validate(); err != nil {
		return err
	}
	if foreground {
		h.Config.Output = out
		return h.run(ctx)
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	// cmd must outlive the CLI's context after the readiness handshake.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), path, "remote-control", "_supervise")
	return h.detach(ctx, cmd, out)
}

func (h Host) run(ctx context.Context) error {
	dir, err := sandbox.RemoteControlDirectory()
	if err != nil {
		return err
	}
	h.Config.Dir = dir
	proxy, err := authproxy.LocalControlProxy(ctx, h.Admin, h.Secret, h.Profile)
	if err != nil {
		return err
	}
	manager, err := sandbox.NewManager(sandbox.ManagerConfig{Socket: h.Node, KataConfig: &kataguard.Config{Socket: h.Node}})
	if err != nil {
		return err
	}
	defer func() { _ = manager.Close() }()
	return Run(ctx, h.Config, proxy, manager)
}

type startupReply struct {
	Message string
	Error   string
}

func (h Host) detach(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	input, err := json.Marshal(h)
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), w
	cmd.Dir, cmd.Env = "/", []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		return fmt.Errorf("starting the Remote Control supervisor: %w", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	stop := context.AfterFunc(ctx, func() { _ = r.Close() })
	var reply startupReply
	err = strictjson.Decode(r, 128<<10, &reply)
	if !stop() || ctx.Err() != nil || err != nil || reply.Error != "" || reply.Message == "" {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-done
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if reply.Error != "" {
			return errors.New(reply.Error)
		}
		return errors.New("the Remote Control supervisor did not start, retry with --foreground")
	}
	_, err = io.WriteString(out, reply.Message)
	return err
}

// Supervise is the re-exec entry point. Close the readiness pipe immediately
// after the relay and the operator socket are both ready. Failure to notify
// (e.g. the parent was interrupted) aborts startup and releases everything.
func Supervise(ctx context.Context, in io.Reader, out io.WriteCloser) error {
	var host Host
	var messages bytes.Buffer
	ready := false
	send := func(reply startupReply) error {
		err := json.NewEncoder(out).Encode(reply)
		return errors.Join(err, out.Close())
	}
	if err := strictjson.Decode(in, 64<<10, &host); err != nil {
		return send(startupReply{Error: "invalid Remote Control supervisor request"})
	}
	host.Config.Output = &messages
	host.Config.ready = func() error {
		ready = true
		return send(startupReply{Message: messages.String()})
	}
	err := host.run(ctx)
	if ready {
		return err
	}
	if err == nil {
		err = errors.New("the Remote Control session ended during startup")
	}
	return send(startupReply{Error: err.Error()})
}
