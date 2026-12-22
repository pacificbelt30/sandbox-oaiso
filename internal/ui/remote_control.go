package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/instanceux"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/rivo/tview"
)

// RemoteControl carries only non-secret defaults and lazy host operations.
// Opening the dashboard must not connect to or start a controller.
type RemoteControl struct {
	Profile  string
	Defaults remotecontrol.Config
	Start    func(context.Context, remotecontrol.Config) error
	Request  func(context.Context, remotecontrol.Command) (remotecontrol.Result, error)
}

type remotePanel struct {
	*sandboxDesktop
	host     RemoteControl
	model    *instanceux.Model
	status   remotecontrol.Result
	inactive bool
}

func (d *sandboxDesktop) remoteControl(host RemoteControl, model *instanceux.Model) {
	if host.Start == nil || host.Request == nil {
		d.message("Remote Control is available through oaiso ui.")
		return
	}
	r := &remotePanel{sandboxDesktop: d, host: host, model: model}
	r.refresh("")
}

func (r *remotePanel) profile() string {
	if r.host.Profile == "" {
		return "default"
	}
	return r.host.Profile
}

func (r *remotePanel) show(page tview.Primitive) {
	r.pages.AddAndSwitchToPage("remote", page, true)
	r.app.SetFocus(page)
}

// A failed or cancelled refresh leaves no session to bind a confirmation to.
func (r *remotePanel) hasSession() bool {
	return !r.inactive && r.status.Status != "" && !r.status.Expires.IsZero()
}

// All sizes keep the primary labels, shortcuts and escape path. Hints use
// otherwise spare lines, so resizing never moves the selection to another VM.
func (r *remotePanel) menu(title, summary, compact string, list *tview.List, back func()) {
	list.SetBorder(true).SetTitle(" " + title + " ")
	list.SetDoneFunc(back)
	list.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyRune && unicode.IsUpper(e.Rune()) {
			return tcell.NewEventKey(tcell.KeyRune, unicode.ToLower(e.Rune()), e.Modifiers())
		}
		return e
	})
	header := tview.NewTextView().SetWrap(false)
	footer := tview.NewTextView().SetWrap(false)
	shortHint := "↑↓ Enter select Esc back"
	if title == "Remote Control" && r.hasSession() {
		shortHint = "↑↓ Enter Esc back X stop"
	}
	minWidth := 54
	for line := range strings.SplitSeq(summary, "\n") {
		minWidth = max(minWidth, tview.TaggedStringWidth(tview.Escape(line)))
	}
	body := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(header, 1, 0, false).AddItem(list, 0, 1, true).AddItem(footer, 1, 0, false)
	body.SetDrawFunc(func(_ tcell.Screen, x, y, w, h int) (int, int, int, int) {
		text, hint := summary, "↑↓ choose · Enter select · Esc back"
		if w < minWidth || h < 14 {
			text, hint = compact, shortHint
			if h < 12 && strings.Count(text, "\n") > 1 {
				// Keep the device list shortcut in view on a ten-line terminal.
				text = text[:strings.LastIndexByte(text, '\n')]
			}
			rows := strings.Split(text, "\n")
			for i, row := range rows {
				rows[i] = truncate(row, max(w, 3))
			}
			text = strings.Join(rows, "\n")
		}
		lines := 1 + strings.Count(text, "\n")
		header.SetText(text)
		footer.SetText(hint)
		body.ResizeItem(header, lines, 0)
		list.ShowSecondaryText(w >= 54 && h-lines-3 >= 2*min(8, list.GetItemCount()))
		return x, y, w, h
	})
	r.show(body)
}

func (r *remotePanel) refresh(note string) {
	// A cancelled read must not restore a previous share, confirmation or QR.
	r.status, r.inactive = remotecontrol.Result{}, false
	r.home(note)
	r.read("Checking Remote Control…", func(ctx context.Context) (func(), error) {
		res, err := r.host.Request(ctx, remotecontrol.Command{Action: "status", Profile: r.host.Profile})
		inactive := errors.Is(err, remotecontrol.ErrInactive)
		if err != nil && !inactive {
			return nil, err
		}
		return func() {
			r.status, r.inactive = res, inactive
			r.home(note)
		}, nil
	})
}

