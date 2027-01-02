package taskboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkTaskSyncUnchanged(b *testing.B) {
	for _, count := range []int{128, 512} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			store := Store{Root: filepath.Join(b.TempDir(), "private")}
			if err := os.Mkdir(store.Root, 0700); err != nil {
				b.Fatal(err)
			}
			rt := &fakeRuntime{states: map[string]RuntimeState{}}
			service := Service{Store: store, Runtime: rt}
			board := boardFile{Version: 1, Tasks: make([]Task, count)}
			for i := range board.Tasks {
				task := Task{ID: fmt.Sprintf("%032x", i), Base: strings.Repeat("a", 40), Spec: Spec{Title: "fixture task", Prompt: strings.Repeat("review change\n", 48), Agent: "shell"}, State: "queued"}
				if i < 8 {
					name := fmt.Sprintf("worker-%04d", i)
					task.State = "running"
					task.Attempts = []Attempt{{Number: 1, Name: name, Worker: name, State: "running", Workspace: "ws-" + name}}
					rt.states[name] = RuntimeState{Found: true, Running: true, ID: name, Workspace: "ws-" + name}
				}
				board.Tasks[i] = task
			}
			data, err := json.Marshal(board)
			if err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(store.path(), data, 0600); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, task := range board.Tasks[:8] {
					if _, err := service.Sync(b.Context(), task.ID); err != nil {
						b.Fatal(err)
					}
				}
				if _, err := store.List(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReviewCapture(b *testing.B) {
	for _, kind := range []string{"tracked", "untracked"} {
		for _, count := range []int{1, 32, 128} {
			b.Run(fmt.Sprintf("%s/%d", kind, count), func(b *testing.B) {
				root := b.TempDir()
				gitTest(b, root, "init", "-b", "main")
				writeTest(b, filepath.Join(root, "seed"), "base\n")
				write := func(value string) {
					for i := range count {
						writeTest(b, filepath.Join(root, fmt.Sprintf("file-%04d.txt", i)), fmt.Sprintf("%s line %d\n", value, i))
					}
				}
				if kind == "tracked" {
					write("old")
				}
				gitTest(b, root, "add", ".")
				gitTest(b, root, "commit", "-m", "fixture")
				gitDir := filepath.Join(root, ".git")
				task := Task{ID: strings.Repeat("a", 32), Base: gitTest(b, root, "rev-parse", "HEAD"), Common: gitDir, Attempts: []Attempt{{Number: 1, Workspace: root, GitDir: gitDir}}}
				write("new")
				b.ReportAllocs()
				for b.Loop() {
					review, err := Capture(b.Context(), task)
					if err != nil || len(review.Changes) != count {
						b.Fatalf("capture: %d changes: %v", len(review.Changes), err)
					}
				}
			})
		}
	}
}
