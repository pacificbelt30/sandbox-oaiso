package cmd

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
)

func pairingQR(code string, columns, rows int) (string, error) {
	lines, err := remotecontrol.PairingQR(code)
	if err != nil {
		return "", err
	}
	width, height := utf8.RuneCountInString(lines[0]), len(lines)+1 // Leave a line for the shell prompt.
	if columns < width || rows < height {
		return "", fmt.Errorf("enlarge the terminal to at least %d columns and %d rows and retry, or omit --qr", width, height)
	}
	var out strings.Builder
	for _, line := range lines {
		out.WriteString("\x1b[0;30;107m")
		out.WriteString(line)
		out.WriteString("\x1b[0m\n")
	}
	return out.String(), nil
}
