package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type recordedKBEvent struct {
	name string
	raw  json.RawMessage
}
type kbEventTestHub struct {
	*fakeHub
	muEvents sync.Mutex
	sent     []recordedKBEvent
	block    chan struct{}
}

func (f *kbEventTestHub) KBEvent(event string, params any) error {
	if f.block != nil {
		<-f.block
	}
	raw, _ := json.Marshal(params)
	f.muEvents.Lock()
	f.sent = append(f.sent, recordedKBEvent{event, raw})
	f.muEvents.Unlock()
	return nil
}

// EventPublisher is the test hub itself: it takes the typed kb events.
func (f *kbEventTestHub) EventPublisher() EventPublisher { return f }

func (f *kbEventTestHub) eventsNow() []recordedKBEvent {
	f.muEvents.Lock()
	defer f.muEvents.Unlock()
	return slices.Clone(f.sent)
}

func settleKBEvents(t *testing.T, s *Component) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) {
		s.kb.events.mu.Lock()
		empty := !s.kb.events.running && len(s.kb.events.pending) == 0
		s.kb.events.mu.Unlock()
		if empty {
			return
		}
	}
	t.Fatal("KB events did not settle")
}

func TestKBEventsFollowSuccessfulWritesAndForget(t *testing.T) {
	f := &kbEventTestHub{fakeHub: newFakeHub()}
	f.hello.KB = &assistantwire.KBSettings{}
	f.setZone(t, "UTC")
	s := newComponent(t, f, nil, Options{Dir: t.TempDir()})
	e := kbEng(t, s)
	if err := e.Store.PutChat(&kb.Chat{ID: "example-chat", Source: "example", Name: "示例会话"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindChat, "example-chat", "private body"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Forget(context.Background(), "example"); err != nil {
		t.Fatal(err)
	}
	settleKBEvents(t, s)
	events := f.eventsNow()
	if len(events) != 3 || events[2].name != assistantwire.EventKBForgotten {
		t.Fatalf("events: %+v", events)
	}
	for i, what := range []string{"metadata", "summary"} {
		var changed assistantwire.KBChanged
		if json.Unmarshal(events[i].raw, &changed) != nil || changed.Kind != kb.KindChat || changed.ID != "example-chat" || changed.What != what {
			t.Fatalf("change: %+v", events[i])
		}
		var fields map[string]any
		_ = json.Unmarshal(events[i].raw, &fields)
		if len(fields) != 3 {
			t.Fatalf("extra event fields: %s", events[i].raw)
		}
	}
	if string(events[2].raw) != `{"source":"example"}` {
		t.Fatalf("forgotten: %s", events[2].raw)
	}
}

type failingKBIndex struct{ *kbStore }

func (*failingKBIndex) DeleteKBEntities(context.Context, string, []string) error {
	return errors.New("index unavailable")
}
func TestKBForgottenWaitsForIndexCleanup(t *testing.T) {
	f := &kbEventTestHub{fakeHub: newFakeHub()}
	f.hello.KB = &assistantwire.KBSettings{}
	st := &failingKBIndex{newKBStore()}
	f.setZone(t, "UTC")
	s := newComponent(t, f, st, Options{Dir: t.TempDir()})
	_ = kbEng(t, s)
	if _, err := s.Forget(context.Background(), "example"); err == nil {
		t.Fatal("failed index deletion reported success")
	}
	settleKBEvents(t, s)
	for _, event := range f.eventsNow() {
		if event.name == assistantwire.EventKBForgotten {
			t.Fatal("forgotten sent before index deletion succeeded")
		}
	}
}

func TestKBEventsDoNotBlockWritesAndQueueIsBounded(t *testing.T) {
	block := make(chan struct{})
	f := &kbEventTestHub{fakeHub: newFakeHub(), block: block}
	s := New(f, Options{})
	defer close(block)
	done := make(chan struct{})
	go func() {
		for i := 0; i < kbEventLimit*2; i++ {
			s.kbChanged(kb.Change{Kind: kb.KindChat, ID: time.Unix(int64(i), 0).String(), What: "metadata"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a slow publisher blocked the writer")
	}
	s.kb.events.mu.Lock()
	n := len(s.kb.events.pending)
	s.kb.events.mu.Unlock()
	if n > kbEventLimit {
		t.Fatalf("unbounded queue: %d", n)
	}
}

type sourceEventTestStore struct {
	*db.DB
	failAppend bool
	failAck    bool
}

func (s *sourceEventTestStore) AppendKBDurableEvents(ctx context.Context, stream kbwire.EventStreamID, events []kbwire.DurableEvent) error {
	if s.failAppend {
		return errors.New("database append unavailable")
	}
	return s.DB.AppendKBDurableEvents(ctx, stream, events)
}

func (s *sourceEventTestStore) AdvanceKBEventCheckpoint(ctx context.Context, stream kbwire.EventStreamID, consumer kbwire.EventConsumer, position kbwire.EventPosition) error {
	if s.failAck {
		return errors.New("checkpoint write unavailable")
	}
	return s.DB.AdvanceKBEventCheckpoint(ctx, stream, consumer, position)
}

func newSourceEventHarness(t *testing.T) (*Component, *kb.Engine, *sourceEventTestStore, *fakeHub) {
	t.Helper()
	database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	store := &sourceEventTestStore{DB: database}
	f := newFakeHub()
	f.hello.KB = &assistantwire.KBSettings{}
	f.setZone(t, "UTC")
	s := newComponent(t, f, store, Options{Dir: t.TempDir()})
	e := kbEng(t, s)
	e.Store.RecordSourceEvents = func() bool { return true }
	return s, e, store, f
}

func sourceEventHead(t *testing.T, e *kb.Engine, want kbwire.EventPosition) kbwire.EventStreamID {
	t.Helper()
	stream, position, err := e.Store.SourceEventHead()
	if stream == "" || position != want || err != nil {
		t.Fatalf("event head: %s %d %v (want %d)", stream, position, err, want)
	}
	return stream
}

func TestDurableConsumerKeepsCheckpointIndependentWhenNodeOffline(t *testing.T) {
	s, e, store, f := newSourceEventHarness(t)
	store.failAppend = true
	ctx := t.Context()
	offline := errors.New("source node offline")
	const generation = "0123456789abcdef0123456789abcdef"
	var asked []string
	now := time.Now().UTC()
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsChanges, func(raw json.RawMessage) (any, error) {
		var ask struct{ Cursor string }
		if err := json.Unmarshal(raw, &ask); err != nil {
			return nil, err
		}
		asked = append(asked, ask.Cursor)
		switch len(asked) {
		case 2:
			return nil, offline
		case 1, 3:
			next, id := "1", "m1"
			if len(asked) == 3 {
				next, id = "2", "m2"
			}
			return assistantwire.ChangesResult{Generation: generation, Next: next, Batches: []connector.ChatBatch{{
				Chat:     kb.SourceChat{ID: "thread", Kind: "dm"},
				Messages: []kb.SourceMessage{{ID: id, Text: id, SenderName: "Example", At: now}},
			}}}, nil
		default:
			t.Fatal("unexpected source read")
			return nil, offline
		}
	})
	for _, method := range []string{assistantwire.ConnectorsArchiveBegin, assistantwire.ConnectorsArchiveEnd} {
		f.answerApp(assistantwire.AppConnectors, method, func(json.RawMessage) (any, error) {
			return assistantwire.ArchiveFenceResult{Acquired: true}, nil
		})
	}
	archive := BusArchive{s: s, id: "example", dir: e.Store.Dir, fenceVersion: assistantwire.ArchiveFenceV1}
	readCursor := func(want string, gap bool) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(e.Store.Dir, "cursors", "example.json"))
		var cur connectorCursor
		if err != nil || json.Unmarshal(raw, &cur) != nil || cur.Cursor != want || (cur.Gap != nil) != gap {
			t.Fatalf("source cursor (want %s, gap=%v): %s %v", want, gap, raw, err)
		}
	}
	if n, err := archiveConnector(ctx, e, "example", archive, true); n != 1 || err != nil {
		t.Fatalf("first collection: %d %v", n, err)
	}
	readCursor("1", false)
	if _, err := s.reconcileSourceEvents(ctx, e); err == nil {
		t.Fatal("failed DB append was not exercised")
	}
	stream := sourceEventHead(t, e, 1)
	if n, err := archiveConnector(ctx, e, "example", archive, true); n != 0 || !errors.Is(err, offline) {
		t.Fatalf("node offline: %d %v", n, err)
	}
	readCursor("1", true)
	if n, err := archiveConnector(ctx, e, "example", archive, true); n != 1 || err != nil {
		t.Fatalf("reconnected collection: %d %v", n, err)
	}
	readCursor("2", false)
	if !slices.Equal(asked, []string{"", "1", "1"}) {
		t.Fatalf("source read skipped the gap: %v", asked)
	}
	if sourceEventHead(t, e, 2) != stream {
		t.Fatal("stream changed during node outage")
	}
	store.failAppend = false
	s.BindExtensions(&retainTestProvider{configured: true, consumer: "writer"})
	// Reopen the actual KB and run its independent reconciliation lane.
	s.Close()
	e = kbEng(t, s)
	s.RunLane(ctx, e, s.sourceEventsLane())
	if frontier, err := store.KBDurableEventFrontier(ctx, stream); frontier != 2 || err != nil {
		t.Fatalf("reconciled DB events: %d %v", frontier, err)
	}
	var delivered []kbwire.SourceEventID
	if n, err := s.consumeSourceEvents(ctx, e, "engine-a", 10, func(_ context.Context, event kbwire.DurableEvent) error {
		delivered = append(delivered, event.EventID)
		return offline
	}); n != 0 || !errors.Is(err, offline) {
		t.Fatalf("offline engine: %d %v", n, err)
	}
	if cp, err := store.KBEventCheckpoint(ctx, stream, "engine-a"); cp != 0 || err != nil {
		t.Fatalf("offline checkpoint: %d %v", cp, err)
	}
	if n, err := s.consumeSourceEvents(ctx, e, "engine-b", 10, func(context.Context, kbwire.DurableEvent) error { return nil }); n != 2 || err != nil {
		t.Fatalf("independent engine: %d %v", n, err)
	}
	// The consumer settled the first event but its checkpoint was lost.
	store.failAck = true
	settled := map[kbwire.SourceEventID]bool{}
	apply := func(_ context.Context, event kbwire.DurableEvent) error {
		delivered = append(delivered, event.EventID)
		settled[event.EventID] = true
		return nil
	}
	if n, err := s.consumeSourceEvents(ctx, e, "engine-a", 10, apply); n != 0 || err == nil {
		t.Fatalf("lost acknowledgement: %d %v", n, err)
	}
	store.failAck = false
	if n, err := s.consumeSourceEvents(ctx, e, "engine-a", 10, apply); n != 2 || err != nil {
		t.Fatalf("replayed delivery: %d %v", n, err)
	}
	if len(settled) != 2 || len(delivered) != 4 || delivered[0] != delivered[1] || delivered[1] != delivered[2] {
		t.Fatalf("event identity changed across replays: %v", delivered)
	}
	for _, consumer := range []kbwire.EventConsumer{"engine-a", "engine-b"} {
		if cp, err := store.KBEventCheckpoint(ctx, stream, consumer); cp != 2 || err != nil {
			t.Fatalf("consumer %s checkpoint: %d %v", consumer, cp, err)
		}
	}
	if cp, err := store.KBEventCheckpoint(ctx, stream, "engine-c"); cp != 0 || err != nil {
		t.Fatalf("new consumer checkpoint: %d %v", cp, err)
	}
	readCursor("2", false)
}

func TestDurableConsumerReconcilesEventGap(t *testing.T) {
	s, e, store, _ := newSourceEventHarness(t)
	ctx := t.Context()
	for _, id := range []string{"m1", "m2", "m3", "m4"} {
		if n, err := e.Ingest(ctx, kbSentSource{}, kb.SourceChat{ID: "thread", Kind: "dm"}, []kb.SourceMessage{{ID: id, Text: id, SenderName: "Example", At: time.Now().UTC()}}); n != 1 || err != nil {
			t.Fatalf("ingest: %d %v", n, err)
		}
	}
	stream := sourceEventHead(t, e, 4)
	receipts, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	// A lost DB append can leave several consecutive holes after other rows were restored.
	if err := store.AppendKBDurableEvents(ctx, stream, []kbwire.DurableEvent{receipts[0], receipts[3]}); err != nil {
		t.Fatal(err)
	}
	if frontier, err := store.KBDurableEventFrontier(ctx, stream); frontier != 1 || err != nil {
		t.Fatalf("gap not detected: %d %v", frontier, err)
	}
	if err := store.AdvanceKBEventCheckpoint(ctx, stream, "engine", 2); !errors.Is(err, kbwire.ErrSourceEventGap) {
		t.Fatalf("non-contiguous ack: %v", err)
	}
	// Periodic reconciliation replays the exact file receipts and positions.
	if _, err := s.reconcileSourceEvents(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendKBDurableEvents(ctx, stream, receipts); err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	got, err := store.KBDurableEventsAfter(ctx, stream, 0, 10)
	if err != nil || len(got) != 4 {
		t.Fatalf("reconciled outbox: %v %v", got, err)
	}
	for i, event := range got {
		if event.EventID != receipts[i].EventID || event.Position != receipts[i].Position || !slices.Equal(event.SourceRefs, receipts[i].SourceRefs) {
			t.Fatalf("row differs from receipt: %+v", event)
		}
	}
	// Missing rows at the beginning are repaired after reopening the KB as well.
	if err := store.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM kb_source_events WHERE stream_id=$1 AND position<=2", stream)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	e = kbEng(t, s)
	if frontier, err := store.KBDurableEventFrontier(ctx, stream); frontier != 0 || err != nil {
		t.Fatalf("first missing event: %d %v", frontier, err)
	}
	if err := store.AdvanceKBEventCheckpoint(ctx, stream, "engine", 1); !errors.Is(err, kbwire.ErrSourceEventGap) {
		t.Fatalf("acknowledged an absent event: %v", err)
	}
	if n, err := s.consumeSourceEvents(ctx, e, "engine", 10, func(context.Context, kbwire.DurableEvent) error { return nil }); n != 4 || err != nil {
		t.Fatalf("consume after reconciliation: %d %v", n, err)
	}
	if err := store.AdvanceKBEventCheckpoint(ctx, stream, "engine", 1); err != nil {
		t.Fatal(err)
	}
	if cp, err := store.KBEventCheckpoint(ctx, stream, "engine"); cp != 4 || err != nil {
		t.Fatalf("late duplicate acknowledgement regressed checkpoint: %d %v", cp, err)
	}
}
