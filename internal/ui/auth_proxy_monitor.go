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
		p.monitor = nil
		p.d.pages.RemovePage("auth-monitor")
		p.d.pages.SwitchToPage("auth-proxy")
		p.d.app.SetFocus(p.list)
	}
	show := func(next string) {
		m.view = next
		p.renderMonitor()
		if next == proxyconsole.Events {
			m.text.ScrollToEnd()
		} else {
			m.text.ScrollToBeginning()
		}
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

func (p *authProxyPanel) renderMonitor() {
	m := p.monitor
	m.text.SetBorder(true).SetTitle(" Auth proxy · " + m.view + " ")
	if p.message != "" {
		m.text.SetText("Auth proxy unavailable · R retry\n" + p.message)
		return
	}
	if p.status.ObservedAt.IsZero() {
		m.text.SetText("Connecting to auth proxy…")
		return
	}
	report, err := proxyconsole.NewReport(p.status, m.view, m.filter, authproxy.EventLimit)
	if err != nil {
		m.text.SetText(proxyconsole.Text(err.Error()))
		return
	}
	m.text.SetText(report.String())
}
