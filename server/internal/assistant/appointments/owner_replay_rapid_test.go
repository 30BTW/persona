package appointments

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

// TestAppointmentOwnerReplayRapid varies the installation, revision, request,
// navigation and replay order around one owner intent. Only the original
// request from the same installation can be redeemed once; a foreign
// installation never reaches the weekly review conversation.
func TestAppointmentOwnerReplayRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC().Truncate(time.Second)
		owner := assistantwire.AppointmentInstallation{
			Extension: "weekly-review", StorageID: "weekly-review", InstalledAt: now.Add(-time.Hour),
		}
		trusted := rapid.Bool().Draw(rt, "trusted-builtin")
		review := rapid.Bool().Draw(rt, "review-owner")
		revision := db.AppointmentRevision{
			Owner: owner, Version: "1.0.0", UpdatedAt: now,
			TrustedBuiltin: trusted, ReviewOwner: review,
		}
		row := db.TodoAppointment{Owner: owner, Ref: wire.AppointmentRef("2026-W52"), Binding: "binding-1", UpdatedAt: now}
		book := &wire.AppointmentBookParams{
			ExternalRef: row.Ref, Binding: row.Binding,
			DueAt: now.Add(time.Hour), ExpectedDueAt: now.Add(time.Hour),
		}

		ask := proposal{Owner: row.Owner, Request: *book, UpdatedAt: row.UpdatedAt.UTC()}
		ctx := db.WithAppointmentScope(t.Context(), revision, "", "", false)
		authorized := trusted || review
		if !authorized {
			if _, _, err := AuthorizeOwner(revision, row, book, nil); err == nil {
				rt.Fatal("unproven revision issued an approval")
			}
			return
		}
		mint := func() (wire.AppointmentApprovalID, func()) {
			rt.Helper()
			id, revoke, err := AuthorizeOwner(revision, row, book, nil)
			if err != nil {
				rt.Fatal(err)
			}
			return id, revoke
		}

		// The original request redeems exactly once; replay fails.
		id, revoke := mint()
		defer revoke()
		decision, err := redeemOwner(ctx, id, ask)
		if err != nil || decision.expires.IsZero() {
			rt.Fatalf("original request did not redeem once: %+v %v", decision, err)
		}
		if _, err := redeemOwner(ctx, id, ask); err == nil {
			rt.Fatal("replay redeemed the same intent twice")
		}

		// A foreign revision cannot redeem its own fresh intent.
		foreign := revision
		foreign.Owner.StorageID = "other-installation"
		foreignCtx := db.WithAppointmentScope(t.Context(), foreign, "", "", false)
		idForeign, revokeForeign := mint()
		defer revokeForeign()
		if _, err := redeemOwner(foreignCtx, idForeign, ask); err == nil {
			rt.Fatal("foreign installation redeemed the intent")
		}

		// A changed request is rejected even with the same revision.
		changed := ask
		changed.Request.DueAt = changed.Request.DueAt.Add(time.Minute)
		idChanged, revokeChanged := mint()
		defer revokeChanged()
		if _, err := redeemOwner(ctx, idChanged, changed); err == nil {
			rt.Fatal("altered request redeemed the intent")
		}

		// An expired intent is rejected.
		idExpired, revokeExpired := mint()
		defer revokeExpired()
		intents.Store(idExpired, ownerIntent{revision: revision, request: ask, expires: now.Add(-time.Second)})
		if _, err := redeemOwner(ctx, idExpired, ask); err == nil {
			rt.Fatal("expired intent redeemed")
		}

		// Navigation to a valid week is only granted to ReviewOwner of the
		// row's own installation; TrustedBuiltin alone keeps the generic call.
		navigation := rapid.SampledFrom([]string{"", "2026-W52", "not-a-week"}).Draw(rt, "navigation")
		origin := callOrigin(ctx, row, wire.AppointmentRef(navigation))
		wantReview := review && revision.Owner == row.Owner &&
			extwire.ValidReviewWeek(orDefault(navigation, string(row.Ref)))
		if (origin.review != "") != wantReview {
			rt.Fatalf("navigation=%q review=%q want=%v", navigation, origin.review, wantReview)
		}
		otherRow := row
		otherRow.Owner = assistantwire.AppointmentInstallation{Extension: "other", StorageID: "other", InstalledAt: now}
		if other := callOrigin(ctx, otherRow, "2026-W52"); other.review != "" {
			rt.Fatalf("foreign row entered the weekly conversation: %+v", other)
		}
	})
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
