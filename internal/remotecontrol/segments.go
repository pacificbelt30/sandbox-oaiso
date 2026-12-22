package remotecontrol

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/gorilla/websocket"
	"github.com/pacificbelt30/codex-dock/internal/authproxy"
	"github.com/pacificbelt30/codex-dock/internal/strictjson"
)

// Codex protocol v3 splits large JSON-RPC messages into base64 segments.
// Reassemble before authorization, then segment the projected reply afresh.
// Never forward an opaque fragment across the permission boundary.
const (
	wireLimit   = authproxy.ControlEnvelopeLimit
	chunkSize   = 96 << 10 // encoded data and envelope must fit in wireLimit
	clientLimit = 256 << 10
)

type wireFrame struct {
	envelope
	Segment *uint32 `json:"segment_id,omitempty"`
	Count   uint32  `json:"segment_count,omitempty"`
	Size    int     `json:"message_size_bytes,omitempty"`
	Chunk   []byte  `json:"message_chunk_base64,omitempty"`
}

type assembly struct {
	key         deliveryKey
	next, count uint32
	size        int
	data        []byte
}

func (a *assembly) append(w wireFrame, limit int) error {
	if w.Seq == nil || w.Segment == nil || w.Count == 0 || w.Count > 128 || *w.Segment >= w.Count ||
		w.Size < 1 || w.Size > limit || len(w.Chunk) == 0 || len(w.Message) != 0 || w.Status != "" ||
		!validID(w.Client) || !validID(w.Stream) {
		return errors.New("invalid relay segment")
	}
	key := deliveryKey{w.stream(), *w.Seq}
	if a.next == 0 {
		a.key, a.size, a.count = key, w.Size, w.Count
	}
	total := len(a.data) + len(w.Chunk)
	if a.key != key || *w.Segment != a.next || w.Size != a.size || w.Count != a.count || total > a.size ||
		(total == a.size) != (a.next+1 == a.count) {
		return errors.New("inconsistent relay segments")
	}
	a.data = append(a.data, w.Chunk...)
	a.next++
	return nil
}

func (f *relayFilter) decodeClient(data []byte) (*wireFrame, error) {
	var w wireFrame
	invalid := errors.New("invalid client frame")
	if strictjson.Decode(bytes.NewReader(data), clientLimit, &w) != nil || !validID(w.Client) ||
		w.Stream != "" && !validID(w.Stream) || w.Status != "" || len(w.Cursor) > 4096 {
		return nil, invalid
	}
	// Codex uses the cursor in an HTTP header when reconnecting.
	for _, c := range w.Cursor {
		if c < 0x21 || c > 0x7e {
			return nil, invalid
		}
	}
	if w.Type != "client_message_chunk" {
		if w.Count != 0 || w.Size != 0 || w.Chunk != nil || w.Segment != nil && w.Type != "ack" {
			return nil, invalid
		}
		return &w, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.streams[w.stream()]
	if st == nil || !st.admitted || len(data) > wireLimit || f.host.revokedClient(w.Client) {
		return nil, invalid
	}
	a := st.partial
	if a == nil || w.Segment != nil && *w.Segment == 0 {
		a = &assembly{}
	}
	if err := a.append(w, clientLimit); err != nil {
		st.partial = nil
		return nil, err
	}
	if a.next < a.count {
		st.partial = a
		return nil, nil
	}
	st.partial = nil
	w.Type, w.Message = "client_message", a.data
	return &wireFrame{envelope: w.envelope}, nil
}

func readServerFrame(ws *websocket.Conn) ([]byte, error) {
	return readServerMessage(func() ([]byte, error) { return readFrame(ws) })
}

// The pinned app-server serializes all segments of one server reply in order.
func readServerMessage(read func() ([]byte, error)) ([]byte, error) {
	var a assembly
	for {
		data, err := read()
		if err != nil {
			return nil, err
		}
		if a.next == 0 && !bytes.Contains(data, []byte("server_message_chunk")) {
			return data, nil
		}
		var w wireFrame
		if json.Unmarshal(data, &w) != nil {
			return nil, errors.New("invalid server frame")
		}
		if w.Type != "server_message_chunk" && a.next == 0 {
			return data, nil
		}
		if w.Type != "server_message_chunk" || w.Cursor != "" || len(data) > wireLimit {
			return nil, errors.New("interrupted server message")
		}
		if err := a.append(w, frameLimit); err != nil {
			return nil, err
		}
		if a.next == a.count {
			w.Type, w.Message = "server_message", a.data
			return json.Marshal(w.envelope)
		}
	}
}

func (f *relayFilter) sendServerFrame(ws *websocket.Conn, data []byte) error {
	return f.sendServerMessage(data, func(frame []byte) error { return sendFrame(ws, frame) })
}

func (f *relayFilter) sendServerMessage(data []byte, send func([]byte) error) error {
	if len(data) <= wireLimit {
		return send(data)
	}
	var e envelope
	if len(data) > frameLimit || json.Unmarshal(data, &e) != nil || e.Type != "server_message" || e.Seq == nil {
		return errors.New("oversized server message")
	}
	body := e.Message
	e.Type, e.Message = "server_message_chunk", nil
	frame := wireFrame{envelope: e, Size: len(body), Count: uint32((len(body) + chunkSize - 1) / chunkSize)}
	f.mu.Lock()
	key := deliveryKey{e.stream(), *e.Seq}
	rec, ok := f.sent[key]
	if !ok && len(f.sent) >= 256 {
		f.mu.Unlock()
		return errors.New("too many unacknowledged server replies")
	}
	rec.segments = frame.Count
	f.sent[key] = rec
	f.mu.Unlock()
	for i := uint32(0); i < frame.Count; i++ {
		n := min(len(body), chunkSize)
		frame.Segment, frame.Chunk, body = &i, body[:n], body[n:]
		b, err := json.Marshal(frame)
		if err != nil || len(b) > wireLimit {
			return errors.New("cannot encode server segment")
		}
		if err := send(b); err != nil {
			return err
		}
	}
	return nil
}
