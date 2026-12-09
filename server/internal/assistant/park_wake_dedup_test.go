//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A park-watch hit opens a new review round even when the worker's last answer is
// byte-identical to the round the supervisor already received. The round Key must
// be part of the fingerprint, otherwise the prior round's semantic receipt swallows
// the wake and the task waits for the ten-minute cardless fallback (#26188).
func TestParkWakeReviewNewRoundBypassesIdenticalAnswerDedup(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()
	now := time.Now()
	entry := prompts.SuperviseEntry{ID: "todo_watch", Kind: sigReview, AgentID: "worker1", Machine: "box",
		Last: "MR review complete: no blocking findings, ready to approve."}

	first := superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@2026-12-09T09:35:54Z",
		Machine: "box", Session: "worker1", To: "conv1"}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 || len(kept) != 1 {
		t.Fatalf("first review reserve: out=%d kept=%d err=%v", len(out), len(kept), err)
	}

	// The ordinary same-answer repeat is still deduplicated (#11614), even with a
	// moved sweep timestamp: the review Key is not news unless the wake is a park hit.
	repeat := first
	repeat.Key = "review@2026-12-09T09:36:00Z"
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{repeat}, now.Add(time.Minute))
	if err != nil || len(out) != 0 {
		t.Fatalf("same-answer review repeat must stay deduped: out=%d err=%v", len(out), err)
	}

	// A watch-hit review is a new external event: its new round Key changes the hash.
	watchWake := superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@2026-12-09T11:22:28Z",
		Machine: "box", Session: "worker1", To: "conv1", ParkWake: true}
	out, kept, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{watchWake}, now.Add(47*time.Minute))
	if err != nil || len(out) != 1 || len(kept) != 1 {
		t.Fatalf("park-wake review must be admitted despite identical answer: out=%d kept=%d err=%v", len(out), len(kept), err)
	}

	// The park-wake's own repeat within the same round stays idempotent.
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{watchWake}, now.Add(48*time.Minute))
	if err != nil || len(out) != 0 {
		t.Fatalf("same park-wake round repeat must be deduped: out=%d err=%v", len(out), err)
	}
}

// The ParkWake marker survives digest merging, so a wake coalesced with a sibling
// still carries its new-round identity to the fingerprint.
func TestParkWakeMarkerMergesIntoCoalescedSignal(t *testing.T) {
	cur := superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@old", ParkWake: true}
	got := mergeTwoSignals(cur, superviseSignal{Todo: "todo_watch", Kind: sigReview, Key: "review@new"})
	if !got.ParkWake {
		t.Fatal("merge dropped the ParkWake marker")
	}
}

// The marker survives durable relay/outbox JSON and defaults to false for rows
// written by older hubs (rolling upgrade).
func TestParkWakeJSONRoundTrip(t *testing.T) {
	raw, err := json.Marshal(superviseSignal{Todo: "t", Kind: sigReview, Key: "k", ParkWake: true})
	if err != nil {
		t.Fatal(err)
	}
	var got superviseSignal
	if err := json.Unmarshal(raw, &got); err != nil || !got.ParkWake {
		t.Fatalf("park wake round trip: %+v err=%v", got, err)
	}
	var legacy superviseSignal
	if err := json.Unmarshal([]byte(`{"Todo":"t","Kind":"review","Key":"k"}`), &legacy); err != nil || legacy.ParkWake {
		t.Fatalf("legacy signal must default ParkWake false: %+v err=%v", legacy, err)
	}
}

// wakeParkWatch itself tags the review it raises as a park wake, so the marker is
// present before gathering, persistence and dedup see the signal (#26188).
func TestWakeParkWatchTagsReviewAsParkWake(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	parkAt := time.Now().UTC()
	if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: parkAt, Verdict: reviewParked, Until: parkAt.Add(time.Hour),
			Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "x", Trigger: "changed"}}})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: task.ID, ParkAt: parkAt}, parkWatchObservation{Hit: true})

	b := &s.supervise
	b.mu.Lock()
	g, ok := b.pending[task.ID+"|"+sigReview]
	b.mu.Unlock()
	if !ok {
		t.Fatal("wakeParkWatch did not gather a sigReview")
	}
	if !g.ParkWake {
		t.Fatal("wakeParkWatch review missing ParkWake marker")
	}
}

// applyParkWakeOn (a named external reply waking a someone_else park) is the same
// external-event review round as a watch hit: its review must carry ParkWake so
// an unchanged worker answer cannot swallow it (#26188 ma-review).
func TestApplyParkWakeOnTagsReviewAsParkWake(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	parkAt := time.Now().UTC()
	wakeOn := &schedule.TaskWakeOn{Source: "larkx", Chat: "c1", Since: parkAt.Add(-time.Hour)}
	if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{
			At: parkAt, Verdict: reviewParked, WaitingOn: parkSomeoneElse,
			Evidence: &ParkEvidence{Kind: "wake_on", WakeOn: wakeOn},
		})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.applyParkWakeOn(t.Context(), task.ID, parkAt, wakeOn,
		&schedule.TaskWakeReplies{At: time.Now(), IDs: []string{"m1"}, Text: "done"}, time.Now())

	b := &s.supervise
	b.mu.Lock()
	g, ok := b.pending[task.ID+"|"+sigReview]
	b.mu.Unlock()
	if !ok {
		t.Fatal("applyParkWakeOn did not gather a sigReview")
	}
	if !g.ParkWake {
		t.Fatal("applyParkWakeOn review missing ParkWake marker")
	}
}
