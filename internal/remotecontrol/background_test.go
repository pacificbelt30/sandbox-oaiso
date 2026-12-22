package remotecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/strictjson"
	"golang.org/x/sys/unix"
)

// A separate process exercises session detachment, startup reporting and
// filtering of inherited settings, including the redirected stdout case.
func TestSupervisorPipe(t *testing.T) {
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == "--child" {
		var host Host
		sid, err := unix.Getsid(0)
		if err != nil || sid != os.Getpid() || strictjson.Decode(os.Stdin, 64<<10, &host) != nil ||
			host.Secret != "private-fixture" || os.Getenv("OPENAI_API_KEY") != "" ||
			os.Getenv("CODEX_DOCK_PROXY_ADMIN_SECRET") != "" || strings.Contains(strings.Join(os.Args, " "), "private-fixture") {
			os.Exit(2)
		}
		switch host.Profile {
		case "failure":
			_ = json.NewEncoder(os.Stdout).Encode(startupReply{Error: "startup rejected"})
		case "cancel":
			time.Sleep(10 * time.Second)
		case "malformed":
			_, _ = os.Stdout.WriteString("not JSON")
		default:
			_ = json.NewEncoder(os.Stdout).Encode(startupReply{Message: "connected\n"})
		}
		_ = os.Stdout.Close()
		os.Exit(0)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "parent-key")
	t.Setenv("CODEX_DOCK_PROXY_ADMIN_SECRET", "parent-secret")
	for _, profile := range []string{"work", "failure", "malformed", "cancel"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if profile == "cancel" {
				time.AfterFunc(100*time.Millisecond, cancel)
			}
			cmd := exec.CommandContext(context.WithoutCancel(ctx), os.Args[0], "-test.run=^TestSupervisorPipe$", "--", "--child")
			var out bytes.Buffer
			err := (Host{Profile: profile, Secret: "private-fixture"}).detach(ctx, cmd, &out)
			switch profile {
			case "work":
				if err != nil || out.String() != "connected\n" {
					t.Fatalf("failed readiness handshake %q (%v)", out.String(), err)
				}
			case "failure":
				if err == nil || err.Error() != "startup rejected" {
					t.Fatalf("lost launch error: %v", err)
				}
			case "malformed":
				if err == nil || !strings.Contains(err.Error(), "--foreground") {
					t.Fatal("malformed success")
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel: %v", err)
				}
			}
			if profile != "work" && out.Len() != 0 {
				t.Fatal("announced a failed session")
			}
		})
	}
}
