package memsrc

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// NoLossReport summarizes zero-loss verification when migrating from a baseline
// standing set (e.g. applicability 32 KB) to the hard-only nucleus4k profile.
type NoLossReport struct {
	Pass                      bool     `json:"pass"`
	BaselineStandingCount     int      `json:"baseline_standing_count"`
	Nucleus4KStandingCount    int      `json:"nucleus4k_standing_count"`
	Nucleus4KStandingBytes    int      `json:"nucleus4k_standing_bytes"`
	Nucleus4KOtherCount       int      `json:"nucleus4k_other_count"`
	Nucleus4KOtherBytes       int      `json:"nucleus4k_other_bytes"`
	Nucleus4KMainWarnBytes    int      `json:"nucleus4k_main_warn_bytes"`
	Nucleus4KOtherWarnBytes   int      `json:"nucleus4k_other_warn_bytes"`
	OverMainWatermark         bool     `json:"over_main_watermark"`
	OverOtherWatermark        bool     `json:"over_other_watermark"`
	RetainedInStandingCount   int      `json:"retained_in_standing_count"`
	RetainedInRecallCount     int      `json:"retained_in_recall_count"`
	CoverageRate              float64  `json:"coverage_rate"`
	LostIDs                   []string `json:"lost_ids,omitempty"`
	LowRankMigratedIDs        []string `json:"low_rank_migrated_ids,omitempty"`
	StandingLifeOrHealthCount int      `json:"standing_life_or_health_count,omitempty"`
	StandingLimitedWhereCount int      `json:"standing_limited_where_count,omitempty"`
	StandingToolsFacetCount   int      `json:"standing_tools_facet_count,omitempty"`
	ConflictPairs             []string `json:"conflict_pairs,omitempty"`
	RetiredSourceStandingIDs  []string `json:"retired_source_standing_ids,omitempty"`
}

// Nucleus4KStandingSummary is the warning-only size report. Other* excludes
// entries whose wire Who is limited to main/leader.
type Nucleus4KStandingSummary struct {
	Count          int  `json:"count"`
	Bytes          int  `json:"bytes"`
	OtherCount     int  `json:"other_count"`
	OtherBytes     int  `json:"other_bytes"`
	MainWarnBytes  int  `json:"main_warn_bytes"`
	OtherWarnBytes int  `json:"other_warn_bytes"`
	OverMain       bool `json:"over_main"`
	OverOther      bool `json:"over_other"`
	CatalogCount   int  `json:"catalog_count,omitempty"`
	CatalogBytes   int  `json:"catalog_bytes,omitempty"`
	OverCatalog    bool `json:"over_catalog,omitempty"`
}

const (
	PendingCorrectionWarnCount = 10
	SceneCatalogWarnRows       = 60
	SceneCatalogWarnBytes      = 12 << 10
)

type PendingCorrectionSummary struct {
	Total, Sent, Blocked int
	Reasons              map[string]int `json:"reasons,omitempty"`
}

func newNucleus4KStandingSummary() Nucleus4KStandingSummary {
	return Nucleus4KStandingSummary{MainWarnBytes: Nucleus4KMainWarnBytes, OtherWarnBytes: Nucleus4KOtherWarnBytes}
}

func (s *Nucleus4KStandingSummary) add(id, text string, who *settle.WireWho) {
	size := len(text) + residentOverhead
	if id != "" {
		size = len(text) + len(id) + 8
	}
	s.Count++
	s.Bytes += size
	if strings.HasPrefix(text, sceneCatalogTag) {
		s.CatalogCount++
		s.CatalogBytes += size
	}
	if !nucleus4KMainLeaderOnly(who) {
		s.OtherCount++
		s.OtherBytes += size
	}
}

func (s *Nucleus4KStandingSummary) finish() {
	s.OverMain = s.Bytes > s.MainWarnBytes
	s.OverOther = s.OtherBytes > s.OtherWarnBytes
	s.OverCatalog = s.CatalogCount > SceneCatalogWarnRows || s.CatalogBytes > SceneCatalogWarnBytes
}

