package ledger

import (
	"encoding/json"
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const CurrentProvenanceCacheVersion = 1

type ProvenanceCacheReport struct {
	Skipped                  bool     `json:"skipped,omitempty"`
	VersionFrom              int      `json:"version_from"`
	VersionTo                int      `json:"version_to"`
	RulesScanned             int      `json:"rules_scanned"`
	RulesUpdated             int      `json:"rules_updated"`
	HydratedWeeksRemoved     int      `json:"hydrated_weeks_removed"`
	HydratedScenesRemoved    int      `json:"hydrated_scenes_removed"`
	PromotionBasesUpdated    int      `json:"promotion_bases_updated"`
	PreservedUnresolvableIDs []string `json:"preserved_unresolvable_ids,omitempty"`
}

func EnsureProvenanceCache(ls *State, st *store.State) ProvenanceCacheReport {
	rep, _ := ensureProvenanceCache(ls, st, false, nil, nil)
	return rep
}

func RecomputeProvenanceCache(ls *State, st *store.State) ProvenanceCacheReport {
	rep, _ := ensureProvenanceCache(ls, st, true, nil, nil)
	return rep
}

func RecomputeProvenanceCacheForSessions(ls *State, st *store.State, changedSessions, affectedEntries map[string]bool) (ProvenanceCacheReport, []store.ProvenanceChange) {
	return ensureProvenanceCache(ls, st, true, changedSessions, affectedEntries)
}

func resolveMergedLiveEntry(st *store.State, e *entry.Entry) *entry.Entry {
	for step := 0; step < 8 && st != nil && e != nil && !e.Live() && e.MergedInto != ""; step++ {
		next := st.Entries[e.MergedInto]
		if next == nil {
			return nil
		}
		e = next
	}
	return e
}

type ruleProvSnap struct {
	W  []string        `json:"w,omitempty"`
	S  []string        `json:"s,omitempty"`
	PB *PromotionBasis `json:"pb,omitempty"`
}

func ruleProvenanceJSON(r *LedgerRule) json.RawMessage {
	raw, _ := json.Marshal(ruleProvSnap{W: r.HydratedWeeks, S: r.HydratedSceneTypes, PB: r.PromotionBasis})
	return raw
}

// ApplyProvenanceCacheJournal applies (reverse=false) or reverts (reverse=true) recorded rule
// snapshots via CAS, counting and listing both conflicts and missing rule IDs.
func ApplyProvenanceCacheJournal(ls *State, journal store.SessionBackfillJournal, reverse, dryRun bool) (applied, already, conflict, missing int, conflictIDs, missingIDs []string) {
	if ls == nil {
		return
	}
	for _, rc := range journal.RuleChanges {
		r := ls.Rules[rc.ID]
		if r == nil {
			missing++
			missingIDs = append(missingIDs, rc.ID)
			continue
		}
		expect, target := rc.Before, rc.After
		if reverse {
			expect, target = rc.After, rc.Before
		}
		cur := ruleProvenanceJSON(r)
		switch {
		case store.JSONBytesEqual(cur, expect):
			if !dryRun {
				var snap ruleProvSnap
				if json.Unmarshal(target, &snap) == nil {
					r.HydratedWeeks, r.HydratedSceneTypes, r.PromotionBasis = snap.W, snap.S, snap.PB
				}
			}
			applied++
		case store.JSONBytesEqual(cur, target):
			already++
		default:
			conflict++
			conflictIDs = append(conflictIDs, rc.ID)
		}
	}
	if !dryRun && conflict == 0 && journal.LedgerCacheFrom != journal.LedgerCacheTo {
		from, to := journal.LedgerCacheFrom, journal.LedgerCacheTo
		if reverse {
			from, to = to, from
		}
		if ls.ProvenanceCacheVersion == from {
			ls.ProvenanceCacheVersion = to
		}
	}
	sort.Strings(conflictIDs)
	sort.Strings(missingIDs)
	return
}

func ruleTouchesAffected(r *LedgerRule, st *store.State, backingIdx *backingEntryIndex, changedSessions, affectedEntries map[string]bool) bool {
	check := func(rawID string) bool {
		b := BaseEntryID(rawID)
		if affectedEntries[b] {
			return true
		}
		e := resolveMergedLiveEntry(st, st.Entries[b])
		if e == nil {
			return false
		}
		if affectedEntries[e.ID] || slices.ContainsFunc(e.Members, func(mid string) bool { return affectedEntries[mid] }) {
			return true
		}
		return slices.ContainsFunc(st.EntryEvidence(e), func(ev entry.Evidence) bool {
			return changedSessions[store.SeenSessionKeyFromRef(ev.Ref)]
		})
	}
	if slices.ContainsFunc(slices.Concat(r.EvidenceIDs, r.ViolationIDs, r.BoundClasses), check) {
		return true
	}
	return backingIdx != nil && r.ID != "" && slices.ContainsFunc(backingIdx.byRef[r.ID], func(e *entry.Entry) bool { return check(e.ID) })
}

func resolveRuleIDs(st *store.State, ids []string) ([]string, bool) {
	if len(ids) == 0 || st == nil {
		return ids, false
	}
	out, missing := make([]string, 0, len(ids)), false
	for _, raw := range ids {
		if e := resolveMergedLiveEntry(st, st.Entries[BaseEntryID(raw)]); e == nil {
			missing, out = true, append(out, raw)
		} else {
			out = append(out, e.ID)
		}
	}
	return out, missing
}

func ensureProvenanceCache(ls *State, st *store.State, force bool, changedSessions, affectedEntries map[string]bool) (ProvenanceCacheReport, []store.ProvenanceChange) {
	var rep ProvenanceCacheReport
	if ls == nil {
		rep.Skipped = true
		return rep, nil
	}
	selective := changedSessions != nil || affectedEntries != nil
	rep.VersionFrom, rep.VersionTo = ls.ProvenanceCacheVersion, ls.ProvenanceCacheVersion
	if (!force && ls.ProvenanceCacheVersion >= CurrentProvenanceCacheVersion) || (selective && len(changedSessions) == 0 && len(affectedEntries) == 0) {
		rep.Skipped = true
		return rep, nil
	}
	ids := make([]string, 0, len(ls.Rules))
	for id := range ls.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var backingIdx *backingEntryIndex
	var idxBatch *exportBatchCtx
	if st != nil {
		idxBatch = newIndexOnlyBatchCtx(ls, st, "", DefaultPolicy())
		backingIdx = idxBatch.backingIdx
	}

	var changes []store.ProvenanceChange
	for _, id := range ids {
		r := ls.Rules[id]
		if r == nil || (selective && !ruleTouchesAffected(r, st, backingIdx, changedSessions, affectedEntries)) {
			continue
		}
		rep.RulesScanned++
		beforeRaw := ruleProvenanceJSON(r)
		oldWeeks, oldScenes, oldPB := slices.Clone(r.HydratedWeeks), slices.Clone(r.HydratedSceneTypes), r.PromotionBasis

		probe := *r
		probe.HydratedWeeks, probe.HydratedSceneTypes, probe.PromotionBasis = nil, nil, nil
		var missEv, missBound, missViol bool
		probe.EvidenceIDs, missEv = resolveRuleIDs(st, r.EvidenceIDs)
		probe.BoundClasses, missBound = resolveRuleIDs(st, r.BoundClasses)
		probe.ViolationIDs, missViol = resolveRuleIDs(st, r.ViolationIDs)
		resolvedRoots := backingEntriesForRuleWithIndex(&probe, st, backingIdx)
		if st != nil && (missEv || missBound || missViol || len(resolvedRoots) == 0) && len(r.EvidenceIDs)+len(r.BoundClasses)+len(r.ViolationIDs) > 0 && (len(oldWeeks) > 0 || len(oldScenes) > 0) {
			rep.PreservedUnresolvableIDs = append(rep.PreservedUnresolvableIDs, id)
			continue
		}
		if st != nil {
			hydrateRuleWithIndex(&probe, st, backingIdx)
		}
		r.HydratedWeeks, r.HydratedSceneTypes = probe.HydratedWeeks, probe.HydratedSceneTypes

		pbChanged := false
		if oldPB != nil {
			rebuilt := &PromotionBasis{Method: oldPB.Method}
			if st != nil && (len(resolvedRoots) > 0 || len(probe.BoundClasses) > 0) {
				if len(probe.BoundClasses) > 0 {
					v07 := CollectRuleProvenanceV07(&probe, st)
					rebuilt.ISOWeeks, rebuilt.SceneTypes, rebuilt.QuoteIDs = len(v07.UserWeeks), slices.Clone(v07.SceneTypes), slices.Clone(v07.QuoteIDs)
				} else {
					prov := collectRuleProvenanceWith(&probe, st, idxBatch)
					rebuilt.ISOWeeks, rebuilt.SceneTypes, rebuilt.QuoteIDs = len(prov.UserWeeks), slices.Clone(prov.SceneTypes), slices.Clone(prov.QuoteIDs)
				}
			} else {
				rebuilt.ISOWeeks, rebuilt.SceneTypes, rebuilt.QuoteIDs = len(r.HydratedWeeks), slices.Clone(r.HydratedSceneTypes), slices.Clone(oldPB.QuoteIDs)
			}
			r.PromotionBasis = rebuilt
			if oldPB.ISOWeeks != rebuilt.ISOWeeks || !slices.Equal(oldPB.SceneTypes, rebuilt.SceneTypes) || !slices.Equal(oldPB.QuoteIDs, rebuilt.QuoteIDs) {
				pbChanged = true
				rep.PromotionBasesUpdated++
			}
		}

		if !slices.Equal(oldWeeks, r.HydratedWeeks) || !slices.Equal(oldScenes, r.HydratedSceneTypes) || pbChanged {
			rep.RulesUpdated++
			rep.HydratedWeeksRemoved += countRemoved(oldWeeks, r.HydratedWeeks)
			rep.HydratedScenesRemoved += countRemoved(oldScenes, r.HydratedSceneTypes)
			if selective {
				changes = append(changes, store.ProvenanceChange{ID: id, Before: beforeRaw, After: ruleProvenanceJSON(r)})
			}
		}
	}

	if ls.ProvenanceCacheVersion < CurrentProvenanceCacheVersion {
		ls.ProvenanceCacheVersion = CurrentProvenanceCacheVersion
	}
	rep.VersionTo = ls.ProvenanceCacheVersion
	sort.Strings(rep.PreservedUnresolvableIDs)
	return rep, changes
}

func countRemoved(before, after []string) int {
	n := 0
	for _, s := range before {
		if !slices.Contains(after, s) {
			n++
		}
	}
	return n
}
