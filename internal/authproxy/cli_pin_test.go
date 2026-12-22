package authproxy

import (
	"regexp"
	"testing"

	dockerdefaults "github.com/pacificbelt30/codex-dock/docker"
	"github.com/pacificbelt30/codex-dock/internal/workerpolicy"
)

func TestRemoteControlCodexPin(t *testing.T) {
	if pinned := pinnedAgentVersion(t, "CODEX_CLI_VERSION"); pinned != workerpolicy.RemoteCodexVersion {
		t.Fatalf("verify the Remote Control protocol and guest exec-server against the new worker pin %s", pinned)
	}
}

func pinnedAgentVersion(t *testing.T, arg string) string {
	t.Helper()
	match := regexp.MustCompile(`(?m)^ARG ` + arg + `=([0-9]+\.[0-9]+\.[0-9]+)$`).FindSubmatch(dockerdefaults.Dockerfile)
	if len(match) != 2 {
		t.Fatal("missing exact embedded CLI pin")
	}
	return string(match[1])
}