func SummarizePendingCorrections(st *store.State, traces []entry.ExitTraceItem) (s PendingCorrectionSummary) {
	s.Reasons = map[string]int{}
	if st == nil {
		return s
	}
	idx := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		idx[tr.ID] = tr
	}
	for id, e := range st.Entries {
		if !entry.IsPendingDisposition(e) {
			continue
		}
		s.Total++
		tr := idx[id]
		if tr.Disposition == entry.ExitDispStanding {
			s.Sent++
			continue
		}
		reason := tr.ExcludeReason
		if reason == "" {
			reason = tr.Disposition
		}
		if reason == "" {
			reason = "untraced"
		}
		s.Blocked++
		s.Reasons[reason]++
	}
	return s
}

// SummarizeNucleus4KEntries computes both watermark estimates from wire entries.
func SummarizeNucleus4KEntries(entries []Entry) Nucleus4KStandingSummary {
	s := newNucleus4KStandingSummary()
	for _, e := range entries {
		if e.Standing {
			s.add(e.ID, e.Text, e.Who)
		}
	}
	s.finish()
	return s
}

// SummarizeNucleus4KCandidates summarizes compiled standing candidates. They
// do not carry folded Who metadata, so Other is the same total upper bound.
func SummarizeNucleus4KCandidates(cands []Candidate) Nucleus4KStandingSummary {
	s := newNucleus4KStandingSummary()
	for _, c := range cands {
		s.add(c.ID, c.Text, nil)
	}
	s.finish()
	return s
}

func nucleus4KRecallReason(profile string) string {
	if NormalizeStandingProfile(profile) == StandingProfileNucleus4K {
		return entry.ExitReasonNucleus4KNonNucleusRecallOnly
	}
	return entry.ExitReasonBudgetFull
}

// nucleus4KMainLeaderOnly reports whether a wire Who restriction names only
// the main and leader roles. It is used only for the second size estimate;
// actual conversation filtering remains the Hub's job.
func nucleus4KMainLeaderOnly(w *settle.WireWho) bool {
	if w == nil || w.Mode != settle.WireModeLimited || len(w.Executors) == 0 {
		return false
	}
	for _, role := range w.Executors {
		if role != "main" && role != "leader" {
			return false
		}
	}
	return true
}

