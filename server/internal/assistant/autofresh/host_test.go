package autofresh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, the owner's roles, each conversation's
// machine and whether the settings rotate it, as a test gives them, and no switch book, history, models or compaction
// behind it.
type fakeHost struct {
	*platformtest.FakeBase
	roles    Roles
	machines map[string]string // TargetMachine's answers; a conversation not here answers ""
	rotates  map[string]bool   // Rotates' answers by machine+"/"+sid; a conversation not here answers false
}

func (fakeHost) ConversationSwitchBusy(string, string, proto.Session) bool { return false }

func (fakeHost) Convswitch() *convswitch.Component { return nil }

func (fakeHost) ExecutionNow(string, proto.Session, *db.LogicalConversation) models.ConversationExecution {
	return models.ConversationExecution{}
}

func (fakeHost) HasPendingMainInteraction(string, string) bool { return false }

func (fakeHost) HistoryTimeout() time.Duration { return time.Second }

func (fakeHost) IsGuest(context.Context, string, string) bool { return false }

func (fakeHost) IsStopping() bool { return false }

func (fakeHost) IsZeroTurnPreparedSegment(context.Context, *db.LogicalConversation, conversationlog.Segment) bool {
	return false
}

func (fakeHost) LogicalHistory() *logicalhistory.Component { return nil }

func (fakeHost) MainAutoCompact() *maincompact.Book { return &maincompact.Book{} }

func (fakeHost) MeetingTurnNow(string, string) bool { return false }

func (fakeHost) Models() *models.Component { return nil }

func (fakeHost) Policy() segmentrotate.Policy { return segmentrotate.Policy{} }

func (fakeHost) QueuedFor(string) int { return 0 }

func (h fakeHost) Roles(context.Context) Roles { return h.roles }

func (h fakeHost) Rotates(_ context.Context, machine string, sid string) bool {
	return h.rotates[machine+"/"+sid]
}

func (fakeHost) SegmentsEnabled(context.Context) bool { return true }

func (h fakeHost) TargetMachine(_ context.Context, sid string) string { return h.machines[sid] }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"). The fake's
// store switches no logical conversation, so a sweep is not ready to run on it.
func TestNewTakesNoService(t *testing.T) {
	c := New(fakeHost{FakeBase: platformtest.NewBase(t)})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if c.Ready(t.Context()) {
		t.Fatal("a store that switches no logical conversation must leave the sweep not ready")
	}
	if got, ok := c.LastSegment(t.Context(), &db.LogicalConversation{}); ok {
		t.Fatalf("a store without the switch receipts must show no last rotation, got %+v", got)
	}
}

// receiptStore is the fake's store with the switch receipts: the ordinal or error it answers, and what each read
// asked.
type receiptStore struct {
	*platformtest.MemStore
	ordinal int
	err     error
	asked   []string
}

func (r *receiptStore) LastAutoFreshSegment(_ context.Context, machine, sid string, floor, active int, operations []string) (int, error) {
	r.asked = append(r.asked, fmt.Sprintf("%s/%s floor %d active %d operations %v", machine, sid, floor, active, operations))
	return r.ordinal, r.err
}

// segment is a segment at ordinal in state, built as the documented zero and its fields (the domain out-literal
// ratchet counts the literals of conversationlog's types across the packages that import it).
func segment(ordinal int, state string) conversationlog.Segment {
	var s conversationlog.Segment
	s.Ordinal, s.Offset, s.State = ordinal, ordinal*100, state
	return s
}

// The last rotation's receipt (the logical switch view's last_auto_fresh_segment) is read from the switch receipts
// only for a conversation the settings rotate whose active segment lies past its clear floor and past the first; the
// read gets the conversation, its floor and its active ordinal, and a read that fails shows no rotation without
// falling back to the batches the switch book saved.
func TestLastSegmentReadsTheReceiptsOfARotatedConversation(t *testing.T) {
	conversation := func(floor, active int) *db.LogicalConversation {
		return &db.LogicalConversation{MachineID: "mac", SessionID: "main", ClearFloorOrdinal: floor,
			Segments: []conversationlog.Segment{segment(active-1, "retired"), segment(active, "active")}}
	}
	for _, tc := range []struct {
		name    string
		rotates bool
		c       *db.LogicalConversation
		err     error
		want    int
		asked   []string
	}{
		{name: "confirmed rotation followed by a manual switch", rotates: true, c: conversation(1, 4), want: 3,
			asked: []string{"mac/main floor 1 active 4 operations []"}},
		{name: "rotation is the active segment", rotates: true, c: conversation(1, 3), want: 3,
			asked: []string{"mac/main floor 1 active 3 operations []"}},
		{name: "not rotated by the settings", c: conversation(1, 4)},
		{name: "first segment", rotates: true, c: conversation(0, 1)},
		{name: "at the clear floor", rotates: true, c: conversation(4, 4)},
		{name: "no active segment", rotates: true, c: &db.LogicalConversation{MachineID: "mac", SessionID: "main",
			Segments: []conversationlog.Segment{segment(3, "retired")}}},
		{name: "receipts unreadable", rotates: true, c: conversation(1, 4), err: errors.New("receipts down"),
			asked: []string{"mac/main floor 1 active 4 operations []"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			store := &receiptStore{MemStore: base.MemStore(), ordinal: 3, err: tc.err}
			if tc.err != nil {
				store.ordinal = 0
			}
			base.SetStore(store)
			c := New(fakeHost{FakeBase: base, rotates: map[string]bool{"mac/main": tc.rotates}})
			if got, ok := c.LastSegment(t.Context(), tc.c); ok != (tc.want > 0) || got.Ordinal != tc.want || got.Offset != tc.want*100 {
				t.Fatalf("last segment %d at %d (found %v), want %d at %d", got.Ordinal, got.Offset, ok, tc.want, tc.want*100)
			}
			if !slices.Equal(store.asked, tc.asked) {
				t.Fatalf("receipt reads %q, want %q", store.asked, tc.asked)
			}
		})
	}
}

