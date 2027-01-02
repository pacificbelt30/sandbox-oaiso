package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/rivo/tview"
)

func TestAuthProxyPanelReviewsOneSessionAndRejectsReplacements(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "synthetic-key")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	proxy, err := authproxy.NewProxy(authproxy.Config{TokenTTL: 60, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	defer proxy.Stop()
	issue := func(name string) {
		t.Helper()
		if _, err := proxy.IssueToken(name, 60); err != nil {
			t.Fatal(err)
		}
	}
	const worker = "target[red]"
	issue("other")
	issue(worker)
	d, update, wait := runDesktop(t)
	var offline atomic.Bool
	offline.Store(true)
	update(func() {
		d.openAuthProxy(func(context.Context) (authproxy.ConsoleService, error) {
			if offline.Load() {
				return nil, errors.New("no admin listener")
			}
			return proxy, nil
		}, worker)
	})
	untilList := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		var got string
		for {
			update(func() {
				name, page := d.pages.GetFrontPage()
				got = name
				if name == "auth-proxy" {
					list := page.(*tview.Flex).GetItem(1).(*tview.List)
					if list.GetItemCount() > 0 {
						got, _ = list.GetItemText(list.GetCurrentItem())
					}
				}
			})
			if strings.Contains(got, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("wanted list item %q, got %q", want, got)
			}
			time.Sleep(time.Millisecond)
		}
	}
	key := func(k tcell.Key, r rune) {
		t.Helper()
		update(func() {
			_, page := d.pages.GetFrontPage()
			page.InputHandler()(tcell.NewEventKey(k, r, 0), func(p tview.Primitive) { d.app.SetFocus(p) })
		})
		wait()
	}
	dialog := func(want, contains string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var matched bool
			update(func() {
				name, page := d.pages.GetFrontPage()
				if name != want {
					return
				}
				text := page.(*tview.Flex).GetItem(0).(*tview.TextView).GetText(false)
				if strings.Contains(text, "synthetic-key") {
					t.Error("credential in dialog")
				}
				matched = strings.Contains(text, contains) && !strings.Contains(text, "loading…")
			})
			if matched {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("did not receive %q content in %s", contains, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	enter := func() { key(tcell.KeyEnter, 0) }
	tab := func() { key(tcell.KeyTab, 0) }
	back := func() { key(tcell.KeyEscape, 0) }
	untilList("Cannot read")
	enter()
	dialog("auth-detail", "no admin listener")
	offline.Store(false)
	back()
	key(tcell.KeyRune, 'r')
	untilList("active · " + tview.Escape(worker))
	key(tcell.KeyRune, 'T')
	dialog("auth-monitor", "Current sessions")
	key(tcell.KeyRune, 'w')
	dialog("auth-monitor", "Traffic · "+worker)
	key(tcell.KeyRune, 'E')
	dialog("auth-monitor", "issue  "+worker)
	key(tcell.KeyRune, 'd')
	dialog("auth-monitor", "Local checks")
	key(tcell.KeyRune, 'A')
	dialog("auth-monitor", "session_expiring")
	key(tcell.KeyRune, 'W')
	dialog("auth-monitor", "other")
	back()
	untilList("active · " + tview.Escape(worker))
	key(tcell.KeyRune, 'I')
	dialog("auth-detail", "2 active")
	back()
	enter()
	dialog("auth-detail", worker)
	tab()
	enter()
	dialog("confirm", "pause session")
	enter() // Cancel is the default.
	dialog("auth-detail", worker)
	if detail, err := proxy.InspectSession(t.Context(), worker); err != nil || detail.State != authproxy.SessionActive {
		t.Fatal("cancel applied an action", err)
	}
	tab()
	enter()
	tab()
	enter()
	dialog("message", "Applied pause")
	enter()
	untilList("paused · " + tview.Escape(worker))
	enter()
	dialog("auth-detail", "paused")
	tab()
	enter()
	dialog("confirm", "resume session")
	issue(worker) // While the confirmation is on screen a new session takes its place.
	tab()
	enter()
	dialog("message", "session changed")
	enter()
	untilList("active · " + tview.Escape(worker))
	back()
	update(func() {
		if d.pages.HasPage("auth-proxy") || d.pages.HasPage("auth-detail") {
			t.Error("leaving the panel retained a live proxy page")
		}
	})
	for _, name := range []string{"other", worker} {
		if s, err := proxy.InspectSession(t.Context(), name); err != nil || s.State != authproxy.SessionActive {
			t.Fatal("unrelated or replacement worker affected", err)
		}
	}
}

func TestAuthProxySessionControlsFitNarrowTerminals(t *testing.T) {
	d, _, _ := testDesktop(t)
	panel := &authProxyPanel{d: d, header: tview.NewTextView(), list: tview.NewList(), refresh: func() {}}
	panel.show()
	session := authproxy.Session{Container: "demo", State: authproxy.SessionActive, Provider: "openai"}
	panel.update(authproxy.ProxyStatus{Sessions: []authproxy.Session{session}}, "", nil)
	screen := tcell.NewSimulationScreen("")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	check := func(formIndex int, want string) {
		t.Helper()
		_, page := d.pages.GetFrontPage()
		form := page.(*tview.Flex).GetItem(formIndex).(*tview.Form)
		for _, width := range []int{24, 28, 32, 40, 47, 48, 60, 80, 120} {
			screen.SetSize(width, 10)
			screen.Clear()
			page.SetRect(0, 0, width, 10)
			page.Draw(screen)
			screen.Show()
			got := screenText(screen)
			if !strings.Contains(got, want) {
				t.Fatalf("width %d hid %s: %s", width, want, got)
			}
			for i := range form.GetButtonCount() {
				if label := form.GetButton(i).GetLabel(); !strings.Contains(got, label) {
					t.Fatalf("width %d hid %s: %s", width, label, got)
				}
			}
		}
	}
	check(2, "demo")
	panel.update(authproxy.ProxyStatus{ObservedAt: time.Now(), Monitor: &authproxy.Monitor{}, Sessions: []authproxy.Session{session}}, "", nil)
	panel.openMonitor("traffic")
	check(1, "Traffic")
	panel.update(authproxy.ProxyStatus{}, "", errors.New("listener offline"))
	if text := panel.monitor.text.GetText(false); !strings.Contains(text, "listener offline") || strings.Contains(text, "requests") {
		t.Fatal("stale metrics after disconnect", text)
	}
	panel.update(authproxy.ProxyStatus{ObservedAt: time.Now(), Monitor: &authproxy.Monitor{Traffic: authproxy.Traffic{Requests: 8}}}, "", nil)
	if text := panel.monitor.text.GetText(false); !strings.Contains(text, "8 requests") {
		t.Fatal("monitor failed to reconnect", text)
	}
	panel.sessionPage(nil, authproxy.SessionDetail{Session: session})
	check(1, "Worker")
	session.State = authproxy.SessionPaused
	panel.sessionPage(nil, authproxy.SessionDetail{Session: session})
	check(1, "Worker")
}

func TestAuthMonitorMergesOnlyRetainedEvents(t *testing.T) {
	d, _, _ := testDesktop(t)
	panel := &authProxyPanel{d: d, list: tview.NewList(), refresh: func() {}}
	panel.openMonitor("events")
	s := authproxy.ProxyStatus{StartedAt: time.Now().UTC(), ObservedAt: time.Now().UTC(), Monitor: &authproxy.Monitor{}}
	send := func(first, last uint64, ids []uint64, want string) {
		t.Helper()
		s.Monitor.Window = &authproxy.EventWindow{First: first, Last: last}
		s.Monitor.Events = nil
		for _, id := range ids {
			s.Monitor.Events = append(s.Monitor.Events, authproxy.ConsoleEvent{Sequence: id, Action: "issue"})
		}
		panel.renderMonitor(s, nil)
		var seqs []string
		for _, e := range panel.monitor.events {
			seqs = append(seqs, fmt.Sprint(e.Sequence))
		}
		q := panel.query.Load()
		if strings.Join(seqs, ",") != want || q.After != last || !q.StartedAt.Equal(s.StartedAt) {
			t.Fatal("incorrect visible history", seqs, q)
		}
	}
	send(1, 2, []uint64{1, 2}, "1,2")
	send(1, 2, nil, "1,2")
	send(2, 257, []uint64{257}, "2,257")
	send(258, 513, nil, "")
	send(259, 514, []uint64{514}, "514")
	s.StartedAt = s.StartedAt.Add(time.Hour)
	send(1, 1, []uint64{1}, "1")
}
