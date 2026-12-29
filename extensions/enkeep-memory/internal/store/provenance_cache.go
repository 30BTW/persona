package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const CurrentProvenanceCacheVersion = 1

// ProvenanceChange records before/after JSON snapshots of one modified entry or rule.
type ProvenanceChange struct {
	ID     string          `json:"id"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

func mergeUniqueSorted(dst, src []string) []string {
	for _, s := range src {
		if s != "" && !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	sort.Strings(dst)
	return dst
}

func countStateOwnerQuotes(st *State, lookup entry.SessionHintLookup) (defCounts, strictCounts entry.OwnerQuoteCounts) {
	if st == nil {
		return
	}
	st.ForEachEntryEvidence(
		func(e *entry.Entry) bool { return e.Live() },
		func(_ *entry.Entry, evs []entry.Evidence) {
			for _, ev := range evs {
				hint := entry.LookupSessionHint(lookup, ev.Ref)
				defCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileDefault))
				strictCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileStrict))
			}
		},
	)
	return
}

type ProvenanceCacheReport struct {
	Skipped                  bool                   `json:"skipped,omitempty"`
	VersionFrom              int                    `json:"version_from"`
	VersionTo                int                    `json:"version_to"`
	EntriesScanned           int                    `json:"entries_scanned"`
	EntriesUpdated           int                    `json:"entries_updated"`
	WeeksRemoved             int                    `json:"weeks_removed"`
	ScenesRemoved            int                    `json:"scenes_removed"`
	SummariesRebuilt         int                    `json:"summaries_rebuilt"`
	SummariesScrubbed        int                    `json:"summaries_scrubbed"`
	PreservedUnresolvableIDs []string               `json:"preserved_unresolvable_ids,omitempty"`
	OwnerQuotesDefault       entry.OwnerQuoteCounts `json:"owner_quotes_default"`
	OwnerQuotesStrict        entry.OwnerQuoteCounts `json:"owner_quotes_strict"`
}

func EnsureProvenanceCache(st *State) ProvenanceCacheReport {
	rep, _, _ := ensureProvenanceCacheWithMutator(st, false, nil, nil, nil)
	return rep
}

func RecomputeProvenanceCache(st *State) ProvenanceCacheReport {
	rep, _, _ := ensureProvenanceCacheWithMutator(st, true, nil, nil, nil)
	return rep
}

// RecomputeProvenanceCacheForSessions selectively recomputes ONLY entries touching changedSessions
// (and aggregate ancestors), rolling up members and preserving unresolvable entries.
func RecomputeProvenanceCacheForSessions(st *State, changedSessions map[string]bool) (ProvenanceCacheReport, []ProvenanceChange, map[string]bool) {
	return ensureProvenanceCacheWithMutator(st, true, nil, changedSessions, nil)
}

// RecomputeProvenanceCacheForEntries selectively recomputes the supplied entries and their ancestors.
func RecomputeProvenanceCacheForEntries(st *State, affectedEntries map[string]bool) (ProvenanceCacheReport, []ProvenanceChange, map[string]bool) {
	return ensureProvenanceCacheWithMutator(st, true, nil, nil, affectedEntries)
}

func (s *Store) EnsureProvenanceCacheLocked() ProvenanceCacheReport {
	if s == nil || s.S == nil {
		return ProvenanceCacheReport{Skipped: true}
	}
	rep, _, _ := ensureProvenanceCacheWithMutator(s.S, false, func(id string) *entry.Entry { return s.MutateEntry(id) }, nil, nil)
	return rep
}

type entryProvSnap struct {
	W []string             `json:"w,omitempty"`
	S []string             `json:"s,omitempty"`
	M *entry.MemberSummary `json:"m,omitempty"`
}

func entryProvenanceJSON(st *State, e *entry.Entry) json.RawMessage {
	w, s := st.EntryObservedProvenance(e)
	raw, _ := json.Marshal(entryProvSnap{W: w, S: s, M: st.MemberSummaryOf(e)})
	return raw
}

func AffectedEntriesForSessions(st *State, changed map[string]bool) map[string]bool {
	affected := map[string]bool{}
	if st == nil || len(changed) == 0 {
		return affected
	}
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		if slices.ContainsFunc(st.EntryEvidence(e), func(ev entry.Evidence) bool { return changed[SeenSessionKeyFromRef(ev.Ref)] }) {
			affected[id] = true
			continue
		}
		if ms := st.MemberSummaryOf(e); ms != nil {
			if raw, err := json.Marshal(ms); err == nil {
				s := string(raw)
				for sid := range changed {
					if strings.Contains(s, "agents/"+sid) {
						affected[id] = true
						break
					}
				}
			}
		}
	}
	expandAffectedAncestors(st, affected)
	return affected
}

func expandAffectedAncestors(st *State, affected map[string]bool) {
	for hop := 0; hop < 6; hop++ {
		added := false
		for id, e := range st.Entries {
			if e == nil || affected[id] {
				continue
			}
			if slices.ContainsFunc(slices.Concat(e.Members, e.Counters, []string{e.MergedInto}), func(r string) bool { return r != "" && affected[r] }) {
				affected[id], added = true, true
			}
		}
		if !added {
			break
		}
	}
}

func resolveMemberEntry(lookup func(string) *entry.Entry, id string) *entry.Entry {
	e := lookup(id)
	for step := 0; step < 8 && e != nil && !e.Live() && e.MergedInto != ""; step++ {
		if next := lookup(e.MergedInto); next != nil {
			e = next
		} else {
			break
		}
	}
	return e
}

func ensureProvenanceCacheWithMutator(st *State, force bool, mutate func(id string) *entry.Entry, changedSessions, affectedEntries map[string]bool) (ProvenanceCacheReport, []ProvenanceChange, map[string]bool) {
	var rep ProvenanceCacheReport
	if st == nil {
		rep.Skipped = true
		return rep, nil, nil
	}
	rep.VersionFrom, rep.VersionTo = st.ProvenanceCacheVersion, st.ProvenanceCacheVersion
	if (!force && st.ProvenanceCacheVersion >= CurrentProvenanceCacheVersion) ||
		(changedSessions != nil && len(changedSessions) == 0) ||
		(affectedEntries != nil && len(affectedEntries) == 0) {
		rep.Skipped = true
		return rep, nil, nil
	}

	var affected map[string]bool
	if changedSessions != nil {
		affected = AffectedEntriesForSessions(st, changedSessions)
	} else if affectedEntries != nil {
		affected = affectedEntries
		expandAffectedAncestors(st, affected)
	}
	hints := st.QuoteHintLookup()
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		if affected == nil || affected[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	rank := func(id string) int {
		if e := st.Entries[id]; e == nil || len(e.Members) == 0 {
			return 0
		} else if e.Grain == entry.Abstract {
			return 2
		}
		return 1
	}
	sort.SliceStable(ids, func(i, j int) bool { return rank(ids[i]) < rank(ids[j]) })

	var lookupCache *EntryLookupCache
	if st.coldStore != nil {
		lookupCache = newSummaryEntryLookupCache(st)
		defer lookupCache.Close()
	}
	lookup := func(id string) *entry.Entry {
		if lookupCache != nil {
			return lookupCache.Lookup(id)
		}
		return st.Entries[id]
	}

	var beforeSnaps map[string]json.RawMessage
	if changedSessions != nil {
		beforeSnaps = make(map[string]json.RawMessage, len(ids))
	}
	recordBefore := func(id string, e *entry.Entry) {
		if beforeSnaps != nil {
			if _, ok := beforeSnaps[id]; !ok {
				beforeSnaps[id] = entryProvenanceJSON(st, e)
			}
		}
	}

	targetOf := func(id string, e *entry.Entry) *entry.Entry {
		if mutate != nil {
			return mutate(id)
		}
		return e
	}
	recomputed := make(map[string]bool, len(ids))
	var collectMember func(mid string, probe *entry.Entry, seen map[string]bool) bool
	collectMember = func(mid string, probe *entry.Entry, seen map[string]bool) bool {
		if mid == "" || seen[mid] {
			return false
		}
		seen[mid] = true
		m := resolveMemberEntry(lookup, mid)
		if m == nil {
			return true
		}
		if recomputed[m.ID] && st.Entries[m.ID] == m && len(m.Members) > 0 {
			mw, ms := st.EntryObservedProvenance(m)
			probe.ObservedUserWeeks = mergeUniqueSorted(probe.ObservedUserWeeks, mw)
			probe.ObservedSceneTypes = mergeUniqueSorted(probe.ObservedSceneTypes, ms)
			return false
		}
		mEv := st.EntryEvidence(m)
		entry.AccumulateObservedProvenance(probe, mEv, hints)
		unresolvable := false
		for _, sub := range m.Members {
			unresolvable = collectMember(sub, probe, seen) || unresolvable
		}
		if len(mEv) == 0 && len(m.Members) == 0 {
			mw, ms := st.EntryObservedProvenance(m)
			return len(mw) > 0 || len(ms) > 0
		}
		return unresolvable
	}

	hasSummary := false
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		hasSummary = hasSummary || st.HasMemberSummary(e)
		rep.EntriesScanned++
		curWeeks, curScenes := st.EntryObservedProvenance(e)
		oldWeeks, oldScenes, ownEv := slices.Clone(curWeeks), slices.Clone(curScenes), st.EntryEvidence(e)
		if len(e.Members) == 0 && len(ownEv) == 0 && (len(oldWeeks) > 0 || len(oldScenes) > 0) {
			rep.PreservedUnresolvableIDs = append(rep.PreservedUnresolvableIDs, id)
			continue
		}
		probe := &entry.Entry{}
		entry.AccumulateObservedProvenance(probe, ownEv, hints)
		missingMember := false
		seenMembers := map[string]bool{id: true}
		for _, mid := range e.Members {
			if collectMember(mid, probe, seenMembers) {
				missingMember = true
			}
		}
		sort.Strings(probe.ObservedUserWeeks)
		sort.Strings(probe.ObservedSceneTypes)
		if missingMember && (len(oldWeeks) > 0 || len(oldScenes) > 0) {
			rep.PreservedUnresolvableIDs = append(rep.PreservedUnresolvableIDs, id)
			continue
		}
		recomputed[id] = true
		if !slices.Equal(oldWeeks, probe.ObservedUserWeeks) || !slices.Equal(oldScenes, probe.ObservedSceneTypes) {
			recordBefore(id, e)
			target := targetOf(id, e)
			target.ObservedUserWeeks, target.ObservedSceneTypes = probe.ObservedUserWeeks, probe.ObservedSceneTypes
			rep.EntriesUpdated++
			rep.WeeksRemoved += countRemovedStrings(oldWeeks, probe.ObservedUserWeeks)
			rep.ScenesRemoved += countRemovedStrings(oldScenes, probe.ObservedSceneTypes)
		}
	}

	if hasSummary {
		hot := make(map[string]bool, len(st.Entries))
		for id := range st.Entries {
			hot[id] = true
		}
		var allMerges []entry.PersonMerge
		mergesLoaded := false
		getAllMerges := func() []entry.PersonMerge {
			if !mergesLoaded {
				allMerges, mergesLoaded = mergePersonGroups(st.PersonMerges, graphPersonMerges(st)), true
			}
			return allMerges
		}
		for _, id := range ids {
			e := st.Entries[id]
			if e == nil || !st.HasMemberSummary(e) {
				continue
			}
			recordBefore(id, e)
			target := targetOf(id, e)
			if st.coldStore != nil || allSummaryMembersResolvable(lookup, e) {
				if ms := buildEntryMemberSummaryWith(st, hot, e, getAllMerges, lookup); ms != nil && !ms.IsEmpty() {
					internMemberSummary(ms)
					target.MemberSummary = ms
				} else {
					target.MemberSummary = nil
				}
				rep.SummariesRebuilt++
			} else if scrubMemberSummaryAutomated(st, target.MemberSummary) {
				rep.SummariesScrubbed++
			}
		}
	}

	if st.ProvenanceCacheVersion < CurrentProvenanceCacheVersion {
		st.ProvenanceCacheVersion = CurrentProvenanceCacheVersion
	}
	rep.VersionTo = st.ProvenanceCacheVersion
	sort.Strings(rep.PreservedUnresolvableIDs)
	rep.OwnerQuotesDefault, rep.OwnerQuotesStrict = countStateOwnerQuotes(st, hints)

	var changes []ProvenanceChange
	for _, id := range ids {
		if before, ok := beforeSnaps[id]; ok && st.Entries[id] != nil {
			if after := entryProvenanceJSON(st, st.Entries[id]); !bytes.Equal(before, after) {
				changes = append(changes, ProvenanceChange{ID: id, Before: before, After: after})
			}
		}
	}
	return rep, changes, affected
}

func countRemovedStrings(before, after []string) int {
	n := 0
	for _, s := range before {
		if !slices.Contains(after, s) {
			n++
		}
	}
	return n
}

func allSummaryMembersResolvable(lookup func(string) *entry.Entry, root *entry.Entry) bool {
	if root == nil {
		return false
	}
	for _, id := range slices.Concat(root.Members, root.Counters) {
		if id != "" && lookup(id) == nil {
			return false
		}
	}
	return true
}

func isAutomatedSummaryRef(st *State, ref string) bool {
	if SeenSessionKeyFromRef(ref) == "" {
		return false
	}
	p := entry.ResolveEvidenceSessionProvenance(entry.Evidence{Source: entry.SrcAgent, Ref: ref}, st.QuoteHint(ref))
	return p.Managed || p.Unverified
}

func scrubMemberSummaryAutomated(st *State, ms *entry.MemberSummary) bool {
	if st == nil || ms == nil {
		return false
	}
	changed := false
	if ms.Ledger != nil {
		n := len(ms.Ledger.Leaves)
		ms.Ledger.Leaves = slices.DeleteFunc(ms.Ledger.Leaves, func(lf entry.MemberLeafEvent) bool { return isAutomatedSummaryRef(st, lf.Ref) })
		changed = changed || len(ms.Ledger.Leaves) != n
	}
	if ms.Overview != nil {
		n1, n2 := len(ms.Overview.Sources), len(ms.Overview.CorrRefs)
		ms.Overview.Sources = slices.DeleteFunc(ms.Overview.Sources, func(src entry.MemberOverviewSource) bool { return isAutomatedSummaryRef(st, src.Ref) })
		ms.Overview.CorrRefs = slices.DeleteFunc(ms.Overview.CorrRefs, func(rk string) bool { return isAutomatedSummaryRef(st, rk) })
		changed = changed || len(ms.Overview.Sources) != n1 || len(ms.Overview.CorrRefs) != n2
	}
	if n := len(ms.PortraitQuotes); n > 0 {
		ms.PortraitQuotes = slices.DeleteFunc(ms.PortraitQuotes, func(q entry.MemberPortraitQuote) bool { return isAutomatedSummaryRef(st, q.Ref) })
		changed = changed || len(ms.PortraitQuotes) != n
	}
	if ms.People != nil {
		n := len(ms.People.TailQuotes)
		ms.People.TailQuotes = slices.DeleteFunc(ms.People.TailQuotes, func(ev entry.Evidence) bool {
			p := entry.ResolveEvidenceSessionProvenance(ev, st.QuoteHint(ev.Ref))
			return p.Managed || p.Unverified
		})
		changed = changed || len(ms.People.TailQuotes) != n
	}
	return changed
}
