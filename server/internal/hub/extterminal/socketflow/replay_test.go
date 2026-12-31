package socketflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestStampEvent(t *testing.T) {
	for in, want := range map[string]string{
		`{"type":"todos"}`: `{"event_seq":7,"type":"todos"}`,
		`{}`:               `{"event_seq":7}`,
		`[1]`:              `[1]`,
	} {
		if got := string(stampEvent([]byte(in), 7)); got != want {
			t.Errorf("stampEvent(%s) = %s, want %s", in, got, want)
		}
		var v any
		if err := json.Unmarshal(stampEvent([]byte(in), 7), &v); err != nil {
			t.Errorf("stampEvent(%s): not JSON: %v", in, err)
		}
	}
}

func TestEventLogSince(t *testing.T) {
	l := NewStream("test")
	now := time.Now()
	for i := range 5 {
		l.addApprovalMirror([]byte(fmt.Sprintf(`{"type":"t","i":%d}`, i)), false, false, now)
	}
	if missed, ok := l.since(l.stream, 5); !ok || len(missed) != 0 {
		t.Fatalf("up to date: %v %v", missed, ok)
	}
	missed, ok := l.since(l.stream, 2)
	if !ok || len(missed) != 3 || missed[0].Seq != 3 || !strings.HasPrefix(string(missed[0].Body), `{"event_seq":3,`) {
		t.Fatalf("missed 3..5: %v %v", missed, ok)
	}
	for name, c := range map[string]struct {
		stream string
		after  int64
	}{"other stream": {"x", 2}, "ahead": {l.stream, 9}, "no stream": {"", 2}} {
		if _, ok := l.since(c.stream, c.after); ok {
			t.Errorf("%s: resumed", name)
		}
	}
	// Fallen out of the log: no resume, the client refreshes.
	l.events = l.events[2:]
	if _, ok := l.since(l.stream, 1); ok {
		t.Fatal("resumed over a hole")
	}
	if _, ok := l.since(l.stream, 2); !ok {
		t.Fatal("the oldest kept event follows: resumable")
	}
	// Too much to catch up on: refresh.
	for range eventReplayMax + 1 {
		l.addApprovalMirror([]byte(`{"type":"t"}`), false, false, now)
	}
	if _, ok := l.since(l.stream, 5); ok {
		t.Fatal("replayed more than a client's queue holds")
	}
	// Old events go.
	l.addApprovalMirror([]byte(`{"type":"t"}`), false, false, now.Add(eventLogAge+time.Minute))
	if len(l.events) != 1 {
		t.Fatalf("aged events kept: %d", len(l.events))
	}
}

// A full log drops its oldest event on every add. It must keep the latest eventLogMax, in order and resumable, without
// copying them all each time: that was 2000 events' worth of copying per broadcast, under Hub.mu.
func TestEventLogFullDropsOldestCheaply(t *testing.T) {
	l := NewStream("test")
	now := time.Now()
	body := []byte(`{"type":"sessions","title":"` + strings.Repeat("t", 200) + `"}`)
	for range eventLogMax {
		l.addApprovalMirror(body, false, false, now)
	}
	const adds = 1000
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range adds {
		l.addApprovalMirror(body, false, false, now)
	}
	runtime.ReadMemStats(&after)
	if per := (after.TotalAlloc - before.TotalAlloc) / adds; per > 8<<10 {
		t.Errorf("an add to a full log allocates %d bytes", per)
	}
	if len(l.events) != eventLogMax || cap(l.events) > 2*eventLogMax {
		t.Fatalf("log holds %d events in an array of %d", len(l.events), cap(l.events))
	}
	size := 0
	for i, e := range l.events {
		if e.Seq != l.seq-int64(eventLogMax-1-i) {
			t.Fatalf("events[%d].Seq = %d, latest %d", i, e.Seq, l.seq)
		}
		size += len(e.Body)
	}
	if size != l.bytes {
		t.Fatalf("bytes = %d, events hold %d", l.bytes, size)
	}
	missed, ok := l.since(l.stream, l.seq-10)
	if !ok || len(missed) != 10 || missed[0].Seq != l.seq-9 ||
		!strings.HasPrefix(string(missed[0].Body), `{"event_seq":`+strconv.FormatInt(l.seq-9, 10)+`,`) {
		t.Fatalf("resume over the last 10: %d events, ok %v", len(missed), ok)
	}
}

