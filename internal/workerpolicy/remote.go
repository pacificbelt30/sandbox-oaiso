package workerpolicy

import "strings"

// RemoteCodexVersion pins both sides of the app-server / exec-server protocol.
const RemoteCodexVersion = "0.179.0"

// The dedicated controller uses the built-in image, with the pinned bootstrap
// as PID 1. Only the isolated Codex state and a pair of data sockets cross
// that boundary. The operator's management socket is never mounted.
const (
	RemoteLabel      = "io.codex-dock.remote-control"
	GuardPath        = "/run/codex-dock-guard"
	RemoteIPC        = "/run/oaiso-remote"
	RemoteHome       = "/home/codex"
	RemoteRPCSocket  = "app.sock"
	RemoteDataSocket = "data.sock"
	RemoteCodex      = "/usr/local/lib/node_modules/@openai/codex/node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"
)

func ValidRemoteIdentity(owner, account string) bool {
	return len(owner) == 32 && len(account) == 64 &&
		strings.Trim(owner+account, "0123456789abcdef") == ""
}
