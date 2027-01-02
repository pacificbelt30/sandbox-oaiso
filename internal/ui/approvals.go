package ui

import (
	"context"
	"fmt"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/approvalview"
	"github.com/pacificbelt30/codex-dock/pkg/cxd/approval"
	"github.com/rivo/tview"
)

// The dashboard, task board and standalone console share this view. Keep a
// reviewed request pinned by both IDs even when the live queue changes.
type approvalPage struct {
	app            *tview.Application
	pages          *tview.Pages
	table          *tview.Table
	detail, status *tview.TextView
	connect        approval.Connect
	worker         string
	back           func()
	ctx            context.Context
	cancel         context.CancelFunc
	busy           bool
	list           []approval.Summary
	reviewed       approval.Summary
	notice         string
}

func RunApprovals(ctx context.Context, connect approval.Connect, worker string) error {
	app := tview.NewApplication()
	p := newApprovalPage(app, connect, worker, app.Stop)
	app.SetRoot(p.pages, true).SetFocus(p.table)
	p.start(ctx)
	defer p.cancel()
	return runTerminal(app)
}

func newApprovalPage(app *tview.Application, connect approval.Connect, worker string, back func()) *approvalPage {
	p := &approvalPage{app: app, connect: connect, worker: worker, back: back, pages: tview.NewPages(),
		table:  tview.NewTable().SetSelectable(true, false).SetFixed(1, 0),
		detail: tview.NewTextView().SetScrollable(true).SetDynamicColors(false).SetWrap(true).SetWordWrap(false),
		status: tview.NewTextView().SetDynamicColors(false).SetText("Loading approvals…")}
	p.table.SetBorder(true).SetTitle(" Pending background approvals ")
	p.detail.SetBorder(true).SetTitle(" Review · untrusted worker data ")
	list := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(p.table, 0, 1, true).AddItem(p.status, 3, 0, false).
		AddItem(tview.NewTextView().SetText("Enter review   R refresh   Q/Esc back   ·   Refreshes every 2s"), 1, 0, false)
	detail := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(p.detail, 0, 1, true).
		AddItem(tview.NewTextView().SetText("↑↓/PgUp/PgDn scroll   A approve…   D deny…   Esc back"), 2, 0, false)
	p.pages.AddPage("list", list, true, true).AddPage("detail", detail, true, false)
	p.table.SetInputCapture(p.listKey)
	p.detail.SetInputCapture(p.detailKey)
	return p
}

func (p *approvalPage) start(parent context.Context) {
	p.ctx, p.cancel = context.WithCancel(parent)
	p.refresh()
	go func() {
		tick := time.NewTicker(pollInterval)
		defer tick.Stop()
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-tick.C:
				p.app.QueueUpdateDraw(p.refresh)
			}
		}
	}()
}

func (p *approvalPage) selected() (approval.Summary, bool) {
	row, _ := p.table.GetSelection()
	if row < 1 || row > len(p.list) {
		return approval.Summary{}, false
	}
	return p.list[row-1], true
}

func (p *approvalPage) listKey(e *tcell.EventKey) *tcell.EventKey {
	switch {
	case e.Key() == tcell.KeyEscape || e.Rune() == 'q' || e.Rune() == 'Q':
		if p.cancel != nil {
			p.cancel()
		}
		p.back()
	case e.Rune() == 'r' || e.Rune() == 'R':
		p.refresh()
	case e.Key() == tcell.KeyEnter:
		if item, ok := p.selected(); ok && !p.busy {
			p.inspect(item)
		}
	default:
		return e
	}
	return nil
}

func (p *approvalPage) detailKey(e *tcell.EventKey) *tcell.EventKey {
	if p.busy {
		return nil
	}
	if e.Key() == tcell.KeyEscape || e.Rune() == 'q' || e.Rune() == 'Q' {
		p.home("")
		return nil
	}
	switch e.Rune() {
	case 'a', 'A':
		p.confirm(approval.Approve)
	case 'd', 'D':
		p.confirm(approval.Deny)
	default:
		return e
	}
	return nil
}

func (p *approvalPage) home(notice string) {
	p.reviewed = approval.Summary{}
	p.detail.Clear()
	p.notice = notice
	p.pages.SwitchToPage("list")
	p.app.SetFocus(p.table)
	p.status.SetText(notice)
	p.refresh()
}

