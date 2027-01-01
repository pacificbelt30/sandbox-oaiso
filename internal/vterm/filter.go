// Package vterm owns the trusted, bounded view of an untrusted guest PTY.
package vterm

import (
	"bytes"
	"unicode"
	"unicode/utf8"
)

const (
	ground = iota
	escape
	csi
	charset
	controlString
	stringEscape
)

// filter accepts the 7-bit VT controls used by text applications. In
// particular, do not give a graphics decoder, hyperlink or clipboard handler
// attacker-controlled payloads. Discard strings *through* the terminator,
// even if they span reads. Only keep a bounded candidate for color queries.
type filter struct {
	state     int
	partial   []byte
	seq       []byte
	digits    int
	oversized bool
	marks     int
}

func (f *filter) push(b byte) {
	if len(f.seq) < 256 {
		f.seq = append(f.seq, b)
	} else {
		f.oversized = true
	}
}

func (f *filter) finishString(out []byte) []byte {
	if !f.oversized {
		switch string(f.seq) {
		case "\x1b]10;?", "\x1b]11;?", "\x1b]12;?":
			out = append(out, f.seq...)
			out = append(out, '\a')
		}
	}
	f.state = ground
	return out
}

func (f *filter) clean(p []byte) []byte {
	if len(f.partial) != 0 {
		p = append(f.partial, p...)
		f.partial = nil
	}
	out := make([]byte, 0, len(p))
	for len(p) > 0 {
		b := p[0]
		if f.state == ground && b >= utf8.RuneSelf {
			if !utf8.FullRune(p) {
				f.partial = append(f.partial, p...)
				break
			}
			r, n := utf8.DecodeRune(p)
			p = p[n:]
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
				continue
			}
			if unicode.IsMark(r) || r == '\u200d' {
				f.marks++
				if f.marks > 6 {
					continue
				}
			} else {
				f.marks = 0
			}
			out = utf8.AppendRune(out, r)
			continue
		}
		p = p[1:]
		if b == '\x18' || b == '\x1a' {
			f.state = ground
			continue
		}
		if f.state == controlString || f.state == stringEscape {
			if b == '\a' || f.state == stringEscape && b == '\\' {
				if f.state == stringEscape && !f.oversized {
					f.seq = f.seq[:len(f.seq)-1]
				}
				out = f.finishString(out)
			} else {
				f.push(b)
				f.state = controlString
				if b == '\x1b' {
					f.state = stringEscape
				}
			}
			continue
		}
		if b == '\x1b' {
			f.seq = append(f.seq[:0], b)
			f.state, f.digits, f.oversized = escape, 0, false
			continue
		}
		switch f.state {
		case ground:
			if b >= ' ' && b < 0x7f || bytes.IndexByte([]byte("\b\t\n\v\f\r\x0e\x0f"), b) >= 0 {
				f.marks = 0
				out = append(out, b)
			}
		case escape:
			f.push(b)
			switch b {
			case '[':
				f.state = csi
			case ']', 'P', '_', '^', 'X':
				f.state = controlString
			case '(', ')', '*', '+', '#', '%':
				f.state = charset
			default:
				if b >= '0' && b <= '~' {
					out = append(out, f.seq...)
				}
				f.state = ground
			}
		case charset:
			if b >= '0' && b <= '~' {
				out = append(out, f.seq...)
				out = append(out, b)
			}
			f.state = ground
		case csi:
			if b >= '0' && b <= '9' {
				f.digits++
				if f.digits > 4 {
					f.oversized = true
				}
			} else {
				f.digits = 0
			}
			f.push(b)
			if b >= '@' && b <= '~' {
				if !f.oversized {
					out = append(out, f.seq...)
				}
				f.state = ground
			} else if b < ' ' || b > '?' {
				f.oversized = true
			}
		}
	}
	return out
}
