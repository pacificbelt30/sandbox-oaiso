package remotecontrol

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

type deliveryKey struct {
	stream callKey
	seq    uint64
}

type receipt struct {
	id         string
	permission permitted
	segments   uint32
}

type streamState struct {
	admitted bool // false while waiting for a pong on a new stream
	activity time.Time
	last     *uint64
	partial  *assembly

	// Acknowledgements cover every earlier envelope on this stream. Hold
	// local acknowledgements until the backend has received the last
	// forwarded envelope, even if we filter out subsequent notifications.
	awaiting *uint64
	skipped  uint64
}

// Stream IDs are scoped to a paired device. The service's sequence numbers
// identify deliveries, while JSON-RPC IDs identify requests within a stream.
type relayFilter struct {
	host    *session
	mu      sync.Mutex
	streams map[callKey]*streamState
	legacy  map[string]string
	pending map[callKey]permitted
	sent    map[deliveryKey]receipt
}

func newFilter(s *session) *relayFilter {
	return &relayFilter{
		host: s, streams: map[callKey]*streamState{}, legacy: map[string]string{},
		pending: map[callKey]permitted{}, sent: map[deliveryKey]receipt{},
	}
}

func (e envelope) stream() callKey { return callKey{e.Client, e.Stream, ""} }

func (f *relayFilter) forgetLocked(stream callKey) {
	delete(f.streams, stream)
	if f.legacy[stream.client] == stream.stream {
		delete(f.legacy, stream.client)
	}
	for k := range f.pending {
		if k.client == stream.client && k.stream == stream.stream {
			delete(f.pending, k)
		}
	}
	for k := range f.sent {
		if k.stream == stream {
			delete(f.sent, k)
		}
	}
}

func (f *relayFilter) revalidate(ctx context.Context) bool {
	// Called only between connections, with both relay pumps stopped.
	if len(f.streams) == 0 {
		return true
	}
	list, err := f.host.devices(ctx)
	if err != nil {
		return false
	}
	for k, stream := range f.streams {
		if !stream.admitted || f.host.revokedClient(k.client) || !slices.ContainsFunc(list, func(d Device) bool { return d.ID == k.client }) {
			f.forgetLocked(k)
			continue
		}
		// Codex replays in order. A previously visible notification may
		// itself be filtered now, for instance after a VM was removed.
		stream.awaiting, stream.skipped = nil, 0
	}
	return true
}

func (f *relayFilter) accept(ctx context.Context, e *envelope, initialize bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Older clients omit stream_id. Pin a random stream to the client for
	// the lifetime of this connection, as the app-server does.
	legacy := e.Stream == ""
	if legacy {
		e.Stream = f.legacy[e.Client]
		if e.Stream == "" {
			e.Stream = "legacy-" + rand.Text()
		}
	}
	k := e.stream()
	st := f.streams[k]
	if st == nil || !st.admitted {
		if !initialize && e.Type != "ping" {
			return false
		}
		// A phone may disappear without a client_closed event. Reclaim
		// slots under pressure at the pinned app-server's idle timeout.
		if st == nil && len(f.streams) >= 32 {
			for key, stream := range f.streams {
				if time.Since(stream.activity) >= 10*time.Minute {
					f.forgetLocked(key)
				}
			}
			if len(f.streams) >= 32 {
				return false
			}
		}
		// The app-server can send frames while it is answering this RPC.
		f.mu.Unlock()
		list, err := f.host.devices(ctx)
		f.mu.Lock()
		if err != nil || f.host.revokedClient(e.Client) || !slices.ContainsFunc(list, func(d Device) bool { return d.ID == e.Client }) {
			return false
		}
		st = &streamState{admitted: initialize}
		f.streams[k] = st
		if legacy {
			f.legacy[e.Client] = e.Stream
		}
	}
	st.activity = time.Now()
	if e.Type == "client_message" {
		// Preserve seq_id for Codex's own duplicate suppression. Do not
		// allocate another pending RPC slot for a replay.
		if st.last != nil && (e.Seq == nil || *e.Seq <= *st.last) {
			return false
		}
		st.last = e.Seq
	}
	return true
}

func (f *relayFilter) control(ctx context.Context, wire wireFrame) ([]byte, error) {
	e := wire.envelope
	if len(e.Message) != 0 || e.Type != "ping" && e.Type != "ack" && e.Type != "client_closed" || e.Type == "ack" && e.Seq == nil {
		return nil, errors.New("invalid stream event")
	}
	if !f.accept(ctx, &e, false) {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := e.stream()
	switch e.Type {
	case "client_closed":
		f.forgetLocked(k)
	case "ack":
		// The two sides can have different chunk counts after projection.
		// Only the final segment acknowledges the complete original message.
		if wire.Segment != nil {
			sent := f.sent[deliveryKey{k, *e.Seq}]
			if sent.segments == 0 || *wire.Segment != sent.segments-1 {
				return nil, nil
			}
		}
		if st := f.streams[k]; st != nil && st.awaiting != nil && *e.Seq >= *st.awaiting {
			*e.Seq = max(*e.Seq, st.skipped)
			st.awaiting, st.skipped = nil, 0
		}
		for d := range f.sent {
			if d.stream == k && d.seq <= *e.Seq {
				delete(f.sent, d)
			}
		}
	}
	return json.Marshal(e)
}

func (f *relayFilter) serverControl(e envelope) ([]byte, []byte, error) {
	pong := e.Type == "pong" && (e.Status == "active" || e.Status == "unknown")
	if (!pong && (e.Type != "ack" || e.Status != "")) || len(e.Message) != 0 || e.Cursor != "" {
		return nil, nil, errors.New("invalid server event")
	}
	return f.deliver(e, true)
}

func (f *relayFilter) deliver(e envelope, visible bool) ([]byte, []byte, error) {
	f.mu.Lock()
	k := e.stream()
	st := f.streams[k]
	switch {
	case st == nil:
		visible = false
	case f.host.revokedClient(e.Client):
		f.forgetLocked(k)
		visible = false
	case !st.admitted:
		visible = e.Type == "pong" && e.Status == "unknown"
		if e.Type == "pong" {
			f.forgetLocked(k)
		}
	case visible:
		if st.awaiting == nil || *e.Seq > *st.awaiting {
			st.awaiting = e.Seq
		}
	case st.awaiting != nil:
		st.skipped = max(st.skipped, *e.Seq)
		f.mu.Unlock()
		return nil, nil, nil
	}
	f.mu.Unlock()
	if !visible {
		e.Type, e.Status, e.Message = "ack", "", nil
		ack, err := json.Marshal(e)
		return nil, ack, err
	}
	out, err := json.Marshal(e)
	return out, nil, err
}

// Save permissions only, never response contents. A replay after a dropped
// connection must go through the same live-thread checks and projections.
func (f *relayFilter) permission(e envelope, method, id string) (bool, permitted, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stream := e.stream()
	st := f.streams[stream]
	admitted := st != nil && st.admitted
	if !admitted || method != "" || id == "" {
		return admitted, permitted{}, false
	}
	d := deliveryKey{stream, *e.Seq}
	if old, ok := f.sent[d]; ok {
		return true, old.permission, old.id == id
	}
	k := callKey{e.Client, e.Stream, id}
	p, ok := f.pending[k]
	delete(f.pending, k)
	if ok && len(f.sent) < 256 {
		f.sent[d] = receipt{id: id, permission: p}
	}
	return true, p, ok
}