// VerifyZeroLossPool evaluates the four zero-loss invariants comparing
// baselineActiveIDs against the complete nucleus4k memory.entries pool:
//   - Standing hygiene: zero life/health domain, and zero limited-where or
//     tools-facet entries outside the pending-correction segment;
//   - Zero loss & recall rank floor: baselineStandingCount > 0, every baseline
//     standing ID is present in standing or active recall, and every migrated
//     active recall entry carries rank >= Nucleus4KDemotedRankMin (760);
//   - Zero mutually conflicting hard rules and zero explicitly retired source
//     references in standing.
func VerifyZeroLossPool(baselineActiveIDs []string, pool []Entry, activeSources map[string]bool) NoLossReport {
	rep := NoLossReport{
		Nucleus4KMainWarnBytes:  Nucleus4KMainWarnBytes,
		Nucleus4KOtherWarnBytes: Nucleus4KOtherWarnBytes,
	}
	retiredIdx := entry.NewRetiredSourceIndex(activeSources)
	standingByID := make(map[string]Entry)
	recallActiveByID := make(map[string]Entry)
	var standingCands []Candidate
	for _, e := range pool {
		if e.Standing {
			standingByID[e.ID] = e
			pendingSegment := strings.HasPrefix(e.Text, pendingCorrectionTag)
			dom := strings.ToLower(strings.TrimSpace(e.Domain))
			if dom == "" {
				dom = deriveWireDomain(nil, e)
			}
			if dom == WireDomainLife || dom == WireDomainHealth {
				rep.StandingLifeOrHealthCount++
			}
			if !pendingSegment && e.Where != nil && strings.EqualFold(strings.TrimSpace(e.Where.Mode), settle.WireModeLimited) {
				rep.StandingLimitedWhereCount++
			}
			if !pendingSegment && strings.EqualFold(strings.TrimSpace(e.Facet), string(entry.Tools)) {
				rep.StandingToolsFacetCount++
			}
			standingCands = append(standingCands, Candidate{
				ID:       e.ID,
				Text:     e.Text,
				Facet:    e.Facet,
				Subjects: e.Subjects,
				Hard:     strings.HasPrefix(strings.TrimSpace(e.Text), HardTag) || e.Layer == WireLayerInteractionRule,
				Last:     e.UpdatedAt,
			})
			if retiredIdx != nil {
				if _, retired := retiredIdx.Match(e.Text); retired {
					rep.RetiredSourceStandingIDs = append(rep.RetiredSourceStandingIDs, e.ID)
				}
			}
			continue
		}
		if e.Status == "active" {
			recallActiveByID[e.ID] = e
		}
	}

	// Check standing set for mutually conflicting hard rules.
	if len(standingCands) >= 2 {
		_, superseded := arbitrateConflictingStanding(standingCands)
		if len(superseded) > 0 {
			losers := make([]string, 0, len(superseded))
			for id := range superseded {
				losers = append(losers, id)
			}
			sort.Strings(losers)
			for _, id := range losers {
				rep.ConflictPairs = append(rep.ConflictPairs, id+"<"+superseded[id])
			}
		}
	}

	// Deduplicate baseline IDs while keeping deterministic order.
	seenBase := make(map[string]bool, len(baselineActiveIDs))
	uniqBase := make([]string, 0, len(baselineActiveIDs))
	for _, id := range baselineActiveIDs {
		id = strings.TrimSpace(id)
		if id == "" || seenBase[id] {
			continue
		}
		seenBase[id] = true
		uniqBase = append(uniqBase, id)
	}
	rep.BaselineStandingCount = len(uniqBase)
	for _, id := range uniqBase {
		if _, ok := standingByID[id]; ok {
			rep.RetainedInStandingCount++
			continue
		}
		if rec, ok := recallActiveByID[id]; ok {
			rep.RetainedInRecallCount++
			if rec.Rank < Nucleus4KDemotedRankMin {
				rep.LowRankMigratedIDs = append(rep.LowRankMigratedIDs, id)
			}
			continue
		}
		rep.LostIDs = append(rep.LostIDs, id)
	}
	if rep.BaselineStandingCount > 0 {
		rep.CoverageRate = float64(rep.RetainedInStandingCount+rep.RetainedInRecallCount) / float64(rep.BaselineStandingCount)
	}
	summary := SummarizeNucleus4KEntries(pool)
	rep.Nucleus4KStandingCount = summary.Count
	rep.Nucleus4KStandingBytes = summary.Bytes
	rep.Nucleus4KOtherCount = summary.OtherCount
	rep.Nucleus4KOtherBytes = summary.OtherBytes
	rep.OverMainWatermark = summary.OverMain
	rep.OverOtherWatermark = summary.OverOther
	rep.Pass = rep.BaselineStandingCount > 0 &&
		len(rep.LostIDs) == 0 &&
		len(rep.LowRankMigratedIDs) == 0 &&
		rep.StandingLifeOrHealthCount == 0 &&
		rep.StandingLimitedWhereCount == 0 &&
		rep.StandingToolsFacetCount == 0 &&
		len(rep.ConflictPairs) == 0 &&
		len(rep.RetiredSourceStandingIDs) == 0
	return rep
}