func TestEventLogReplays400InOrderAndRequiresSnapshotsFor401(t *testing.T) {
	log := NewStream("test")
	now := time.Now()
	for seq := 1; seq <= 401; seq++ {
		log.addApprovalMirror([]byte(`{"type":"todos"}`), false, false, now)
	}
	events, ok := log.since(log.stream, 1)
	if !ok || len(events) != 400 {
		t.Fatalf("gap 400: got %d events, resumed %v", len(events), ok)
	}
	for index, event := range events {
		if event.Seq != int64(index+2) {
			t.Fatalf("event %d has sequence %d", index, event.Seq)
		}
	}
	if events, ok := log.since(log.stream, 0); ok || len(events) != 0 {
		t.Fatalf("gap 401: got %d events, resumed %v", len(events), ok)
	}
}

// The log owns event_seq: a body that carries its own at the top level (a node's hook.event; a manager's
// ws.broadcast loses its own earlier, in relayBroadcastFrom) goes out with the hub's only, or the apps would read the
// sender's number (the last of two) as their resume cursor. A body that has the name only deeper down or as text comes back byte for byte.
func TestStampEventOwnsTheKey(t *testing.T) {
	for in, want := range map[string]string{
		`{"event_seq":999999,"type":"task_plan"}`:                    `{"event_seq":7,"type":"task_plan"}`,
		`{"a":1,"event_seq":3,"type":"todos"}`:                       `{"event_seq":7,"a":1,"type":"todos"}`,
		`{"event_seq":1,"event_seq":2,"type":"todos"}`:               `{"event_seq":7,"type":"todos"}`,
		`{"event_seq":"x"}`:                                          `{"event_seq":7}`,
		`{"event_seq":1,"n":1.50,"big":12345678901234567890}`:        `{"event_seq":7,"big":12345678901234567890,"n":1.50}`,
		`{"event_seq":1,"note":"<b>&</b>","type":"inbox"}`:           `{"event_seq":7,"note":"<b>&</b>","type":"inbox"}`,
		`{"event_seq":1,"note":"\u003cb\u003e","type":"hook_event"}`: `{"event_seq":7,"note":"\u003cb\u003e","type":"hook_event"}`,
		// Not at the top level: the body comes back as it was, key order and spacing kept.
		`{"type":"inbox","item":{"event_seq":5}}`:     `{"event_seq":7,"type":"inbox","item":{"event_seq":5}}`,
		`{"z":1,"type":"todos","list":["event_seq"]}`: `{"event_seq":7,"z":1,"type":"todos","list":["event_seq"]}`,
		`{"type": "todos", "note": "event_seq"}`:      `{"event_seq":7,"type": "todos", "note": "event_seq"}`,
		// The apps read exact keys: a case variant is the sender's own field.
		`{"Event_seq":1,"type":"todos"}`: `{"event_seq":7,"Event_seq":1,"type":"todos"}`,
	} {
		got := stampEvent([]byte(in), 7)
		if string(got) != want {
			t.Errorf("stampEvent(%s) = %s, want %s", in, got, want)
		}
		// Decode every top-level key in written order: a key sent twice stays twice.
		dec := json.NewDecoder(bytes.NewReader(got))
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			t.Fatalf("not a JSON object: %s", got)
		}
		var seqs []string
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				t.Fatalf("%s: %v", got, err)
			}
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				t.Fatalf("%s: %v", got, err)
			}
			if k == "event_seq" {
				seqs = append(seqs, string(v))
			}
		}
		if len(seqs) != 1 || seqs[0] != "7" {
			t.Errorf("stampEvent(%s): event_seq %v, want only the hub's 7", in, seqs)
		}
	}
}

func TestHasEventSeq(t *testing.T) {
	for in, want := range map[string]bool{
		`"event_seq"`: true, `{"event_seq":1}`: true, `{"q":"qq","last_seq":1,"event_seq":2}`: true, `["event_seq"]`: true,
		``: false, `q`: false, `"event_seq`: false, `event_seq"`: false, `{"last_seq":1,"seq":2}`: false,
		`{"Event_seq":1}`: false, `{"event_sequence":1}`: false, `{"xevent_seq":1}`: false,
	} {
		if got := hasEventSeq([]byte(in)); got != want {
			t.Errorf("hasEventSeq(%s) = %v", in, got)
		}
	}
}

