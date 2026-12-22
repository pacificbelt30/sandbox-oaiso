package remotecontrol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

func clientPart(body string, n uint32) wireFrame {
	seq := uint64(8)
	chunks := [][]byte{[]byte(body[:len(body)/2]), []byte(body[len(body)/2:])}
	return wireFrame{envelope: envelope{Type: "client_message_chunk", Client: "phone", Stream: "one", Seq: &seq}, Segment: &n, Count: 2, Size: len(body), Chunk: chunks[n]}
}

func TestClientSegmentsAreCheckedAfterReassembly(t *testing.T) {
	for _, method := range []string{"thread/read", "command/exec"} {
		f := activeFilter(t)
		msg := fmt.Sprintf(`{"method":%q,"id":7,"params":{"threadId":"blue"}}`, method)
		for i := uint32(0); i < 2; i++ {
			data, _ := json.Marshal(clientPart(msg, i))
			out, err := f.incoming(t.Context(), data)
			if err != nil || (out == nil) != (i == 0) {
				t.Fatal("partial, missing or malformed message", err)
			}
			if i == 1 && (bytes.Contains(out, []byte("command/exec")) || bytes.Contains(out, []byte("message_chunk")) || !bytes.Contains(out, []byte(`"client_message"`))) {
				t.Fatal("raw or disallowed message forwarded")
			}
		}
		if _, ack, err := f.outgoing(serverFrame(`{"id":7,"result":{"thread":{"id":"blue"}}}`)); err != nil || ack != nil {
			t.Fatal("invalid reply")
		}
		if f.streams[callKey{"phone", "one", ""}].partial != nil {
			t.Fatal("stale assembly")
		}
	}
}

func TestRejectInconsistentSegments(t *testing.T) {
	const msg = `{"method":"thread/list","id":7,"params":{}}`
	for _, change := range []func(*wireFrame){
		func(w *wireFrame) { w.Client = "other" }, func(w *wireFrame) { w.Stream = "two" }, func(w *wireFrame) { *w.Seq++ },
		func(w *wireFrame) { w.Segment = nil }, func(w *wireFrame) { w.Count = 129 }, func(w *wireFrame) { w.Size-- },
		func(w *wireFrame) { w.Size = clientLimit + 1 }, func(w *wireFrame) { w.Chunk = nil }, func(w *wireFrame) { w.Message = json.RawMessage("{}") },
	} {
		f := activeFilter(t)
		first, _ := json.Marshal(clientPart(msg, 0))
		if out, err := f.incoming(t.Context(), first); out != nil || err != nil {
			t.Fatal("unexpected first fragment result")
		}
		second := clientPart(msg, 1)
		change(&second)
		data, _ := json.Marshal(second)
		if out, err := f.incoming(t.Context(), data); out != nil || err == nil {
			t.Fatal("inconsistent segments accepted")
		}
	}
}

func TestProjectLargeHistoryBeforeResegmentation(t *testing.T) {
	f := activeFilter(t)
	if _, err := f.incoming(t.Context(), clientFrame("thread/read", `{"threadId":"blue","includeTurns":true}`)); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("出力", 40000)
	original := serverFrame(fmt.Sprintf(`{"id":7,"result":{"thread":{"id":"blue","path":"/host/private","turns":[%q]}}}`, body))
	var chunks [][]byte
	store := func(b []byte) error {
		if len(b) > wireLimit {
			t.Fatal("exceeded wire limit")
		}
		chunks = append(chunks, b)
		return nil
	}
	read := func() ([]byte, error) {
		if len(chunks) == 0 {
			return nil, io.EOF
		}
		b := chunks[0]
		chunks = chunks[1:]
		return b, nil
	}
	if err := activeFilter(t).sendServerMessage(original, store); err != nil || len(chunks) < 2 {
		t.Fatal("expected segmented response", err)
	}
	partial := chunks
	chunks = partial[1:]
	if _, err := readServerMessage(read); err == nil {
		t.Fatal("accepted partial history")
	}
	chunks = partial
	frame, err := readServerMessage(read)
	if err != nil || !bytes.Equal(frame, original) {
		t.Fatal("failed to reconstruct history", err)
	}
	out, ack, err := f.outgoing(frame)
	if err != nil || ack != nil || out == nil {
		t.Fatal("missing projected history")
	}
	if err = f.sendServerMessage(out, store); err != nil || len(chunks) < 2 {
		t.Fatal("missing projected segments", err)
	}
	for i := range chunks {
		receipt, err := f.incoming(t.Context(), fmt.Appendf(nil, `{"type":"ack","client_id":"phone","stream_id":"one","seq_id":4,"segment_id":%d}`, i))
		if err != nil || (receipt != nil) != (i == len(chunks)-1) || bytes.Contains(receipt, []byte("segment_id")) {
			t.Fatal("acknowledged a partial response")
		}
	}
	if len(f.sent) != 0 {
		t.Fatal("missing cumulative ack")
	}
	projected, err := readServerMessage(read)
	if err != nil || bytes.Contains(projected, []byte("/host/private")) || !bytes.Contains(projected, []byte(body)) || !bytes.Contains(projected, []byte("[blue] Oaiso")) {
		t.Fatal("unfiltered or incomplete history", err)
	}
}