// All view changes happen on the tview loop. Network operations, including
// credential resolution, never block keyboard input or pane redraws.
func (p *approvalPage) call(op func(context.Context, approval.Service) (func(), error)) {
	if p.busy || p.ctx.Err() != nil {
		return
	}
	p.busy = true
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, 12*time.Second)
		defer cancel()
		svc, err := p.connect(ctx)
		var next func()
		if err == nil {
			next, err = op(ctx, svc)
		}
		if p.ctx.Err() != nil {
			return
		}
		p.app.QueueUpdateDraw(func() {
			p.busy = false
			if p.ctx.Err() != nil {
				return
			}
			if err != nil {
				p.render(nil)
				p.status.SetText(approvalview.Text(err.Error()))
				return
			}
			next()
		})
	}()
}

func (p *approvalPage) refresh() {
	if page, _ := p.pages.GetFrontPage(); page != "list" {
		return
	}
	p.call(func(ctx context.Context, svc approval.Service) (func(), error) {
		list, err := svc.ListApprovals(ctx, p.worker)
		return func() { p.render(list) }, err
	})
}

func (p *approvalPage) render(list []approval.Summary) {
	selected, _ := p.selected()
	p.list = list
	p.table.Clear()
	for i, h := range []string{"Worker", "Action", "Agent", "Until UTC", "Request"} {
		p.table.SetCell(0, i, tview.NewTableCell(h).SetSelectable(false).SetTextColor(tcell.ColorYellow))
	}
	row := 1
	for i, item := range list {
		for col, text := range []string{item.Worker, item.Kind, item.Agent, item.ExpiresAt.UTC().Format("15:04:05"), item.ID} {
			p.table.SetCell(i+1, col, tview.NewTableCell(tview.Escape(approvalview.Text(text))).SetMaxWidth([]int{24, 12, 7, 9, 32}[col]))
		}
		if item.ID == selected.ID {
			row = i + 1
		}
	}
	status := "No pending approvals."
	if len(list) > 0 {
		p.table.Select(row, 0)
		status = fmt.Sprintf("%d pending · Enter to inspect the full action.", len(list))
	}
	if p.worker != "" {
		status += " Worker " + approvalview.Text(p.worker)
	}
	if p.notice != "" {
		status = p.notice + "\n" + status
	}
	p.status.SetText(status)
}

func (p *approvalPage) inspect(item approval.Summary) {
	p.status.SetText("Loading the requested action…")
	p.call(func(ctx context.Context, svc approval.Service) (func(), error) {
		req, err := svc.GetApproval(ctx, item.ID)
		if err == nil && (req.ID != item.ID || req.WorkerID != item.WorkerID) {
			err = approval.ErrStale
		}
		return func() {
			p.reviewed = req.Summary
			p.detail.SetText(approvalview.Detail(req)).ScrollToBeginning()
			p.pages.SwitchToPage("detail")
			p.app.SetFocus(p.detail)
		}, err
	})
}

func (p *approvalPage) confirm(action string) {
	item := p.reviewed
	d := approval.Decision{ID: item.ID, WorkerID: item.WorkerID, Choice: action}
	if !d.Valid() || !time.Now().Before(item.ExpiresAt) {
		p.home(approval.ErrStale.Error())
		return
	}
	verb := "Deny"
	if action == approval.Approve {
		verb = "Approve"
	}
	text := fmt.Sprintf("%s %s on %s?\n%s", verb, approvalview.Text(item.Kind), approvalview.Text(item.Worker), item.ID)
	if item.Kind == "permissions" && action == approval.Approve {
		text += "\nApplies to the rest of this turn."
	}
	modal := tview.NewModal().SetText(tview.Escape(text)).
		AddButtons([]string{"Cancel", verb}).SetDoneFunc(func(index int, _ string) {
		p.pages.RemovePage("confirm")
		if index != 1 {
			p.pages.SwitchToPage("detail")
			p.app.SetFocus(p.detail)
			return
		}
		p.detail.Clear()
		p.reviewed = approval.Summary{}
		p.notice = ""
		p.render(nil)
		p.status.SetText("Sending decision…")
		p.pages.SwitchToPage("list")
		p.app.SetFocus(p.table)
		p.call(func(ctx context.Context, svc approval.Service) (func(), error) {
			_, err := svc.DecideApproval(ctx, d)
			// A failed or uncertain decision must stay visible across automatic
			// refreshes. Never retry or transfer it to the new selection.
			return func() {
				if err != nil {
					p.home(approvalview.Text(err.Error()))
					return
				}
				p.home(fmt.Sprintf("Recorded %s for %s.", action, item.ID))
			}, nil
		})
	})
	p.pages.AddAndSwitchToPage("confirm", modal, true)
	p.app.SetFocus(modal)
}
