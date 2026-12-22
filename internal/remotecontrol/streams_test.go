package remotecontrol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRelayStreamLifecycle(t *testing.T) {
	f := activeFilter(t)
	f.host.codex = sessionRPC(t, func(method string, p object) object {
		if method != "remoteControl/client/list" {
			t.Errorf("unexpected %s", method)
		}
		return object{"data": []object{{"clientId": "phone"}}}
	})
	forward := func(data string) []byte {
		t.Helper()
		out, err := f.incoming(t.Context(), []byte(data))
		if err != nil || out == nil {
			t.Fatalf("expected forwarded frame (%v)", err)
		}
		return out
	}
	const keys = `"client_id":"phone","stream_id":"one"`
	forward(`{"type":"ping",` + keys + `,"cursor":"ping-1"}`)
	out, ack, err := f.outgoing([]byte(`{"type":"pong","status":"active",` + keys + `,"seq_id":1}`))
	if err != nil || ack != nil || !bytes.Contains(out, []byte(`"active"`)) {
		t.Fatal("no pong for admitted client")
	}
	req := `{"type":"client_message",` + keys + `,"seq_id":0,"cursor":"resume:0=","message":{"id":7,"method":"thread/read","params":{"threadId":"blue"}}}`
	first := forward(req)
	if !bytes.Contains(first, []byte(`"seq_id":0`)) || !bytes.Contains(first, []byte(`"cursor":"resume:0="`)) {
		t.Fatal("lost replay metadata")
	}
	if msg, err := f.incoming(t.Context(), []byte(req)); err != nil || msg != nil {
		t.Fatal("duplicate delivery")
	}
	reply := serverFrame(`{"id":7,"result":{"thread":{"id":"blue","path":"private"}}}`)
	out, ack, err = f.outgoing(reply)
	if err != nil || ack != nil || out == nil || bytes.Contains(out, []byte("private")) {
		t.Fatal("unfiltered reply")
	}
	if !f.revalidate(t.Context()) {
		t.Fatal("paired client not restored")
	}
	f.host.routes["blue"].cancel()
	out, _, err = f.outgoing(reply)
	if err != nil || !bytes.Contains(out, []byte("error")) {
		t.Fatal("replay after VM disconnect was not rechecked")
	}
	forward(`{"type":"ack",` + keys + `,"seq_id":4,"cursor":"ack-4"}`)
	if out, ack, err = f.outgoing(reply); err != nil || out != nil || ack == nil || len(f.sent) != 0 {
		t.Fatal("acknowledged response remained eligible")
	}
	next := strings.Replace(req, `"seq_id":0`, `"seq_id":1`, 1)
	forward(next)
	forward(`{"type":"client_closed",` + keys + `}`)
	if len(f.pending) != 0 || len(f.streams) != 0 {
		t.Fatal("stale stream state")
	}
	if out, err := f.incoming(t.Context(), []byte(next)); err != nil || out != nil {
		t.Fatal("closed client submitted a request")
	}
}

func TestRelayCumulativeAcknowledgements(t *testing.T) {
	f := activeFilter(t)
	f.host.codex = sessionRPC(t, func(method string, p object) object {
		return object{"data": []object{{"clientId": "phone"}}}
	})
	if _, err := f.incoming(t.Context(), clientFrame("thread/read", `{"threadId":"blue"}`)); err != nil {
		t.Fatal(err)
	}
	reply := serverFrame(`{"id":7,"result":{"thread":{"id":"blue","path":"private"}}}`)
	hidden := []byte(`{"type":"server_message","client_id":"phone","stream_id":"one","seq_id":5,"message":{"method":"configWarning","params":{}}}`)
	for attempt := range 2 {
		if attempt == 1 && !f.revalidate(t.Context()) {
			t.Fatal("client not restored")
		}
		if out, ack, err := f.outgoing(reply); err != nil || out == nil || ack != nil || bytes.Contains(out, []byte("private")) {
			t.Fatal("lost an unacknowledged reply")
		}
		if out, ack, err := f.outgoing(hidden); err != nil || out != nil || ack != nil {
			t.Fatal("filtered notification acknowledged a pending reply")
		}
	}
	for _, tc := range []struct{ in, want uint64 }{{3, 3}, {4, 5}} {
		in := fmt.Appendf(nil, `{"type":"ack","client_id":"phone","stream_id":"one","seq_id":%d,"cursor":"pos"}`, tc.in)
		out, err := f.incoming(t.Context(), in)
		var e envelope
		if err != nil || json.Unmarshal(out, &e) != nil || e.Type != "ack" || e.Cursor != "pos" || e.Seq == nil || *e.Seq != tc.want {
			t.Fatalf("ack %d should cover through %d", tc.in, tc.want)
		}
	}
	if len(f.sent) != 0 {
		t.Fatal("receipt retained after acknowledgement")
	}
}

