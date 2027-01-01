package instanceux

import (
	"bytes"
	"context"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
	prefixKey  = byte(16) // Ctrl+P
	detachKey  = byte(17) // Ctrl+Q
)

type keyFilter struct {
	prefix        bool
	pending       []byte
	pasting, wrap bool
	tabs          bool
}

// Split reads may cut either the detach chord or a bracketed paste delimiter.
// During a paste, all bytes stay on the tab and mode selected at its start.
func (f *keyFilter) feed(data []byte, bracketed bool) ([]byte, string) {
	out := make([]byte, 0, len(data)+len(f.pending))
	for _, b := range data {
		if f.prefix && b == '\x1b' {
			out = append(out, prefixKey)
			f.prefix = false
		}
		if len(f.pending) != 0 || b == '\x1b' {
			f.pending = append(f.pending, b)
			delimiter := pasteStart
			if f.pasting {
				delimiter = pasteEnd
			}
			if bytes.HasPrefix([]byte(delimiter), f.pending) {
				if len(f.pending) == len(delimiter) {
					if !f.pasting {
						f.wrap = bracketed
					}
					if f.wrap {
						out = append(out, f.pending...)
					}
					f.pasting = !f.pasting
					f.pending = nil
				}
				continue
			}
			out = append(out, f.pending[:len(f.pending)-1]...)
			f.pending = nil
			if b == '\x1b' {
				f.pending = []byte{b}
				continue
			}
		}
		if f.pasting {
			out = append(out, b)
			continue
		}
		if f.prefix {
			f.prefix = false
			if b == detachKey {
				return out, "detach"
			}
			if f.tabs {
				switch b {
				case 'n', '+':
					return out, "new"
				case ']':
					return out, "next"
				case '[':
					return out, "previous"
				case 'd':
					return out, "dashboard"
				}
			}
			out = append(out, prefixKey)
			if b == prefixKey {
				continue
			}
		}
		if b == prefixKey {
			f.prefix = true
		} else {
			out = append(out, b)
		}
	}
	return out, ""
}

func (f *keyFilter) flush() []byte {
	p := f.pending
	f.pending = nil
	return p
}

type keyRead struct {
	data []byte
	err  error
	eof  bool
}

// Poll rather than leaving a goroutine blocked on the user's terminal when
// returning to the dashboard. A lone Escape must reach interactive editors.
func readKeys(ctx context.Context, input *os.File, keys chan<- keyRead) {
	fd := int(input.Fd())
	send := func(r keyRead) bool {
		select {
		case <-ctx.Done():
			return false
		case keys <- r:
			return true
		}
	}
	buf := make([]byte, 32<<10)
	for ctx.Err() == nil {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN | unix.POLLHUP | unix.POLLERR}}
		n, err := unix.Poll(fds, 40)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			send(keyRead{err: err})
			return
		}
		if n == 0 {
			continue
		}
		n, err = unix.Read(fd, buf)
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		if n <= 0 || err != nil {
			send(keyRead{eof: true, err: err})
			return
		}
		if !send(keyRead{data: bytes.Clone(buf[:n])}) {
			return
		}
	}
}

func escapeTimeout(f *keyFilter) <-chan time.Time {
	if !f.pasting && len(f.pending) > 0 {
		return time.After(50 * time.Millisecond)
	}
	return nil
}
