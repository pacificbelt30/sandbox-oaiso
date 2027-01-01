package ui

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/instanceux"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/rivo/tview"
)

type terminalChoice struct {
	session terminal.SessionInfo
	mode    terminal.AttachMode
	create  bool
}

func terminalMenu(name string, sessions []terminal.SessionInfo, choose func(terminalChoice), back func()) *tview.List {
	list := tview.NewList().ShowSecondaryText(true)
	list.SetBorder(true).SetTitle(" " + tview.Escape(name) + " · Terminals · Enter control · O observe · Esc back ")
	var primary terminal.SessionInfo
	var running []terminal.SessionInfo
	count := 0
	for _, s := range sessions {
		if s.State != "running" {
			continue
		}
		label := "Main"
		if s.Kind == "primary" {
			primary = s
		} else {
			count++
			label = fmt.Sprintf("Shell %d", count)
		}
		if s.HasController {
			label += " · in use"
		}
		running = append(running, s)
		list.AddItem(label, fmt.Sprintf("%dx%d · %d viewing · %s", s.Cols, s.Rows, s.ObserverCount, s.SessionID), 0, func() {
			choose(terminalChoice{session: s, mode: terminal.Control})
		})
	}
	if primary.SessionID != "" {
		list.AddItem("+ Shell", "New login shell in the same VM", '+', func() {
			choose(terminalChoice{session: primary, mode: terminal.Control, create: true})
		})
	}
	list.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyEscape {
			back()
			return nil
		}
		if e.Rune() == 'o' || e.Rune() == 'O' {
			if index := list.GetCurrentItem(); index >= 0 && index < len(running) {
				choose(terminalChoice{session: running[index], mode: terminal.Observe})
			}
			return nil
		}
		return e
	})
	return list
}

func showTerminals(ctx context.Context, app *tview.Application, pages *tview.Pages, m *sandbox.Manager, w sandbox.Worker, footer *tview.TextView, back, refresh func()) {
	if w.Status != "running" {
		footer.SetText("Start this sandbox with R before attaching.")
		return
	}
	load, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sessions, err := m.ListSessions(load, w.ID)
	if err != nil {
		footer.SetText(tview.Escape(err.Error()))
		return
	}
	closeMenu := func() { pages.RemovePage("terminals"); back() }
	list := terminalMenu(w.Name, sessions, func(choice terminalChoice) {
		closeMenu()
		var attachErr error
		app.Suspend(func() {
			if choice.create {
				size := instanceux.TerminalSize(os.Stdin, true)
				create, stop := context.WithTimeout(ctx, 30*time.Second)
				choice.session, attachErr = m.CreateShellSession(create, choice.session.Ref(), terminal.ShellSessionRequest{ShellRequestID: rand.Text(), Cols: size.Cols, Rows: size.Rows})
				stop()
				if attachErr != nil {
					return
				}
				sessions = append(sessions, choice.session)
			}
			_, attachErr = instanceux.Interact(ctx, m, choice.session, instanceux.TerminalOptions{Mode: choice.mode, Tabs: sessions})
		})
		if attachErr != nil {
			footer.SetText(tview.Escape(attachErr.Error()))
		}
		go refresh()
	}, closeMenu)
	if list.GetItemCount() == 0 {
		footer.SetText("No running terminal. C opens a temporary shell.")
		return
	}
	pages.AddAndSwitchToPage("terminals", list, true)
	app.SetFocus(list)
}
