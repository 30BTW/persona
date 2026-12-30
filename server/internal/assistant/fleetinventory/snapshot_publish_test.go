package fleetinventory

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func sampleFullSnapshot(seq uint64) assistantwire.Snapshot {
	return assistantwire.Snapshot{
		Epoch:       "epoch-1",
		Seq:         seq,
		At:          time.Unix(1700000000+int64(seq), 0).UTC(),
		TasksKernel: true,
		Profile:     &assistantwire.Profile{Main: "main-1", Timezone: "UTC", Keep: []assistantwire.SessionRef{{MachineID: "m1", SessionID: "s1"}}},
		Sessions: []assistantwire.SessionView{
			{
				MachineID:          "m2",
				SessionID:          "s2",
				Title:              "Second Title",
				Archived:           true,
				Tags:               []string{"tag-a"},
				Queued:             []string{"queued msg"},
				Undelivered:        []proto.UndeliveredMessage{{Text: "pending"}},
				Origin:             "user",
				OriginRef:          "ref-2",
				OpenedBy:           "ext-a",
				Supervising:        true,
				Direction:          &proto.Direction{Project: "Dir"},
				ModelPick:          &proto.ModelPick{Model: "opus"},
				ListedInAgents:     true,
				UpdatesPausedCount: 3,
			},
			{
				MachineID: "m1",
				SessionID: "s1",
				Title:     "First Title",
			},
		},
		Interactions: []proto.Interaction{{ID: "ix-1"}},
		Tasks:        []assistantwire.TaskView{{ID: "t1", Label: "Daily"}},
		Todos: &assistantwire.TodoReport{
			Links:     []assistantwire.TodoLink{{MachineID: "m2", SessionID: "s2", TodoID: "td-2"}, {MachineID: "m1", SessionID: "s1", TodoID: "td-1"}},
			Completed: []assistantwire.TodoLink{{MachineID: "m1", SessionID: "s1", TodoID: "td-done"}},
			Quiet:     []assistantwire.SessionRef{{MachineID: "m1", SessionID: "s1"}},
			Origins:   map[string]proto.WorkState{"s1": {Phase: proto.WorkDone}},
		},
		Work:     &assistantwire.WorkReport{Sessions: []assistantwire.SessionWork{{MachineID: "m1", SessionID: "s1"}}},
		Channels: &assistantwire.ChannelsReport{Marks: []assistantwire.ChannelMark{{MachineID: "m1", SessionID: "s1"}}},
		Inbox:    &assistantwire.InboxReport{Agents: []assistantwire.SessionRef{{MachineID: "m1", SessionID: "s1"}}},
	}
}

func TestSlimSnapshotCompatibility(t *testing.T) {
	full := sampleFullSnapshot(7)

	// Old Hub (SlimSnapshot=false): preserves all fields untouched.
	legacy := SlimSnapshot(full, false)
	if legacy.Work == nil || len(legacy.Tasks) != 1 || legacy.Channels == nil || legacy.Inbox == nil || len(legacy.Interactions) != 1 {
		t.Fatalf("legacy snapshot dropped fields: %+v", legacy)
	}
	if legacy.Sessions[0].Title != "Second Title" || legacy.Todos == nil || len(legacy.Todos.Completed) != 1 {
		t.Fatalf("legacy snapshot altered nested fields: %+v", legacy)
	}

	// New Hub (SlimSnapshot=true): strips Hub-ignored fields, keeps routing/OpenedBy/Profile/Todos.Links.
	slim := SlimSnapshot(full, true)
	if slim.Epoch != full.Epoch || slim.Seq != full.Seq || !slim.At.Equal(full.At) || !slim.TasksKernel {
		t.Fatalf("slim snapshot lost envelope/kernel fields: %+v", slim)
	}
	if slim.Work != nil || slim.Tasks != nil || slim.Channels != nil || slim.Inbox != nil || slim.Interactions != nil {
		t.Fatalf("slim snapshot retained ignored top-level fields: %+v", slim)
	}
	if slim.Profile != full.Profile {
		t.Fatal("slim snapshot dropped profile")
	}
	if slim.Todos == nil || len(slim.Todos.Links) != 2 || len(slim.Todos.Completed) != 0 || len(slim.Todos.Quiet) != 0 || len(slim.Todos.Origins) != 0 {
		t.Fatalf("slim snapshot todos unexpected: %+v", slim.Todos)
	}
	if slim.Todos.Links[0].SessionID != "s1" || slim.Todos.Links[1].SessionID != "s2" {
		t.Fatalf("slim snapshot todo links not canonically sorted: %+v", slim.Todos.Links)
	}
	if len(slim.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(slim.Sessions))
	}
	wantSessions := []assistantwire.SessionView{
		{MachineID: "m1", SessionID: "s1"},
		{MachineID: "m2", SessionID: "s2", OpenedBy: "ext-a"},
	}
	for i, want := range wantSessions {
		if slim.Sessions[i].MachineID != want.MachineID || slim.Sessions[i].SessionID != want.SessionID ||
			slim.Sessions[i].OpenedBy != want.OpenedBy || slim.Sessions[i].Title != "" ||
			slim.Sessions[i].Archived || slim.Sessions[i].Supervising || slim.Sessions[i].Direction != nil ||
			len(slim.Sessions[i].Queued) != 0 || len(slim.Sessions[i].Undelivered) != 0 {
			t.Fatalf("slim session[%d] = %+v, want %+v", i, slim.Sessions[i], want)
		}
	}
}

