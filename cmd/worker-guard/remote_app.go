package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/pacificbelt30/codex-dock/internal/remoteapp"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// This PID 1 mode is exclusively for the networkless runc service. There
// are no user-supplied executable, arguments, mount targets or destinations.
func remoteApp(args []string) error {
	if len(args) != 1 || os.Getpid() != 1 || os.Geteuid() == 0 || os.Getegid() == 0 {
		return errors.New("expected a non-root Remote Control service")
	}
	port, err := strconv.ParseUint(args[0], 10, 16)
	if err != nil || port < 1024 {
		return errors.New("invalid Remote Control loopback port")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Flags&net.FlagLoopback == 0 {
		return errors.New("expected a loopback-only Remote Control namespace")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return remoteapp.Run(ctx, workerpolicy.RemoteCodex, workerpolicy.RemoteHome, workerpolicy.RemoteIPC, int(port))
}