// nucleus4KResident keeps eligibility independent of rendered size. Every
// ledger-hard candidate that survives the shared gates enters standing, plus
// at most one general profile line. All other candidates stay in dynamic
// recall; there is no aggregate-budget or segment-budget rejection.
func nucleus4KResident(cands []Candidate, _ int, asOfDay string, wantTrace bool, opts ResidentOptions) ([]Candidate, []entry.ExitTraceItem) {
	retiredIdx := entry.NewRetiredSourceIndex(opts.ActiveSources)

	var allInput []Candidate
	excludedReason := make(map[string]string)
	excludedCoveredBy := make(map[string]string)
	excludedDisp := make(map[string]string)
	recordExcl := func(c Candidate, disp, reason, covBy string) {
		if c.ID == "" {
			return
		}
		if _, exists := excludedReason[c.ID]; exists {
			return
		}
		excludedDisp[c.ID] = disp
		excludedReason[c.ID] = reason
		if covBy != "" {
			excludedCoveredBy[c.ID] = covBy
		}
	}

	wireGate := newStandingWireGate(opts, asOfDay)
	wireNoSend := make(map[string]bool)

	// Phase 0: generic safety, scope, privacy and retirement admission.
	eligible := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		c.Bucket = c.bucket()
		if wantTrace {
			allInput = append(allInput, c)
		}
		if nucleus4KIsCatalogCandidate(c) {
			probe := Entry{ruleExecutors: []string{"main", "leader"}}
			if len(c.ruleExecutors) > 0 {
				probe.Who = &settle.WireWho{Mode: settle.WireModeLimited, Executors: c.ruleExecutors}
			}
			narrowed, keep := applyRuleExecutorAllowlist(probe)
			if !keep {
				recordExcl(c, entry.ExitDispExcluded, entry.ExitReasonApplicabilityNoSend, "")
				continue
			}
			c.ruleExecutors = narrowed.Who.Executors
		}
		alreadyBlocked := c.ID != "" && wireNoSend[c.ID]
		if noSend, _ := wireGate.evaluate(c, false, settle.WireApplicability{}, opts, alreadyBlocked); noSend {
			if c.ID != "" {
				wireNoSend[c.ID] = true
			}
			recordExcl(c, entry.ExitDispExcluded, entry.ExitReasonApplicabilityNoSend, "")
			continue
		}
		if disp, reason, covBy, ok := nucleus4KCheckPhase0Admission(c, asOfDay, opts, retiredIdx); !ok {
			recordExcl(c, disp, reason, covBy)
			continue
		}
		eligible = append(eligible, c)
	}

	// Qualification is decided once. Pending corrections and explicit non-hard
	// confirmations form additive segments; only hard rules enter arbitration.
	var profilePool, hardPool, extraPool []Candidate
	for _, c := range eligible {
		if c.Pending {
			c.Text = pendingCorrectionTag + c.Text
			extraPool = append(extraPool, c)
			continue
		}
		if nucleus4KIsCatalogCandidate(c) {
			c.Text = sceneCatalogTag + c.Text
			extraPool = append(extraPool, c)
			continue
		}
		if c.LedgerStatus == entry.LedgerStatusHard && c.Bucket != BucketHot {
			if c.IsConfirmedHard() {
				hardPool = append(hardPool, c)
			} else {
				recordExcl(c, entry.ExitDispRecallOnly, entry.ExitReasonAutoHardNoUserQuote, "")
			}
			continue
		}
		if nucleus4KIsGeneralOverviewProfile(c) {
			profilePool = append(profilePool, c)
			continue
		}
		recordExcl(c, entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KNonNucleusRecallOnly, "")
	}

	arbitratedHard, superseded := arbitrateConflictingStanding(hardPool)
	for _, c := range hardPool {
		if winID, lost := superseded[c.ID]; lost {
			recordExcl(c, entry.ExitDispExcluded, entry.ExitReasonSupersededConflict, winID)
		}
	}
	hardPool = arbitratedHard

	sortPool := func(pool []Candidate, hotOrder bool) {
		sort.SliceStable(pool, func(i, j int) bool {
			a, b := pool[i], pool[j]
			ah := a.IsConfirmedHard() || a.Pinned
			bh := b.IsConfirmedHard() || b.Pinned
			if ah != bh {
				return ah
			}
			if a.RecentViol14d != b.RecentViol14d {
				return a.RecentViol14d > b.RecentViol14d
			}
			if a.ViolationCount != b.ViolationCount {
				return a.ViolationCount > b.ViolationCount
			}
			if !hotOrder {
				ca, cb := standingImportanceClass(a), standingImportanceClass(b)
				if ca != cb {
					return ca > cb
				}
				sa, sb := isUserSovereignStanding(a), isUserSovereignStanding(b)
				if sa != sb {
					return sa
				}
			}
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			if a.Days != b.Days {
				return a.Days > b.Days
			}
			if a.Last != b.Last {
				return a.Last > b.Last
			}
			return a.ID < b.ID
		})
	}
	sortPool(profilePool, false)
	sortPool(hardPool, true)
	if len(profilePool) > 1 {
		for _, c := range profilePool[1:] {
			recordExcl(c, entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KNonNucleusRecallOnly, "")
		}
	}

	dedup := newApplicabilityGlobalDedup(32)
	chosen := make([]Candidate, 0, len(hardPool)+1)
	chosenIDs := make(map[string]bool, len(hardPool)+1)
	addChosen := func(c Candidate) {
		chosen = append(chosen, c)
		if c.ID != "" {
			chosenIDs[c.ID] = true
		}
	}
	admit := func(c Candidate) {
		if c.ID != "" && chosenIDs[c.ID] {
			recordExcl(c, entry.ExitDispCoveredByStanding, "", c.ID)
			return
		}
		ck := newCandidateCoverageKey(c)
		if priorID, dup := dedup.checkDuplicate(c, &ck, true); dup {
			recordExcl(c, entry.ExitDispCoveredByStanding, "", priorID)
			return
		}
		addChosen(c)
		dedup.add(c, &ck)
	}
	if len(profilePool) > 0 {
		admit(profilePool[0])
	}
	for _, c := range hardPool {
		admit(c)
	}
	for _, c := range extraPool {
		addChosen(c)
	}

	if !wantTrace {
		return chosen, nil
	}
	traces := make([]entry.ExitTraceItem, 0, len(allInput))
	tracedID := make(map[string]bool, len(allInput))
	for _, c := range allInput {
		if c.ID != "" {
			if tracedID[c.ID] {
				continue
			}
			tracedID[c.ID] = true
		}
		kind := c.TraceKind
		if kind == "" {
			kind = TraceKindEntry
		}
		tr := entry.ExitTraceItem{
			ID:   c.ID,
			Kind: kind,
			Text: tracePreview(c.Text),
		}
		if chosenIDs[c.ID] {
			tr.Disposition = entry.ExitDispStanding
			tr.Slot = Nucleus4KSlot
		} else if disp, ok := excludedDisp[c.ID]; ok {
			tr.Disposition = disp
			tr.ExcludeReason = excludedReason[c.ID]
			tr.CoveredBy = excludedCoveredBy[c.ID]
		} else {
			tr.Disposition = entry.ExitDispRecallOnly
			tr.ExcludeReason = entry.ExitReasonNucleus4KNonNucleusRecallOnly
		}
		traces = append(traces, tr)
	}
	return chosen, traces
}

