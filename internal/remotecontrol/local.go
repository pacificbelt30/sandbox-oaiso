package remotecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

// Command describes a local user action on the private controller socket.
type Command struct {
	Action  string `json:"action"`
	Name    string `json:"name,omitempty"`
	Profile string `json:"profile,omitempty"`
	QR      bool   `json:"qr,omitempty"`

	// A TUI review can outlive the controller session, a VM or a share.
	// Check the reviewed snapshot inside the serialized operator request.
	IfSessionEnds time.Time `json:"if_session_ends,omitzero"`
	WorkerID      string    `json:"worker_id,omitempty"`
	Boot          string    `json:"boot_id,omitempty"`
	Thread        string    `json:"thread_id,omitempty"`
}

type SharedVM struct {
	Name   string `json:"name"`
	Thread string `json:"thread_id"`
	Ready  bool   `json:"ready"`
}

type Result struct {
	CleanupPending     bool       `json:"-"` // Local hint only. Recovery still requires the profile lock and ownership checks.
	Runtime            string     `json:"runtime,omitempty"`
	Mode               string     `json:"mode,omitempty"`
	Status             string     `json:"status,omitempty"`
	Expires            time.Time  `json:"expires_at,omitzero"`
	Code               string     `json:"manual_pairing_code,omitempty"`
	QR                 string     `json:"pairing_code,omitempty"`
	Pairing            string     `json:"pairing,omitempty"`
	PendingRevocations []string   `json:"pending_revocations,omitempty"`
	Workers            []SharedVM `json:"workers,omitempty"`
	Devices            []Device   `json:"devices,omitempty"`
	Error              string     `json:"error,omitempty"`
}

func (s *session) command(ctx context.Context, c Command) (Result, error) {
	var out Result
	if c.Profile != s.profile {
		return out, errors.New("select the same --auth-profile used for remote-control start")
	}
	if c.QR && c.Action != "pair" {
		return out, errors.New("use QR codes only for pairing")
	}
	if !c.IfSessionEnds.IsZero() && !c.IfSessionEnds.Equal(s.proxy.Credentials().Expires) {
		return out, errors.New("the Remote Control session changed, refresh and review the action again")
	}
	if (c.WorkerID != "" || c.Boot != "") && (c.Action != "add" || c.WorkerID == "" || c.Boot == "") ||
		c.Thread != "" && c.Action != "remove" {
		return out, errors.New("invalid VM selection")
	}
	switch c.Action {
	case "status":
		var status connection
		if err := s.codex.call(ctx, "remoteControl/status/read", nil, &status); err != nil {
			return out, err
		}
		if !validID(status.Status) {
			return out, errors.New("invalid controller connection status")
		}
		out.Status = status.Status
		out.Runtime, out.Mode = "runc", "foreground"
		if s.notify != nil {
			out.Mode = "background"
		}
		out.PendingRevocations = s.state.PendingRevocations
		out.Expires = s.proxy.Credentials().Expires
		for _, b := range s.state.Workers {
			out.Workers = append(out.Workers, SharedVM{b.Name, b.Thread, s.active(b.Thread)})
		}
		if s.pairCode != "" {
			if time.Now().Before(s.pairUntil) {
				var state struct {
					Claimed bool `json:"claimed"`
				}
				err := s.codex.call(ctx, "remoteControl/pairing/status", object{s.pairField: s.pairCode}, &state)
				out.Pairing = "pending"
				if err != nil {
					out.Pairing = "unknown"
				} else if state.Claimed {
					out.Pairing = "claimed"
					s.pairCode = ""
				}
			} else {
				out.Pairing = "expired"
				s.pairCode = ""
			}
		}
	case "pair":
		var pair struct {
			Code        string `json:"manualPairingCode"`
			QR          string `json:"pairingCode"`
			Expires     int64  `json:"expiresAt"`
			Environment string `json:"environmentId"`
		}
		if err := s.codex.call(ctx, "remoteControl/pairing/start", object{"manualCode": !c.QR}, &pair); err != nil {
			return out, err
		}
		s.pairField, s.pairCode = "", ""
		expires := time.Unix(pair.Expires, 0)
		if pair.Expires > 1e12 {
			expires = time.UnixMilli(pair.Expires)
		}
		if pair.Environment != s.state.Environment || !expires.After(time.Now()) {
			return out, errors.New("invalid or expired pairing request")
		}
		if c.QR {
			if pair.QR == "" || len(pair.QR) > 1024 {
				return out, errors.New("no valid QR pairing code returned")
			}
			out.QR, s.pairField, s.pairCode = pair.QR, "pairingCode", pair.QR
		} else {
			if !validID(pair.Code) {
				return out, errors.New("no manual code available, try oaiso remote-control pair --qr")
			}
			out.Code, s.pairField, s.pairCode = pair.Code, "manualPairingCode", pair.Code
		}
		s.pairUntil, out.Expires = expires, expires
	case "devices":
		devices, err := s.devices(ctx)
		if err != nil {
			return out, err
		}
		out.Devices = devices
	case "add":
		b, err := s.attach(ctx, c, false)
		if err != nil {
			return out, err
		}
		out.Workers = []SharedVM{{b.Name, b.Thread, true}}
	case "remove":
		if err := s.remove(ctx, c); err != nil {
			return out, err
		}
		out.Status = "removed"
	case "revoke":
		if err := s.revoke(ctx, c.Name); err != nil {
			return out, err
		}
		out.Status = "revoked"
	case "stop":
		out.Status = "stopping"
	default:
		return out, errors.New("unknown Remote Control operation")
	}
	return out, nil
}

