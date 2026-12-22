package remotecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pacificbelt30/codex-dock/internal/authproxy"
)

// Exercise the same stdio request and reply paths as the pinned app-server
// without invoking a local user installation.
func sessionRPC(t *testing.T, respond func(string, object) object) *rpc {
	t.Helper()
	requests, in := io.Pipe()
	out, replies := io.Pipe()
	_, cancel := context.WithCancel(t.Context())
	c := &rpc{in: in, done: make(chan struct{}), waiting: make(map[int64]chan message), cancel: cancel}
	go func() {
		defer replies.Close()
		dec := json.NewDecoder(requests)
		for {
			var req struct {
				ID     int64
				Method string
				Params object
			}
			if dec.Decode(&req) != nil {
				return
			}
			packet := object{"id": req.ID}
			if result := respond(req.Method, req.Params); result != nil {
				packet["result"] = result
			} else {
				packet["error"] = object{"code": -32000, "message": "private diagnostic with credentials"}
			}
			if json.NewEncoder(replies).Encode(packet) != nil {
				return
			}
		}
	}()
	go func() {
		defer close(c.done)
		c.read(out)
	}()
	t.Cleanup(c.close)
	return c
}

func TestPairingAndRevocation(t *testing.T) {
	s := testSession(t)
	s.dir = t.TempDir()
	s.state.Environment = "env"
	s.proxy = &authproxy.ControlClient{}
	var claimed, revoked bool
	s.codex = sessionRPC(t, func(method string, p object) object {
		switch method {
		case "remoteControl/pairing/start":
			if p["manualCode"] != true {
				t.Error("missing manual pairing request")
			}
			return object{"environmentId": "env", "expiresAt": time.Now().Add(time.Minute).UnixMilli(), "manualPairingCode": "TEST-ONLY"}
		case "remoteControl/pairing/status":
			if p["manualPairingCode"] != "TEST-ONLY" {
				t.Error("wrong pairing code")
			}
			result := object{"claimed": claimed}
			claimed = true
			return result
		case "remoteControl/status/read":
			return object{"status": "connected", "environmentId": "env"}
		case "remoteControl/client/list":
			if p["environmentId"] != "env" {
				t.Error("unexpected environment")
			}
			if revoked {
				return object{"data": []object{}}
			}
			return object{"data": []object{{"clientId": "phone", "displayName": "Test phone"}}}
		case "remoteControl/client/revoke":
			if p["environmentId"] != "env" || p["clientId"] != "phone" {
				t.Error("unexpected device")
			}
			revoked = true
			return object{}
		default:
			t.Errorf("unexpected RPC %s", method)
			return nil
		}
	})
	call := func(action, name string) Result {
		t.Helper()
		result, err := s.command(t.Context(), Command{Action: action, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if call("pair", "").Code != "TEST-ONLY" {
		t.Fatal("missing pairing code")
	}
	for _, want := range []string{"pending", "claimed", ""} {
		result := call("status", "")
		serialized, _ := json.Marshal(result)
		if result.Pairing != want || bytes.Contains(serialized, []byte("TEST-ONLY")) {
			t.Fatal("incorrect or sensitive status")
		}
	}
	if len(call("devices", "").Devices) != 1 {
		t.Fatal("missing paired device")
	}
	f := newFilter(s)
	frame := clientFrame("initialize", "{}")
	unknown := bytes.Replace(frame, []byte("phone"), []byte("other"), 1)
	if msg, err := f.incoming(t.Context(), unknown); msg != nil || err != nil {
		t.Fatal("unpaired device admitted")
	}
	if msg, err := f.incoming(t.Context(), frame); msg == nil || err != nil {
		t.Fatal("paired device denied")
	}
	if err := s.revoke(t.Context(), "other"); err == nil {
		t.Fatal("revocation allowed for unknown client")
	}
	if call("revoke", "phone").Status != "revoked" || len(call("devices", "").Devices) != 0 {
		t.Fatal("device still present")
	}
	if msg, err := f.incoming(t.Context(), clientFrame("thread/list", "{}")); msg != nil || err != nil {
		t.Fatal("revoked stream still active")
	}
	if msg, ack, err := f.outgoing(serverFrame(`{"id":7,"result":{"private":"value"}}`)); msg != nil || ack == nil || err != nil {
		t.Fatal("late response reached revoked device")
	}
}

func TestQRPairingStatus(t *testing.T) {
	s := testSession(t)
	s.state.Environment = "env"
	s.proxy = &authproxy.ControlClient{}
	const code = "opaque-test+/=?"
	s.codex = sessionRPC(t, func(method string, p object) object {
		switch method {
		case "remoteControl/pairing/start":
			if p["manualCode"] != false {
				t.Error("unexpected manual pairing request")
			}
			return object{"pairingCode": code, "manualPairingCode": nil, "environmentId": "env", "expiresAt": time.Now().Add(time.Minute).Unix()}
		case "remoteControl/status/read":
			return object{"status": "connected", "environmentId": "env"}
		case "remoteControl/pairing/status":
			if len(p) != 1 || p["pairingCode"] != code {
				t.Error("wrong pairing status request")
			}
			return object{"claimed": true}
		default:
			t.Errorf("unexpected RPC %s", method)
			return nil
		}
	})
	result, err := s.command(t.Context(), Command{Action: "pair", QR: true})
	if err != nil || result.QR != code || result.Code != "" {
		t.Fatal("missing QR code or mixed pairing modes")
	}
	for _, want := range []string{"claimed", ""} {
		result, err = s.command(t.Context(), Command{Action: "status"})
		if err != nil || result.Pairing != want || result.QR != "" || result.Code != "" || s.pairCode != "" {
			t.Fatal("incorrect or sensitive QR pairing status")
		}
	}
	if _, err = s.command(t.Context(), Command{Action: "stop", QR: true}); err == nil {
		t.Fatal("accepted QR flag outside pairing")
	}
}

func TestRevokeBlocksBeforeDeviceLookup(t *testing.T) {
	f := activeFilter(t)
	s := f.host
	s.dir = t.TempDir()
	s.state = state{Account: accountKey("work", "1", "account"), Port: 23456}
	s.codex = sessionRPC(t, func(method string, _ object) object {
		if method != "remoteControl/client/list" || !s.revokedClient("phone") {
			t.Error("device not yet blocked at lookup")
		}
		return nil
	})
	err := s.revoke(t.Context(), "phone")
	if err == nil || !strings.Contains(err.Error(), "blocked on this host") || strings.Contains(err.Error(), "private") {
		t.Fatal("missing local-only revocation warning")
	}
	if out, err := f.incoming(t.Context(), clientFrame("thread/list", "{}")); err != nil || out != nil {
		t.Fatal("device retained access after lookup failure")
	}
	restored, err := loadState(s.dir)
	if err != nil || !restored.blockedClients()["phone"] {
		t.Fatal("restart lost the local block")
	}
	s = &session{state: restored, dir: s.dir, revoked: restored.blockedClients(), proxy: &authproxy.ControlClient{}}
	s.codex = sessionRPC(t, func(method string, _ object) object {
		switch method {
		case "remoteControl/status/read":
			return object{"status": "connected"}
		case "remoteControl/client/list":
			return object{"data": []object{}}
		default:
			t.Error("unexpected request", method)
			return nil
		}
	})
	result, err := s.command(t.Context(), Command{Action: "status"})
	if err != nil || !slices.Equal(result.PendingRevocations, []string{"phone"}) || !s.revokedClient("phone") {
		t.Fatal("unconfirmed revocation not visible after restart")
	}
	if err := s.revoke(t.Context(), "phone"); err != nil {
		t.Fatal(err)
	}
	if state, err := loadState(s.dir); err != nil || len(state.PendingRevocations) != 0 {
		t.Fatal("retained a confirmed revocation")
	}
}

func TestRevokeWithoutWritableState(t *testing.T) {
	s := testSession(t)
	s.dir = filepath.Join(t.TempDir(), "missing")
	online := false
	s.codex = sessionRPC(t, func(method string, _ object) object {
		if online && method == "remoteControl/client/list" {
			return object{"data": []object{{"clientId": "phone"}}}
		}
		if online && method == "remoteControl/client/revoke" {
			return object{}
		}
		return nil
	})
	for range 2 {
		err := s.revoke(t.Context(), "phone")
		if err == nil || !strings.Contains(err.Error(), "this session only") || len(s.state.PendingRevocations) != 0 || !s.revokedClient("phone") {
			t.Fatal("failed write treated as a persistent block")
		}
	}
	online = true
	if err := s.revoke(t.Context(), "phone"); err != nil {
		t.Fatal("local storage error prevented remote revocation")
	}
}

func TestRegistrationAndPairingFailClosed(t *testing.T) {
	s := testSession(t)
	s.dir = t.TempDir()
	s.state = state{Environment: "expected", Installation: "local"}
	s.codex = sessionRPC(t, func(method string, p object) object {
		switch method {
		case "remoteControl/enable":
			return object{"status": "connected", "environmentId": "different", "installationId": "local"}
		case "remoteControl/pairing/start":
			return object{"environmentId": "different", "manualPairingCode": "TEST-ONLY", "expiresAt": time.Now().Add(time.Minute).Unix()}
		case "remoteControl/client/list":
			return object{"data": []object{{"clientId": "phone"}}}
		default:
			return nil
		}
	})
	if err := s.connect(t.Context()); err == nil || s.state.Environment != "expected" {
		t.Fatal("changed remote environment accepted")
	}
	if result, err := s.command(t.Context(), Command{Action: "pair"}); err == nil || result.Code != "" || s.pairCode != "" {
		t.Fatal("paired to a different host")
	}
	if err := s.revoke(t.Context(), "phone"); err == nil || strings.Contains(err.Error(), "private") || !s.revokedClient("phone") {
		t.Fatal("failed revocation leaked details or resumed local access")
	}
}

func TestAccountKeySeparatesLogins(t *testing.T) {
	s := &session{profile: "work"}
	for _, profile := range []string{"", "other"} {
		for _, action := range []string{"pair", "status", "devices", "add", "remove", "revoke", "stop"} {
			if _, err := s.command(t.Context(), Command{Action: action, Profile: profile}); err == nil || !strings.Contains(err.Error(), "--auth-profile") {
				t.Fatalf("cross-profile command accepted: %s", action)
			}
		}
	}
	a := accountKey("work", "generation-a", "account")
	if len(a) != 64 || slices.Contains([]string{accountKey("other", "generation-a", "account"), accountKey("work", "generation-b", "account"), accountKey("work", "generation-a", "different")}, a) {
		t.Fatal("account state reused across login boundaries")
	}
}