func (r *remotePanel) home(note string) {
	list := tview.NewList()
	status := r.status
	summary, compact := "Status unavailable · "+r.profile(), "Status unavailable"
	if r.inactive {
		summary = "Stopped · " + r.profile() + " · Experimental\nStart when needed. Requires a ChatGPT OAuth proxy."
		compact = "Stopped · " + r.profile()
		if status.CleanupPending {
			summary = "Host unavailable · " + r.profile() + "\nRefresh if starting. Clean up after an interrupted session."
			compact = "Check session cleanup"
			list.AddItem("Clean up…", "Retry cleanup without starting a session", 'x', func() {
				text := fmt.Sprintf("Retry cleanup for %s?\n\nRemove a verified leftover controller and its temporary files. A live session will block cleanup. Pairings and VM bindings are kept.", r.profile())
				r.change("Clean", text, remotecontrol.Command{Action: "cleanup"}, "Cleanup complete")
			})
		}
		list.AddItem("Start…", "Review the background session before connecting", 's', r.start).
			AddItem("Start options", "Change lifetime, model or trusted local image", 'e', r.options)
	} else if r.hasSession() {
		ends := status.Expires.Local().Format("15:04")
		compact = fmt.Sprintf("%s · %d shared\nEnds %s", status.Status, len(status.Workers), ends)
		summary = fmt.Sprintf("%s · %s · %s (%s) · Ends %s\nShared VMs · %d", status.Status, r.profile(), status.Runtime, status.Mode, ends, len(status.Workers))
		if status.Pairing != "" {
			summary += " · Pairing " + status.Pairing
			compact += " · " + status.Pairing
		}
		if n := len(status.PendingRevocations); n > 0 {
			summary += fmt.Sprintf(" · Pending removals · %d", n)
			compact = fmt.Sprintf("%s\nRetry unpair · %d", status.Status, n)
			list.AddItem("Retry unpair", "Locally blocked devices awaiting confirmation", 'b', r.blocked)
		}
		list.AddItem("Pair with QR…", "Show a private QR code for your phone", 'p', func() { r.pair(true) }).
			AddItem("Manual code…", "Show a private code to type on your phone", 'm', func() { r.pair(false) }).
			AddItem("Share a VM…", "Choose one running VM for all paired devices", 'a', r.share).
			AddItem("Shared VMs", "Review conversations and stop sharing a VM", 'v', r.shares).
			AddItem("Devices", "List paired devices and unpair one", 'd', r.devices).
			AddItem("Session details", "Profile, session end, pairing and VM status", 'i', r.details)
	}
	if note != "" {
		summary += "\n" + note
		compact += "\n" + note
	}
	list.AddItem("Refresh", "Check the current status for this profile", 'r', func() { r.refresh("") })
	if r.hasSession() {
		list.AddItem("Stop…", "Disconnect this profile and keep pairings", 'x', r.stop)
	}
	r.menu("Remote Control", summary, compact, list, r.back)
}

