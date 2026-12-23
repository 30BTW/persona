package db

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTimelineTurnJudgmentsRoundTripAndPrune(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-95 * 24 * time.Hour)

	const (
		machine = wireids.MachineID("m-test")
		session = wireids.SessionID("chat-1")
	)

	rows := []TimelineTurnJudgment{
		{
			MachineID:     machine,
			SessionID:     session,
			History:       "h1",
			ItemID:        proto.UserInputItemID("u1#0"),
			Seq:           1,
			ContentHash:   "hash-1",
			PromptVersion: 1,
			ModelFP:       "fp-a",
			Marks:         []string{proto.MarkDecision},
			Reason:        "User picked Option B.",
			JudgedAt:      now,
		},
		{
			MachineID:     machine,
			SessionID:     session,
			History:       "h1",
			ItemID:        proto.UserInputItemID("u2#0"),
			Seq:           3,
			ContentHash:   "hash-2",
			PromptVersion: 1,
			ModelFP:       "fp-a",
			Marks:         nil, // ordinary turn cached with empty marks
			JudgedAt:      old,
		},
		{
			// Separate history token (e.g. after rewind) must stay isolated.
			MachineID:     machine,
			SessionID:     session,
			History:       "h2",
			ItemID:        proto.UserInputItemID("u1#0"),
			Seq:           1,
			ContentHash:   "hash-1-rewound",
			PromptVersion: 1,
			ModelFP:       "fp-a",
			Marks:         []string{proto.MarkConclusion},
			JudgedAt:      now,
		},
	}
	if err := d.UpsertTimelineTurnJudgments(ctx, rows); err != nil {
		t.Fatalf("UpsertTimelineTurnJudgments: %v", err)
	}

	got, err := d.TimelineTurnJudgments(ctx, machine, session, "h1")
	if err != nil {
		t.Fatalf("TimelineTurnJudgments(h1): %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("h1 count = %d, want 2: %+v", len(got), got)
	}
	r1 := got["u1#0"]
	if !slices.Equal(r1.Marks, []string{proto.MarkDecision}) || r1.ContentHash != "hash-1" || r1.PromptVersion != 1 || r1.Reason != "User picked Option B." {
		t.Fatalf("u1#0 = %+v", r1)
	}
	r2 := got["u2#0"]
	if len(r2.Marks) != 0 || r2.ContentHash != "hash-2" {
		t.Fatalf("u2#0 = %+v", r2)
	}

	// Upsert updates existing row in place on content/prompt change.
	if err := d.UpsertTimelineTurnJudgments(ctx, []TimelineTurnJudgment{{
		MachineID:     machine,
		SessionID:     session,
		History:       "h1",
		ItemID:        proto.UserInputItemID("u1#0"),
		Seq:           1,
		ContentHash:   "hash-1-v2",
		PromptVersion: 2,
		ModelFP:       "fp-b",
		Marks:         []string{proto.MarkDecision, proto.MarkConclusion},
		Reason:        "Finalized plan and summary.",
		JudgedAt:      now,
	}}); err != nil {
		t.Fatalf("UpsertTimelineTurnJudgments update: %v", err)
	}
	got, err = d.TimelineTurnJudgments(ctx, machine, session, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got["u1#0"].Marks, []string{proto.MarkDecision, proto.MarkConclusion}) || got["u1#0"].PromptVersion != 2 {
		t.Fatalf("updated u1#0 = %+v", got["u1#0"])
	}

	// Rewound history h2 stays unaffected.
	gotH2, err := d.TimelineTurnJudgments(ctx, machine, session, "h2")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotH2) != 1 || !slices.Equal(gotH2["u1#0"].Marks, []string{proto.MarkConclusion}) {
		t.Fatalf("h2 = %+v", gotH2)
	}

	// Prune older than 90 days drops u2#0 and keeps fresh rows.
	pruned, err := d.PruneTimelineTurnJudgments(ctx, now.Add(-90*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneTimelineTurnJudgments: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
	got, err = d.TimelineTurnJudgments(ctx, machine, session, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["u1#0"].ItemID != "u1#0" {
		t.Fatalf("after prune h1 = %+v", got)
	}
}

// A turn's judgment under an earlier history token is found for the same item, source, prompt and model only, the newest
// one, and moving it neither ages it nor replaces one the new token has (#39845).
func TestMoveTimelineTurnJudgmentsToANewToken(t *testing.T) {
	d, ctx := open(t), context.Background()
	const (
		machine = wireids.MachineID("m-move")
		session = wireids.SessionID("chat-move")
	)
	at := time.Now().UTC().Truncate(time.Second)
	row := func(history, item, hash, reason string, age time.Duration) TimelineTurnJudgment {
		return TimelineTurnJudgment{MachineID: machine, SessionID: session, History: history, ItemID: proto.UserInputItemID(item), Seq: 1,
			ContentHash: hash, PromptVersion: 2, ModelFP: "fp", Marks: []string{proto.MarkDecision}, Reason: reason, JudgedAt: at.Add(-age)}
	}
	otherPrompt, otherModel, otherSession := row("h1", "prompt", "p:0", "no", 0), row("h1", "model", "m:0", "no", 0), row("h1", "session", "s:0", "no", 0)
	otherPrompt.PromptVersion, otherModel.ModelFP, otherSession.SessionID = 1, "fp-old", "another chat"
	if err := d.UpsertTimelineTurnJudgments(ctx, []TimelineTurnJudgment{
		row("h1", "same", "a:0", "older", 2*time.Hour), row("h2", "same", "a:0", "newer", time.Hour),
		row("h1", "edited", "b:0", "no", 0), row("h1", "kept", "k:0", "from h1", 0), row("h3", "kept", "k:1", "already here", 0),
		row("h3", "current", "c:0", "h3's own", 0), otherPrompt, otherModel, otherSession,
	}); err != nil {
		t.Fatal(err)
	}
	var want []TimelineTurnJudgment
	for item, source := range map[string]string{"same": "a", "edited": "b2", "kept": "k", "current": "c", "prompt": "p", "model": "m", "session": "s"} {
		want = append(want, row("h3", item, source, "", 0))
	}
	found, err := d.EarlierTimelineTurnJudgments(ctx, want)
	if err != nil || len(found) != 2 || found["same"].Reason != "newer" || found["same"].History != "h2" || found["kept"].Reason != "from h1" {
		t.Fatalf("found %+v (err %v), want same from h2 and kept from h1", found, err)
	}
	same, kept := found["same"], found["kept"]
	same.Seq = 7
	if err := d.MoveTimelineTurnJudgments(ctx, "h3", []TimelineTurnJudgment{same, kept}); err != nil {
		t.Fatal(err)
	}
	got, err := d.TimelineTurnJudgments(ctx, machine, session, "h3")
	if err != nil || len(got) != 3 {
		t.Fatalf("under h3: %+v (err %v)", got, err)
	}
	if r := got["same"]; r.Reason != "newer" || r.Seq != 7 || !r.JudgedAt.Equal(at.Add(-time.Hour)) || r.ContentHash != "a:0" {
		t.Errorf("same = %+v, want h2's judgment with its own time", r)
	}
	if r := got["kept"]; r.Reason != "already here" {
		t.Errorf("kept = %+v, want the token's own judgment", r)
	}
	if left, err := d.TimelineTurnJudgments(ctx, machine, session, "h2"); err != nil || len(left) != 0 {
		t.Errorf("h2 still has %+v (err %v)", left, err)
	}
}
