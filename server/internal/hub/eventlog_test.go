package hub

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

// A manager's ws.broadcast with its own top-level event_seq reaches the apps with the key once, the hub's number, and
// a resuming app is replayed that same body.
func TestBusBroadcastCarriesOnlyTheHubsEventSeq(t *testing.T) {
	h, srv, _ := newBusHub(t)
	app := wsApp(t, h)
	r := helloAssistant(t, h, srv, echoService)
	msg := json.RawMessage(`{"event_seq":999999,"plan":{"event_seq":5,"id":"p1"},"type":"task_plan"}`)
	if err := r.peer.Notify("ws.broadcast", map[string]any{"message": msg}); err != nil {
		t.Fatal(err)
	}
	raw := nextTyped(t, app, "task_plan")
	if !jsonEqual(withoutSeq(raw), withoutSeq(msg)) {
		t.Fatalf("the apps got %s, want %s (with the hub's event_seq)", raw, msg)
	}
	h.mu.Lock()
	stream, _, _, _ := h.replay.Resume("", 0, false, randomHex)
	_, _, _, events := h.replay.Resume(stream, 0, true, randomHex)
	h.mu.Unlock()
	var loggedSeq int64
	logged := false
	for i := range events {
		if bytes.Equal(events[i].Body, raw) {
			loggedSeq = events[i].Seq
			logged = true
		}
	}
	if !logged {
		t.Fatalf("the log does not hold what the apps got: %s", raw)
	}
	if seqs := topLevel(t, raw, "event_seq"); len(seqs) != 1 || seqs[0] != strconv.FormatInt(loggedSeq, 10) {
		t.Fatalf("the apps got %s: event_seq %v, want only the hub's %d", raw, seqs, loggedSeq)
	}

	resumed := &client{out: make(chan []byte, 512)}
	h.mu.Lock()
	h.helloLocked(resumed, wsHello{Type: "hello"}, stream, loggedSeq-1, true)
	h.mu.Unlock()
	var hello map[string]any
	if err := json.Unmarshal(<-resumed.out, &hello); err != nil || hello["resumed"] != true {
		t.Fatalf("hello: %v %v", hello, err)
	}
	if replayed := nextTyped(t, resumed, "task_plan"); !bytes.Equal(replayed, raw) {
		t.Fatalf("replayed %s, the apps got %s", replayed, raw)
	}
}

// nextTyped is the next message of type typ c gets, skipping others.
func nextTyped(t *testing.T, c *client, typ string) []byte {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case b := <-c.out:
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(b, &head) == nil && head.Type == typ {
				return b
			}
		case <-deadline:
			t.Fatalf("no %s within 5s", typ)
		}
	}
}

// topLevel is every value key has at the top level of the JSON object b, as written and in order: a key sent twice is
// there twice (a map would keep one).
func topLevel(t *testing.T, b []byte, key string) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not a JSON object: %s", b)
	}
	var out []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		if k == key {
			out = append(out, string(v))
		}
	}
	return out
}
