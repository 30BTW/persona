package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

// HistoryDailyPipeline returns the narrow history.DailyPipeline port backed by
// this Curator's live daily pipeline (dailyParts chunking, verify.Window citation
// verification, observation/fact gating, and Curator.Observe ingestion).
func (c *Curator) HistoryDailyPipeline() history.DailyPipeline {
	if c == nil {
		return nil
	}
	return &historyDailyPipelineAdapter{c: c}
}

type historyDailyPipelineAdapter struct {
	c *Curator
}

// ChunkLines delegates line chunking directly to dailyParts so oversized single
// days use the exact daily token budget (dailyBatchTokens) and overlap window.
func (a *historyDailyPipelineAdapter) ChunkLines(lines []norm.Line) []history.DailyChunk {
	if len(lines) == 0 {
		return nil
	}
	shown := make(map[int]bool, len(lines))
	for _, l := range lines {
		shown[l.N] = true
	}
	u := &Unit{Lines: lines}
	parts := dailyParts(u, triage.Decision{Shown: shown})
	out := make([]history.DailyChunk, 0, len(parts))
	for _, p := range parts {
		out = append(out, history.DailyChunk{
			Part:  p.part,
			Shown: p.d.Shown,
		})
	}
	return out
}

func extractBalancedJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = strings.TrimSpace(s[nl+1:])
		}
		if strings.HasSuffix(s, "```") {
			s = strings.TrimSpace(s[:len(s)-3])
		}
	}
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return strings.TrimSpace(raw)
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	end := strings.LastIndexByte(s, '}')
	if end > start {
		return s[start : end+1]
	}
	return strings.TrimSpace(raw)
}

type rawFactV2Envelope struct {
	Ctx  string `json:"ctx"`
	Qual string `json:"qual"`
	Chg  bool   `json:"chg"`
	Unc  bool   `json:"unc"`
	Vt   *struct {
		F string `json:"f"`
		T string `json:"t"`
		P string `json:"p"`
		B string `json:"b"`
	} `json:"vt"`
}

func isAnchorOrQuoteReject(code string) bool {
	switch code {
	case verify.AnchorNotFound, verify.OutOfScope, verify.QuoteNotFound, verify.QuoteWrongLine, verify.QuoteWrongSpeaker, verify.NoEvidence:
		return true
	default:
		return false
	}
}

