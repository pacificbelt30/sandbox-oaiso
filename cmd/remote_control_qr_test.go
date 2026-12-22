package cmd

import (
	"strings"
	"testing"

	"rsc.io/qr"
)

func TestPairingQR(t *testing.T) {
	const code = "fixture-only+/&=?#"
	want, err := qr.Encode("https://chatgpt.com/codex/pair?pairing_code=fixture-only%2B%2F%26%3D%3F%23", qr.M)
	if err != nil {
		t.Fatal(err)
	}
	columns, rows := want.Size+8, (want.Size+9)/2+1
	for _, size := range [][2]int{{columns - 1, rows}, {columns, rows - 1}} {
		if raw, err := pairingQR(code, size[0], size[1]); raw != "" || err == nil || strings.Contains(err.Error(), code) {
			t.Fatal("small terminal leaked pairing details or wrapped the QR")
		}
	}
	for _, invalid := range []string{"", strings.Repeat("x", 1025), strings.Repeat("&", 1024)} {
		if raw, err := pairingQR(invalid, 200, 200); err == nil || raw != "" {
			t.Fatal("invalid pairing payload")
		}
	}
	display, err := pairingQR(code, columns, rows)
	if err != nil || strings.Contains(display, "https://") || strings.Contains(display, "fixture") {
		t.Fatal("unexpected plain text in terminal QR")
	}
	lines := strings.Split(strings.TrimSuffix(display, "\n"), "\n")
	if len(lines) != rows-1 {
		t.Fatalf("unexpected QR height %d", len(lines))
	}
	for row, line := range lines {
		cells := []rune(strings.TrimSuffix(strings.TrimPrefix(line, "\x1b[0;30;107m"), "\x1b[0m"))
		if len(cells) != columns {
			t.Fatalf("unexpected QR width %d", len(cells))
		}
		for col, cell := range cells {
			x, y := col-4, row*2-4
			if !strings.ContainsRune(" ▀▄█", cell) || (cell == '█' || cell == '▀') != want.Black(x, y) ||
				(cell == '█' || cell == '▄') != want.Black(x, y+1) {
				t.Fatalf("wrong QR cell at %d,%d", col, row)
			}
		}
	}
}
