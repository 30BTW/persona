// Package reviewowner decides whether an installed extension may act as the
// weekly review owner. The host owns the legacy entry; an installation never
// grants the role by its id or by the pages its manifest happens to contain.
//
//persona:layer library
package reviewowner

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// reviewsContribution is the host-bound legacy entry for the weekly review
// page. Only modapi names it.
const reviewsContribution = "ui/reviews"

// Owner is the durable installation identity an appointment row is bound to.
func Owner(record extension.Record) assistantwire.AppointmentInstallation {
	return assistantwire.AppointmentInstallation{
		Extension:   wireids.ExtensionID(record.ID),
		StorageID:   wireids.ExtensionID(record.StorageKey()),
		InstalledAt: record.InstalledAt.UTC().Truncate(time.Microsecond),
	}
}

// Revision assembles the in-process appointment authority for one exact
// installation snapshot. sourceVerified is the host's ContributionProvider
// result; current says the snapshot is the enabled, problem-free revision the
// registry serves now. ReviewOwner is granted only when both hold and the
// host-bound review entry is declared by the complete manifest.
func Revision(record extension.Record, full *extension.Manifest, sourceVerified, current bool) db.AppointmentRevision {
	revision := db.AppointmentRevision{
		Owner:              Owner(record),
		Version:            record.Version,
		Source:             record.Source,
		BuiltinPredecessor: record.BuiltinPredecessor,
		UpdatedAt:          record.UpdatedAt.UTC().Truncate(time.Microsecond),
		TrustedBuiltin:     record.TrustedBuiltin(),
	}
	if current && sourceVerified && providesReviewsEntry(record, full) {
		revision.ReviewOwner = true
	}
	return revision
}

// providesReviewsEntry matches the installation id against the single
// host-owned alias that carries the reviews page over HTTP, then verifies the
// complete declaration. A package cannot select the entry itself. A
// contribution switched off in the UI only hides the page: it does not revoke
// the owner identity of existing appointments or calls, so the disabled
// contribution list is deliberately not part of this proof.
func providesReviewsEntry(record extension.Record, full *extension.Manifest) bool {
	if full == nil {
		return false
	}
	for _, alias := range modapi.ExtensionAliases() {
		if string(alias.ID) == record.ID && alias.RequiresHTTP &&
			slices.Contains(alias.Contributions, reviewsContribution) &&
			moduleslot.ProvidesModule(alias, full) {
			return true
		}
	}
	return false
}
