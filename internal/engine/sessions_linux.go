//go:build linux

package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/containerd/containerd/api/services/tasks/v1"
	tasktype "github.com/containerd/containerd/api/types/task"
	cd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/errdefs"
	"github.com/containerd/errdefs/pkg/errgrpc"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/pacificbelt30/codex-dock/internal/vterm"
	"golang.org/x/sys/unix"
)

// Only metadata is durable. Never serialize a lease, screen or input. The
// first record is the primary and a new VM start replaces the entire slice.
type terminalRecord struct {
	Info                    terminal.SessionInfo
	PID                     uint32
	RequestKey, Fingerprint string
}

func (r *record) terminal(id string) *terminalRecord {
	for i := range r.Terminals {
		if r.Terminals[i].Info.SessionID == id {
			return &r.Terminals[i]
		}
	}
	return nil
}

// The session map and process lifecycle are protected by b.mu. PTY operations
// use the narrower locks in vterm, so long polls never block VM management.
type terminalProcess struct {
	*vterm.Session
	process   cd.Process
	dir       string
	collector *terminalIO // related shell only, the main task uses its hub
	cancel    context.CancelFunc
	done      chan struct{}
}

func (p *terminalProcess) Input(ctx context.Context, data []byte) error {
	fd, err := unix.Open(filepath.Join(p.dir, "stdin.fifo"), unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		return terminal.Denied
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := unix.Write(fd, data)
		if n > 0 {
			data = data[n:]
		}
		switch err {
		case nil, unix.EINTR:
		case unix.EAGAIN:
			_, _ = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}, 20)
		default:
			return err
		}
	}
	return nil
}

func (p *terminalProcess) Resize(ctx context.Context, size terminal.Size) error {
	return p.process.Resize(ctx, uint32(size.Cols), uint32(size.Rows))
}

func terminalSize(r *record) (terminal.Size, error) {
	var size terminal.Size
	labels := r.Config.Labels
	label := labels[terminal.Label]
	if label == "" {
		return size, nil
	}
	if r.Host.Runtime != "io.containerd.kata.v2" || !r.Config.Tty || !r.Config.OpenStdin ||
		labels["codex-dock.managed"] != "true" || labels["codex-dock.isolation"] != "kata" ||
		labels["codex-dock.authentication-session"] != "" || labels["codex-dock.allocation"] == "" ||
		labels["codex-dock.verified-profile"] == "" || len(r.Config.Entrypoint) != 3 ||
		r.Config.Entrypoint[0] != "/run/codex-dock-guard" || r.Config.Entrypoint[1] != "wait" ||
		r.Config.Entrypoint[2] != labels["codex-dock.allocation"] {
		return size, terminal.Denied
	}
	if _, err := fmt.Sscanf(label, "%dx%d", &size.Cols, &size.Rows); err != nil || !size.Valid() || fmt.Sprintf("%dx%d", size.Cols, size.Rows) != label {
		return size, terminal.Invalid
	}
	return size, nil
}

func (b *Backend) newTerminal(info terminal.SessionInfo, process cd.Process, fresh bool) *terminalProcess {
	if b.terminals == nil {
		b.terminals = make(map[string]*terminalProcess)
	}
	dir := b.path(info.WorkerID)
	if info.Kind == "shell" {
		dir = filepath.Join(dir, "shells", info.SessionID)
	}
	p := &terminalProcess{process: process, dir: dir, done: make(chan struct{})}
	p.Session = vterm.New(info, p, fresh)
	b.terminals[info.SessionID] = p
	return p
}

func (b *Backend) beginTerminal(r *record) error {
	size, err := terminalSize(r)
	if err != nil || size == (terminal.Size{}) {
		return err
	}
	sid, err := id()
	if err != nil {
		return err
	}
	b.closeTerminals(r.ID)
	if err = os.RemoveAll(filepath.Join(b.path(r.ID), "shells")); err != nil {
		return err
	}
	info := terminal.SessionInfo{WorkerID: r.ID, SessionID: sid, Kind: "primary", State: "starting", Cols: size.Cols, Rows: size.Rows}
	r.Terminals = []terminalRecord{{Info: info}}
	// Invalidate the previous generation on disk before creating another task.
	if err = b.save(r); err != nil {
		return err
	}
	b.newTerminal(info, nil, true)
	return nil
}

func (b *Backend) primaryView(r *record) io.Writer {
	if len(r.Terminals) > 0 {
		if p := b.terminals[r.Terminals[0].Info.SessionID]; p != nil {
			return p.Session
		}
	}
	return nil
}

func (p *terminalProcess) retire() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	if p.collector != nil {
		p.collector.Cancel()
		p.collector = nil
	}
	select {
	case <-p.done:
	default:
		close(p.done)
	}
}

// Revocation differs from a natural exit. A stop, quarantine, deletion or
// server shutdown invalidates all existing handles immediately.
func (b *Backend) closeTerminals(worker string) {
	for sid, p := range b.terminals {
		if worker != "" && p.Info().WorkerID != worker {
			continue
		}
		p.Close()
		p.retire()
		delete(b.terminals, sid)
	}
}

