//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
)

func TestSessionReviewTerminalAnswerRequiresMatchingDurableOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, requested, winning, delivery string
		accepted                           bool
	}{
		{"same dismiss", "dismiss", "dismiss", "", true},
		{"same sent report", sessionreview.ReviewAnswerSend, sessionreview.ReviewAnswerSend, sessionreview.ReviewDeliverySent, true},
		{"opposite decision", "dismiss", sessionreview.ReviewAnswerSend, sessionreview.ReviewDeliverySent, false},
		{"send without delivery receipt", sessionreview.ReviewAnswerSend, sessionreview.ReviewAnswerSend, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st := t.Context(), todoTestDB(t)
			first, replay := newSessionReviewFixtureOn(t, st), newSessionReviewFixtureOn(t, st)
			e := sessionReview{ID: sessionReviewPrefix + "competing", MachineID: sessionReviewMachine, SessionID: sessionReviewSource,
				State: sessionreview.Pending, StartedAt: time.Now().UTC(), Delivery: tc.delivery}
			if err := first.ft.s.sessionReviewComp().AddForTest(ctx, e); err != nil {
				t.Fatal(err)
			}
			// The request and the other manager's replay saw the same pending revision.
			if seen, _, err := replay.ft.s.sessionReviewComp().ForAnswer(ctx, e.ID); err != nil || seen.State != sessionreview.Pending {
				t.Fatalf("original inventory = %+v, %v", seen, err)
			}
			if err := first.ft.s.sessionReviewComp().FinishAnswerForTest(ctx, e, tc.winning); err != nil {
				t.Fatal(err)
			}
			err := replay.ft.s.sessionReviewComp().FinishAnswerForTest(ctx, e, tc.requested)
			if tc.accepted && err != nil || !tc.accepted && !errors.Is(err, sessionreview.ErrBookConflict) {
				t.Fatalf("concurrent outcome = %v, want accepted=%t", err, tc.accepted)
			}
			var doc sessionreview.BookDocument
			if _, err := st.Setting(ctx, sessionreview.BookSettingKey, &doc); err != nil {
				t.Fatal(err)
			}
			winner, ok := sessionreview.ByIDForTest(doc.Reviews, e.ID)
			want := sessionreview.ReviewStateDismissed
			if tc.winning == sessionreview.ReviewAnswerSend {
				want = sessionreview.ReviewStateSent
			}
			if !ok || doc.Revision != 2 || winner.State != want || winner.ResolvedAt == nil || winner.Delivery != tc.delivery {
				t.Fatalf("winning revision was overwritten: %+v", doc)
			}
			if calls := sessionReviewSendAttempts(replay.ft.f); len(calls) != 0 {
				t.Fatalf("acknowledging the winning revision sent to the node again: %+v", calls)
			}
		})
	}
}
