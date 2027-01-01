package vterm

import (
	"crypto/rand"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/rivo/uniseg"
)

// Keep only the latest immutable rows and their revisions. This coalesces
// updates for all readers without retaining a second history of secret text.
// A reader more than 1 MiB of output behind gets a full refresh.
const updateWindow = 1 << 20

type display struct {
	filter                      filter
	vt                          *cvt.Emulator
	replies                     chan<- []byte
	prefix                      string
	revision, replace, captured uint64
	changed                     [terminal.MaxRows]uint64
	screen                      terminal.Screen
}

func newDisplay(size terminal.Size, complete bool, replies chan<- []byte) *display {
	d := &display{prefix: rand.Text() + ".", revision: 1, replies: replies}
	d.screen = terminal.Screen{Cols: size.Cols, Rows: size.Rows, Complete: complete}
	d.init()
	return d
}

func (d *display) init() {
	d.vt = cvt.NewEmulator(int(d.screen.Cols), int(d.screen.Rows))
	d.vt.SetScrollbackSize(1)
	d.vt.SetCallbacks(cvt.Callbacks{
		EnableMode:  func(m ansi.Mode) { d.mode(m, true) },
		DisableMode: func(m ansi.Mode) { d.mode(m, false) },
		AltScreen:   func(on bool) { d.screen.Alternate = on; d.replace = d.revision },
	})
	// cvt writes query responses synchronously to an io.Pipe. Never wait for
	// a guest that has stopped reading or for a client to attach.
	go drainReplies(d.vt, d.replies)
}

func drainReplies(vt *cvt.Emulator, replies chan<- []byte) {
	var buf [512]byte
	for {
		n, err := vt.Read(buf[:])
		if err != nil {
			return
		}
		if n != 0 {
			select {
			case replies <- slices.Clone(buf[:n]):
			default:
			}
		}
	}
}

func (d *display) mode(m ansi.Mode, on bool) {
	switch m {
	case ansi.ModeBracketedPaste:
		d.screen.Modes.BracketedPaste = on
	case ansi.ModeCursorKeys:
		d.screen.Modes.ApplicationCursor = on
	}
}

func (d *display) close() { _ = d.vt.Close() }

// A malformed sequence must never take down the node or stop the FIFO drain.
func (d *display) recoverParser() {
	if recover() != nil {
		d.close()
		d.filter = filter{}
		d.screen = terminal.Screen{Cols: d.screen.Cols, Rows: d.screen.Rows}
		d.replace = d.revision
		d.init()
	}
}

func (d *display) resize(size terminal.Size) {
	d.revision++
	d.replace = d.revision
	d.screen.Cols, d.screen.Rows = size.Cols, size.Rows
	defer d.recoverParser()
	d.vt.Resize(int(size.Cols), int(size.Rows))
}

func (d *display) feed(p []byte) {
	d.revision += uint64(len(p))
	defer d.recoverParser()
	buf := d.filter.clean(p)
	// If a combining mark arrives in a separate read, join it with the
	// preceding cell rather than putting it at the next insertion point.
	for len(buf) > 0 && buf[0] >= utf8.RuneSelf {
		r, n := utf8.DecodeRune(buf)
		if !unicode.IsMark(r) {
			break
		}
		pos := d.vt.CursorPosition()
		x := pos.X - 1
		for x > 0 && d.vt.CellAt(x, pos.Y).Width == 0 {
			x--
		}
		if x >= 0 {
			cell := *d.vt.CellAt(x, pos.Y)
			if len(cell.Content)+n <= 20 {
				cell.Content += string(r)
				d.vt.SetCell(x, pos.Y, &cell)
			}
		}
		buf = buf[n:]
	}
	// Bound the size of a single cluster retained by the emulator (including
	// arbitrary chains of ZWJ emoji). Plain ASCII takes the fast path.
	if len(buf) > 20 && !ascii(buf) {
		buf = boundClusters(buf)
	}
	_, _ = d.vt.Write(buf)
}

