//go:build linux

package instanceux

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/pacificbelt30/codex-dock/internal/terminal"
	"golang.org/x/sys/unix"
)

func hostTerminal(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close() })
	fd := int(master.Fd())
	if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	if err = unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: 100, Row: 30}); err != nil {
		t.Fatal(err)
	}
	return master, slave
}

// The transport stub controls when a second VM is busy. The real manager,
// poll loop, raw PTY, renderer and detach logic run on the client side.
func TestTerminalTabRoutingThroughPTY(t *testing.T) {
	master, slave := hostTerminal(t)
	settings := func() *unix.Termios {
		attr, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		return attr
	}
	before := settings()
	var mu sync.Mutex
	input := map[string]string{}
	seq := map[string]uint64{}
	attached := map[string]bool{}
	var tabs []terminal.SessionInfo
	for _, id := range []string{"first", "busy", "last"} {
		tabs = append(tabs, terminal.SessionInfo{WorkerID: id, SessionID: id, Kind: "primary", State: "running", Cols: 100, Rows: 29})
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req terminal.Request
		if r.URL.Path != terminal.Endpoint || json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := req.Ref.SessionID
		var resp terminal.Response
		screen := terminal.Screen{Cursor: "start", Complete: true, Cols: 100, Rows: 29,
			Lines: []terminal.Line{{Runs: []terminal.Run{{Text: "screen-" + id, Width: 12}}}}}
		mu.Lock()
		switch req.Action {
		case "attach":
			if id == "busy" || attached[id] {
				resp.Error = terminal.Busy
				break
			}
			attached[id] = true
			resp.Lease, resp.Screen = id, screen
		case "read":
			mu.Unlock()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(req.Wait):
				_ = json.NewEncoder(w).Encode(terminal.Response{Frame: terminal.Frame{Kind: "idle", Cursor: "start"}})
				return
			}
		case "snapshot":
			resp.Screen = screen
		case "resize":
			if req.Size != (terminal.Size{Cols: 100, Rows: 29}) {
				t.Errorf("did not reserve a header row: %+v", req.Size)
			}
			resp.Size = req.Size
		case "input":
			if !attached[id] || req.Lease != id || seq[id]+1 != req.Seq {
				t.Errorf("invalid input route for %s at seq %d", id, req.Seq)
			}
			input[id] += string(req.Input)
			seq[id] = req.Seq
			resp.Written = terminal.WriteResult{Seq: req.Seq, Accepted: len(req.Input)}
		case "detach":
			delete(attached, id)
		default:
			t.Errorf("unexpected request %s", req.Action)
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
		if resp.Lease != "" {
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		}
	})}
	socket := filepath.Join(t.TempDir(), "term.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })
	m, err := sandbox.NewManager(sandbox.ManagerConfig{Socket: socket, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Interact(ctx, m, tabs[0], TerminalOptions{Input: slave, Output: slave, Tabs: tabs})
		done <- err
	}()
	step := func(marker, keys string) {
		t.Helper()
		buf := make([]byte, 4096)
		var seen strings.Builder
		for !strings.Contains(seen.String(), marker) {
			select {
			case err := <-done:
				t.Fatalf("exited before %s: %v", marker, err)
			case <-ctx.Done():
				t.Fatalf("missing %q in %q", marker, seen.String())
			default:
			}
			fds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
			n, err := unix.Poll(fds, 50)
			if err == unix.EINTR || n == 0 {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			n, err = master.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			seen.Write(buf[:n])
		}
		if _, err := master.WriteString(keys); err != nil {
			t.Fatal(err)
		}
	}
	step("screen-first", "one\x10]")
	step("Unavailable", "discard\x10]")
	step("screen-last", pasteStart+"two\x10]"+pasteEnd+"\x10\x11")
	step("screen-first", "three\x03\x10d")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attached) != 0 || !reflect.DeepEqual(input, map[string]string{"first": "onethree\x03", "last": "two\x10]"}) {
		t.Fatalf("wrong destination or leaked control: %q %v", input, attached)
	}
	if !reflect.DeepEqual(before, settings()) {
		t.Fatal("failed to restore terminal mode")
	}
}
