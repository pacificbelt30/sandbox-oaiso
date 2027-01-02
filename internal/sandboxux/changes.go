package sandboxux

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type ChangeExecutor interface {
	ExecWithOptions(context.Context, string, sandbox.ExecOptions) (int64, error)
}

const (
	changeLimit   = 256 << 10
	statusHeading = "\n--- status ---\n"
	diffHeading   = "\n--- diff ---\n"

	// Only these fixed pairs share a guest exec. The validated base is a
	// positional argument, never shell source. A failed first Git stops the
	// pair; each successful command appends one NUL to frame its output.
	changeGit     = "git --literal-pathspecs --no-pager -c core.fsmonitor=false -c color.ui=false "
	summaryScript = changeGit + "status --short --untracked-files=normal && printf '\\000' && " +
		changeGit + "diff --no-ext-diff --no-textconv HEAD -- && printf '\\000'"
	listScript = changeGit + "diff --no-ext-diff --no-textconv --no-renames --name-status -z \"$1\" -- && printf '\\000' && " +
		changeGit + "ls-files --others --exclude-standard -z && printf '\\000'"
)

// Git runs only inside the VM. Never resolve guest-controlled .git pointers or
// execute its Git configuration using host Git during result inspection.
func WorkspaceChanges(ctx context.Context, guest ChangeExecutor, id string) (string, error) {
	status, diff, err := changePair(ctx, guest, id, "")
	if err != nil {
		return "", err
	}
	return statusHeading + status + diffHeading + diff, nil
}

func changePair(ctx context.Context, guest ChangeExecutor, id, base string) (string, string, error) {
	script, first, second := summaryScript, "status", "diff"
	limit := changeLimit - len(statusHeading) - len(diffHeading)
	if base != "" {
		script, first, second = listScript, "diff", "ls-files"
		limit = 2 * changeLimit
	}
	var out bytes.Buffer
	stdout := &LimitedWriter{Writer: &out, Remaining: int64(limit + 2)}
	stderr := &LimitedWriter{Writer: io.Discard, Remaining: 64 << 10}
	code, err := guest.ExecWithOptions(ctx, id, sandbox.ExecOptions{
		Argv:       []string{"/bin/sh", "-c", script, "oaiso-git", base},
		WorkingDir: "/workspace", Stdout: stdout, Stderr: stderr,
	})
	if err != nil {
		return "", "", err
	}
	if stdout.Exceeded || stderr.Exceeded {
		return "", "", fmt.Errorf("guest output exceeds display limit")
	}
	data := out.Bytes()
	// Short status quotes special characters. With -z a nonempty list
	// already ends with NUL, so an empty field separates the two lists.
	end := bytes.IndexByte(data, 0)
	if base != "" && end > 0 {
		end = bytes.Index(data, []byte{0, 0})
		if end >= 0 {
			end++
		}
	}
	if code != 0 {
		stage := first
		if end >= 0 {
			stage = second
		}
		return "", "", fmt.Errorf("guest Git %s failed (exit %d); check the workspace and comparison reference", stage, code)
	}
	if end < 0 || end+1 >= len(data) || data[len(data)-1] != 0 {
		return "", "", fmt.Errorf("incomplete guest Git output")
	}
	left, right := data[:end], data[end+1:len(data)-1]
	if len(left) > changeLimit || len(right) > changeLimit {
		return "", "", fmt.Errorf("guest output exceeds display limit")
	}
	if base != "" && len(right) > 0 && right[len(right)-1] != 0 {
		return "", "", fmt.Errorf("incomplete untracked file list")
	}
	return string(left), string(right), nil
}
