package updateprogram

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// approvalFor is how long the owner has to answer with a token.
const approvalFor = 15 * time.Minute

// Approval is one warning that installing a release leaves some clients behind, and the owner's answer to it. It holds
// for the release and the clients it was made for, and only while this very warning stands: one that went away and
// came back is another Approval, even with the same clients. So it is compared by pointer, never by content. The
// updater's lock guards it. The zero Approval is for no release and must not be used.
type Approval struct {
	selection Selection
	impact    ImpactSet
	token     string
	expires   time.Time
}

// NewApproval asks about installing r, which leaves the clients in impact behind.
func NewApproval(r *update.Published, impact ImpactSet) *Approval {
	return &Approval{selection: NewSelection(r), impact: impact}
}

// Covers says whether a still asks the right question about r: the same files and the same clients. A nil Approval
// covers nothing.
func (a *Approval) Covers(r *update.Published, impact ImpactSet) bool {
	return a != nil && SameCandidate(a.selection.release, r) && maps.Equal(a.impact, impact)
}

// Token is what the owner answers with. mint makes a new one when there is none or its time is over.
func (a *Approval) Token(now time.Time, mint func() string) string {
	if a.token == "" || !now.Before(a.expires) {
		a.token, a.expires = mint(), now.Add(approvalFor)
	}
	return a.token
}

// Spend takes the owner's answer: the same token cannot start another update.
func (a *Approval) Spend() { a.token = "" }

// Impact is the clients the warning is about.
func (a *Approval) Impact() ImpactSet { return a.impact }

// Allows says whether an update may go on after a check that found risk, when current is what the owner is asked now.
// Only a manual update that was started with an answer to current itself passes a warning. It does not decide about a
// hard block, which nobody can allow.
func (a *Approval) Allows(risk proto.HubUpgradeRisk, current *Approval, auto bool) bool {
	return risk != proto.HubUpgradeRiskClientCompatWarning || !auto && a != nil && a == current
}
