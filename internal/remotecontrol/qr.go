package remotecontrol

import (
	"errors"
	"net/url"
	"strings"

	"rsc.io/qr"
)

// The opaque code is a credential. It must stay in memory and must never
// reach an external encoder, a process argument or a diagnostic.
func PairingQR(code string) ([]string, error) {
	if code == "" || len(code) > 1024 {
		return nil, errors.New("invalid QR pairing response")
	}
	link := "https://chatgpt.com/codex/pair?pairing_code=" + url.QueryEscape(code)
	matrix, err := qr.Encode(link, qr.M)
	if err != nil {
		return nil, errors.New("cannot render this pairing code, try manual pairing")
	}

	// Four modules of white space on every edge. The half blocks put two
	// square modules in each terminal cell, with a fixed dark-on-light palette.
	const border = 4
	width := matrix.Size + 2*border
	lines := make([]string, 0, (width+1)/2)
	for y := -border; y < matrix.Size+border; y += 2 {
		var out strings.Builder
		for x := -border; x < matrix.Size+border; x++ {
			top, bottom := matrix.Black(x, y), matrix.Black(x, y+1)
			switch {
			case top && bottom:
				out.WriteRune('█')
			case top:
				out.WriteRune('▀')
			case bottom:
				out.WriteRune('▄')
			default:
				out.WriteByte(' ')
			}
		}
		lines = append(lines, out.String())
	}
	return lines, nil
}
