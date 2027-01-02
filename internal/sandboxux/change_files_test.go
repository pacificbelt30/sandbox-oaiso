package sandboxux

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
)

type changeGitFixture struct{ dir string }

func (f changeGitFixture) ExecWithOptions(ctx context.Context, _ string, o sandbox.ExecOptions) (int64, error) {
	command := exec.CommandContext(ctx, o.Argv[0], o.Argv[1:]...)
	command.Dir = f.dir
	command.Stdout = o.Stdout
	command.Stderr = o.Stderr
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	err := command.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return int64(exit.ExitCode()), nil
	}
	return 0, err
}

func TestCompareLaunchIncludesGuestCommitsAndUntrackedFiles(t *testing.T) {
	dir := fixtureRepo(t)
	base := gitFixture(t, dir, "rev-parse", "HEAD")
	putFile(t, filepath.Join(dir, "tracked.txt"), "committed inside guest 日本語\n")
	gitFixture(t, dir, "-c", "commit.gpgsign=false", "commit", "-qam", "guest change")
	putFile(t, filepath.Join(dir, "new 日本語.txt"), "untracked")
	putFile(t, filepath.Join(dir, ".env"), "secret")
	guest := changeGitFixture{dir: dir}
	head, err := CompareWorkspace(t.Context(), guest, "worker", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(head.Files) != 1 || head.Files[0].Path != "new 日本語.txt" {
		t.Fatal("HEAD comparison", head)
	}
	result, err := CompareWorkspace(t.Context(), guest, "worker", base)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 2 {
		t.Fatal(result)
	}
	patch, err := CompareFile(t.Context(), guest, "worker", base, "tracked.txt")
	if err != nil || !strings.Contains(patch, "committed inside guest 日本語") {
		t.Fatal(patch, err)
	}
	for _, name := range []string{".env", "../outside", ":(glob)*"} {
		if name == ":(glob)*" {
			putFile(t, filepath.Join(dir, name), "literal filename")
			if _, err := CompareFile(t.Context(), guest, "worker", base, name); err != nil {
				t.Fatal("literal pathspec failed", err)
			}
		} else if _, err := CompareFile(t.Context(), guest, "worker", base, name); err == nil {
			t.Fatal("unsafe path accepted", name)
		}
	}
	if _, err := CompareWorkspace(t.Context(), guest, "worker", "--output=/tmp/unwanted"); err == nil {
		t.Fatal("option accepted as comparison base")
	}
}

type execChanges func(context.Context, string, sandbox.ExecOptions) (int64, error)

func (run execChanges) ExecWithOptions(ctx context.Context, id string, opts sandbox.ExecOptions) (int64, error) {
	return run(ctx, id, opts)
}

func TestChangePairsUseOneExecAndMatchGit(t *testing.T) {
	dir := fixtureRepo(t)
	f := changeGitFixture{dir: dir}
	calls := 0
	guest := execChanges(func(ctx context.Context, id string, opts sandbox.ExecOptions) (int64, error) {
		calls++
		if id != "worker" || opts.WorkingDir != "/workspace" || opts.TTY || opts.Stdin != nil {
			t.Fatalf("unexpected exec options: %+v", opts)
		}
		return f.ExecWithOptions(ctx, id, opts)
	})
	for _, step := range []string{"clean", "tracked", "both"} {
		switch step {
		case "tracked":
			putFile(t, filepath.Join(dir, "tracked.txt"), "changed\n--- diff ---\n")
		case "both":
			putFile(t, filepath.Join(dir, "日本語 $(echo literal).txt"), "new")
		}
		status, err := runChangeGit(t.Context(), f, "worker", "status", "--short", "--untracked-files=normal")
		if err != nil {
			t.Fatal(err)
		}
		diff, err := runChangeGit(t.Context(), f, "worker", "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--")
		if err != nil {
			t.Fatal(err)
		}
		calls = 0
		out, err := WorkspaceChanges(t.Context(), guest, "worker")
		if err != nil || calls != 1 || out != "\n--- status ---\n"+status+"\n--- diff ---\n"+diff {
			t.Fatalf("%s: %v after %d calls, got %q", step, err, calls, out)
		}
		calls = 0
		comp, err := CompareWorkspace(t.Context(), guest, "worker", "HEAD")
		if err != nil || calls != 1 || len(comp.Files) != map[string]int{"clean": 0, "tracked": 1, "both": 2}[step] {
			t.Fatalf("%s: %v after %d calls, got %+v", step, err, calls, comp)
		}
	}
}

func TestChangePairRejectsFailedOrPartialOutput(t *testing.T) {
	for _, tt := range []struct {
		base, output string
		code         int64
		want         string
	}{
		{"", "partial", 13, "status failed (exit 13)"},
		{"", "status\x00partial", 14, "diff failed (exit 14)"},
		{"HEAD", "M\x00file\x00", 128, "diff failed (exit 128)"},
		{"HEAD", "M\x00file\x00\x00", 17, "ls-files failed (exit 17)"},
		{"", "status\x00partial", 0, "incomplete"},
		{"HEAD", "M\x00file\x00\x00other\x00", 0, "incomplete"},
		{"HEAD", "\x00" + strings.Repeat("x", changeLimit+1) + "\x00\x00", 0, "limit"},
		{"HEAD", strings.Repeat("x", changeLimit+1) + "\x00\x00\x00", 0, "limit"},
	} {
		guest := execChanges(func(_ context.Context, _ string, opts sandbox.ExecOptions) (int64, error) {
			_, err := io.WriteString(opts.Stdout, tt.output)
			return tt.code, err
		})
		first, second, err := changePair(t.Context(), guest, "worker", tt.base)
		if err == nil || !strings.Contains(err.Error(), tt.want) || first != "" || second != "" {
			t.Errorf("want %s without partial output, got %v", tt.want, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	guest := execChanges(func(ctx context.Context, _ string, opts sandbox.ExecOptions) (int64, error) {
		_, _ = io.WriteString(opts.Stdout, "partial")
		return 0, ctx.Err()
	})
	if got, err := WorkspaceChanges(ctx, guest, "worker"); err != context.Canceled || got != "" {
		t.Fatal("canceled invocation returned output", got, err)
	}
}
