// Package remoteapp runs inside the non-root controller container. The only
// connections out of its private loopback namespace are two Unix sockets.
package remoteapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

// Run translates the pinned app-server's local HTTP/WS transport to a
// single, filtered host endpoint. It has no general-purpose dial operation.
func Run(parent context.Context, bin, home, ipc string, port int) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	addr := "127.0.0.1:" + strconv.Itoa(port)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr)
	if err != nil {
		return errors.New("cannot bind the Remote Control origin")
	}
	defer func() { _ = ln.Close() }()
	go func() {
		defer cancel()
		forward(ctx, ln, filepath.Join(ipc, workerpolicy.RemoteDataSocket))
	}()

	env := []string{"HOME=" + home, "CODEX_HOME=" + filepath.Join(home, ".codex"),
		"PATH=/usr/local/bin:/usr/bin:/bin", "NO_PROXY=127.0.0.1,localhost",
		"OTEL_SDK_DISABLED=true", "CODEX_EXEC_SERVER_URL=none"}
	probe, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	check := exec.CommandContext(probe, bin, "--version")
	check.Env, check.Dir, check.WaitDelay = env, home, time.Second
	version, err := check.Output()
	if err != nil || strings.TrimSpace(string(version)) != "codex-cli "+workerpolicy.RemoteCodexVersion {
		return errors.New("incompatible Remote Control Codex CLI")
	}
	// The file holds only a short-lived alias. It never appears in the
	// container's launch spec, image metadata, command line or node logs.
	var auth struct {
		Tokens struct {
			Token string `json:"access_token"`
		} `json:"tokens"`
	}
	data, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json"))
	if err != nil || json.Unmarshal(data, &auth) != nil || !strings.HasPrefix(auth.Tokens.Token, "host-cdx-") {
		return errors.New("missing Remote Control grant")
	}
	rpc, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", filepath.Join(ipc, workerpolicy.RemoteRPCSocket))
	if err != nil {
		return errors.New("controller unavailable")
	}
	defer func() { _ = rpc.Close() }()
	closeRPC := context.AfterFunc(ctx, func() { _ = rpc.Close() })
	defer closeRPC()
	app := exec.CommandContext(ctx, bin, "app-server", "--stdio")
	app.Dir, app.Stdout, app.WaitDelay = home, rpc, 3*time.Second
	app.Env = append(env, "CODEX_REFRESH_TOKEN_URL_OVERRIDE=http://"+addr+"/oauth/token?cdx="+auth.Tokens.Token)
	in, err := app.StdinPipe()
	if err != nil {
		return err
	}
	if err := app.Start(); err != nil {
		return errors.New("cannot start Codex app-server")
	}
	// A supervisor crash closes the socket even if the app-server has no
	// requests outstanding. Do not leave a usable controller behind.
	go func() {
		_, _ = io.Copy(in, rpc)
		cancel()
	}()
	err = app.Wait()
	if ctx.Err() == nil && err != nil {
		return errors.New("the Codex app-server stopped")
	}
	return nil
}

func forward(ctx context.Context, ln net.Listener, path string) {
	slots := make(chan struct{}, 96)
	for {
		local, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				defer func() { _ = local.Close() }()
				peer, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", path)
				if err != nil {
					return
				}
				defer func() { _ = peer.Close() }()
				stop := context.AfterFunc(ctx, func() { _ = peer.Close(); _ = local.Close() })
				defer stop()
				go func() { _, _ = io.Copy(peer, local); _ = peer.Close() }()
				_, _ = io.Copy(local, peer)
			}()
		default:
			_ = local.Close()
		}
	}
}
