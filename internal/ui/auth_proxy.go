package ui

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/proxyconsole"
	"github.com/rivo/tview"
)

// RunAuthProxy also works for a standalone proxy, without a worker node.
func RunAuthProxy(ctx context.Context, connect proxyconsole.Connect) error {
	app := tview.NewApplication()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := newSandboxDesktop(app, ctx, desktopBackend{}, app.Stop, nil)
	defer d.close()
	d.openAuthProxy(connect, "")
	app.SetRoot(d.pages, true).SetBeforeDrawFunc(drawTerminalSizeNotice)
	guardTerminalSize(app, d.pages)
	return runTerminal(app)
}

type authProxyPanel struct {
	d       *sandboxDesktop
	header  *tview.TextView
	list    *tview.List
	status  authproxy.ProxyStatus
	client  authproxy.ConsoleService
	refresh func()
	back    func()
	message string
	monitor *authMonitor
	query   atomic.Pointer[authproxy.StatusQuery]
}

func (d *sandboxDesktop) openAuthProxy(connect proxyconsole.Connect, preferred string) {
	ctx, cancel := context.WithCancel(d.ctx)
	panel := &authProxyPanel{
		d: d, header: tview.NewTextView().SetWrap(false).SetText("Connecting to auth proxy…"),
		list: tview.NewList().ShowSecondaryText(true),
		back: func() {
			cancel()
			d.pages.RemovePage("auth-proxy")
			d.back()
		},
	}
	panel.list.SetBorder(true).SetTitle(" Auth proxy · sessions ")
	type snapshot struct {
		client authproxy.ConsoleService
		status authproxy.ProxyStatus
	}
	// The refresh loop serializes load and apply. Keep the exact request
	// (including the filter) so a slow result cannot replace another view.
	var request *authproxy.StatusQuery
	load := func(ctx context.Context) (snapshot, error) {
		request = panel.query.Load()
		q := authproxy.StatusQuery{View: authproxy.ViewSummary}
		if request != nil {
			q = *request
		}
		client, err := connect(ctx)
		if err != nil {
			return snapshot{}, err
		}
		status, err := authproxy.ReadStatus(ctx, client, q)
		return snapshot{client, status}, err
	}
	apply := func(result snapshot, err error) {
		d.app.QueueUpdateDraw(func() {
			if ctx.Err() != nil || request != panel.query.Load() {
				return
			}
			if request != nil {
				panel.renderMonitor(result.status, err)
				return
			}
			panel.client = result.client
			panel.update(result.status, preferred, err)
			if err == nil {
				preferred = ""
			}
		})
	}
	panel.refresh, _ = startDashboardRefresh(ctx, pollInterval, load,
		func(s snapshot) { apply(s, nil) }, func(err error) { apply(snapshot{}, err) })
	panel.show()
	panel.refresh()
}

func (p *authProxyPanel) show() {
	buttons := tview.NewForm().AddButton("Proxy info", p.info).AddButton("Monitor", func() { p.openMonitor(proxyconsole.Traffic) }).AddButton("Refresh", p.refresh).AddButton("Back", p.back)
	hint := tview.NewTextView().SetText("Enter session · I info · R refresh · Esc back\nT traffic · D diagnose · E events · A alerts")
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(p.header, 2, 0, false).
		AddItem(p.list, 0, 1, true).AddItem(buttons, 3, 0, false).AddItem(hint, 2, 0, false)
	fitDesktopActions(body, buttons, hint, "I", "T", "R", "Esc")
	navigate := p.d.pageFormNavigation(p.list, buttons, p.back)
	body.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if view := monitorKey(e.Rune()); view != "" {
			p.openMonitor(view)
			return nil
		}
		switch e.Rune() {
		case 'r', 'R':
			p.refresh()
		case 'i', 'I':
			p.info()
		case 'q', 'Q':
			p.back()
		default:
			return navigate(e)
		}
		return nil
	})
	p.d.pages.AddAndSwitchToPage("auth-proxy", body, true)
	p.d.app.SetFocus(p.list)
}