// nucleus4KCheckPhase0Admission applies the shared Phase 0 generic admission
// filters to standing candidates.
func nucleus4KCheckPhase0Admission(c Candidate, asOfDay string, opts ResidentOptions, retiredIdx *entry.RetiredSourceIndex) (disp, reason, covBy string, ok bool) {
	// Shared lineage tombstone gate.
	if len(opts.Tombstones) > 0 && matchesLineageTombstone(c, opts.Tombstones) {
		return entry.ExitDispExcluded, entry.ExitReasonLedgerTombstoned, "", false
	}
	// Hub rulebook dedup gate.
	if len(opts.HubRulebook) > 0 {
		if matched, rbRef := matchesHubRulebook(c, opts.HubRulebook); matched {
			return entry.ExitDispCoveredByStanding, entry.ExitReasonSupersededByAuthority, rbRef, false
		}
	}
	// Retired source reference guard (explicit-retired-only against opts.ActiveSources).
	if retiredIdx != nil {
		if _, retired := retiredIdx.Match(c.Text); retired {
			return entry.ExitDispExcluded, entry.ExitReasonRetiredSourceRef, "", false
		}
	}
	// Personal detail items stay in on-demand entity recall rather than the 4 KB nucleus.
	if c.PersonalDetail {
		return entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KPersonalDetailRecallOnly, "", false
	}
	// Rule 1: tools / env_procedure -> dynamic recall only (except pending corrections).
	if !c.Pending && (strings.EqualFold(strings.TrimSpace(c.Facet), string(entry.Tools)) ||
		c.MemoryClassV06 == string(entry.ClassEnvProcedure)) {
		return entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KToolsRecallOnly, "", false
	}
	// Rule 2: non-universal where (limited/scoped) -> dynamic recall only.
	whereUniversal, pendingAllowed := nucleus4KWhereUniversal(c, asOfDay, opts)
	if (!c.Pending && !whereUniversal) || (c.Pending && !pendingAllowed) {
		return entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KScopedRecallOnly, "", false
	}
	// Rule 3: domain and sensitive-subject admission (the latter still applies to pending).
	dom := deriveCandidateDomain(c)
	if hasNucleus4KSensitiveSubject(c.Subjects) || (dom != "" && dom != WireDomainGeneral && (!c.Pending || dom != WireDomainWork)) {
		return entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KDomainRecallOnly, "", false
	}
	return "", "", "", true
}

func hasNucleus4KSensitiveSubject(subjects []string) bool {
	for _, raw := range subjects {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "life", "生活", "health", "健康", "track:life", "track:health":
			return true
		}
	}
	return false
}

func deriveCandidateDomain(c Candidate) string {
	if dom := strings.ToLower(strings.TrimSpace(c.Domain)); dom != "" {
		if dom == WireDomainLife && hasHealthCategoryOrSubject(nil, c.Subjects) {
			return WireDomainHealth
		}
		return dom
	}
	return deriveWireDomain(nil, Entry{
		Facet:    c.Facet,
		Subjects: c.Subjects,
		Text:     c.Text,
	})
}