func socketName(dir string) string { return filepath.Join(dir, "host.sock") }

func (s *session) serve(dir string, out io.Writer) error {
	path := socketName(dir)
	if err := removeSocket(path); err != nil {
		return err
	}
	ln, closeListener, err := listenPrivate(path)
	if err != nil {
		return err
	}
	defer closeListener()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-s.ctx.Done():
		case <-s.codex.done:
		case <-done:
			return
		}
		_ = ln.Close()
	}()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	mode := "foreground, Ctrl-C to stop"
	if s.notify != nil {
		mode = "background"
	}
	if _, err := fmt.Fprintf(out, "Remote Control connected until %s (runc, %s). Use oaiso remote-control pair or add NAME.\n", s.proxy.Credentials().Expires.Format(time.RFC3339), mode); err != nil {
		return err
	}
	if s.notify != nil {
		if err := s.notify(); err != nil {
			return err
		}
	}
	if s.ready != nil {
		close(s.ready)
	}
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			select {
			case <-s.codex.done:
				return errors.New("the Codex app-server exited")
			default:
				return err
			}
		}
		if s.handle(conn) {
			return nil
		}
	}
}

// The private socket serializes local management and never accepts relay RPC.
func (s *session) handle(conn *net.UnixConn) bool {
	defer func() {
		if s.stopConn != conn {
			_ = conn.Close()
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var c Command
	if strictjson.Decode(conn, 2048, &c) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	defer cancel()
	reply, err := s.command(ctx, c)
	if err != nil {
		reply = Result{Error: err.Error()}
	} else if c.Action == "stop" {
		s.stopConn = conn
		return true
	}
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_ = json.NewEncoder(conn).Encode(reply)
	return false
}

func (s *session) reportStop(err error) {
	if s.stopConn == nil {
		return
	}
	reply := Result{Status: "stopped"}
	if err != nil {
		reply = Result{Error: err.Error()}
	}
	_ = s.stopConn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_ = json.NewEncoder(s.stopConn).Encode(reply)
	_ = s.stopConn.Close()
}

var ErrInactive = errors.New("no active host session for this --auth-profile, run oaiso remote-control start")

func Request(ctx context.Context, dir string, command Command) (Result, error) {
	var result Result
	operator := profileDir(dir, command.Profile)
	if privateDir(dir, false) != nil || privateDir(operator, false) != nil {
		return result, ErrInactive
	}
	path, release, err := unixPath(socketName(operator))
	if err != nil {
		return result, err
	}
	defer release()
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if command.Action == "status" {
			_, statErr := os.Lstat(filepath.Join(operator, journalName))
			result.CleanupPending = statErr == nil
		}
		return result, ErrInactive
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(70 * time.Second))
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return result, errors.New("expected a Unix socket")
	}
	if err = json.NewEncoder(conn).Encode(command); err != nil {
		return result, err
	}
	if err = socket.CloseWrite(); err != nil {
		return result, err
	}
	if err = strictjson.Decode(conn, 128<<10, &result); err != nil {
		return result, errors.New("the Remote Control session ended or returned invalid data")
	}
	if result.Error != "" {
		return result, errors.New(result.Error)
	}
	return result, nil
}
