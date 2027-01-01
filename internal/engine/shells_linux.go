//go:build linux

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"

	cd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/opencontainers/runtime-spec/specs-go"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

const (
	maxRunningShells  = 8
	maxRetainedShells = 128
)

func shellHash(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func previousShell(r *record, parent string, req terminal.ShellSessionRequest) (*terminalRecord, error) {
	key := shellHash(req.ShellRequestID)
	running := 0
	for i := range r.Terminals {
		item := &r.Terminals[i]
		if item.Info.ParentSessionID != parent {
			continue
		}
		if item.RequestKey == key {
			if item.Fingerprint != shellHash(req) {
				return nil, terminal.Conflict
			}
			switch item.Info.State {
			case "starting":
				return nil, terminal.Pending
			case "running", "exited":
				return item, nil
			default:
				return nil, terminal.Unknown
			}
		}
		if item.Info.State != "exited" {
			running++
		}
	}
	if running >= maxRunningShells || len(r.Terminals) > maxRetainedShells {
		return nil, terminal.Capacity
	}
	return nil, nil
}

// Inherit the immutable worker spec (including uid/gid, groups, rlimits,
// no-new-privileges and environment). Do not inspect the agent's environ or
// interpolate a guest path into a shell script. Resolve cwd inside the VM,
// through its PID namespace, with the original worker credentials.
func shellSpec(base *specs.Process, req terminal.ShellSessionRequest) *specs.Process {
	spec := *base
	spec.Terminal = true
	spec.ConsoleSize = &specs.Box{Width: uint(req.Cols), Height: uint(req.Rows)}
	spec.Args = []string{"/bin/" + req.Shell, "-l"}
	spec.Cwd = req.WorkingDir
	if spec.Cwd == "" {
		spec.Cwd = "/workspace"
		spec.Args = []string{"/bin/sh", "-c", `cd -P /proc/1/cwd 2>/dev/null || cd /workspace || exit 1; exec "$1" -l`, "oaiso-shell", spec.Args[0]}
	}
	return &spec
}

// b.mu is held from checking the generation to registering the VM-owned
// process. Losing the client cannot leave an unrecorded or duplicated shell.
func (b *Backend) createShell(ctx context.Context, r *record, c cd.Container, parent *terminalRecord, req terminal.ShellSessionRequest) (terminal.SessionInfo, error) {
	var zero terminal.SessionInfo
	if parent.Info.Kind != "primary" {
		return zero, terminal.Invalid
	}
	prev, err := previousShell(r, parent.Info.SessionID, req)
	if err != nil {
		return zero, err
	}
	if prev != nil {
		return b.terminalInfo(*prev), nil
	}
	if b.terminalInfo(*parent).State != "running" {
		return zero, terminal.Missing
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	task, err := c.Task(ctx, nil)
	if err != nil || task.Pid() != parent.PID || r.Spec.Process == nil {
		return zero, terminal.Missing
	}
	status, err := task.Status(ctx)
	if err != nil || status.Status != cd.Running {
		return zero, terminal.Pending
	}
	sid, err := id()
	if err != nil {
		return zero, err
	}
	info := terminal.SessionInfo{WorkerID: r.ID, SessionID: sid, Kind: "shell", ParentSessionID: parent.Info.SessionID, Cols: req.Cols, Rows: req.Rows, State: "starting"}
	r.Terminals = append(r.Terminals, terminalRecord{Info: info, RequestKey: shellHash(req.ShellRequestID), Fingerprint: shellHash(req)})
	if err = b.save(r); err != nil {
		return zero, terminal.Unknown
	}
	p := b.newTerminal(info, nil, true)
	err = b.startShell(ctx, task, p, shellSpec(r.Spec.Process, req))
	item := &r.Terminals[len(r.Terminals)-1]
	if err != nil {
		p.Close()
		p.retire()
		delete(b.terminals, sid)
		if p.process != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, _ = p.process.Delete(cleanup, cd.WithProcessKill)
			stop()
		}
		// Keep a failed intent when the runtime outcome is uncertain.
		item.Info.State = "unknown"
		if b.save(r) != nil {
			return zero, terminal.Unknown
		}
		return zero, terminal.Unknown
	}
	item.PID = p.process.Pid()
	item.Info.State = "running"
	if err = b.save(r); err != nil {
		return zero, terminal.Unknown
	}
	if err = p.Activate(); err != nil {
		return zero, err
	}
	return p.Info(), nil
}

func (b *Backend) startShell(ctx context.Context, task cd.Task, p *terminalProcess, spec *specs.Process) error {
	info := p.Info()
	creator, err := b.logIOAt(p.dir, info.SessionID, true, true, 0)
	if err != nil {
		return err
	}
	p.process, err = task.Exec(ctx, info.SessionID, spec, func(id string) (cio.IO, error) {
		base, err := creator(id)
		if err != nil {
			return nil, err
		}
		owned, ok := base.(*loggingIO)
		if !ok {
			_ = base.Close()
			return nil, terminal.Unknown
		}
		p.collector, err = openSessionIO(p.dir, owned, 0, p.Session)
		if err != nil {
			_ = base.Close()
			return nil, err
		}
		return p.collector, nil
	})
	if err != nil {
		return err
	}
	if err = b.watchShell(p); err != nil {
		return err
	}
	if err = p.process.Start(ctx); err != nil {
		return err
	}
	return p.Resize(ctx, terminal.Size{Cols: info.Cols, Rows: info.Rows})
}

func (b *Backend) watchShell(p *terminalProcess) error {
	ctx, cancel := context.WithCancel(namespaces.WithNamespace(context.Background(), Namespace))
	p.cancel = cancel
	wait, err := p.process.Wait(ctx)
	if err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		status, ok := <-wait
		b.mu.Lock()
		defer b.mu.Unlock()
		info := p.Info()
		if b.closed || b.terminals[info.SessionID] != p || info.State == "exited" {
			return
		}
		cleanup, stop := context.WithTimeout(namespaces.WithNamespace(context.Background(), Namespace), 10*time.Second)
		defer stop()
		r, _, loadErr := b.load(cleanup, info.WorkerID)
		p.retire()
		var result *int
		if ok {
			if code, _, err := status.Result(); err == nil {
				value := int(code)
				result = &value
			}
		}
		if result == nil {
			p.Close()
		} else {
			p.End(result)
		}
		if loadErr == nil {
			if item := r.terminal(info.SessionID); item != nil {
				item.Info.State, item.Info.ExitCode = p.Info().State, result
				_ = b.save(r)
			}
		}
		if result != nil {
			if _, err := p.process.Delete(cleanup); err == nil {
				_ = os.RemoveAll(p.dir)
			}
		}
	}()
	return nil
}
