package ui

import (
	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/proxyconsole"
	"github.com/rivo/tview"
)

// The monitor shares the panel's refresh loop and never holds a client or
// action revision. A worker filter stays pinned even if the selection moves.
type authMonitor struct {
	text                   *tview.TextView
	view, selected, filter string
	events                 []authproxy.ConsoleEvent
	scroll                 bool
}

func monitorKey(key rune) string {
	switch key {
	case 't', 'T':
		return proxyconsole.Traffic
	case 'd', 'D':
		return proxyconsole.Diagnose
	case 'e', 'E':
		return proxyconsole.Events
	case 'a', 'A':
		return proxyconsole.Alerts
	}
	return ""
}

func (p *authProxyPanel) openMonitor(view string) {
	m := &authMonitor{text: tview.NewTextView().SetDynamicColors(false).SetScrollable(true)}
	p.monitor = m
	if i := p.list.GetCurrentItem(); i >= 0 && i < len(p.status.Sessions) {
		m.selected = p.status.Sessions[i].Container
	}
	back := func() {
		p.query.Store(nil)
		p.monitor = nil
		p.d.pages.RemovePage("auth-monitor")
		p.d.pages.SwitchToPage("auth-proxy")
		p.d.app.SetFocus(p.list)
		p.refresh()
	}
	show := func(next string) {
		m.view = next
		m.events = nil
		m.scroll = next == proxyconsole.Events
		q := &authproxy.StatusQuery{View: next, Worker: m.filter}
		if m.scroll {
			q.Limit = authproxy.EventLimit
		}
		p.query.Store(q)
		m.text.SetBorder(true).SetTitle(" Auth proxy · " + m.view + " ")
		title := (proxyconsole.Report{View: next, Worker: m.filter}).Title()
		m.text.SetText(title + " · loading…").ScrollToBeginning()
		p.refresh()
	}
	form := tview.NewForm()
	for _, item := range []struct{ label, view string }{
		{"Traffic", proxyconsole.Traffic}, {"Diagnose", proxyconsole.Diagnose}, {"Events", proxyconsole.Events}, {"Alerts", proxyconsole.Alerts},
	} {
		form.AddButton(item.label, func() { show(item.view) })
	}
	form.AddButton("Back", back)
	hint := tview.NewTextView().SetText("T traffic · D diagnose · E events · A alerts\nW selected / all · R refresh · PgUp/PgDn scroll · Esc back")
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(m.text, 0, 1, true).AddItem(form, 3, 0, false).AddItem(hint, 2, 0, false)
	fitDesktopActions(body, form, hint, "T", "D", "E", "A", "Esc")
	navigate := p.d.pageFormNavigation(m.text, form, back)
	body.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if next := monitorKey(e.Rune()); next != "" {
			show(next)
			return nil
		}
		switch e.Rune() {
		case 'r', 'R':
			p.refresh()
		case 'w', 'W':
			if m.filter == "" {
				m.filter = m.selected
			} else {
				m.filter = ""
			}
			show(m.view)
		case 'q', 'Q':
			back()
		default:
			if !m.text.HasFocus() && (e.Key() == tcell.KeyPgUp || e.Key() == tcell.KeyPgDn) {
				m.text.InputHandler()(e, nil)
				return nil
			}
			return navigate(e)
		}
		return nil
	})
	show(view)
	p.d.pages.AddAndSwitchToPage("auth-monitor", body, true)
	p.d.app.SetFocus(m.text)
}

func (p *authProxyPanel) renderMonitor(s authproxy.ProxyStatus, err error) {
	m := p.monitor
	if err != nil {
		m.text.SetText("Auth proxy unavailable · R retry\n" + proxyconsole.Text(err.Error()))
		return
	}
	report, err := proxyconsole.NewReport(s, m.view, m.filter, authproxy.EventLimit)
	if err != nil {
		m.text.SetText(proxyconsole.Text(err.Error()))
		return
	}
	// Keep a bounded rolling view even when the server only sends new
	// events. The ring advances for other workers too, including when no
	// events match this filter. A new process starts an independent history.
	if w := s.Monitor.Window; m.view == proxyconsole.Events && w != nil {
		next := *p.query.Load()
		if !next.StartedAt.Equal(s.StartedAt) {
			m.events = nil
		}
		for len(m.events) > 0 && m.events[0].Sequence < w.First {
			m.events = m.events[1:]
		}
		m.events = append(m.events, report.Events...)
		report.Events = m.events
		next.StartedAt, next.After = s.StartedAt, w.Last
		p.query.Store(&next)
	}
	m.text.SetText(report.String())
	if m.scroll {
		m.text.ScrollToEnd()
		m.scroll = false
	}
}
