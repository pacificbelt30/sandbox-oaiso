package ui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/rivo/tview"
)

func (r *remotePanel) pair(qr bool) {
	label, kind := "Show", "manual code"
	if qr {
		label, kind = "Show QR", "QR code"
	}
	text := fmt.Sprintf("Show a private %s for %s?\n\nOnly do this on a private screen. A paired phone can send tasks to every shared VM. Esc hides the code but does not revoke it.", kind, r.profile())
	r.change(label, text, remotecontrol.Command{Action: "pair", QR: qr}, "")
}

func (r *remotePanel) showCode(res remotecontrol.Result, qr bool) {
	var matrix []string
	if qr {
		var err error
		matrix, err = remotecontrol.PairingQR(res.QR)
		if err != nil {
			r.message(err.Error())
			return
		}
	} else if res.Code == "" {
		r.message("No manual code available. Try Pair with QR.")
		return
	}
	// This page is replaced on exit and never stored in navigation history.
	// Expiry must hide the credential even when dashboard polling is stalled.
	code, until := res.Code, res.Expires
	page := tview.NewBox()
	ctx, cancel := context.WithDeadline(r.ctx, until)
	hide := func() {
		cancel()
		code, matrix = "", nil
		r.refresh("")
	}
	context.AfterFunc(ctx, func() {
		if ctx.Err() != context.DeadlineExceeded || r.ctx.Err() != nil {
			return
		}
		r.app.QueueUpdateDraw(func() {
			if _, front := r.pages.GetFrontPage(); front == page && r.ctx.Err() == nil {
				hide()
			}
		})
	})
	page.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyEscape || e.Key() == tcell.KeyEnter {
			hide()
		}
		return nil
	})
	page.SetDrawFunc(func(screen tcell.Screen, x, y, w, h int) (int, int, int, int) {
		if time.Now().Before(until) {
			drawPairing(screen, x, y, w, h, code, matrix, until)
		}
		return x, y, w, h
	})
	r.show(page)
}

func drawPairing(screen tcell.Screen, x, y, w, h int, code string, matrix []string, until time.Time) {
	center := func(row int, text string) {
		tview.Print(screen, text, x, y+row, w, tview.AlignCenter, tcell.ColorYellow)
	}
	ends := until.Local().Format("15:04:05")
	hint := "Private · Expires " + ends + " · Esc hide"
	if w < 40 {
		hint = "Ends " + ends + " · Esc hide"
	}
	center(h-1, hint)
	if len(matrix) == 0 {
		lines := (len(code) + w - 1) / w
		row := (h - 1 - lines) / 2
		center(row-1, "Manual pairing code")
		for len(code) > 0 {
			n := min(w, len(code))
			tview.Print(screen, code[:n], x, y+row, w, tview.AlignCenter, tcell.ColorWhite)
			row++
			code = code[n:]
		}
		return
	}
	width, height := utf8.RuneCountInString(matrix[0]), len(matrix)
	if w < width || h <= height {
		center(h/2-1, fmt.Sprintf("QR needs %d×%d", width, height+1))
		center(h/2, "Resize or use manual")
		return
	}
	// A text fallback for any half block would change the QR modules.
	charset := screen.CharacterSet()
	isUTF8 := strings.EqualFold(charset, "UTF-8") || strings.EqualFold(charset, "UTF8")
	if screen.Colors() < 8 || !isUTF8 {
		center(h/2-1, "QR display unavailable")
		center(h/2, "Use manual pairing")
		return
	}
	// Never wrap the image or crop its white border. Paint both colours so
	// light terminal themes cannot invert the QR.
	style := tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(tcell.ColorWhite)
	left, top := x+(w-width)/2, y+(h-height-1)/2
	for row, line := range matrix {
		col := left
		for _, cell := range line {
			screen.SetContent(col, top+row, cell, nil, style)
			col++
		}
	}
}
