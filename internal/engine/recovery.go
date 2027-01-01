//go:build linux

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	cd "github.com/containerd/containerd/v2/client"

	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
)

// A node restart reattaches existing containerd FIFOs and loopback listeners.
// It never restarts or recreates a VM merely because the manager restarted.
func (b *Backend) recover(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.client.Containers(ctx, `labels."`+owned+`"=="true"`)
	if err != nil {
		return err
	}
	if err = b.recoverIntents(ctx); err != nil {
		return err
	}
	if err = b.recoverWorkspaceOperations(); err != nil {
		return err
	}
	if err = b.recoverNetworks(ctx, all); err != nil {
		return err
	}
	for _, c := range all {
		r, _, err := b.load(ctx, c.ID())
		if err != nil {
			return err
		}
		if r.PrimaryOutputLimit != primaryOutputLimit {
			// A pre-limit binary logger is owned by the shim and cannot be
			// reconfigured in place. Stop its task before accepting management
			// traffic, cap retained history, and require the next explicit start
			// to create a logger with the current policy.
			if err = b.stop(ctx, r, c, 0); err != nil {
				return fmt.Errorf("stopping worker %s for output-policy migration: %w", r.ID, err)
			}
			if err = enforceOutputRetention(b.path(r.ID), primaryOutputLimit); err != nil {
				return fmt.Errorf("capping worker %s output during policy migration: %w", r.ID, err)
			}
			r.PrimaryOutputLimit = primaryOutputLimit
			if err = b.save(r); err != nil {
				return fmt.Errorf("saving worker %s output-policy migration: %w", r.ID, err)
			}
			continue
		}
		if r.Quarantined {
			if err = b.stop(ctx, r, c, 0); err != nil {
				return fmt.Errorf("complete quarantined worker stop %s: %w", r.ID, err)
			}
			continue
		}
		if quotaErr := b.validateRootFSQuota(r); quotaErr != nil {
			// Preserve old/invalid snapshots, but stop execution before opening
			// management traffic. Storage migration never silently drops data.
			if err := b.stop(ctx, r, c, 0); err != nil {
				return fmt.Errorf("stopping unbounded worker %s: %w", r.ID, err)
			}
			continue
		}
		if workspaceErr := b.ensureManagedWorkspace(r); workspaceErr != nil {
			if err = b.stop(ctx, r, c, 0); err != nil {
				return fmt.Errorf("stopping worker with unverifiable managed workspace: %w", err)
			}
			continue
		}
		h, err := newHub()
		if err != nil {
			return err
		}
		task, err := c.Task(ctx, nil)
		if errdefs.IsNotFound(err) {
			_ = h.Close()
			continue
		}
		if err != nil {
			_ = h.Close()
			return err
		}
		h.io = task.IO()
		if err = b.recoverTerminals(ctx, r, task); err != nil {
			return err
		}
		if r.Host.Runtime != "runc" && r.Config.Tty {
			if _, err := os.Lstat(filepath.Join(b.path(r.ID), "terminal.fifo")); err == nil {
				terminal, err := openSessionIO(b.path(r.ID), &loggingIO{}, primaryOutputLimit, b.primaryView(r))
				if err != nil {
					return err
				}
				h.io = terminal
			} else if !os.IsNotExist(err) {
				return err
			}
		} else if r.Host.Runtime == "runc" && r.Config.OpenStdin && !r.Config.Tty {
			if _, err := os.Lstat(filepath.Join(b.path(r.ID), "output.fifo")); err == nil {
				output, err := openRuncStdinIO(b.path(r.ID), &loggingIO{}, primaryOutputLimit)
				if err != nil {
					return err
				}
				h.io = output
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		b.hubs[r.ID] = h
		if err = b.prepareSupervisor(ctx, r); err != nil {
			_ = h.Close()
			delete(b.hubs, r.ID)
			return fmt.Errorf("prepare recovered worker supervisor %s: %w", r.ID, err)
		}
		wait, err := task.Wait(namespaces.WithNamespace(context.Background(), Namespace))
		if err != nil {
			return err
		}
		state, err := task.Status(ctx)
		if err != nil {
			return err
		}
		if state.Status == cd.Running {
			if err = b.openPorts(ctx, r); err != nil {
				return err
			}
		}
		h.exit = newTaskExit()
		go b.watch(r.ID, h, task, wait)
	}
	return nil
}
func (b *Backend) watch(cid string, h *hub, task cd.Task, wait <-chan cd.ExitStatus) {
	h.exit.capture(wait)
	status := h.exit.status
	code, at, waitErr := status.Result()
	b.mu.Lock()
	if b.closed || b.hubs[cid] != h {
		b.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(namespaces.WithNamespace(context.Background(), Namespace), 30*time.Second)
	defer cancel()
	r, _, err := b.load(ctx, cid)
	if err == nil && waitErr == nil {
		b.observeResources(r)
		r.ExitCode = int(code)
		r.FinishedAt = at.Format(time.RFC3339Nano)
	}
	b.closePorts(cid)
	if h.io != nil {
		done := make(chan struct{})
		go func() { h.io.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			h.io.Cancel()
			<-done
		}
	}
	_ = h.Close()
	delete(b.hubs, cid)
	if err == nil && waitErr == nil {
		b.endTerminals(r)
		err = b.save(r)
	} else {
		b.closeTerminals(cid)
	}
	if err == nil && waitErr == nil {
		err = b.deleteTask(ctx, r, task)
	}
	b.mu.Unlock()
	if err != nil { // No credentials/task data in node logs; VM inventory retains the failure.
		fmt.Printf("containerd task %s cleanup retained for retry: %v\n", cid, err)
	}
}
