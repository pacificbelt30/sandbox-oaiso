package instanceux

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pacificbelt30/codex-dock/internal/terminal"
)

func TestDetachAndPasteBoundaries(t *testing.T) {
	payload := "漢字\x10\x11\x10]\x03"
	for _, wrap := range []bool{true, false} {
		for _, tabs := range []bool{true, false} {
			data := "\x03^" + pasteStart + payload + pasteEnd + "ok\x10\x11discard"
			want := "\x03^" + payload + "ok"
			if wrap {
				want = "\x03^" + pasteStart + payload + pasteEnd + "ok"
			}
			for step := 1; step <= len(data); step++ {
				f := keyFilter{tabs: tabs}
				var result bytes.Buffer
				var action string
				for i := 0; i < len(data) && action == ""; i += step {
					var p []byte
					p, action = f.feed([]byte(data[i:min(len(data), i+step)]), wrap)
					result.Write(p)
				}
				if action != "detach" || result.String() != want {
					t.Fatalf("step=%d action=%s data=%q", step, action, result.String())
				}
			}
		}
	}
}

func TestPrefixBeforeEscapeAndDelayedPasteEnd(t *testing.T) {
	f := keyFilter{tabs: true}
	input := "\x10\x1b[A\x10" + pasteStart + "\x10\x11"
	p, action := f.feed([]byte(input+pasteEnd[:3]), true)
	if string(p) != input || action != "" || escapeTimeout(&f) != nil {
		t.Fatalf("reordered input or broke paste: %q %s", p, action)
	}
	p, action = f.feed([]byte(pasteEnd[3:]+"\x10]"), true)
	if string(p) != pasteEnd || action != "next" {
		t.Fatalf("lost delimiter: %q %s", p, action)
	}
}

func TestTabHotkeysOnlyInTabView(t *testing.T) {
	for key, action := range map[string]string{"n": "new", "]": "next", "[": "previous", "d": "dashboard"} {
		var f keyFilter
		p, got := f.feed([]byte("\x10"+key), false)
		if string(p) != "\x10"+key || got != "" {
			t.Fatal(p, got)
		}
		f.tabs = true
		p, got = f.feed([]byte("\x10"+key), false)
		if len(p) != 0 || got != action {
			t.Fatal(p, got)
		}
	}
	f := keyFilter{tabs: true}
	p, action := f.feed([]byte("\x10\x10\x10x\x1b[A\x1b"), true)
	if string(p) != "\x10\x10x\x1b[A" || action != "" || string(f.flush()) != "\x1b" {
		t.Fatal(p, action)
	}
}

func TestRenderOnlyControlledSequences(t *testing.T) {
	lines := []terminal.Line{{Row: 0, Runs: []terminal.Run{{Text: "\x1b]52;c;guest\a", FG: "\x1b[1m", Width: 13}, {Text: "日本", Width: 4, FG: "#ff00ff", BG: "#00ff00", Attrs: terminal.Bold}}}}
	for _, tty := range []bool{true, false} {
		var b bytes.Buffer
		r := renderer{out: &b, tty: tty, cols: 80, rows: 24, title: "Main\x1b]"}
		if err := r.paint(true, lines, terminal.Caret{Visible: true, Col: 4}, terminal.Modes{ApplicationCursor: true}); err != nil {
			t.Fatal(err)
		}
		got := b.String()
		if strings.Contains(got, "\x1b]") || strings.Contains(got, "\a") || !strings.Contains(got, "日本") {
			t.Fatalf("unsafe text %q", got)
		}
		if tty && (!strings.Contains(got, "38;2;255;0;255") || !strings.Contains(got, "\x1b[2;5H")) {
			t.Fatal(got)
		}
		if !tty && strings.Contains(got, "\x1b") {
			t.Fatal(got)
		}
	}
	if clipped("e\u0301日本", 3) != "e\u0301日" {
		t.Fatal("clipped within a grapheme")
	}
}