func rawItemCitedDay(raw json.RawMessage, lineDay map[int]string, fallback string) string {
	if len(lineDay) == 0 {
		return fallback
	}
	var head struct {
		Evidence []struct {
			N int `json:"n"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return fallback
	}
	best := ""
	for _, ev := range head.Evidence {
		if d := lineDay[ev.N]; d != "" && d > best {
			best = d
		}
	}
	if best != "" {
		return best
	}
	return fallback
}

func canonicalHistoryEntryID(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	if dk := entry.ToolErrorKey(e); dk != "" {
		return "t-" + dk
	}
	return EntryID(e.Facet, e.Grain, e.Text, e.Person)
}

func storeEvidenceDaySpan(ev []store.Evidence, fallback string) (string, string) {
	first, last := "", ""
	for _, x := range ev {
		d := x.Day
		if d == "" {
			d = fallback
		}
		if d == "" {
			continue
		}
		if first == "" || d < first {
			first = d
		}
		if last == "" || d > last {
			last = d
		}
	}
	if first == "" {
		return fallback, fallback
	}
	return first, last
}

// VerifyAndProject runs verify.Window (including multi-day per-line day and
// original line-number mapping) and curate's daily fact and observation gates
// without mutating store state.
func (a *historyDailyPipelineAdapter) VerifyAndProject(req history.DailyVerifyRequest) (*history.DailyVerifyResult, error) {
	c := a.c
	if c == nil {
		return nil, errors.New("curate: history daily pipeline has no curator")
	}

	jsonBody := extractBalancedJSONObject(req.RawAnswer)
	var head struct {
		Facts        []json.RawMessage `json:"facts"`
		Observations []json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(jsonBody), &head); err != nil {
		return nil, err
	}
	if head.Observations == nil && head.Facts == nil {
		return nil, errors.New("curate: history daily output missing observations and facts arrays")
	}

	if c.St != nil {
		c.St.Lock()
		defer c.St.Unlock()
	}

	lang := strings.TrimSpace(req.Language)
	if lang == "" {
		lang = c.language()
	}
	prompt := strings.TrimSpace(req.PromptVersion)
	if prompt == "" {
		prompt = schema.DailyPrompt
	}

	entityKind, chatID, normRef := provenance.SplitRef(req.Chat)
	if strings.TrimSpace(req.Entity) != "" {
		entityKind = strings.TrimSpace(req.Entity)
	}
	if entityKind == "" {
		entityKind = "chats"
	}
	if chatID == "" {
		chatID = req.Chat
	}
	if normRef == "" {
		normRef = "chats/" + strings.TrimPrefix(strings.TrimSpace(req.Chat), "chats/")
	}

	memberIDs := make([]string, 0, len(req.Members))
	k := &known{
		people:   make(map[string]string, len(req.Members)),
		projects: make(map[string]string, len(req.Projects)),
		byName:   map[string][]string{},
		k7:       true,
		k7group:  true,
	}
	if c.St != nil && c.St.S != nil {
		k.k7 = entry.On(c.St.S.Switches, entry.K7WorldFacts)
		k.k7group = entry.On(c.St.S.Switches, entry.K7GroupByProject)
	}
	indexKnown := func(name, ref string) {
		q := norm.Q(name)
		if q != "" && !slices.Contains(k.byName[q], ref) {
			k.byName[q] = append(k.byName[q], ref)
		}
	}
	for _, m := range req.Members {
		if m.ID == "" {
			continue
		}
		memberIDs = append(memberIDs, m.ID)
		if m.Name != "" {
			k.people[m.ID] = m.Name
			indexKnown(m.Name, "people/"+m.ID)
		}
		for _, alias := range m.Aliases {
			indexKnown(alias, "people/"+m.ID)
		}
	}
	projectIDs := make([]string, 0, len(req.Projects))
	for _, p := range req.Projects {
		pid := strings.TrimPrefix(strings.TrimSpace(p.ID), "projects/")
		if pid == "" {
			continue
		}
		projectIDs = append(projectIDs, pid)
		if p.Name != "" {
			k.projects[pid] = p.Name
			indexKnown(p.Name, "projects/"+pid)
			if distinctiveName(p.Name) && !slices.Contains(k.topics, p.Name) {
				k.topics = append(k.topics, p.Name)
			}
		}
	}

	u := &Unit{
		Ref:    normRef,
		Entity: entityKind,
		Day:    req.Day,
		Meta: kbsrc.Meta{
			ID:       chatID,
			Name:     req.ChatName,
			Kind:     req.Kind,
			Source:   req.Source,
			SourceID: req.MailSourceID,
			Space:    req.Space,
			People:   memberIDs,
			Projects: projectIDs,
			Tags:     req.Tags,
		},
		Lines:         req.Lines,
		Who:           req.Who,
		WhoAuthority:  req.WhoAuthority,
		WhoReportedBy: req.WhoReportedBy,
		Era:           entry.EraHistory,
	}

	shown := req.Shown
	if len(shown) == 0 {
		shown = make(map[int]bool, len(req.Lines))
		for _, l := range req.Lines {
			shown[l.N] = true
		}
	}
	w := c.window(u, shown, req.OwnerNames)
	w.LineDay = req.LineDay
	w.LineOrigN = req.LineOrigN
	for _, pid := range memberIDs {
		if name := k.people[pid]; name != "" {
			w.Names = append(w.Names, name)
		}
	}

	res := &history.DailyVerifyResult{
		Facts:        len(head.Facts),
		Observations: len(head.Observations),
		Entries:      []*entry.Entry{},
	}
	recordNonReal := func(raw json.RawMessage) {
		res.NonRealFiltered++
		day := rawItemCitedDay(raw, req.LineDay, req.Day)
		if day != "" {
			if res.NonRealByDay == nil {
				res.NonRealByDay = make(map[string]int)
			}
			res.NonRealByDay[day]++
		}
	}

	anchorRejs := 0
	parseRejs := 0
	for _, rawFact := range head.Facts {
		trimmed := bytes.TrimSpace(rawFact)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var env rawFactV2Envelope
		_ = json.Unmarshal(trimmed, &env)
		if settle.IsNonRealContext(env.Ctx) {
			recordNonReal(trimmed)
			continue
		}
		var it schema.Item
		if err := json.Unmarshal(trimmed, &it); err != nil {
			res.Rejected++
			parseRejs++
			continue
		}
		ev, rej, flags := w.Item(it)
		var sens []string
		if rej == "" {
			rej, sens = c.factGateWithLang(it, ev, req.OwnerNames, lang)
		}
		if rej == "" {
			sens = ensureFinancePayloadCategory(it, sens)
			if slices.Contains(schema.WorldKinds, it.Kind) && aboutKnown(k, it.About) {
				rej = worldGateWithOptions(w, it, ev, k, false)
			} else {
				rej = itemGateWithOptions(w, store.Fact, it, ev, k, false)
			}
		}
		if rej == "" {
			rej = factCheck(it)
		}
		if rej == "" {
			ev, rej = w.Supply(it.Claim, ev)
		}
		if rej != "" {
			res.Rejected++
			if isAnchorOrQuoteReject(rej) {
				anchorRejs++
			}
			continue
		}
		for i := range ev {
			ev[i].Quote = verify.Redact(ev[i].Quote)
		}
		evKept := factEvidence(ev, false)
		firstDay, lastDay := storeEvidenceDaySpan(evKept, req.Day)
		we := c.worldEntry(u, k, w, it, evKept, flags, sens)
		we.ID = canonicalHistoryEntryID(we)
		we.Status = entry.Candidate
		we.Count = 0
		we.First = firstDay
		we.Last = lastDay
		we.ValidFrom = strings.TrimSpace(it.When)
		we.OriginVersion = entryOriginVersion(prompt)
		we.Updated = req.NowRFC
		if env.Vt != nil && (strings.TrimSpace(env.Vt.F) != "" || strings.TrimSpace(env.Vt.T) != "") {
			we.Vt = &entry.ValidTime{
				F: strings.TrimSpace(env.Vt.F),
				T: strings.TrimSpace(env.Vt.T),
				P: strings.TrimSpace(env.Vt.P),
				B: strings.TrimSpace(env.Vt.B),
			}
		}
		if q := strings.TrimSpace(env.Qual); q != "" {
			we.Qual = q
		}
		if env.Chg || env.Unc {
			applyExtractV2(we, extractObsNorm{Chg: env.Chg, Unc: env.Unc})
		}
		res.Entries = append(res.Entries, we)
	}

	v2Obs := parseExtractV2Observations(jsonBody, len(head.Observations))
	for i, rawObs := range head.Observations {
		trimmed := bytes.TrimSpace(rawObs)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var nv extractObsNorm
		if i < len(v2Obs) {
			nv = v2Obs[i]
		}
		if nv.NonReal {
			recordNonReal(trimmed)
			continue
		}
		var o schema.Observation
		if err := json.Unmarshal(trimmed, &o); err != nil {
			res.Rejected++
			parseRejs++
			continue
		}
		r := c.checkObservation(w, u, k, "", o, lang)
		if r.rej == "" {
			co := o
			co.Text = r.e.Text
			co.Choice = r.e.Choice
			co.TaskHint, co.ExitCriteria = r.e.TaskHint, r.e.ExitCriteria
			co.Steps, co.AntiPatterns = slices.Clone(r.e.Steps), slices.Clone(r.e.AntiPatterns)
			if rej := wordingCheck(obsFields(&co), lang, req.OwnerNames); rej != "" {
				r = observation{rej: rej}
			} else if r.e.Facet == entry.Tools && entry.UnchangedRetryAdvice(r.e) {
				r = observation{rej: obsFacetNotAllowed}
			}
		}
		if r.rej != "" || r.e == nil {
			res.Rejected++
			if isAnchorOrQuoteReject(r.rej) {
				anchorRejs++
			}
			continue
		}
		applyExtractV2(r.e, nv)
		r.e.ID = canonicalHistoryEntryID(r.e)
		r.e.Status = entry.Candidate
		r.e.Count = 0
		r.e.First = r.firstDay
		r.e.Last = r.lastDay
		r.e.OriginVersion = entryOriginVersion(prompt)
		r.e.ScopeDefaulted = scopeDefaultedAtBirth(prompt, o.Scope, r.e.Scopes)
		r.e.Updated = req.NowRFC
		res.Entries = append(res.Entries, r.e)
	}

	// H05: on a multi-day composite pack, ANY citation-mapping/anchor/quote or item
	// parse failure (even if another day in the same pack succeeded) must trigger
	// date-bisect retry before marking any day done. Legitimate empty responses or
	// NonReal-only items leave anchorRejs==0 and parseRejs==0 so they do not bisect.
	if len(req.LineDay) > 0 && (anchorRejs > 0 || parseRejs > 0) {
		res.NeedsBisect = true
	}
	return res, nil
}

// ObserveHistory ingests verified history entries through Curator.Observe under
// the store lock, preserving Candidate/Era=history/Count=0/newer-Last invariants
// and never resurrecting deleted, rejected, tombstoned, or user-edited entries.
func (a *historyDailyPipelineAdapter) ObserveHistory(_ context.Context, entries []*entry.Entry, runID string) ([]*entry.Entry, error) {
	c := a.c
	if c == nil || c.St == nil {
		return nil, errors.New("curate: ObserveHistory requires an initialized store")
	}
	c.St.Lock()
	defer c.St.Unlock()
	return c.ObserveHistoryLocked(entries, runID)
}

// ObserveHistoryLocked ingests verified history entries through Curator.Observe
// while the caller already holds c.St.Lock(). It enforces hot/cold/LiveDelta
// cross-ID protection and strict lazy hydration before merging so serve-mode
// lazy fields are never dropped.
func (c *Curator) ObserveHistoryLocked(entries []*entry.Entry, runID string) ([]*entry.Entry, error) {
	return c.ObserveHistoryLockedWithPreStage(entries, runID, nil)
}

// ObserveHistoryLockedWithPreStage performs all read-only validation, cold/lazy
// checks, and target entry pre-computation BEFORE invoking preStage(staged). If
// preStage (typically Store.StageHistoryEntries) returns an error, neither
// st.S.Entries nor events.jsonl is mutated (H06 atomic staging). Only after
// preStage succeeds are the mutations committed through Curator.Observe.
func (c *Curator) ObserveHistoryLockedWithPreStage(entries []*entry.Entry, runID string, preStage func(staged []*entry.Entry) error) ([]*entry.Entry, error) {
	if c == nil || c.St == nil || c.St.S == nil {
		return nil, errors.New("curate: ObserveHistoryLocked requires an initialized store")
	}
	if len(entries) == 0 {
		return nil, nil
	}
	st := c.St
	var pendingTombstones []entry.LineageTombstone
	if snap := st.LiveDelta().Snapshot(); snap != nil {
		pendingTombstones = snap.ActiveTombstones
	}

	candidates := make([]*entry.Entry, 0, len(entries))
	candEvs := make([][]entry.Evidence, 0, len(entries))
	candFacets := make(map[entry.Facet]bool, len(entries))
	for _, e := range entries {
		if e == nil {
			continue
		}
		ev := st.S.EntryEvidence(e)
		if len(ev) == 0 {
			continue
		}
		if tombstoned(st.S, e.Facet, e.Text, e.Person) {
			continue
		}
		if st.S.SecondaryObservation(e) || blockedUntrustedAgentAuthority(st.S, e) {
			continue
		}
		id := canonicalHistoryEntryID(e)
		if store.IsEntrySuppressedByTombstones(e, id, st.S.WrongLineages) ||
			store.IsEntrySuppressedByTombstones(e, id, pendingTombstones) {
			continue
		}
		candidates = append(candidates, e)
		candEvs = append(candEvs, ev)
		candFacets[e.Facet] = true
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	isProtected := func(cand *entry.Entry) bool {
		if cand == nil {
			return false
		}
		return history.IsProtectedHistoryEntry(cand) ||
			store.IsEntrySuppressedByTombstones(cand, cand.ID, st.S.WrongLineages) ||
			store.IsEntrySuppressedByTombstones(cand, cand.ID, pendingTombstones)
	}

	blocked := make([]bool, len(candidates))
	for _, hot := range st.S.Entries {
		if hot == nil || !candFacets[hot.Facet] || !isProtected(hot) {
			continue
		}
		hotEv, evErr := st.S.EntryEvidenceStrict(hot)
		if evErr != nil {
			return nil, fmt.Errorf("read lazy evidence for protected entry %s: %w", hot.ID, evErr)
		}
		for i, e := range candidates {
			if blocked[i] {
				continue
			}
			if history.MatchesHistoryConflict(e, hot, candEvs[i], hotEv) {
				blocked[i] = true
			}
		}
	}
	if st.HasColdTier() && !st.ColdLoaded() {
		if serr := st.S.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, true, func(batch []*entry.Entry) error {
			for _, cold := range batch {
				if cold == nil || !candFacets[cold.Facet] || !isProtected(cold) {
					continue
				}
				coldEv := st.S.EntryEvidence(cold)
				for i, e := range candidates {
					if blocked[i] {
						continue
					}
					if history.MatchesHistoryConflict(e, cold, candEvs[i], coldEv) {
						blocked[i] = true
					}
				}
			}
			return nil
		}); serr != nil {
			return nil, fmt.Errorf("scan cold entries for protected history conflicts: %w", serr)
		}
	}

	// Phase 1: preflight every surviving candidate (lazy hydration + cold lookup +
	// hot/in-batch overlap twin resolution) and assemble pre-stage snapshots on
	// detached clones using the exact same initialization & merge helpers as
	// Curator.Observe (P1-2), without mutating state or events.
	type readyCandidate struct {
		entry          *entry.Entry
		targetID       string
		viaOverlapTwin bool
	}
	ready := make([]readyCandidate, 0, len(candidates))
	stagedByID := make(map[string]*entry.Entry, len(candidates))
	var stagedOrder []string
	cPreview := &Curator{St: c.St}
	mergeMode := c.applicabilityMergeMode()
	nowStr := c.stamp()

	for i, e := range candidates {
		if blocked[i] {
			continue
		}
		// R3-P1-1: apply the exact same pre-ID normalization as Curator.Observe
		// (secret redaction, single primary domain unification, Grain/Origin,
		// guardrail exemptions, v0.6 memory class, and Clock) on a detached copy
		// used by BOTH Phase 1 preview and Phase 3 commit.
		normCand := e.Clone()
		normalizeIncomingObservedEntry(st.S, normCand)
		if normCand.Clock == "" {
			normCand.Clock = st.S.EntryClockOf(normCand)
		}
		id := canonicalHistoryEntryID(normCand)
		if c.wrongLineageBlocks(normCand, id, true) {
			continue
		}
		var base *entry.Entry
		var inBatchPreview *entry.Entry
		viaOverlapTwin := false
		if prev := stagedByID[id]; prev != nil {
			inBatchPreview = prev
		} else if ex := st.S.Entries[id]; ex != nil {
			if isProtected(ex) || c.wrongLineageBlocks(ex, id, true) {
				continue
			}
			fullEx, herr := st.HydrateEntryFullStrictLocked(id)
			if herr != nil {
				return nil, fmt.Errorf("hydrate existing entry %s before Curator.Observe: %w", id, herr)
			}
			base = fullEx
		} else if st.HasColdTier() && !st.ColdLoaded() {
			coldOld, ok, cerr := st.LookupColdOnly(id)
			if cerr != nil {
				return nil, fmt.Errorf("lookup cold entry %s before Curator.Observe: %w", id, cerr)
			}
			if ok && coldOld != nil {
				if isProtected(coldOld) || c.wrongLineageBlocks(coldOld, id, true) {
					continue
				}
				base = coldOld
			}
		}
		// P1-2 & R3-P1-1: ALWAYS check overlapTwin when exact ID was not found in
		// staged/hot/cold (matching Curator.Observe even when a cold tier is
		// attached), picking the lexicographically smallest matching twin across
		// hot store entries and earlier staged entries in this batch. Record
		// viaOverlapTwin and targetID so Phase 1 preview and Phase 3 commit target
		// the exact same entry with withScopes=false.
		if inBatchPreview == nil && base == nil && entry.ToolErrorKey(normCand) == "" {
			hotTwin := overlapTwin(st.S, normCand)
			batchTwin := overlapTwinInMap(st.S, stagedByID, normCand)
			useBatch := batchTwin != nil && (hotTwin == nil || batchTwin.ID <= hotTwin.ID)
			if useBatch {
				inBatchPreview = batchTwin
				id = batchTwin.ID
				viaOverlapTwin = true
			} else if hotTwin != nil {
				if isProtected(hotTwin) || c.wrongLineageBlocks(hotTwin, hotTwin.ID, true) {
					continue
				}
				fullTwin, herr := st.HydrateEntryFullStrictLocked(hotTwin.ID)
				if herr != nil {
					return nil, fmt.Errorf("hydrate overlap twin %s before Curator.Observe: %w", hotTwin.ID, herr)
				}
				base = fullTwin
				id = hotTwin.ID
				viaOverlapTwin = true
				if prev := stagedByID[id]; prev != nil {
					inBatchPreview = prev
				}
			}
		}

		minDay, maxDay := evidenceDaySpan(candEvs[i])
		preview := inBatchPreview
		if preview == nil {
			if base != nil {
				preview = base.Clone()
				stagedOrder = append(stagedOrder, id)
			} else {
				preview = normCand.Clone()
				initNewObservedEntryCore(cPreview, st.S, preview, id, minDay, maxDay, true, nowStr, mergeMode, claimObserveOpts{})
				stagedOrder = append(stagedOrder, id)
				stagedByID[id] = preview
				ready = append(ready, readyCandidate{entry: normCand, targetID: id, viaOverlapTwin: false})
				continue
			}
		}
		// Merge onto the detached preview clone using the exact same mergeSighting/Claims
		// rules (including withScopes=!viaOverlapTwin) without touching c.fastObsSink,
		// c.claimsReread, or any store/event state.
		mergeSightingDeltaCoreWithOpts(cPreview, preview, normCand.Clone(), maxDay, !viaOverlapTwin, mergeMode, false, true, runID, claimObserveOpts{})
		preview.Updated = nowStr
		stagedByID[id] = preview
		ready = append(ready, readyCandidate{entry: normCand, targetID: id, viaOverlapTwin: viaOverlapTwin})
	}
	if len(ready) == 0 {
		return nil, nil
	}

	// Phase 2: durable pre-staging BEFORE touching st.S.Entries or events.jsonl.
	if preStage != nil {
		staged := make([]*entry.Entry, 0, len(stagedOrder))
		for _, id := range stagedOrder {
			if snap := stagedByID[id]; snap != nil {
				staged = append(staged, snap)
			}
		}
		if err := preStage(staged); err != nil {
			return nil, err
		}
	}

	// Phase 3: apply through Curator.Observe with the exact same timestamp,
	// pre-normalized candidates, and pinned targetID/viaOverlapTwin so live
	// state matches the staged snapshot byte-for-byte.
	written := make([]*entry.Entry, 0, len(ready))
	seenWritten := make(map[string]int, len(ready))
	for _, rc := range ready {
		gotID := c.observePrimaryWithClaimsLocked(rc.entry.Clone(), runID, true, claimObserveOpts{
			stampOverride:        nowStr,
			pinnedTargetID:       rc.targetID,
			pinnedViaOverlapTwin: rc.viaOverlapTwin,
			preNormalized:        true,
		})
		if gotID == "" {
			continue
		}
		stored := st.S.Entries[gotID]
		if stored == nil {
			continue
		}
		if idx, exists := seenWritten[gotID]; exists {
			written[idx] = stored.Clone()
		} else {
			seenWritten[gotID] = len(written)
			written = append(written, stored.Clone())
		}
	}
	return written, nil
}
