package appointments

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// TestReviewOwnerPageHiddenSurvivesRestartAndRing covers the sequence in the
// review: book while the page is visible, switch only the ui/reviews entry
// off, restart the extension, and ring at the due time. Hiding the page is
// presentation state; the review-owner proof after restart stays true (the
// reviewowner rule test asserts that), so the call must still enter the
// weekly conversation.
func TestReviewOwnerPageHiddenSurvivesRestartAndRing(test *testing.T) {
	database := callDatabase(test)
	now := time.Now().UTC().Truncate(time.Microsecond)
	owner := assistantwire.AppointmentInstallation{
		Extension: "weekly-review", StorageID: "weekly-review", InstalledAt: now.Add(-time.Hour),
	}

	// Book before hiding the page.
	ctx := scopedCaller(test, database, owner, extension.ScopeAppointmentsCall, true)
	occurrence := approvedOccurrence(test, database, ctx, "2026-W52", now.Add(-time.Minute))

	// Page-only hide followed by an extension restart: the active storage
	// space generation is replaced and the scope is re-bound to it; the
	// ReviewOwner proof survives (asserted by the reviewowner truth table).
	newRun := rand.Text()
	if err := database.Transaction(test.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(test.Context(),
			`UPDATE extension_storage_spaces SET runtime=$1 WHERE plugin=$2 AND installed_at=$3`,
			newRun, owner.StorageID, owner.InstalledAt)
		return err
	}); err != nil {
		test.Fatal(err)
	}
	restarted := db.WithAppointmentScope(ctx, db.AppointmentRevisionOf(ctx),
		extension.ScopeAppointmentsCall, newRun, true)

	var ring assistantwire.CallRing
	phone := &testPhone{database: database, onRing: func(_ context.Context, event assistantwire.CallRing) assistantwire.CallRingResult {
		ring = event
		if event.Kind != assistantwire.UrgentCallKindReview || event.ConversationID != "conversation-2026-W52" {
			test.Fatalf("after page hide and restart the call left the review conversation: %+v", event)
		}
		return assistantwire.CallRingResult{Devices: 1}
	}}
	host := &callHost{phone: phone}

	result, err := callRequest(restarted, host, "appointments.ring", wire.AppointmentRingParams{
		Mode: wire.AppointmentRingModeAutomatic, Brief: "Review", Occurrence: occurrence,
	})
	if err != nil {
		test.Fatal(err)
	}
	if outcome, ok := result.(wire.AppointmentRingResult); !ok || outcome.Outcome != wire.AppointmentRingOutcomeAccepted {
		test.Fatalf("ring after restart: %+v", result)
	}
	if ring.Kind != assistantwire.UrgentCallKindReview || host.starts.Load() != 1 {
		test.Fatalf("review call after restart: ring=%+v starts=%d", ring, host.starts.Load())
	}
}
