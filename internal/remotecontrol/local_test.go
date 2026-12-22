package remotecontrol

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

func TestPrivateControlSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s := testSession(t)
	s.ctx = ctx
	s.proxy = &authproxy.ControlClient{}
	s.codex = sessionRPC(t, func(method string, _ object) object {
		if method != "remoteControl/status/read" {
			t.Errorf("unexpected host request %s", method)
			return nil
		}
		return object{"status": "connected"}
	})
	path := socketName(dir)
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.serve(dir, io.Discard); err == nil {
		t.Fatal("overwrote a non-socket file")
	}
	if original, err := os.ReadFile(path); err != nil || string(original) != "keep" {
		t.Fatal("unexpected file change")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A previous controller could have been killed without unlinking.
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	_ = stale.Close()
	ready, announce := io.Pipe()
	defer ready.Close()
	done := make(chan error, 1)
	go func() {
		defer announce.Close()
		err := s.serve(dir, announce)
		s.reportStop(err)
		done <- err
	}()
	if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("missing startup notice (%v)", err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0600 || info.Mode()&os.ModeSocket == 0 {
		t.Fatal("management socket not private")
	}
	if _, err := Request(ctx, dir, Command{Profile: "other", Action: "stop"}); err == nil || !strings.Contains(err.Error(), "--auth-profile") {
		t.Fatal("wrong profile stopped the host")
	}
	client, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	_, err = io.WriteString(client, `{"profile":"","action":"status","action":"stop"}`)
	if err != nil {
		t.Error(err)
	}
	_ = client.Close()
	if result, err := Request(ctx, dir, Command{Action: "status"}); err != nil || result.Status != "connected" {
		t.Fatalf("expected a connected host after a malformed stop (%v)", err)
	}
	if result, err := Request(ctx, dir, Command{Action: "stop"}); err != nil || result.Status != "stopped" {
		t.Fatalf("could not stop controller (%v)", err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("host did not stop")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("socket not removed on stop")
	}
	if _, err := Request(ctx, dir, Command{Action: "status"}); err == nil || !strings.Contains(err.Error(), "remote-control start") {
		t.Fatal("missing restart hint")
	}
}
