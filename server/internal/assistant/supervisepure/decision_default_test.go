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
		return supervisepure.NeedsUserReviewReply("todo_1", deadline, why, "", "", "", false, grants, false, false, false, held, false, false, "", false, true, false, 0, 0, 0)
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

// Keeping a decision waiting drops only the deadline nobody asked for. One the review named stays as a reminder, and a
// decision the owner does not keep waiting is as it was.
func TestOwnerWaits(t *testing.T) {
	asked := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	ordinary := asked.Add(24 * time.Hour)
	for _, c := range []struct {
		name            string
		asked, at, want time.Time
		waits           bool
	}{
		{"kept waiting, no deadline named", time.Time{}, ordinary, time.Time{}, true},
		{"kept waiting, a deadline named", asked, asked, asked, true},
		{"taken by default, no deadline named", time.Time{}, ordinary, ordinary, false},
		{"taken by default, a deadline named", asked, asked, asked, false},
	} {
		if at, waits := supervisepure.OwnerWaits(c.asked, c.at, c.waits); !at.Equal(c.want) || waits != c.waits {
			t.Errorf("%s: %v %v, want %v", c.name, at, waits, c.want)
		}
	}
	if got := supervisepure.NoDefaultReason(false, "another reason"); got != "another reason" {
		t.Errorf("a decision not kept waiting: %q", got)
	}
}

// What task_review answers about a decision the owner keeps waiting: a reminder at its deadline is promised only while the
// decision is with them, held for a briefing or not, and no default is mentioned.
func TestReplyAboutOneTheOwnerKeepsWaiting(t *testing.T) {
	why := supervisepure.NoDefaultReason(true, "another reason")
	for _, held := range []bool{false, true} {
		for _, deadline := range []string{"", "12-25 09:00"} {
			got := supervisepure.NeedsUserReviewReply("todo_1", deadline, why, "", "", "", true, false, true, false, false, held, false, false, "", false, true, false, 0, 0, 0)
			if !strings.Contains(got, "keeps priority and acceptance decisions waiting") || !strings.Contains(got, "back to you to confirm its facts still hold") {
				t.Errorf("held %v, deadline %q: %s", held, deadline, got)
			}
			if strings.Contains(got, "reminded only if it is still waiting for them then") != (deadline != "") {
				t.Errorf("held %v, deadline %q: the reminder: %s", held, deadline, got)
			}
			for _, words := range []string{"only reminded again", "takes the recommendation", "default is taken", "cannot be undone"} {
				if strings.Contains(got, words) {
					t.Errorf("held %v, deadline %q: it says %q: %s", held, deadline, words, got)
				}
			}
		}
	}
}
