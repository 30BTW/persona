package sessioncache

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// DecodeArchived decodes EventFleetArchived params.
func DecodeArchived(params []byte) (assistantwire.FleetArchived, bool) {
	var p assistantwire.FleetArchived
	return p, json.Unmarshal(params, &p) == nil
}

// DecodeArchivedPatch decodes EventFleetArchivedPatch params.
func DecodeArchivedPatch(params []byte) (assistantwire.FleetArchivedPatch, error) {
	var p assistantwire.FleetArchivedPatch
	return p, json.Unmarshal(params, &p)
}

// TakeArchived updates a machine's archived rows, index, owner, and patch baseline.
func TakeArchived(
	rows *[]proto.Session,
	at *map[string]int,
	by *string,
	state *ArchivedList,
	epoch *byte,
	manager string,
	list []proto.Session,
	incomplete bool,
) {
	list = NormalizeLegacyOrigins(list)
	if incomplete && *by == manager {
		list = MergeIncompleteArchived(list, *rows)
	}
	*rows, *at, *by = list, ArchivedIndex(list), manager
	state.Take(epoch, manager, incomplete)
}

// ApplyArchivedPatch applies p onto rows/at if state accepts it, returning whether
// the patch applied or whether a resync was already asked on epoch.
func ApplyArchivedPatch(
	rows *[]proto.Session,
	at *map[string]int,
	state *ArchivedList,
	epoch *byte,
	manager string,
	p assistantwire.FleetArchivedPatch,
) (applied, asked bool) {
	if state.Asked(epoch) {
		return false, true
	}
	p.Upsert = NormalizeLegacyOrigins(p.Upsert)
	next, nextAt, ok := state.Apply(epoch, manager, *rows, *at, p)
	if !ok {
		return false, false
	}
	*rows, *at = next, nextAt
	return true, false
}

// ArchivedList tracks the Hub's incremental patch baseline for a machine's
// archived rows (EventFleetArchived / EventFleetArchivedPatch).
type ArchivedList struct {
	epoch   *byte
	manager string
	ready   bool
	patches int
	asked   bool
}

// Reset clears the archived patch baseline so no patch applies until a fresh
// complete EventFleetArchived snapshot arrives.
func (a *ArchivedList) Reset() { *a = ArchivedList{} }

// Take records a full EventFleetArchived baseline from manager on handshake
// epoch. Incomplete deliveries merge into retained rows and never establish a
// patch baseline.
func (a *ArchivedList) Take(epoch *byte, manager string, incomplete bool) {
	if incomplete {
		*a = ArchivedList{epoch: epoch, manager: manager}
		return
	}
	*a = ArchivedList{epoch: epoch, manager: manager, ready: true}
}

// Asked reports whether a full archived resync has already been requested on
// handshake epoch and has not yet arrived.
func (a *ArchivedList) Asked(epoch *byte) bool { return a.epoch == epoch && a.asked }

// Lost clears the baseline after an inapplicable patch on handshake epoch and
// records whether EventFleetArchivedResync was sent.
func (a *ArchivedList) Lost(epoch *byte, asked bool) { *a = ArchivedList{epoch: epoch, asked: asked} }

// Apply validates p against the recorded baseline and builds a new immutable
// archived slice and index without mutating current. It returns ok=false if
// epoch, manager, patch base, or row IDs do not match cleanly.
func (a *ArchivedList) Apply(
	epoch *byte,
	manager string,
	current []proto.Session,
	currentAt map[string]int,
	p assistantwire.FleetArchivedPatch,
) (next []proto.Session, nextAt map[string]int, ok bool) {
	if !a.ready || a.epoch != epoch || a.manager != manager || p.Base == nil || *p.Base != a.patches {
		return nil, nil, false
	}
	removeSet := make(map[string]struct{}, len(p.Remove))
	for _, rid := range p.Remove {
		id := string(rid)
		if id == "" {
			return nil, nil, false
		}
		if _, dup := removeSet[id]; dup {
			return nil, nil, false
		}
		if _, exists := currentAt[id]; !exists {
			return nil, nil, false
		}
		removeSet[id] = struct{}{}
	}
	upsertByID := make(map[string]proto.Session, len(p.Upsert))
	for i := range p.Upsert {
		id := p.Upsert[i].SessionID
		if id == "" {
			return nil, nil, false
		}
		if _, dup := upsertByID[id]; dup {
			return nil, nil, false
		}
		if _, removed := removeSet[id]; removed {
			return nil, nil, false
		}
		upsertByID[id] = p.Upsert[i]
	}
	next = make([]proto.Session, 0, max(0, len(current)-len(removeSet)+len(p.Upsert)))
	consumed := make(map[string]struct{}, len(upsertByID))
	for i := range current {
		id := current[i].SessionID
		if _, removed := removeSet[id]; removed {
			continue
		}
		if updated, ok := upsertByID[id]; ok {
			next = append(next, updated)
			consumed[id] = struct{}{}
			continue
		}
		next = append(next, current[i])
	}
	for i := range p.Upsert {
		id := p.Upsert[i].SessionID
		if _, done := consumed[id]; !done {
			next = append(next, p.Upsert[i])
		}
	}
	a.patches++
	return next, ArchivedIndex(next), true
}