func TestSnapshotDigestCanonical(t *testing.T) {
	a := SlimSnapshot(sampleFullSnapshot(1), true)
	b := SlimSnapshot(sampleFullSnapshot(99), true)
	b.Epoch = "epoch-other"
	b.At = time.Unix(1800000000, 0).UTC()
	// Reverse slices to ensure canonical ordering.
	b.Sessions[0], b.Sessions[1] = b.Sessions[1], b.Sessions[0]
	b.Todos.Links[0], b.Todos.Links[1] = b.Todos.Links[1], b.Todos.Links[0]

	da, okA := SnapshotDigest(a)
	db, okB := SnapshotDigest(b)
	if !okA || !okB || da != db {
		t.Fatalf("expected identical canonical digest: ok=(%v,%v) equal=%v", okA, okB, da == db)
	}

	// Mutating only a Hub-ignored field before SlimSnapshot keeps the slim digest identical.
	mutIgnored := sampleFullSnapshot(100)
	mutIgnored.Work.Sessions[0].SessionID = "changed"
	mutIgnored.Sessions[0].Title = "Brand New Title"
	mutIgnored.Sessions[0].Supervising = false
	dIgnored, _ := SnapshotDigest(SlimSnapshot(mutIgnored, true))
	if dIgnored != da {
		t.Fatal("Hub-ignored field mutation changed slim snapshot digest")
	}

	// Mutating a Hub-consumed field must change the digest.
	mutUsed := SlimSnapshot(sampleFullSnapshot(101), true)
	mutUsed.Sessions[1].OpenedBy = "ext-b"
	dUsed, _ := SnapshotDigest(mutUsed)
	if dUsed == da {
		t.Fatal("OpenedBy mutation did not change digest")
	}

	// Older Hubs receive the full payload: a real tag edit changes SessionView.Tags and must not be
	// mistaken for an unchanged resend. Slim snapshots intentionally omit tags because their Hub does not read them.
	mutTags := sampleFullSnapshot(102)
	mutTags.Sessions[0].Tags = []string{"new-tag"}
	dTags, _ := SnapshotDigest(mutTags)
	dFull, _ := SnapshotDigest(sampleFullSnapshot(1))
	if dTags == dFull {
		t.Fatal("tag mutation did not change the full snapshot digest")
	}
}

func TestSnapshotPublisherDedupeAndForceResync(t *testing.T) {
	var pub SnapshotPublisher
	var sent []uint64
	send := func(_ context.Context, s assistantwire.Snapshot) error {
		sent = append(sent, s.Seq)
		return nil
	}

	ctx := context.Background()
	s1 := SlimSnapshot(sampleFullSnapshot(1), true)
	s2 := SlimSnapshot(sampleFullSnapshot(2), true)
	s3 := SlimSnapshot(sampleFullSnapshot(3), true)
	s4 := SlimSnapshot(sampleFullSnapshot(4), true)
	s4.Profile = &assistantwire.Profile{Main: "main-2", Timezone: "Asia/Tokyo"}

	if err := pub.Send(ctx, s1, false, send); err != nil {
		t.Fatalf("send 1: %v", err)
	}
	// Identical payload, non-forced: skipped.
	if err := pub.Send(ctx, s2, false, send); err != nil {
		t.Fatalf("send 2: %v", err)
	}
	// Identical payload, forced Resync: delivered.
	if err := pub.Send(ctx, s3, true, send); err != nil {
		t.Fatalf("send 3: %v", err)
	}
	// Changed payload, non-forced: delivered.
	if err := pub.Send(ctx, s4, false, send); err != nil {
		t.Fatalf("send 4: %v", err)
	}
	if len(sent) != 3 || sent[0] != 1 || sent[1] != 3 || sent[2] != 4 {
		t.Fatalf("sent seqs = %v, want [1 3 4]", sent)
	}

	// On send error, dedupe baseline clears so the next identical snapshot retries.
	s5 := SlimSnapshot(sampleFullSnapshot(5), true)
	s5.Profile = &assistantwire.Profile{Main: "main-3"}
	failErr := errors.New("bus unavailable")
	if err := pub.Send(ctx, s5, false, func(context.Context, assistantwire.Snapshot) error { return failErr }); !errors.Is(err, failErr) {
		t.Fatalf("expected failErr, got %v", err)
	}
	s6 := SlimSnapshot(sampleFullSnapshot(6), true)
	s6.Profile = &assistantwire.Profile{Main: "main-3"}
	if err := pub.Send(ctx, s6, false, send); err != nil {
		t.Fatalf("send 6 after failure: %v", err)
	}
	if sent[len(sent)-1] != 6 {
		t.Fatalf("expected retry seq 6, sent = %v", sent)
	}
}