func ascii(p []byte) bool {
	for _, b := range p {
		if b >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func boundClusters(p []byte) []byte {
	rest, state, n := p, -1, 0
	for len(rest) != 0 {
		var cluster []byte
		cluster, rest, _, state = uniseg.FirstGraphemeCluster(rest, state)
		if len(cluster) > 20 {
			cluster = []byte("�")
		}
		n += copy(p[n:], cluster)
	}
	return p[:n]
}

func rgb(c color.Color) string {
	if c == nil {
		return ""
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

func attrs(s uv.Style) uint8 {
	a := s.Attrs & (terminal.Bold | terminal.Faint | terminal.Italic)
	if s.Underline != 0 {
		a |= terminal.Underline
	}
	if s.Attrs&uv.AttrReverse != 0 {
		a |= terminal.Reverse
	}
	if s.Attrs&uv.AttrStrikethrough != 0 {
		a |= terminal.Strike
	}
	return a
}

func (d *display) line(y int) terminal.Line {
	line := terminal.Line{Row: uint16(y), Runs: []terminal.Run{}}
	var run terminal.Run
	var text strings.Builder
	flush := func() {
		if run.Width != 0 {
			run.Text = text.String()
			line.Runs = append(line.Runs, run)
			text.Reset()
		}
	}
	for x := 0; x < int(d.screen.Cols); {
		cell := d.vt.CellAt(x, y)
		if cell == nil || cell.Width < 1 || x+cell.Width > int(d.screen.Cols) {
			cell = &uv.EmptyCell
		}
		s := cell.Style
		fg, bg, a := rgb(s.Fg), rgb(s.Bg), attrs(s)
		if run.FG != fg || run.BG != bg || run.Attrs != a {
			flush()
			run = terminal.Run{FG: fg, BG: bg, Attrs: a}
		}
		value := cell.Content
		if value == "" || s.Attrs&uv.AttrConceal != 0 {
			value = strings.Repeat(" ", cell.Width)
		} else if len(value) > 20 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			value = "�" + strings.Repeat(" ", cell.Width-1)
		}
		text.WriteString(value)
		run.Width += uint16(cell.Width)
		x += cell.Width
	}
	flush()
	if n := len(line.Runs); n > 0 {
		last := &line.Runs[n-1]
		if last.BG == "" && last.FG == "" && last.Attrs == 0 {
			trimmed := strings.TrimRight(last.Text, " ")
			last.Width -= uint16(len(last.Text) - len(trimmed))
			last.Text = trimmed
			if last.Width == 0 {
				line.Runs = line.Runs[:n-1]
			}
		}
	}
	return line
}

func (d *display) snapshot() terminal.Screen {
	if d.captured != d.revision {
		lines := make([]terminal.Line, d.screen.Rows)
		for y := range lines {
			l := d.line(y)
			if y < len(d.screen.Lines) && slices.Equal(l.Runs, d.screen.Lines[y].Runs) {
				l = d.screen.Lines[y]
			} else {
				d.changed[y] = d.revision
			}
			lines[y] = l
		}
		d.screen.Lines = lines
		pos := d.vt.CursorPosition()
		d.screen.Caret = terminal.Caret{Col: uint16(pos.X), Row: uint16(pos.Y), Visible: !d.vt.CursorHidden()}
		d.screen.Cursor = d.prefix + strconv.FormatUint(d.revision, 36)
		d.captured = d.revision
	}
	return d.screen
}

func (d *display) frame(after string) (terminal.Frame, error) {
	pos, ok := strings.CutPrefix(after, d.prefix)
	rev, err := strconv.ParseUint(pos, 36, 64)
	if !ok || err != nil || rev == 0 || rev > d.revision || strconv.FormatUint(rev, 36) != pos {
		return terminal.Frame{}, terminal.Invalid
	}
	screen := d.snapshot()
	f := terminal.Frame{After: after, Cursor: screen.Cursor}
	switch {
	case rev == d.revision:
		f.Kind = "idle"
	case rev < d.replace || d.revision-rev > updateWindow:
		f.Kind, f.Screen = "replace", &screen
	default:
		f.Kind, f.Caret, f.Modes = "patch", &screen.Caret, &screen.Modes
		for y, l := range screen.Lines {
			if d.changed[y] > rev {
				f.Lines = append(f.Lines, l)
			}
		}
	}
	return f, nil
}
