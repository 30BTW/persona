package supervisepure_test

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
)

// Whatever a review says, a recommendation only the owner may take is never taken for them: a deadline of the review's
// own is kept as a reminder, and none is added. Every other decision without a deadline is taken at the ordinary time
// unless the review says it cannot be undone, and one with a deadline does what the review said.
func TestDecisionDefault(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	after := now.Add(24 * time.Hour)
	rapid.Check(t, func(r *rapid.T) {
		var asked time.Time
		if rapid.Bool().Draw(r, "deadline named") {
			asked = now.Add(time.Duration(rapid.IntRange(1, 720).Draw(r, "hours")) * time.Hour)
		}
		reversible := rapid.SampledFrom([]*bool{nil, new(bool), func() *bool { v := true; return &v }()}).Draw(r, "reversible")
		cardOnly, ownerOnly := rapid.Bool().Draw(r, "card only"), rapid.Bool().Draw(r, "owner only")
		at, taken := supervisepure.DecisionDefault(asked, reversible, cardOnly, ownerOnly, after)
		if (cardOnly || ownerOnly) && taken {
			r.Fatal("taken by default although only the owner may take it")
		}
		want := asked
		switch {
		case cardOnly:
			want = time.Time{}
		case asked.IsZero() && !ownerOnly:
			want = after
		}
		if !at.Equal(want) {
			r.Fatalf("deadline %v, want %v", at, want)
		}
		if saidNo := reversible != nil && !*reversible; !cardOnly && !ownerOnly && taken != (!saidNo && (reversible != nil || asked.IsZero())) {
			r.Fatalf("taken %v for reversible %v, deadline named %v", taken, reversible, !asked.IsZero())
		}
	})
}

// What task_review answers about a card that grants execution never says a default is taken or that it cannot be undone,
// held for a briefing or not; a card that grants nothing keeps its words.
func TestReplyAboutAGrant(t *testing.T) {
	const why = "only the user's own press grants execution"
	reply := func(deadline string, grants, held bool) string {
		return supervisepure.NeedsUserReviewReply("todo_1", deadline, why, "", "", "", false, grants, false, false, held, false, false, "", false, true, false, 0, 0, 0)
	}
	const later, taken = "12-25 09:00", "a reversible default is taken"
	if got := reply("", true, true); strings.Contains(got, taken) || !strings.Contains(got, why) {
		t.Errorf("held: %q", got)
	}
	if got := reply(later, true, false); strings.Contains(got, "cannot be undone") || !strings.Contains(got, why) {
		t.Errorf("not held: %q", got)
	}
	if got := reply(later, false, false); !strings.Contains(got, "cannot be undone") {
		t.Errorf("a card that grants nothing: %q", got)
	}
	if got := reply("", false, true); !strings.Contains(got, taken) {
		t.Errorf("held without a grant: %q", got)
	}
}