func TestSnapshotPublisherLockFreeOrderingAndStaleDrop(t *testing.T) {
	var pub SnapshotPublisher
	ctx := context.Background()

	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var delivered []uint64

	// Start slow RPC #1.
	t1 := pub.Enqueue(SlimSnapshot(sampleFullSnapshot(1), true), false)
	done1 := make(chan error, 1)
	go func() {
		done1 <- pub.Deliver(ctx, t1, func(_ context.Context, s assistantwire.Snapshot) error {
			close(entered)
			<-release
			mu.Lock()
			delivered = append(delivered, s.Seq)
			mu.Unlock()
			return nil
		})
	}()
	<-entered

	// While RPC #1 is blocked, Enqueue must not block (simulating pubMu unlocked before RPC).
	s2 := SlimSnapshot(sampleFullSnapshot(2), true)
	s2.Profile = &assistantwire.Profile{Main: "v2"}
	s3 := SlimSnapshot(sampleFullSnapshot(3), true)
	s3.Profile = &assistantwire.Profile{Main: "v3"}
	t2 := pub.Enqueue(s2, false) // will be superseded by t3
	t3 := pub.Enqueue(s3, false)

	// Start a waiter with canceled ctx in between to prove queue cleanup never stalls subsequent waiters.
	sCancel := SlimSnapshot(sampleFullSnapshot(4), true)
	sCancel.Profile = &assistantwire.Profile{Main: "v4-canceled"}
	tCancel := pub.Enqueue(sCancel, true)
	cctx, cancel := context.WithCancel(ctx)
	cancel()

	s5 := SlimSnapshot(sampleFullSnapshot(5), true)
	s5.Profile = &assistantwire.Profile{Main: "v5"}
	t5 := pub.Enqueue(s5, false)

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		_ = pub.Deliver(ctx, t2, func(_ context.Context, s assistantwire.Snapshot) error {
			mu.Lock()
			delivered = append(delivered, s.Seq)
			mu.Unlock()
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = pub.Deliver(ctx, t3, func(_ context.Context, s assistantwire.Snapshot) error {
			mu.Lock()
			delivered = append(delivered, s.Seq)
			mu.Unlock()
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		err := pub.Deliver(cctx, tCancel, func(_ context.Context, s assistantwire.Snapshot) error {
			mu.Lock()
			delivered = append(delivered, s.Seq)
			mu.Unlock()
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled waiter err = %v, want context.Canceled", err)
		}
	}()
	go func() {
		defer wg.Done()
		_ = pub.Deliver(ctx, t5, func(_ context.Context, s assistantwire.Snapshot) error {
			mu.Lock()
			delivered = append(delivered, s.Seq)
			mu.Unlock()
			return nil
		})
	}()

	close(release)
	if err := <-done1; err != nil {
		t.Fatalf("deliver 1: %v", err)
	}
	wg.Wait()

	// Out-of-order stale Seq <= 5 must be dropped without invoking send.
	var staleCalls atomic.Int32
	stale := SlimSnapshot(sampleFullSnapshot(4), true)
	stale.Profile = &assistantwire.Profile{Main: "stale"}
	if err := pub.Send(ctx, stale, true, func(context.Context, assistantwire.Snapshot) error {
		staleCalls.Add(1)
		return nil
	}); !errors.Is(err, assistantwire.ErrStaleSnapshot) {
		t.Fatalf("stale send err = %v, want ErrStaleSnapshot", err)
	}
	if staleCalls.Load() != 0 {
		t.Fatalf("stale snapshot invoked send %d times", staleCalls.Load())
	}

	// Verify monotonic delivery and that latest snapshot (5) won last.
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) < 2 || delivered[0] != 1 || delivered[len(delivered)-1] != 5 {
		t.Fatalf("unexpected delivery sequence: %v", delivered)
	}
	for i := 1; i < len(delivered); i++ {
		if delivered[i] <= delivered[i-1] {
			t.Fatalf("non-monotonic snapshot delivery: %v", delivered)
		}
	}
}