func (p *authProxyPanel) update(s authproxy.ProxyStatus, preferred string, err error) {
	if index := p.list.GetCurrentItem(); index >= 0 && index < len(p.status.Sessions) {
		preferred = p.status.Sessions[index].Container
	}
	p.status = s
	if p.monitor != nil {
		defer p.renderMonitor(s, err)
	}
	p.list.Clear()
	if err != nil {
		p.message = proxyconsole.Text(err.Error())
		p.header.SetText("Auth proxy unavailable\nI for details · R retry")
		p.list.AddItem("Cannot read sessions", tview.Escape(p.message), 0, p.info)
		return
	}
	p.message = ""
	source := s.Source
	if s.Profile != "" {
		source = s.Profile
	}
	if s.Revoked {
		source = "REVOKED"
	}
	alerts := map[string]int{}
	banner := ""
	if m := s.Monitor; m != nil {
		for _, a := range m.Alerts {
			alerts[a.Container]++
		}
		if len(m.Alerts) > 0 {
			banner = fmt.Sprintf("! %d alerts · ", len(m.Alerts))
		}
	}
	p.header.SetText(fmt.Sprintf("%sOpenAI %s · Anthropic %s · %s · mTLS=%t\n%s · %s UTC",
		banner, proxyconsole.Text(s.OpenAI.Mode), proxyconsole.Text(s.Anthropic.Mode), proxyconsole.Text(source),
		s.WorkerMTLS, proxyconsole.Summary(s), s.ObservedAt.UTC().Format("15:04:05")))
	if len(s.Sessions) == 0 {
		p.list.AddItem("No unexpired sessions", "Enter for proxy details", 0, p.info)
		return
	}
	selected := 0
	for index, session := range s.Sessions {
		if session.Container == preferred {
			selected = index
		}
		line := fmt.Sprintf("%s · %s", proxyconsole.Text(session.State), proxyconsole.Text(session.Container))
		if count := alerts[session.Container]; count > 0 {
			line += fmt.Sprintf(" · !%d", count)
		}
		hint := fmt.Sprintf("%s left · %s · %d requests · %d in flight",
			proxyconsole.Remaining(session.ExpiresAt, s.ObservedAt), proxyconsole.Text(session.Provider), session.Requests, session.InFlight)
		p.list.AddItem(tview.Escape(line), tview.Escape(hint), 0, func() { p.inspect(p.client, session) })
	}
	p.list.SetCurrentItem(selected)
}

func (p *authProxyPanel) returnToList() {
	p.d.pages.RemovePage("auth-detail")
	p.d.pages.SwitchToPage("auth-proxy")
	p.d.app.SetFocus(p.list)
	p.refresh()
}

func (p *authProxyPanel) info() {
	text := p.message
	if text == "" && p.client == nil {
		text = "Connecting to auth proxy…"
	} else if text == "" {
		text = proxyconsole.Overview(p.status)
	}
	back := p.returnToList
	p.d.desktopDialog("auth-detail", " Auth proxy · details ", text, tview.NewForm().AddButton("Back", back), false, back)
}

func (p *authProxyPanel) inspect(client authproxy.ConsoleService, session authproxy.Session) {
	p.d.read("Reading worker session", func(ctx context.Context) (func(), error) {
		detail, err := client.InspectSession(ctx, session.Container)
		if err != nil {
			return nil, err
		}
		if detail.Revision != session.Revision {
			return nil, fmt.Errorf("session changed, return to the list and select it again")
		}
		return func() { p.sessionPage(client, detail) }, nil
	})
}

func (p *authProxyPanel) sessionPage(client authproxy.ConsoleService, detail authproxy.SessionDetail) {
	form := tview.NewForm()
	action := func(label, action string) {
		form.AddButton(label, func() { p.confirm(client, detail.Session, action) })
	}
	usable := !detail.WorkerMTLS || detail.MTLSBound && detail.ObservedAt.Before(detail.MTLSExpiresAt)
	if usable {
		if detail.State == authproxy.SessionPaused {
			action("Resume", authproxy.Resume)
		} else {
			action("Pause", authproxy.Pause)
			action("Disconnect", authproxy.Disconnect)
		}
	}
	action("Revoke", authproxy.Revoke)
	form.AddButton("Refresh", func() { p.inspect(client, detail.Session) })
	form.AddButton("Back", p.returnToList)
	p.d.desktopDialog("auth-detail", " Auth session · Tab for actions ", proxyconsole.Detail(detail), form, false, p.returnToList)
}

func (p *authProxyPanel) confirm(client authproxy.ConsoleService, session authproxy.Session, action string) {
	change, prompt, err := proxyconsole.Review(session, action)
	if err != nil {
		p.d.message(err.Error())
		return
	}
	p.d.confirmation(prompt, func() {
		p.d.work(func(ctx context.Context) (func(), error) {
			result, err := client.ControlSession(ctx, change)
			return func() {
				p.returnToList()
				if err != nil {
					p.d.message(err.Error())
					return
				}
				p.d.message(proxyconsole.Applied(result))
			}, nil
		})
	}, func() {})
}
