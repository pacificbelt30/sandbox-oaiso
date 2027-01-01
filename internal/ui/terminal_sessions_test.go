package ui

import (
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/rivo/tview"
)

func TestTerminalMenuTargetsPinnedSession(t *testing.T) {
	sessions := []terminal.SessionInfo{
		{Kind: "primary", State: "running", SessionID: "parent", WorkerID: "worker"},
		{Kind: "shell", State: "exited", SessionID: "stale"},
		{Kind: "shell", State: "running", ParentSessionID: "parent", SessionID: "child", WorkerID: "worker"},
	}
	var choice terminalChoice
	back := false
	list := terminalMenu("test", sessions, func(item terminalChoice) { choice = item }, func() { back = true })
	if list.GetItemCount() != 3 {
		t.Fatal(list.GetItemCount())
	}
	list.SetCurrentItem(1)
	list.InputHandler()(tcell.NewEventKey(tcell.KeyRune, 'o', 0), func(tview.Primitive) {})
	if choice.session.SessionID != "child" || choice.mode != terminal.Observe {
		t.Fatal(choice)
	}
	list.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, 0), func(tview.Primitive) {})
	if choice.session.SessionID != "child" || choice.mode != terminal.Control {
		t.Fatal(choice)
	}
	list.InputHandler()(tcell.NewEventKey(tcell.KeyRune, '+', 0), func(tview.Primitive) {})
	if !choice.create || choice.session.SessionID != "parent" {
		t.Fatal(choice)
	}
	list.InputHandler()(tcell.NewEventKey(tcell.KeyEscape, 0, 0), func(tview.Primitive) {})
	if !back {
		t.Fatal("no return")
	}
}