func nucleus4KIsCatalogCandidate(c Candidate) bool {
	return c.FromLedger && c.LedgerStatus == entry.LedgerStatusActive &&
		(c.UserEdited || entry.HasExplicitConfirmation(c.Origin, c.ConfirmedBy, c.HardReason))
}

// nucleus4KIsGeneralOverviewProfile admits only the overview-generated
// general profile family. Portrait claims, L0 identity entries, and
// ledger cognitive patterns are deliberately not profile candidates.
func nucleus4KIsGeneralOverviewProfile(c Candidate) bool {
	return !c.FromLedger &&
		c.Bucket == BucketProfile &&
		strings.HasPrefix(c.ID, "ov:profile:")
}

// nucleus4KWhereUniversal returns the legacy non-pending admission result and
// whether a pending correction's scope is actually delivered by the wire fold.
func nucleus4KWhereUniversal(c Candidate, asOfDay string, opts ResidentOptions) (bool, bool) {
	universal := true
	scopeField := false
	if sc := strings.ToLower(strings.TrimSpace(c.Scope)); sc != "" && sc != "global" && sc != "any" {
		universal, scopeField = false, true
	}
	if c.ApplicabilityReading == nil {
		return universal, universal
	}
	if scopeField && !c.Pending {
		return false, false
	}
	readingScoped := false
	for _, g := range c.ApplicabilityReading.Groups {
		if g.App.Place.Value == settle.TriLimited && len(g.App.Place.LimitedTo) > 0 {
			readingScoped = true
		}
	}
	raw := memsrcFoldForWire(opts.ClaimsSource, c.ID, *c.ApplicabilityReading, c.ApplicabilityCorrections, asOfDay, false)
	if raw.Where.Mode == settle.WireModeLimited {
		universal = false
	}
	if !c.Pending || (universal && !readingScoped) {
		return universal, true
	}
	foldOpts := WireFoldOptions{Source: opts.ClaimsSource, Now: asOfDay}
	if opts.WireFoldOptions != nil {
		foldOpts = *opts.WireFoldOptions
	}
	w := foldReadingForWire(c.ID, *c.ApplicabilityReading, c.ApplicabilityCorrections, nil, foldOpts, nil, false)
	if !scopeField && w.Where != nil && w.Where.Mode == settle.WireModeAny {
		return universal, true
	}
	return universal, !w.NoSend && opts.WireApplicabilityActive && w.Where != nil && w.Where.Mode == settle.WireModeLimited
}

// arbitrateConflictingStanding detects mutually exclusive standing rules on the
// same topic/object with opposing permission/prohibition polarity and retains the
// higher-authority (or newer) rule while recording superseded loser IDs -> winner ID.
// Purely generic: relies on structural permission polarity and entry.ClassifyPermissionPolarity.
func arbitrateConflictingStanding(cands []Candidate) (kept []Candidate, superseded map[string]string) {
	if len(cands) < 2 {
		return cands, nil
	}
	type indexed struct {
		origIdx  int
		cand     Candidate
		pol      int // +1 permissive/grant, -1 restrictive/forbid, 0 neutral
		stemSet  norm.BigramSet
		subjects map[string]bool
	}
	items := make([]indexed, len(cands))
	for i, c := range cands {
		pol := candidateConflictPolarity(c)
		stem := stripConflictPolarityCues(StripStandingTag(c.Text))
		subs := make(map[string]bool, len(c.Subjects)+len(c.AnchorTerms))
		for _, s := range c.Subjects {
			if low := strings.ToLower(strings.TrimSpace(s)); low != "" && !strings.HasPrefix(low, "track:") {
				subs[low] = true
			}
		}
		for _, a := range c.AnchorTerms {
			if low := strings.ToLower(strings.TrimSpace(a)); low != "" {
				subs[low] = true
			}
		}
		items[i] = indexed{
			origIdx:  i,
			cand:     c,
			pol:      pol,
			stemSet:  norm.NewBigramSet(stem),
			subjects: subs,
		}
	}

	// Sort a working index by authority/recency descending so earlier items strictly beat later ones.
	order := make([]int, len(items))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return conflictWinnerBefore(items[order[i]].cand, items[order[j]].cand)
	})

	superseded = make(map[string]string)
	dropped := make([]bool, len(items))
	var winners []int

	for _, idx := range order {
		cur := items[idx]
		lostTo := ""
		for _, wIdx := range winners {
			win := items[wIdx]
			if cur.cand.ID != "" && cur.cand.ID == win.cand.ID {
				continue
			}
			if candidatesMutuallyConflicting(win.cand, win.pol, win.stemSet, win.subjects, cur.cand, cur.pol, cur.stemSet, cur.subjects) {
				lostTo = win.cand.ID
				if lostTo == "" {
					lostTo = "conflict_winner"
				}
				break
			}
		}
		if lostTo != "" {
			dropped[idx] = true
			if cur.cand.ID != "" {
				superseded[cur.cand.ID] = lostTo
			}
			continue
		}
		winners = append(winners, idx)
	}

	if len(superseded) == 0 {
		return cands, nil
	}
	kept = make([]Candidate, 0, len(cands)-len(superseded))
	for i, c := range cands {
		if !dropped[i] {
			kept = append(kept, c)
		}
	}
	return kept, superseded
}