func remoteLifetime(d time.Duration) string {
	if d%time.Minute != 0 {
		return d.String()
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return strings.TrimSuffix(d.String(), "0s")
}

func (r *remotePanel) start() {
	cfg := r.host.Defaults
	if err := cfg.Validate(); err != nil {
		r.message(err.Error() + "\nCheck Start options (E).")
		return
	}
	review := fmt.Sprintf("Start Remote Control for %s?\n\nAll paired devices regain access to previously shared VMs still on the same boot. Closing the TUI keeps the session running. Use Stop to disconnect.\n\nLifetime  %s\nModel     %s\nImage     %s\n\nUse only a trusted local image with Codex CLI %s.", r.profile(), remoteLifetime(cfg.TTL), cfg.Model, cfg.Image, remotecontrol.CodexVersion)
	r.confirmButton("Start", review, func() {
		r.startWork("Starting Remote Control…", 10*time.Minute, false, func(ctx context.Context) (func(), error) {
			if err := r.host.Start(ctx, cfg); err != nil {
				return nil, err
			}
			return func() { r.refresh("Session started") }, nil
		})
	}, func() {})
}

func (r *remotePanel) options() {
	cfg := r.host.Defaults
	form := tview.NewForm().SetItemPadding(0)
	// At 25+ columns tview inserts a blank line above the buttons. Leave
	// five rows inside the border even on a ten-row terminal.
	form.SetBorder(true).SetBorderPadding(1, 0, 1, 1).SetTitle(" Start options ")
	// Typing a shorter lifetime must replace the default. Go duration syntax
	// would otherwise silently interpret e.g. "2h8h" as a ten-hour session.
	field := func(label, current string) *tview.InputField {
		input := tview.NewInputField().SetLabel(label).SetPlaceholder(current)
		input.SetPlaceholderStyle(tcell.StyleDefault.Background(tview.Styles.ContrastBackgroundColor).Foreground(tcell.ColorWhite).Italic(true))
		form.AddFormItem(input)
		return input
	}
	ttl := field("TTL", remoteLifetime(cfg.TTL))
	model := field("Model", cfg.Model)
	image := field("Image", cfg.Image)
	back := func() { r.home("") }
	form.AddButton("Cancel", back).AddButton("Apply", func() {
		cfg = r.host.Defaults
		if value := strings.TrimSpace(ttl.GetText()); value != "" {
			cfg.TTL, _ = time.ParseDuration(value)
		}
		if value := strings.TrimSpace(model.GetText()); value != "" {
			cfg.Model = value
		}
		if value := strings.TrimSpace(image.GetText()); value != "" {
			cfg.Image = value
		}
		if err := cfg.Validate(); err != nil {
			r.message(err.Error())
			return
		}
		r.host.Defaults = cfg
		r.home("Options applied")
	}).SetCancelFunc(back)
	hint := tview.NewTextView().SetWrap(false).SetText("TTL 1m–24h · Tab next\nEsc back · Blank = keep")
	r.show(tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 0, 1, true).AddItem(hint, 2, 0, false))
}

func (r *remotePanel) stop() {
	text := fmt.Sprintf("Stop Remote Control for %s?\n\nDisconnect all devices. Paired devices and VM bindings are saved. VMs and the proxy keep running.", r.profile())
	r.change("Stop", text, remotecontrol.Command{Action: "stop"}, "Session stopped")
}

func (r *remotePanel) change(label, text string, cmd remotecontrol.Command, note string) {
	cmd.Profile, cmd.IfSessionEnds = r.host.Profile, r.status.Expires
	r.confirmButton(label, text, func() {
		r.work(func(ctx context.Context) (func(), error) {
			res, err := r.host.Request(ctx, cmd)
			if err != nil {
				// Revocation can block a device locally before the service
				// confirms it. Refresh after dismissal, without replaying a write.
				return func() {
					check := func() { r.refresh("") }
					r.desktopDialog("remote", " Remote Control ", err.Error(), tview.NewForm().AddButton("Refresh", check), true, check)
				}, nil
			}
			if cmd.Action == "pair" {
				return func() { r.showCode(res, cmd.QR) }, nil
			}
			return func() { r.refresh(note) }, nil
		})
	}, func() {})
}

func (r *remotePanel) details() {
	s := r.status
	text := fmt.Sprintf("Profile  %s\nStatus   %s\nHost     %s (%s)\nEnds     %s\n", r.profile(), s.Status, s.Runtime, s.Mode, s.Expires.Local().Format(time.RFC1123))
	if s.Pairing != "" {
		text += "Pairing  " + s.Pairing + "\n"
	}
	for _, id := range s.PendingRevocations {
		text += "\nBlocked locally · retry unpair for " + id
	}
	text += fmt.Sprintf("\n\nShared VMs (%d)", len(s.Workers))
	for _, vm := range s.Workers {
		text += "\n" + sharedVMLabel(vm) + "\n" + vm.Thread
	}
	back := func() { r.home("") }
	r.desktopDialog("remote", " Session details ", text, tview.NewForm().AddButton("Back", back), false, back)
}
