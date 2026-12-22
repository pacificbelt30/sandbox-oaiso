package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
	"github.com/pacificbelt30/codex-dock/internal/workertransport"
	"golang.org/x/sys/unix"
)

// The pinned linux/amd64 npm package installs a Node launcher in
// /usr/local/bin. Execute its native binary directly so that a containerd
// cancellation targets the process holding the guest stdio pipes.
const guestCodex = workerpolicy.RemoteCodex

// Check the boot inside the exec process to cover a restart between host
// inspection and attach. No relay-supplied command, path or environment.
func remoteExec(operation string, args []string) error {
	if operation != "remote-model" && operation != "remote-exec" {
		return errors.New("unknown remote operation")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(args) != 1 || len(args[0]) != 36 || strings.TrimSpace(string(boot)) != args[0] {
		return errors.New("remote executor boot identity changed")
	}
	home := os.Getenv("HOME")
	if os.Geteuid() == 0 || !filepath.IsAbs(home) {
		return errors.New("invalid remote executor identity")
	}
	if err := os.Chdir("/workspace"); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if operation == "remote-model" {
		// One HTTP exchange over the existing guest TLS relay. No upstream
		// destination or listen address is accepted from the caller.
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(context.Background(), "tcp", workertransport.LocalAddr)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		go func() { _, _ = io.Copy(conn, os.Stdin); _ = conn.Close() }()
		_, err = io.Copy(os.Stdout, conn)
		return err
	}
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	check := exec.CommandContext(ctx, guestCodex, "--version")
	check.Env = env
	check.WaitDelay = time.Second
	version, err := check.Output()
	if err != nil || strings.TrimSpace(string(version)) != "codex-cli "+workerpolicy.RemoteCodexVersion {
		return errors.New("incompatible guest Codex CLI")
	}
	return syscall.Exec(guestCodex, []string{"codex", "exec-server", "--listen", "stdio"}, env)
}
