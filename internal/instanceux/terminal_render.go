package instanceux

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

func TerminalSize(in *os.File, tabs bool) terminal.Size {
	cols, rows, err := term.GetSize(int(in.Fd()))
	if err != nil || cols <= 0 || rows <= 0 {
		return terminal.Size{Cols: 80, Rows: 24}
	}
	if tabs {
		rows = max(1, rows-1)
	}
	return terminal.Size{Cols: uint16(min(terminal.MaxCols, cols)), Rows: uint16(min(terminal.MaxRows, rows))}
}

type renderer struct {
	out        io.Writer
	tty        bool
	cols, rows int
	title      string
}

// Only generate our own SGR and cursor controls. Never forward guest strings
// verbatim, including when standard output is redirected to another terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return '�'
		}
		return r
	}, s)
}

func colorCode(b *strings.Builder, selector int, value string) {
	if len(value) != 7 || value[0] != '#' {
		return
	}
	n, err := strconv.ParseUint(value[1:], 16, 24)
	if err != nil {
		return
	}
	fmt.Fprintf(b, ";%d;2;%d;%d;%d", selector, n>>16, n>>8&255, n&255)
}

func style(b *strings.Builder, r terminal.Run) {
	b.WriteString("\x1b[0")
	for i, n := range []int{1, 2, 3, 4, 7, 9} {
		if r.Attrs&(1<<i) != 0 {
			fmt.Fprintf(b, ";%d", n)
		}
	}
	colorCode(b, 38, r.FG)
	colorCode(b, 48, r.BG)
	b.WriteByte('m')
}

func clipped(text string, width int) string {
	if width <= 0 {
		return ""
	}
	g := uniseg.NewGraphemes(text)
	end := 0
	for g.Next() {
		width -= g.Width()
		if width < 0 {
			break
		}
		_, end = g.Positions()
	}
	return text[:end]
}

func (r renderer) paint(full bool, lines []terminal.Line, caret terminal.Caret, modes terminal.Modes) error {
	var buf strings.Builder
	offset := 0
	if r.tty {
		buf.WriteString("\x1b[?25l")
		if full {
			buf.WriteString("\x1b[0m\x1b[2J")
		}
		if r.title != "" {
			offset = 1
			if full {
				buf.WriteString("\x1b[H\x1b[1;37;44m\x1b[K")
				buf.WriteString(clipped(printable(r.title), r.cols))
				buf.WriteString("\x1b[0m")
			}
		}
	}
	for _, line := range lines {
		if r.tty {
			if int(line.Row) >= r.rows {
				continue
			}
			fmt.Fprintf(&buf, "\x1b[%d;1H\x1b[0m\x1b[K", 1+offset+int(line.Row))
		}
		left := r.cols
		for _, run := range line.Runs {
			value := printable(run.Text)
			if r.tty {
				if left <= 0 {
					break
				}
				style(&buf, run)
				if int(run.Width) > left {
					value = clipped(value, left)
				}
				left -= int(run.Width)
			}
			buf.WriteString(value)
		}
		if !r.tty && len(line.Runs) > 0 {
			buf.WriteByte('\n')
		}
	}
	if r.tty {
		buf.WriteString("\x1b[0m")
		if modes.ApplicationCursor {
			buf.WriteString("\x1b[?1h")
		} else {
			buf.WriteString("\x1b[?1l")
		}
		if caret.Visible && int(caret.Row) < r.rows && int(caret.Col) < r.cols {
			fmt.Fprintf(&buf, "\x1b[%d;%dH\x1b[?25h", 1+offset+int(caret.Row), 1+int(caret.Col))
		}
	}
	_, err := io.WriteString(r.out, buf.String())
	return err
}