// What the log keeps for a resuming app is what the apps got: the sender's event_seq taken out there too.
func TestEventLogKeepsTheStampedBody(t *testing.T) {
	l := NewStream("test")
	now := time.Now()
	l.addApprovalMirror([]byte(`{"type":"todos"}`), false, false, now)
	sent := l.addApprovalMirror([]byte(`{"event_seq":999999,"type":"task_plan"}`), false, false, now)
	if want := `{"event_seq":2,"type":"task_plan"}`; string(sent) != want {
		t.Fatalf("sent %s, want %s", sent, want)
	}
	missed, ok := l.since(l.stream, 1)
	if !ok || len(missed) != 1 || missed[0].Seq != 2 || !bytes.Equal(missed[0].Body, sent) {
		t.Fatalf("replay after 1: %v %v, want %s", missed, ok, sent)
	}
	if l.bytes != len(`{"event_seq":1,"type":"todos"}`)+len(sent) {
		t.Fatalf("bytes = %d", l.bytes)
	}
}

type replayFixture struct {
	data       []byte
	takeErr    error
	ids        []string
	idCalls    int
	projected  []byte
	matched    bool
	projectErr error
	logs       []string
}

func (f *replayFixture) TakeSetting(_ context.Context, _ string, dst any) (bool, error) {
	if f.takeErr != nil {
		return false, f.takeErr
	}
	if len(f.data) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(f.data, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (f *replayFixture) PutSetting(_ context.Context, _ string, _ any) error { return nil }

func (f *replayFixture) NewStreamID() string {
	id := "id"
	if f.idCalls < len(f.ids) {
		id = f.ids[f.idCalls]
	}
	f.idCalls++
	return id
}

func (f *replayFixture) ProjectSavedUpdate(raw []byte) ([]byte, bool, error) {
	return f.projected, f.matched, f.projectErr
}

func (f *replayFixture) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

// Told as a blocked bot's, a card leaves no word in the events kept for an app that was away: not where it was told before, nor in what
// the Fleet activity showed of it and of its chat. The events keep their numbers, and others are as they were sent. So is what a hub
// that is started again goes on with.
func TestReplayLeavesACardToOrca(t *testing.T) {
	r := &Replay{}
	r.Rotate(NewStream("s1"))
	now := time.Now()
	say := func(kind, body string) {
		t.Helper()
		if _, ok := r.Append(kind, []byte(body), false, false, now, nil); !ok {
			t.Fatal(body)
		}
	}
	const other = `{"type":"interaction","interaction":{"id":"ix2","manager":"assistant","machine_id":"mac","session_id":"chat2","summary":"KEPT"}}`
	const elsewhere = `{"type":"interaction","interaction":{"id":"ix1","manager":"work","machine_id":"box","session_id":"chat","summary":"KEPT"}}`
	say("interaction", `{"type":"interaction","interaction":{"id":"ix1","manager":"assistant","machine_id":"mac","session_id":"chat","summary":"SECRET","questions":[{"question":"SECRET?"}]}}`)
	say("fleet", `{"type":"fleet","fleet":{"phase":"needsYou","needsYou":2,"items":[{"id":"mac/chat","title":"SECRET","detail":"SECRET","kind":"question","interaction":"ix1"},{"id":"mac/chat2","title":"KEPT","detail":"KEPT","kind":"question","interaction":"ix2"}]}}`)
	say("fleet", `{"type":"fleet","fleet":{"phase":"working","needsYou":0,"items":[{"id":"mac/chat","title":"SECRET","detail":"SECRET","kind":"working"}]}}`)
	say("interaction", other)
	say("interaction", elsewhere)
	say("agents", `{"type":"agents","session_ids":["chat"]}`)
	const told = `{"type":"interaction","interaction":{"id":"ix1","manager":"assistant","machine_id":"mac","session_id":"chat","bot":{"id":"b1","name":"Helper","home":true,"blocked":true},"summary":"in Orca"}}`
	say("interaction", told)
	missed := func() []loggedEvent {
		t.Helper()
		_, _, resumed, missed := r.Resume("s1", 0, true, nil)
		if !resumed || len(missed) != 7 {
			t.Fatalf("resumed %v with %d events", resumed, len(missed))
		}
		return missed
	}
	size := 0
	for i, e := range missed() {
		if size += len(e.Body); e.Seq != int64(i+1) || !bytes.Contains(e.Body, []byte(`"event_seq":`+strconv.Itoa(i+1))) || bytes.Contains(e.Body, []byte("SECRET")) || !json.Valid(e.Body) {
			t.Errorf("event %d: %s", i+1, e.Body)
		}
	}
	got := missed()
	if string(got[0].Body) != string(stampEvent([]byte(told), 1)) || string(got[3].Body) != string(stampEvent([]byte(other), 4)) || string(got[4].Body) != string(stampEvent([]byte(elsewhere), 5)) {
		t.Errorf("the cards: %s %s %s", got[0].Body, got[3].Body, got[4].Body)
	}
	if fleet := string(got[1].Body); strings.Count(fleet, "KEPT") != 2 || !strings.Contains(fleet, `"interaction":"ix1"`) || !strings.Contains(fleet, `"needsYou":2`) {
		t.Errorf("the activity lost more than the words: %s", fleet)
	}
	for _, e := range r.Handover(now).saved.Events {
		if bytes.Contains(e.Body, []byte("SECRET")) || r.current.bytes != size {
			t.Errorf("the next hub goes on with %s; %d bytes counted, %d kept", e.Body, r.current.bytes, size)
		}
	}
	// Told as another again, it is one more event, whole. What was said before stays as it is now.
	say("interaction", `{"type":"interaction","interaction":{"id":"ix1","manager":"assistant","machine_id":"mac","session_id":"chat","bot":{"id":"b1","name":"Helper","home":true},"summary":"SECRET"}}`)
	if _, _, _, all := r.Resume("s1", 0, true, nil); len(all) != 8 || !bytes.Contains(all[7].Body, []byte("SECRET")) || bytes.Contains(all[0].Body, []byte("SECRET")) {
		t.Errorf("after the lift: %d events", len(all))
	}
}

func TestReplayDeleteAcrossRotation(t *testing.T) {
	r := &Replay{}
	r.Rotate(NewStream("s1"))
	now := time.Now()
	frameM1 := []byte(`{"type":"assistant_feed","conversation":"c1","manager":"m1"}`)
	frameM2 := []byte(`{"type":"assistant_feed","conversation":"c1","manager":"m2"}`)
	body1, ok := r.Append("assistant_feed", frameM1, false, false, now, nil)
	if !ok {
		t.Fatal("m1 frame rejected before deletion")
	}
	body2, ok := r.Append("assistant_feed", frameM2, false, false, now, nil)
	if !ok {
		t.Fatal("m2 frame rejected")
	}

	oldBytes := r.current.bytes
	r.DeleteConversation("m1", "machine1", "c1")

	current, seq, resumed, missed := r.Resume("s1", 0, true, nil)
	if !resumed || current != "s1" || seq != 2 || len(missed) != 2 {
		t.Fatalf("resume = %q seq=%d resumed=%v n=%d", current, seq, resumed, len(missed))
	}
	deletedJSON, err := json.Marshal(proto.NewConversationDeletedEvent(wireids.MachineID("machine1"), wireids.SessionID("c1")))
	if err != nil {
		t.Fatal(err)
	}
	wantDeleted := stampEvent(deletedJSON, missed[0].Seq)
	if !bytes.Equal(missed[0].Body, wantDeleted) {
		t.Fatalf("m1 frame was not rewritten: %s", missed[0].Body)
	}
	if !bytes.Equal(missed[1].Body, body2) {
		t.Fatalf("m2 frame changed: %s", missed[1].Body)
	}
	if r.current.bytes != oldBytes+len(wantDeleted)-len(body1) {
		t.Fatalf("bytes = %d, want %d", r.current.bytes, oldBytes+len(wantDeleted)-len(body1))
	}

	// Rotation keeps tombstones: the old manager's late frame is rejected without a sequence,
	// while the other manager starts the new stream at seq 1.
	r.Rotate(NewStream("s2"))
	if _, accepted := r.Append("assistant_feed", frameM1, false, false, now, nil); accepted {
		t.Fatal("late frame from deleted manager accepted after rotation")
	}
	newBody, accepted := r.Append("assistant_feed", frameM2, false, false, now, nil)
	if !accepted {
		t.Fatal("other manager rejected after rotation")
	}
	if _, _, _, got := r.Resume("s2", 0, true, nil); len(got) != 1 || got[0].Seq != 1 || !bytes.Equal(got[0].Body, newBody) {
		t.Fatalf("new stream contents = %+v", got)
	}
}

func TestReplayTakeDiscardsBrokenUpdate(t *testing.T) {
	now := time.Now()
	normal := func(seq int64) []byte {
		return stampEvent([]byte(`{"type":"assistant_feed","conversation":"c"}`), seq)
	}
	brokenUpdate := stampEvent([]byte(`{"type":"hub_update","conversation":"c"}`), 2)
	saved := savedEventLog{
		Stream:  "old-stream",
		Seq:     3,
		SavedAt: now,
		Events: []loggedEvent{
			{Seq: 1, At: now, Body: normal(1)},
			{Seq: 2, At: now, Body: brokenUpdate},
			{Seq: 3, At: now, Body: normal(3)},
		},
	}
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("projection error discards whole stream", func(t *testing.T) {
		f := &replayFixture{
			data: data, ids: []string{"unused", "fresh"},
			projectErr: errors.New("project boom"),
		}
		got := TakeStream(context.Background(), f, f)
		if got.stream != "fresh" || got.seq != 0 || len(got.events) != 0 {
			t.Fatalf("got %+v, want empty fresh stream", got)
		}
	})

	t.Run("stale handover starts fresh", func(t *testing.T) {
		stale := saved
		stale.SavedAt = now.Add(-(eventLogStale + time.Minute))
		b, _ := json.Marshal(stale)
		f := &replayFixture{data: b, ids: []string{"fresh"}}
		got := TakeStream(context.Background(), f, f)
		if got.stream != "fresh" || got.seq != 0 || len(got.events) != 0 {
			t.Fatalf("stale continuation = %+v", got)
		}
	})

	t.Run("take error logs and starts fresh", func(t *testing.T) {
		f := &replayFixture{takeErr: errors.New("store down"), ids: []string{"fresh"}}
		got := TakeStream(context.Background(), f, f)
		if got.stream != "fresh" || got.seq != 0 {
			t.Fatalf("error fallback = %+v", got)
		}
		if len(f.logs) == 0 {
			t.Fatal("take error was not logged")
		}
	})

	t.Run("same-name string without an update event is preserved", func(t *testing.T) {
		body := stampEvent([]byte(`{"type":"other","note":"hub_update"}`), 1)
		one := savedEventLog{Stream: "s", Seq: 1, SavedAt: now, Events: []loggedEvent{{Seq: 1, At: now, Body: body}}}
		b, _ := json.Marshal(one)
		f := &replayFixture{data: b, ids: []string{"fresh"}, projected: body, matched: false}
		got := TakeStream(context.Background(), f, f)
		if got.stream != "s" || got.seq != 1 || len(got.events) != 1 || !bytes.Equal(got.events[0].Body, body) {
			t.Fatalf("non-update frame changed: %+v", got)
		}
	})
}

type handoverStore struct {
	data []byte
	puts int
}

func (s *handoverStore) TakeSetting(_ context.Context, _ string, dst any) (bool, error) {
	if len(s.data) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(s.data, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (s *handoverStore) PutSetting(_ context.Context, _ string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.data = b
	s.puts++
	return nil
}

func TestHandoverWithoutStreamDoesNotOverwrite(t *testing.T) {
	now := time.Now()
	want := savedEventLog{
		Stream: "prior", Seq: 2, SavedAt: now,
		Events: []loggedEvent{
			{Seq: 1, At: now, Body: []byte(`{"event_seq":1}`)},
			{Seq: 2, At: now, Body: []byte(`{"event_seq":2}`)},
		},
	}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	store := &handoverStore{data: data}

	// A zero-value Replay (startup stopped before loadEventLog) must not overwrite.
	var r Replay
	if err := r.Handover(now).Save(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if store.puts != 0 {
		t.Fatalf("empty handover wrote %d times", store.puts)
	}
	got := TakeStream(context.Background(), store, &replayFixture{})
	if got.stream != "prior" || got.seq != 2 || len(got.events) != 2 ||
		!bytes.Equal(got.events[1].Body, want.Events[1].Body) {
		t.Fatalf("prior handover not preserved: %+v", got)
	}

	// A created stream with zero frames still has an id and must be saved.
	empty := Replay{}
	empty.Rotate(NewStream("empty"))
	if err := empty.Handover(now).Save(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if store.puts != 1 {
		t.Fatalf("zero-frame stream writes = %d, want 1", store.puts)
	}
	var saved savedEventLog
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Stream != "empty" || len(saved.Events) != 0 || saved.Seq != 0 {
		t.Fatalf("saved empty stream = %+v", saved)
	}
}