func conflictWinnerBefore(a, b Candidate) bool {
	if a.DemotedByConflict != b.DemotedByConflict {
		return !a.DemotedByConflict
	}
	aa, ba := conflictAuthorityRank(a), conflictAuthorityRank(b)
	if aa != ba {
		return aa > ba
	}
	if a.Last != b.Last {
		return a.Last > b.Last
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.Days != b.Days {
		return a.Days > b.Days
	}
	return a.ID < b.ID
}

func conflictAuthorityRank(c Candidate) int {
	switch {
	case c.IsConfirmedHard():
		return 5
	case c.Pinned:
		return 4
	case c.UserEdited:
		return 3
	case c.UserOwned || c.SeedConfirmed:
		return 2
	case c.Hard:
		return 1
	default:
		return 0
	}
}

func candidatesMutuallyConflicting(
	a Candidate, aPol int, aStem norm.BigramSet, aSubs map[string]bool,
	b Candidate, bPol int, bStem norm.BigramSet, bSubs map[string]bool,
) bool {
	if aPol == 0 || bPol == 0 || aPol == bPol {
		return false
	}
	// Require opposite polarity AND substantive topic overlap (either high stem
	// Jaccard similarity or shared subject/anchor plus moderate stem overlap).
	if aStem.Len() == 0 || bStem.Len() == 0 {
		return false
	}
	if norm.JaccardSetsAtLeast(aStem, bStem, 0.45) {
		return true
	}
	sharedSub := false
	for k := range aSubs {
		if bSubs[k] {
			sharedSub = true
			break
		}
	}
	if sharedSub && norm.JaccardSetsAtLeast(aStem, bStem, 0.25) {
		return true
	}
	return false
}

var (
	// Multi-character unambiguous Chinese prohibition prefixes scoped exclusively to
	// nucleus4k standing conflict arbitration (keeps the global entry polarity
	// classifier untouched for legacy/core15). Excludes "不准" to avoid matching
	// "不准确" ("inaccurate").
	nucleus4KMultiCharProhibitRe = regexp.MustCompile(
		`(?:不允许|不许|不准许)[^，。；,.;]{0,10}(?:直接|自动|擅自|强推|推送|直推|外发|发送|删除|删改|合并|合入|部署|发布|轮换|修改凭据|放行|跳过确认|免确认)`)
	// Single-character Chinese prohibition prefixes MUST sit immediately before
	// the guarded action verb (zero spacing) and never inside compounds such as
	// "特别"/"别人"/"区别"/"分别".
	nucleus4KAdjacentProhibitRe = regexp.MustCompile(
		`(?:别再?|勿)(?:直接|自动|擅自|强推|推送|直推|外发|发送|删除|删改|合并|合入|部署|发布|轮换|修改凭据|放行|跳过确认|免确认)`)
)

func isBieCompoundLeadRune(r rune) bool {
	switch r {
	case '特', '区', '分', '个', '识', '判', '差', '告', '离', '类', '级', '性', '国', '派', '系', '有', '无':
		return true
	default:
		return false
	}
}

func hasNucleus4KChineseProhibitPrefix(text string) bool {
	if nucleus4KMultiCharProhibitRe.MatchString(text) {
		return true
	}
	for _, loc := range nucleus4KAdjacentProhibitRe.FindAllStringIndex(text, -1) {
		start := loc[0]
		if strings.HasPrefix(text[start:], "别") && start > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:start])
			if isBieCompoundLeadRune(prev) {
				continue
			}
		}
		return true
	}
	return false
}

