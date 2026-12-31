package entry

import "slices"

// Gen returns the in-memory Copy-on-Write generation marker of e.
func (e *Entry) Gen() uint64 {
	if e == nil {
		return 0
	}
	return e.gen
}

// SetGen sets the in-memory Copy-on-Write generation marker of e.
func (e *Entry) SetGen(g uint64) {
	if e == nil {
		return
	}
	e.gen = g
}

// Clone returns a pure in-memory deep copy of e with zero JSON serialization and zero shared mutable slices or
// pointers. The returned copy starts at generation 0; callers publishing or mutating under CoW assign its generation.
func (e *Entry) Clone() *Entry {
	if e == nil {
		return nil
	}
	cp := *e
	cp.gen = 0
	if e.Situations != nil {
		cp.Situations = slices.Clone(e.Situations)
	}
	if e.Steps != nil {
		cp.Steps = slices.Clone(e.Steps)
	}
	if e.AntiPatterns != nil {
		cp.AntiPatterns = slices.Clone(e.AntiPatterns)
	}
	if e.Commitment != nil {
		cm := *e.Commitment
		cp.Commitment = &cm
	}
	if e.Vt != nil {
		// ValidTime holds only strings, so a struct copy is a full deep copy.
		vt := *e.Vt
		cp.Vt = &vt
	}
	if e.Categories != nil {
		cp.Categories = slices.Clone(e.Categories)
	}
	if e.CatsRemoved != nil {
		cp.CatsRemoved = slices.Clone(e.CatsRemoved)
	}
	if e.Scopes != nil {
		cp.Scopes = slices.Clone(e.Scopes)
	}
	if e.Evidence != nil {
		cp.Evidence = slices.Clone(e.Evidence)
	}
	if e.Members != nil {
		cp.Members = slices.Clone(e.Members)
	}
	if e.Counters != nil {
		cp.Counters = slices.Clone(e.Counters)
	}
	if e.ActiveDays != nil {
		cp.ActiveDays = slices.Clone(e.ActiveDays)
	}
	if e.Kinds != nil {
		cp.Kinds = slices.Clone(e.Kinds)
	}
	if e.MapSuggestion != nil {
		sug := *e.MapSuggestion
		cp.MapSuggestion = &sug
	}
	if e.Seed != nil {
		sd := *e.Seed
		cp.Seed = &sd
	}
	if e.User != nil {
		u := *e.User
		cp.User = &u
	}
	if e.Verdicts != nil {
		cp.Verdicts = slices.Clone(e.Verdicts)
		for i := range cp.Verdicts {
			if d := cp.Verdicts[i].Disposition; d != nil {
				dc := *d
				cp.Verdicts[i].Disposition = &dc
			}
		}
	}
	if e.Export != nil {
		ex := *e.Export
		cp.Export = &ex
	}
	if e.Flags != nil {
		cp.Flags = slices.Clone(e.Flags)
	}
	if e.Leverage != nil {
		lv := *e.Leverage
		cp.Leverage = &lv
	}
	if e.ObservedSceneTypes != nil {
		cp.ObservedSceneTypes = slices.Clone(e.ObservedSceneTypes)
	}
	if e.ObservedUserWeeks != nil {
		cp.ObservedUserWeeks = slices.Clone(e.ObservedUserWeeks)
	}
	if e.MemberSummary != nil {
		cp.MemberSummary = e.MemberSummary.Clone()
	}
	if e.Claims != nil {
		cp.Claims = e.Claims.Clone()
	}
	return &cp
}

// CloneAsHistoryCandidate returns a deep copy of e with history-lane
// invariants enforced: Candidate status, Count=0, and EraHistory stamped on
// every evidence row. Intended for restoring freshly archived/verified history
// projections before store ingestion.
func (e *Entry) CloneAsHistoryCandidate() *Entry {
	cp := e.Clone()
	if cp == nil {
		return nil
	}
	cp.Status = Candidate
	cp.Count = 0
	for i := range cp.Evidence {
		cp.Evidence[i].Era = EraHistory
	}
	return cp
}

// EvidenceDays returns the sorted unique calendar days (YYYY-MM-DD) referenced
// by e's evidence rows, First, and Last fields.
func (e *Entry) EvidenceDays() []string {
	if e == nil {
		return nil
	}
	seen := make(map[string]bool, len(e.Evidence)+2)
	var out []string
	add := func(d string) {
		if len(d) >= 10 {
			d = d[:10]
		}
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	add(e.First)
	add(e.Last)
	for _, ev := range e.Evidence {
		add(ev.Day)
	}
	slices.Sort(out)
	return out
}

// MatchesPrivacy reports whether e's text or any evidence row's quote, speaker,
// or ref triggers matchText or matchSpeaker.
func (e *Entry) MatchesPrivacy(matchText, matchSpeaker func(string) bool) bool {
	if e == nil {
		return false
	}
	if matchText != nil && matchText(e.Text) {
		return true
	}
	for _, ev := range e.Evidence {
		if matchText != nil && (matchText(ev.Quote) || matchText(ev.Speaker) || matchText(ev.Ref)) {
			return true
		}
		if matchSpeaker != nil && matchSpeaker(ev.Speaker) {
			return true
		}
	}
	return false
}