func TestRelayReclaimsInactiveStreams(t *testing.T) {
	f := newFilter(testSession(t))
	f.host.codex = sessionRPC(t, func(method string, p object) object {
		return object{"data": []object{{"clientId": "phone"}}}
	})
	for i := range 32 {
		k := callKey{"phone", fmt.Sprintf("stream-%d", i), ""}
		f.streams[k] = &streamState{activity: time.Now(), admitted: true}
	}
	input := clientFrame("initialize", "{}")
	if msg, err := f.incoming(t.Context(), input); err != nil || msg != nil {
		t.Fatal("evicted an active phone stream")
	}
	old := callKey{"phone", "stream-3", ""}
	f.streams[old].activity = time.Now().Add(-11 * time.Minute)
	f.sent[deliveryKey{old, 9}] = receipt{id: "8"}
	if msg, err := f.incoming(t.Context(), input); err != nil || msg == nil || f.streams[old] != nil || len(f.sent) != 0 || len(f.streams) != 32 {
		t.Fatal("failed to reuse an abandoned stream slot")
	}
}

func TestLegacyAndUnknownStreams(t *testing.T) {
	f := newFilter(testSession(t))
	f.host.codex = sessionRPC(t, func(method string, p object) object {
		return object{"data": []object{{"clientId": "phone"}}}
	})
	for _, id := range []string{"other", "phone"} {
		w, err := f.incoming(t.Context(), fmt.Appendf(nil, `{"type":"ping","client_id":%q,"stream_id":"one"}`, id))
		if err != nil || (w != nil) != (id == "phone") {
			t.Fatal("unexpected ping authorization")
		}
	}
	if out, err := f.incoming(t.Context(), clientFrame("thread/list", "{}")); err != nil || out != nil {
		t.Fatal("ping authorized a stream")
	}
	if out, ack, err := f.outgoing([]byte(`{"type":"pong","status":"unknown","client_id":"phone","stream_id":"one","seq_id":1}`)); err != nil || out == nil || ack != nil || len(f.streams) != 0 {
		t.Fatal("unknown stream did not expire")
	}
	var stream string
	for _, method := range []string{"initialize", "thread/list"} {
		data := bytes.Replace(clientFrame(method, "{}"), []byte(`"stream_id":"one",`), nil, 1)
		if method != "initialize" {
			data = bytes.Replace(data, []byte(`"id":7`), []byte(`"id":8`), 1)
		}
		out, err := f.incoming(t.Context(), data)
		var e envelope
		if err != nil || json.Unmarshal(out, &e) != nil || !validID(e.Stream) || stream != "" && stream != e.Stream {
			t.Fatal("unbound legacy client")
		}
		stream = e.Stream
	}
	f.host.revoked["phone"] = true
	if !f.revalidate(t.Context()) || len(f.streams) != 0 || len(f.pending) != 0 || len(f.legacy) != 0 {
		t.Fatal("reconnected revoked client")
	}
}

func TestStreamEventsFailClosed(t *testing.T) {
	for _, event := range []string{
		`"type":"ping","message":{"method":"initialize"}`,
		`"type":"ack","seq_id":-1`, `"type":"ack","seq_id":"1"`, `"type":"ack","seq_id":0.5`,
		`"type":"client_closed","message":{}`, `"type":"ping","cursor":"invalid\nheader"`,
		`"type":"client_message","seq_id":1,"segment_id":0,"message":{"method":"initialized"}`,
	} {
		f := activeFilter(t)
		if out, err := f.incoming(t.Context(), fmt.Appendf(nil, `{"client_id":"phone","stream_id":"one",%s}`, event)); err == nil || out != nil {
			t.Errorf("accepted %s", event)
		}
	}
	f := activeFilter(t)
	if out, ack, err := f.outgoing([]byte(`{"client_id":"phone","stream_id":"one","type":"pong","seq_id":8,"status":"unknown","message":{"private":1}}`)); err == nil || out != nil || ack != nil {
		t.Fatal("unexpected server pong data")
	}
}