func (b *Backend) endTerminals(r *record) {
	for i := range r.Terminals {
		item := &r.Terminals[i]
		if item.Info.State == "exited" {
			continue
		}
		item.Info.State = "exited"
		if i == 0 {
			code := r.ExitCode
			item.Info.ExitCode = &code
		}
		if p := b.terminals[item.Info.SessionID]; p != nil {
			p.retire()
			p.End(item.Info.ExitCode)
		}
	}
}

func (b *Backend) terminalInfo(item terminalRecord) terminal.SessionInfo {
	if p := b.terminals[item.Info.SessionID]; p != nil && p.Info().WorkerID == item.Info.WorkerID {
		return p.Info()
	}
	if item.Info.State != "exited" {
		item.Info.State = "unknown"
	}
	return item.Info
}

// LoadProcess returns an exec handle whose Pid is unset after reconnect.
// Query the shim by the persisted worker and exec IDs for a live identity
// check. Never call Start on a recovered process to populate that field.
func (b *Backend) terminalStatus(ctx context.Context, item *terminalRecord) (*tasktype.Process, error) {
	req := &tasks.GetRequest{ContainerID: item.Info.WorkerID}
	wantID := item.Info.WorkerID
	if item.Info.Kind == "shell" {
		req.ExecID = item.Info.SessionID
		wantID = req.ExecID
	}
	res, err := b.client.TaskService().Get(ctx, req)
	if err != nil {
		return nil, errgrpc.ToNative(err)
	}
	if res.Process == nil || res.Process.ID != wantID || res.Process.Pid != item.PID {
		return nil, terminal.Missing
	}
	return res.Process, nil
}

func (b *Backend) recoverTerminals(ctx context.Context, r *record, task cd.Task) error {
	if len(r.Terminals) == 0 {
		return nil
	}
	size, err := terminalSize(r)
	if err != nil || !size.Valid() || r.Terminals[0].Info.Kind != "primary" {
		return fmt.Errorf("invalid retained terminal configuration")
	}
	for i := range r.Terminals {
		item := &r.Terminals[i]
		info := item.Info
		if !hexID.MatchString(info.SessionID) || info.WorkerID != r.ID || !(terminal.Size{Cols: info.Cols, Rows: info.Rows}).Valid() ||
			b.terminals[info.SessionID] != nil || i > 0 && (info.Kind != "shell" || info.ParentSessionID != r.Terminals[0].Info.SessionID) {
			return fmt.Errorf("invalid retained terminal identity")
		}
		if info.State == "exited" {
			continue
		}
		var process cd.Process = task
		if i > 0 {
			if b.primaryView(r) == nil {
				continue
			}
			process, err = task.LoadProcess(ctx, info.SessionID, nil)
			if errdefs.IsNotFound(err) {
				item.Info.State = "unknown"
				continue
			}
			if err != nil {
				return err
			}
		}
		status, err := b.terminalStatus(ctx, item)
		if err == terminal.Missing || errdefs.IsNotFound(err) {
			item.Info.State = "unknown"
			continue
		}
		if err != nil {
			return err
		}
		if status.Status == tasktype.Status_STOPPED {
			code := int(status.ExitStatus)
			item.Info.State, item.Info.ExitCode = "exited", &code
			continue
		}
		if status.Status != tasktype.Status_RUNNING || info.State != "running" {
			// Includes a crash during bootstrap. Never infer a gate release.
			item.Info.State = "unknown"
			continue
		}
		p := b.newTerminal(info, process, false)
		if err = verifyTerminalFIFOs(p.dir); err != nil {
			return err
		}
		if i == 0 {
			continue
		}
		p.collector, err = openSessionIO(p.dir, &loggingIO{}, 0, p.Session)
		if err != nil {
			return err
		}
		if err = b.watchShell(p); err != nil {
			return err
		}
	}
	return b.save(r)
}

func verifyTerminalFIFOs(dir string) error {
	for _, name := range []string{"stdin.fifo", "terminal.fifo"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			return fmt.Errorf("unavailable terminal FIFO")
		}
	}
	return nil
}

func (b *Backend) activateTerminal(r *record, item *terminalRecord) error {
	if item.Info.Kind != "primary" || item.Info.State != "starting" {
		return terminal.Invalid
	}
	p := b.terminals[item.Info.SessionID]
	if p == nil {
		return terminal.Missing
	}
	item.Info.State = "running"
	if err := b.save(r); err != nil {
		return err
	}
	return p.Activate()
}

// Wait for a shell exit outside b.mu. A stop or a generation change closes
// done as well, so the caller rechecks the exact record before reporting it.
func (b *Backend) terminateShell(ctx context.Context, p *terminalProcess) error {
	if err := p.process.Kill(ctx, unix.SIGKILL); err != nil && !errdefs.IsNotFound(err) {
		return terminal.Unknown
	}
	select {
	case <-ctx.Done():
		return terminal.Unknown
	case <-p.done:
		return nil
	case <-time.After(10 * time.Second):
		return terminal.Unknown
	}
}
