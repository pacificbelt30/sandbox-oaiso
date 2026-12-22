package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/pacificbelt30/codex-dock/internal/instanceux"
	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/rivo/tview"
)

type remoteScreen struct {
	t      *testing.T
	d      *sandboxDesktop
	screen tcell.SimulationScreen
	model  *instanceux.Model
	back   *bool
}

func newRemoteScreen(t *testing.T) *remoteScreen {
	t.Helper()
	d, app, back := testDesktop(t)
	screen := tcell.NewSimulationScreen("UTF-8")
	app.SetScreen(screen)
	screen.SetSize(80, 24)
	guardTerminalSize(app, d.pages)
	app.SetBeforeDrawFunc(drawTerminalSizeNotice)
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	t.Cleanup(func() {
		app.Stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Remote Control event loop did not stop")
		}
	})
	return &remoteScreen{t, d, screen, instanceux.NewModel(), back}
}

func (s *remoteScreen) update(fn func()) {
	s.t.Helper()
	s.d.app.QueueUpdateDraw(fn)
	end := time.Now().Add(5 * time.Second)
	for {
		idle := false
		s.d.app.QueueUpdate(func() { idle = !s.d.busy })
		if idle {
			return
		}
		if time.Now().After(end) {
			s.t.Fatal("Remote Control operation timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func (s *remoteScreen) keys(keys string) {
	s.t.Helper()
	for _, ch := range keys {
		s.update(func() {
			key := tcell.KeyRune
			if ch < 32 {
				key = tcell.Key(ch)
			}
			event := tcell.NewEventKey(key, ch, 0)
			if event = s.d.app.GetInputCapture()(event); event != nil {
				s.d.pages.InputHandler()(event, func(p tview.Primitive) { s.d.app.SetFocus(p) })
			}
		})
	}
}

func (s *remoteScreen) resize(width, height int) {
	s.t.Helper()
	s.update(func() { s.screen.SetSize(width, height) })
}

func (s *remoteScreen) text() string {
	var lines strings.Builder
	s.d.app.QueueUpdate(func() {
		cells, w, _ := s.screen.GetContents()
		for i, cell := range cells {
			lines.Write(cell.Bytes)
			if (i+1)%w == 0 {
				lines.WriteByte('\n')
			}
		}
	})
	return lines.String()
}

func (s *remoteScreen) want(values ...string) {
	s.t.Helper()
	text := s.text()
	for _, v := range values {
		if !strings.Contains(text, v) {
			s.t.Fatalf("missing %q on screen\n%s", v, text)
		}
	}
}

func activeRemoteHost() RemoteControl {
	return RemoteControl{
		Profile:  "work",
		Defaults: remotecontrol.Config{Image: "local:fixture", Model: "model-a", TTL: 8 * time.Hour},
		Start:    func(context.Context, remotecontrol.Config) error { return fmt.Errorf("unexpected start") },
	}
}

func TestRemoteControlVisibleInActions(t *testing.T) {
	s := newRemoteScreen(t)
	for _, worker := range []*sandbox.Worker{nil, {ID: "id", Name: "vm", Status: "running"}, {ID: "id", Name: "vm", Status: "stopped"}} {
		menu := dashboardActionMenu(worker, true, func() string { return "id" }, func(*tcell.EventKey) {}, func() {}, func() {})
		s.update(func() {
			s.d.pages.AddAndSwitchToPage("actions", dashboardMenuPage(menu), true)
			s.d.app.SetFocus(menu)
		})
		for _, size := range [][2]int{{80, 24}, {40, 18}, {24, 10}, {80, 24}} {
			s.resize(size[0], size[1])
			s.want("Actions", "New sandbox", "Remote Control", "(y)", "Esc back")
			if size[0] == 80 {
				s.want("Y · connect a phone and share selected VMs")
			} else if strings.Contains(s.text(), "Y · connect") {
				t.Fatal("showed a clipped action hint")
			}
		}
	}
}

func TestRemoteControlOptIn(t *testing.T) {
	s := newRemoteScreen(t)
	var calls []string
	var started remotecontrol.Config
	active := false
	end := time.Now().Add(time.Hour)
	host := activeRemoteHost()
	host.Start = func(_ context.Context, cfg remotecontrol.Config) error {
		calls = append(calls, "start")
		started, active = cfg, true
		return nil
	}
	host.Request = func(_ context.Context, c remotecontrol.Command) (remotecontrol.Result, error) {
		calls = append(calls, c.Action)
		if c.Profile != "work" {
			t.Error("wrong profile")
		}
		if c.Action == "stop" {
			if !c.IfSessionEnds.Equal(end) {
				t.Error("stopping unreviewed session")
			}
			active = false
			return remotecontrol.Result{Status: "stopped"}, nil
		}
		if !active {
			return remotecontrol.Result{}, remotecontrol.ErrInactive
		}
		return remotecontrol.Result{Status: "connected", Runtime: "runc", Mode: "background", Expires: end}, nil
	}
	menu := dashboardActionMenu(nil, false, func() string { return "" }, func(e *tcell.EventKey) {
		if e.Rune() == 'y' {
			s.d.remoteControl(host, s.model)
		}
	}, func() { t.Error("required VM") }, func() {})
	s.update(func() { s.d.pages.AddAndSwitchToPage("menu", menu, true); s.d.app.SetFocus(menu) })
	if len(calls) != 0 {
		t.Fatal("opening Actions contacted the controller")
	}
	s.keys("Y")
	s.want("Stopped", "Start…", "work", "Start options")
	s.keys("s\x1bR")
	s.keys("s\r")
	s.want("Stopped")
	s.keys("e")
	for _, dims := range [][2]int{{24, 10}, {25, 10}, {80, 10}, {32, 12}, {40, 16}, {80, 24}, {120, 30}} {
		s.resize(dims[0], dims[1])
		s.want("TTL", "8h", "Model", "Image", "Cancel", "Apply")
	}
	s.keys("25h\t\t\t\t\r")
	s.want("1m through 24h")
	s.keys("\x1b\x1be")
	s.keys("2h\t\t\t\t\r")
	s.want("Options applied")
	if !slices.Equal(calls, []string{"status", "status"}) {
		t.Fatalf("implicit mutation %v", calls)
	}
	s.keys("S")
	s.want("Start Remote Control", "work", "2h", "model-a", "local:fixture", "Cancel", "Start")
	s.keys("\t")
	s.resize(22, 9)
	s.keys("\r")
	s.want("Resize")
	if active {
		t.Fatal("accepted invisible confirmation")
	}
	s.resize(24, 10)
	s.want("Cancel", "Start", "PgUp/Dn", "Tab", "Esc back")
	s.keys("\r")
	s.want("connected", "Devices", "X stop")
	if !active || started.TTL != 2*time.Hour || started.Image != "local:fixture" || started.Model != "model-a" {
		t.Fatal("wrong start settings")
	}
	s.keys("x\x1b\x1b")
	if !*s.back || !active {
		t.Fatal("leaving the panel stopped the host")
	}
	s.update(func() { s.d.remoteControl(host, s.model) })
	s.keys("X\t\r")
	s.want("Stopped")
	if active || !slices.Equal(calls, []string{"status", "status", "start", "status", "status", "stop", "status"}) {
		t.Fatalf("wrong session lifecycle %v", calls)
	}
}

func TestRemoteControlLifetime(t *testing.T) {
	for _, want := range []string{"8h", "10m", "1h30m", "1m15s", "3h0m2s"} {
		d, err := time.ParseDuration(want)
		if err != nil || remoteLifetime(d) != want {
			t.Fatalf("incorrect lifetime display for %s", want)
		}
	}
}

func TestRemoteControlVMAndDeviceReview(t *testing.T) {
	s := newRemoteScreen(t)
	host := activeRemoteHost()
	guest := sandbox.Worker{Name: "green", ID: "selected", Status: "running", AgentPolicy: "interactive", Image: "work:1"}
	s.model.Replace([]sandbox.Worker{
		{Name: "stopped", ID: "old", Status: "stopped", AgentPolicy: "interactive"},
		{Name: "private", ID: "hidden", Status: "running", AgentPolicy: "private"},
		{Name: "blue", ID: "other", Status: "running", AgentPolicy: "interactive"}, guest,
	})
	s.model.SelectedID = guest.ID
	s.d.backend.RemoteBoot = func(_ context.Context, w sandbox.Worker) (string, error) {
		if w.ID != guest.ID {
			return "", fmt.Errorf("wrong VM")
		}
		return "boot-id", nil
	}
	status := remotecontrol.Result{Status: "connected", Expires: time.Now().Add(time.Hour), Runtime: "runc", Mode: "background"}
	var changes []remotecontrol.Command
	host.Request = func(_ context.Context, c remotecontrol.Command) (remotecontrol.Result, error) {
		if c.Profile != "work" {
			t.Error("wrong profile")
		}
		if c.Action == "status" {
			return status, nil
		}
		if !c.IfSessionEnds.Equal(status.Expires) {
			t.Error("review not bound to session")
		}
		if c.Action == "devices" {
			return remotecontrol.Result{Devices: []remotecontrol.Device{{ID: "phone-1", Name: "[red]phone\x1b[31m\n"}}}, nil
		}
		changes = append(changes, c)
		switch c.Action {
		case "add":
			status.Workers = []remotecontrol.SharedVM{{Name: c.Name, Thread: "convo-a", Ready: true}, {Name: "old", Thread: "convo-b"}}
		case "remove":
			status.Workers = status.Workers[1:]
		case "revoke":
			if len(status.PendingRevocations) == 0 {
				status.PendingRevocations = []string{c.Name}
				return remotecontrol.Result{}, fmt.Errorf("device blocked on this host, retry revoke")
			}
			status.PendingRevocations = nil
		default:
			t.Errorf("unexpected %s", c.Action)
		}
		return remotecontrol.Result{}, nil
	}
	s.update(func() { s.d.remoteControl(host, s.model) })
	s.keys("A")
	s.want("green", "blue")
	if strings.Contains(s.text(), "stopped") || strings.Contains(s.text(), "private") {
		t.Fatal("offered unavailable VM")
	}
	s.keys("\r")
	s.want("Share green", "ALL paired", "Cancel", "Share", "selected")
	s.keys("\r\r")
	if len(changes) > 0 {
		t.Fatal("Enter repeated shared VM without review")
	}
	s.update(func() { s.model.Replace(nil) })
	s.keys("\t\r")
	if len(changes) != 1 || changes[0].Name != "green" || changes[0].WorkerID != "selected" || changes[0].Boot != "boot-id" {
		t.Fatal("share target changed during review")
	}
	s.want("Shared green")
	s.keys("V")
	s.want("ready · green", "paused · old")
	s.keys("\r")
	s.want("Unshare", "convo-a")
	s.keys("\t\r")
	if len(changes) != 2 || changes[1].Action != "remove" || changes[1].Thread != "convo-a" {
		t.Fatal("removed an unreviewed VM")
	}
	s.keys("D")
	s.want("[red]phone\\x1b[31m\\n", "phone-1")
	s.keys("\r")
	s.want("Unpair", "phone-1", "[red]phone\\x1b[31m\\n")
	s.keys("\x1b\r\t\r")
	if len(changes) != 3 || changes[2].Name != "phone-1" || changes[2].Action != "revoke" {
		t.Fatal("unpaired the wrong device")
	}
	s.want("device blocked on this host", "Refresh")
	s.keys("\r")
	s.want("Retry unpair")
	s.keys("b\r")
	s.want("phone-1")
	s.keys("\t\r")
	if len(changes) != 4 || changes[3].Name != "phone-1" || changes[3].Action != "revoke" {
		t.Fatal("unable to retry a blocked device")
	}
	s.want("Device unpaired")
}

func TestRemoteControlFailedRefreshDiscardsSession(t *testing.T) {
	s := newRemoteScreen(t)
	host := activeRemoteHost()
	reads := 0
	host.Request = func(_ context.Context, cmd remotecontrol.Command) (remotecontrol.Result, error) {
		if cmd.Action != "status" {
			t.Errorf("sent %s without a reviewed session", cmd.Action)
		}
		reads++
		switch reads {
		case 2:
			return remotecontrol.Result{}, fmt.Errorf("connection lost")
		case 3:
			return remotecontrol.Result{Status: "connected"}, nil
		default:
			return remotecontrol.Result{Status: "connected", Expires: time.Now().Add(time.Hour)}, nil
		}
	}
	s.update(func() { s.d.remoteControl(host, s.model) })
	s.want("connected", "Stop…")
	s.keys("r")
	s.want("connection lost")
	s.keys("\x1b")
	s.resize(24, 10)
	for range 2 {
		s.keys("SXPMADVB")
		s.want("Status unavailable", "Refresh")
		if strings.Contains(s.text(), "X stop") || strings.Contains(s.text(), "Stop…") {
			t.Fatal("offered an unbound stop after a failed read")
		}
		s.keys("r")
	}
	s.want("connected", "X stop")
}

func TestRemoteControlCleanupWithoutRestart(t *testing.T) {
	s := newRemoteScreen(t)
	host := activeRemoteHost()
	pending := true
	var calls []string
	host.Request = func(_ context.Context, c remotecontrol.Command) (remotecontrol.Result, error) {
		calls = append(calls, c.Action)
		if c.Action == "status" {
			return remotecontrol.Result{CleanupPending: pending}, remotecontrol.ErrInactive
		}
		if c.Action != "cleanup" || c.Profile != "work" {
			t.Error("unexpected mutation")
		}
		pending = false
		return remotecontrol.Result{Status: "stopped"}, nil
	}
	s.update(func() { s.d.remoteControl(host, s.model) })
	s.want("Clean up…")
	s.keys("x\r")
	if !pending {
		t.Fatal("Enter on default button performed cleanup")
	}
	s.keys("x\t\r")
	s.want("Stopped", "Cleanup complete")
	if strings.Contains(s.text(), "Clean up…") || !slices.Equal(calls, []string{"status", "cleanup", "status"}) {
		t.Fatal("cleanup started or stopped a live controller")
	}
}

func TestRemoteControlQRNeedsUnicode(t *testing.T) {
	screen := tcell.NewSimulationScreen("US-ASCII")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(80, 24)
	drawPairing(screen, 0, 0, 80, 24, "", []string{"▀▄█"}, time.Now().Add(time.Minute))
	screen.Show()
	cells, _, _ := screen.GetContents()
	var text strings.Builder
	for _, cell := range cells {
		text.Write(cell.Bytes)
	}
	if !strings.Contains(text.String(), "Use manual pairing") || strings.ContainsAny(text.String(), "▀▄█") {
		t.Error("expected manual pairing guidance on a non-UTF-8 terminal")
	}
}

func TestRemoteControlPrivatePairing(t *testing.T) {
	s := newRemoteScreen(t)
	host := activeRemoteHost()
	codes := 0
	status := remotecontrol.Result{Status: "connected", Expires: time.Now().Add(time.Hour)}
	const opaque = "fixture-only+/&=?#"
	host.Request = func(_ context.Context, c remotecontrol.Command) (remotecontrol.Result, error) {
		if c.Action == "status" {
			return status, nil
		}
		if c.Action != "pair" || !c.IfSessionEnds.Equal(status.Expires) {
			t.Error("unexpected pairing request")
		}
		codes++
		status.Pairing = "pending"
		if c.QR {
			return remotecontrol.Result{QR: opaque, Expires: time.Now().Add(time.Minute)}, nil
		}
		return remotecontrol.Result{Code: "FIXTURE-ONLY", Expires: time.Now().Add(600 * time.Millisecond)}, nil
	}
	s.update(func() { s.d.remoteControl(host, s.model) })
	s.keys("P\x1bM\r")
	if codes != 0 {
		t.Fatal("code requested without explicit consent")
	}
	s.keys("p\t\r")
	s.want("Esc hide")
	if codes != 1 || strings.Contains(s.text(), opaque) {
		t.Fatal("bad QR presentation")
	}
	lines, err := remotecontrol.PairingQR(opaque)
	if err != nil {
		t.Fatal(err)
	}
	width, height := utf8.RuneCountInString(lines[0]), len(lines)
	for _, dims := range [][2]int{{24, 10}, {width - 1, height + 1}, {width, height}, {width, height + 1}, {80, 24}, {140, 52}} {
		w, h := dims[0], dims[1]
		s.resize(w, h)
		if w < width || h <= height {
			s.want("QR needs", "Esc hide")
			if strings.ContainsAny(s.text(), "▀▄█") {
				t.Error("displayed truncated QR")
			}
			continue
		}
		s.d.app.QueueUpdate(func() {
			cells, _, _ := s.screen.GetContents()
			for y, line := range lines {
				for x, ch := range []rune(line) {
					cell := cells[((h-height-1)/2+y)*w+(w-width)/2+x]
					fg, bg, _ := cell.Style.Decompose()
					if string(cell.Bytes) != string(ch) || fg != tcell.ColorBlack || bg != tcell.ColorWhite {
						t.Errorf("misrendered QR cell %d,%d at %dx%d", x, y, w, h)
						return
					}
				}
			}
		})
	}
	s.keys("\x1b")
	s.want("Pairing pending")
	if codes != 1 || strings.ContainsAny(s.text(), "▀▄█") {
		t.Fatal("QR retained or reissued on resize or exit")
	}
	s.resize(24, 10)
	s.keys("M\t\r")
	s.want("FIXTURE-ONLY", "Esc hide")
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.text(), "connected") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	s.want("connected")
	if strings.Contains(s.text(), "FIXTURE-ONLY") || codes != 2 {
		t.Fatal("credential remained visible or was silently refreshed")
	}
}
