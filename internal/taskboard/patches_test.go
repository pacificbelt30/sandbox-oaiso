package taskboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Use an independent per-path Git invocation as the compatibility reference
// for patch bytes and for selection IDs already persisted by older clients.
func singleFilePatch(t *testing.T, r Repository, base, name, status string) string {
	t.Helper()
	var env []string
	args := []string{"diff", "--binary", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", base, "--", name}
	if status == "?" {
		p, cleanup, err := temporaryIndex()
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		env = []string{"GIT_INDEX_FILE=" + p}
		for _, cmd := range [][]string{{"read-tree", "--empty"}, {"add", "--", name}} {
			if _, err := r.run(t.Context(), env, nil, cmd...); err != nil {
				t.Fatal(err)
			}
		}
		args = []string{"diff", "--cached", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "--", name}
	}
	raw, err := r.run(t.Context(), env, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestCaptureBatchMatchesIndividualPatchesAndPreservesIndex(t *testing.T) {
	root := taskRepository(t)
	gitDir := filepath.Join(root, ".git")
	repo := Repository{Root: root, GitDir: gitDir, Common: gitDir}
	files := map[string]string{
		"private.txt": "M", "a b": "M", "deleted": "D", "zero": "?", "binary": "M",
		"executable": "M", "staged": "A", "日本語.txt": "?", "zz.txt": "M",
		" leading and trailing ": "?", ":(glob)*": "?", "--flag": "?", "quotes\"and\\slash": "M",
	}
	for path, status := range files {
		if status == "M" || status == "D" {
			writeTest(t, filepath.Join(root, path), "base\n")
		}
	}
	gitTest(t, root, "add", ".")
	gitTest(t, root, "commit", "-m", "base")
	base := gitTest(t, root, "rev-parse", "HEAD")
	order := filepath.Join(t.TempDir(), "order")
	writeTest(t, order, "zz.txt\nstaged\nbinary\nzero\n")
	gitTest(t, root, "config", "diff.orderFile", order)
	var names []string
	for name := range files {
		names = append(names, name)
		full := filepath.Join(root, name)
		switch name {
		case "deleted":
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
		case "binary":
			writeTest(t, full, "before\x00after")
		case "executable":
			if err := os.Chmod(full, 0700); err != nil {
				t.Fatal(err)
			}
		case "zero":
			writeTest(t, full, "")
		default:
			writeTest(t, full, name+"\ndiff --git a/spoof b/spoof\nno final newline")
		}
	}
	sort.Strings(names)
	gitTest(t, root, "add", "--", "staged")
	writeTest(t, filepath.Join(root, ".env"), "excluded")
	writeTest(t, filepath.Join(root, "line\nbreak"), "excluded")
	readIndex := func() []byte {
		index, err := os.ReadFile(filepath.Join(gitDir, "index"))
		if err != nil {
			t.Fatal(err)
		}
		return index
	}
	index := readIndex()
	task := Task{ID: strings.Repeat("a", 32), Base: base, Common: gitDir, Attempts: []Attempt{{Workspace: root, GitDir: gitDir, Number: 1}}}
	got, err := Capture(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(index, readIndex()) {
		t.Fatal("capture changed the user's index")
	}
	want := Review{Version: 1, Task: task.ID, Attempt: 1, Source: base, Excluded: []string{".env", "line\nbreak"}}
	for _, name := range names {
		c, err := parseChange(name, files[name], singleFilePatch(t, repo, base, name, files[name]))
		if err != nil {
			t.Fatal(err)
		}
		want.Changes = append(want.Changes, c)
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	want.ID = digestText(raw)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("batch review %s differs from per-file %s: %d vs %d changes; excluded %q", got.ID, want.ID, len(got.Changes), len(want.Changes), got.Excluded)
	}
}

func TestCaptureChunksLongPathLists(t *testing.T) {
	root := taskRepository(t)
	gitDir := filepath.Join(root, ".git")
	task := Task{Base: gitTest(t, root, "rev-parse", "HEAD"), Common: gitDir, Attempts: []Attempt{{Workspace: root, GitDir: gitDir, Number: 1}}}
	for i := range 320 {
		writeTest(t, filepath.Join(root, fmt.Sprintf("%03d-%s", i, strings.Repeat("z", 210))), fmt.Sprint(i))
	}
	got, err := Capture(t.Context(), task)
	if err != nil || len(got.Changes) != 320 {
		t.Fatal("chunked capture", len(got.Changes), err)
	}
	for i, c := range got.Changes {
		if !strings.Contains(c.Patch, fmt.Sprintf("\n+%d\n", i)) {
			t.Fatal("mismatched patch", i)
		}
	}
}

func TestBatchDiffRejectsUnrequestedMissingAndExtraPaths(t *testing.T) {
	for _, data := range []string{
		":meta\x00other\x00\x00diff --git a/other b/other\n",
		":meta\x00expected\x00\x00",
		":meta\x00expected\x00\x00diff --git a/expected b/expected\ndiff --git a/other b/other\n",
		":meta\x00expected\x00:meta\x00other\x00\x00diff --git a/expected b/expected\n",
	} {
		if _, err := splitPatches([]byte(data), []string{"expected"}, map[string]string{}); err == nil {
			t.Errorf("accepted invalid combined diff: %q", data)
		}
	}
}

func TestGitCommandEnforcesOutputLimit(t *testing.T) {
	root := taskRepository(t)
	if _, err := gitCommandLimit(t.Context(), root, "", nil, nil, 8, "rev-parse", "HEAD"); err == nil {
		t.Fatal("git output bypassed byte limit")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	repo := Repository{Root: root, GitDir: filepath.Join(root, ".git"), Common: filepath.Join(root, ".git")}
	if _, err := reviewPatches(ctx, repo, "HEAD", nil, []string{"file"}); err == nil {
		t.Fatal("canceled Git read succeeded")
	}
}