// Targets are the conversations the policy names (the main conversation and the leaders, once each), each on the
// machine the Host answers, and a conversation whose machine is "" (an outside or ended direction) is left out.
func TestTargetsAreThePolicysConversationsOnTheirMachines(t *testing.T) {
	c := New(fakeHost{
		FakeBase: platformtest.NewBase(t),
		roles:    NewRoles("main", "mac", []string{"lead-a", "lead-ended", "lead-b", "lead-a"}),
		machines: map[string]string{"main": "mac", "lead-a": "box", "lead-b": "box"},
	})
	policy := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, true, true)
	want := []segmentrotate.Ref{segmentrotate.NewRef("mac", "main"), segmentrotate.NewRef("box", "lead-a"), segmentrotate.NewRef("box", "lead-b")}
	if got := c.Targets(t.Context(), policy); !slices.Equal(got, want) {
		t.Fatalf("targets %v, want %v", got, want)
	}
	leadersOnly := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, false, true)
	if got := c.Targets(t.Context(), leadersOnly); !slices.Equal(got, want[1:]) {
		t.Fatalf("targets without the main conversation %v, want %v", got, want[1:])
	}
}

// The main conversation is the owner's only on the machine its route runs on, as the root's isMainSession says.
func TestRolesIsMainNeedsTheRouteMachine(t *testing.T) {
	r := NewRoles("main", "mac", []string{"lead-a"})
	for _, tc := range []struct {
		machine, sid string
		want         bool
	}{
		{"mac", "main", true},
		{"box", "main", false},
		{"mac", "lead-a", false},
		{"", "main", false},
	} {
		if got := r.isMain(tc.machine, tc.sid); got != tc.want {
			t.Errorf("isMain(%q, %q) = %v, want %v", tc.machine, tc.sid, got, tc.want)
		}
	}
	if NewRoles("", "mac", nil).isMain("mac", "") {
		t.Error("no main conversation is no conversation's")
	}
}

// A restarted manager reads the cooldown from the settled automatic batches it saved: a rotation that switched holds
// the conversation for the policy's cooldown, and a batch that has not settled holds nothing.
func TestPersistedCooldownReadsSettledAutomaticBatches(t *testing.T) {
	now := time.Now().UTC()
	policy := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, true, true)
	batch := func(settled bool) convswitch.ConversationSwitchState {
		return convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{
			CreatedAt: now.Add(-10 * time.Minute),
			Items:     []convswitch.ConversationSwitchItem{{Machine: "mac", ConversationID: "main", Outcome: convswitch.Switched}},
			AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: settled},
		}}}
	}
	if !autoFreshPersistedCoolingDown(batch(true), "mac", "main", now, policy, nil) {
		t.Fatal("a rotation settled ten minutes ago must still cool down")
	}
	if autoFreshPersistedCoolingDown(batch(true), "mac", "main", now.Add(2*time.Hour), policy, nil) {
		t.Fatal("the cooldown must end after the policy's minutes")
	}
	if autoFreshPersistedCoolingDown(batch(true), "mac", "other", now, policy, nil) {
		t.Fatal("another conversation's rotation must not hold this one")
	}
	if autoFreshPersistedCoolingDown(batch(false), "mac", "main", now, policy, nil) {
		t.Fatal("a batch that has not settled must hold nothing")
	}
}

// Pruning drops only the automatic batches that settled, with every item settled, longer ago than the batches are
// kept; the owner's own batches stay.
func TestPruneDropsOnlyOldSettledAutomaticBatches(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-segmentrotate.BatchKeep - time.Hour)
	switched := []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switched}}
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{
		{ID: "old-settled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-unsettled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{}},
		{ID: "old-running", CreatedAt: old, Items: []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switching}},
			AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "recent-settled", CreatedAt: now, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-owners", CreatedAt: old, Items: switched},
	}}
	if !pruneAutoFreshSegments(&state, now) {
		t.Fatal("pruning an old settled batch must report a change")
	}
	var ids []string
	for _, b := range state.Batches {
		ids = append(ids, b.ID)
	}
	if want := []string{"old-unsettled", "old-running", "recent-settled", "old-owners"}; !slices.Equal(ids, want) {
		t.Fatalf("batches left %v, want %v", ids, want)
	}
	if pruneAutoFreshSegments(&state, now) {
		t.Fatal("nothing left to prune must report no change")
	}
}
