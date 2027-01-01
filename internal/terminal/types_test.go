package terminal

import (
	"errors"
	"strings"
	"testing"
)

func TestShellSessionDefaultsAndReplay(t *testing.T) {
	expected := ShellSessionRequest{ShellRequestID: "審査", Shell: "sh", Cols: 80, Rows: 24}
	for _, request := range []ShellSessionRequest{
		{ShellRequestID: "審査"},
		{ShellRequestID: "審査", Shell: "auto"},
		expected,
	} {
		got, err := request.Normalize()
		if err != nil || got != expected {
			t.Fatalf("normalizing equivalent request: %+v, %v", got, err)
		}
	}
	for _, shell := range []string{"sh", "bash", "zsh"} {
		request := ShellSessionRequest{
			ShellRequestID: strings.Repeat("a", 256), Shell: shell, WorkingDir: "/作業 1",
			Cols: MaxCols, Rows: MaxRows,
		}
		if got, err := request.Normalize(); err != nil || got != request {
			t.Fatalf("changed a valid shell request: %+v, %v", got, err)
		}
	}
}

func TestInvalidShellSessionRequest(t *testing.T) {
	reject := func(req ShellSessionRequest) {
		t.Helper()
		if _, err := req.Normalize(); !errors.Is(err, Invalid) {
			t.Fatalf("request %+v: %v", req, err)
		}
	}
	for _, id := range []string{"", " \t ", "a\x00b", "\xff", strings.Repeat("あ", 86)} {
		reject(ShellSessionRequest{ShellRequestID: id})
	}
	for _, shell := range []string{"fish", "/bin/sh", "sh -c", "../sh"} {
		reject(ShellSessionRequest{ShellRequestID: "one", Shell: shell})
	}
	for _, dir := range []string{"relative", "/a/..", "//tmp", "/tmp/", "/a/./b", "/\xff", "/tmp\x00", "/" + strings.Repeat("a", 4096)} {
		reject(ShellSessionRequest{ShellRequestID: "one", WorkingDir: dir})
	}
	for _, size := range []Size{{0, 24}, {80, 0}, {MaxCols + 1, 1}, {1, MaxRows + 1}} {
		reject(ShellSessionRequest{ShellRequestID: "one", Cols: size.Cols, Rows: size.Rows})
	}
}