// candidateConflictPolarity maps structural PermissionPolarity directly (treating
// explicit PermissionNeutral as 0 without falling back), checks nucleus4k's local
// precise Chinese prohibition prefixes, and delegates remaining unclassified
// candidates to entry.ClassifyPermissionPolarity.
func candidateConflictPolarity(c Candidate) int {
	switch strings.ToLower(strings.TrimSpace(c.PermissionPolarity)) {
	case entry.PermissionGrantOrRelax:
		return 1
	case entry.PermissionRestrictOrVerify:
		return -1
	case entry.PermissionNeutral:
		return 0
	}
	clean := StripStandingTag(c.Text)
	if hasNucleus4KChineseProhibitPrefix(clean) {
		return -1
	}
	switch entry.ClassifyPermissionPolarity(clean, "") {
	case entry.PermissionGrantOrRelax:
		return 1
	case entry.PermissionRestrictOrVerify:
		return -1
	default:
		return 0
	}
}

func stripConflictPolarityCues(text string) string {
	low := strings.ToLower(text)
	for _, cue := range conflictStemStripPhrases {
		low = strings.ReplaceAll(low, cue, " ")
	}
	return strings.TrimSpace(low)
}

// conflictStemStripPhrases removes common permission/prohibition boilerplate so
// topic-overlap Jaccard compares the action/target rather than the polarity verb.
// Never used for polarity classification (see candidateConflictPolarity).
var conflictStemStripPhrases = []string{
	"must not", "do not", "don't", "never ", "forbid", "prohibit", "block ", "require approval", "ask before", "confirm before",
	"without asking", "without confirmation", "auto-approve", "automatically ", "skip confirmation", "allow ", "permit ", "directly ", "freely ",
	"不允许", "不能", "严禁", "禁止", "不得", "切勿", "不要", "不可", "必须先确认", "未经确认不得", "先询问再",
	"无需确认", "跳过确认", "免确认", "自动执行", "直接执行", "可直接", "允许", "放行",
}

// nucleus4KDemotedRankForEntry computes a deterministic recall rank in
// [Nucleus4KDemotedRankMin, Nucleus4KDemotedRankMax] (760..880) for active
// curated entries migrated to the dynamic recall pool under StandingProfileNucleus4K.
func nucleus4KDemotedRankForEntry(st *store.State, e *entry.Entry, baseRank int) int {
	if e == nil {
		return baseRank
	}
	if !nucleus4KEligibleForDemotedFloor(st, e) {
		return baseRank
	}
	bonus := 0
	if st.EntryHard(e) {
		bonus += 60
	}
	if e.Pinned {
		bonus += 40
	}
	if entry.IsTrueUserOwned(e) || (e.User != nil && strings.TrimSpace(e.User.Text) != "") {
		bonus += 30
	}
	if e.Facet == entry.Tools || e.EffectiveMemoryClass() == entry.ClassEnvProcedure {
		bonus += 20
	}
	r := Nucleus4KDemotedRankMin + bonus
	if r > Nucleus4KDemotedRankMax {
		r = Nucleus4KDemotedRankMax
	}
	if baseRank > r {
		return min(baseRank, Nucleus4KDemotedRankMax)
	}
	return r
}

func nucleus4KEligibleForDemotedFloor(st *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if StatusInState(st, e) == "active" {
		return true
	}
	if st.EntryHard(e) || e.Pinned || (e.User != nil && strings.TrimSpace(e.User.Text) != "") || entry.IsTrueUserOwned(e) || userConfirmedRight(e) {
		return true
	}
	return false
}

// nucleus4KDemotedRankForSynthetic clamps high-value synthetic recall entries
// (ledger rules, overview contracts/principles/guardrails, portrait claims) into
// [Nucleus4KDemotedRankMin, Nucleus4KDemotedRankMax] (760..880) under nucleus4k.
func nucleus4KDemotedRankForSynthetic(baseRank int, hard, confirmed bool) int {
	r := Nucleus4KDemotedRankMin + 20
	if confirmed {
		r += 40
	}
	if hard {
		r += 60
	}
	if r > Nucleus4KDemotedRankMax {
		r = Nucleus4KDemotedRankMax
	}
	if baseRank > r {
		return min(baseRank, Nucleus4KDemotedRankMax)
	}
	return r
}
