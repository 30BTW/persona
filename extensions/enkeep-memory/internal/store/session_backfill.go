package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
)

const (
	CurrentSessionBackfillVersion = 2
	CurrentJournalVersion         = 2
)

type SessionBackfillObservation struct {
	HasAuthoritativeOrigin bool               `json:"has_authoritative_origin,omitempty"`
	StartedByPersona       bool               `json:"started_by_persona,omitempty"`
	FirstMsgOrigin         string             `json:"first_msg_origin,omitempty"`
	FirstMsgRelay          string             `json:"first_msg_relay,omitempty"`
	FirstMsgText           string             `json:"first_msg_text,omitempty"`
	Cwd                    string             `json:"cwd,omitempty"`
	SuggestedClass         entry.SessionClass `json:"suggested_class,omitempty"`
	ExplicitOverride       bool               `json:"explicit_override,omitempty"`
	ExplicitClass          entry.SessionClass `json:"explicit_class,omitempty"`
	ExplicitByPersona      bool               `json:"explicit_by_persona,omitempty"`
	ExplicitReason         string             `json:"explicit_reason,omitempty"`
}

type SessionBackfillOptions struct {
	DryRun       bool
	Observations map[string]SessionBackfillObservation
	Rules        *entry.SessionProvenanceRules
}

// SeenSessionSnapshot stores only provenance fields (no Last, titles, paths, or quotes) for CAS rollback.
type SeenSessionSnapshot struct {
	SessionClass       entry.SessionClass `json:"session_class,omitempty"`
	SessionClassReason string             `json:"session_class_reason,omitempty"`
	FirstMsgOrigin     string             `json:"first_msg_origin,omitempty"`
	FirstMsgRelay      string             `json:"first_msg_relay,omitempty"`
	ByPersona          bool               `json:"by_persona,omitempty"`
}

// ProvenanceChange records before/after JSON snapshots of one modified entry or rule for lossless CAS rollback.
type ProvenanceChange struct {
	ID     string          `json:"id"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

type SessionBackfillJournalEntry struct {
	SessionID string              `json:"session_id"`
	Before    SeenSessionSnapshot `json:"before"`
	After     SeenSessionSnapshot `json:"after"`
}

type SessionBackfillJournal struct {
	Version         int                           `json:"version"`
	VersionFrom     int                           `json:"version_from"`
	VersionTo       int                           `json:"version_to"`
	StoreCacheFrom  int                           `json:"store_cache_from,omitempty"`
	StoreCacheTo    int                           `json:"store_cache_to,omitempty"`
	LedgerCacheFrom int                           `json:"ledger_cache_from,omitempty"`
	LedgerCacheTo   int                           `json:"ledger_cache_to,omitempty"`
	SHA256          string                        `json:"sha256"`
	Entries         []SessionBackfillJournalEntry `json:"entries"`
	EntryChanges    []ProvenanceChange            `json:"entry_changes,omitempty"`
	RuleChanges     []ProvenanceChange            `json:"rule_changes,omitempty"`
}

type SessionRollbackReport struct {
	DryRun                   bool     `json:"dry_run"`
	JournalEntries           int      `json:"journal_entries"`
	Restored                 int      `json:"restored"`
	AlreadyRolledBack        int      `json:"already_rolled_back"`
	SkippedConflict          int      `json:"skipped_conflict"`
	SkippedMissing           int      `json:"skipped_missing"`
	ConflictSessionIDs       []string `json:"conflict_session_ids,omitempty"`
	MissingSessionIDs        []string `json:"missing_session_ids,omitempty"`
	EntriesRestored          int      `json:"entries_restored,omitempty"`
	EntriesAlreadyRolledBack int      `json:"entries_already_rolled_back,omitempty"`
	EntriesSkippedConflict   int      `json:"entries_skipped_conflict,omitempty"`
	EntriesSkippedMissing    int      `json:"entries_skipped_missing,omitempty"`
	ConflictEntryIDs         []string `json:"conflict_entry_ids,omitempty"`
	MissingEntryIDs          []string `json:"missing_entry_ids,omitempty"`
	RulesRestored            int      `json:"rules_restored,omitempty"`
	RulesAlreadyRolledBack   int      `json:"rules_already_rolled_back,omitempty"`
	RulesSkippedConflict     int      `json:"rules_skipped_conflict,omitempty"`
	RulesSkippedMissing      int      `json:"rules_skipped_missing,omitempty"`
	ConflictRuleIDs          []string `json:"conflict_rule_ids,omitempty"`
	MissingRuleIDs           []string `json:"missing_rule_ids,omitempty"`
}

func snapshotOfSeen(ss *SeenSession) SeenSessionSnapshot {
	return SeenSessionSnapshot{ss.SessionClass, ss.SessionClassReason, ss.FirstMsgOrigin, ss.FirstMsgRelay, ss.ByPersona}
}

// JSONBytesEqual compares two JSON payloads ignoring formatting whitespace.
func JSONBytesEqual(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil {
		return bytes.Equal(ca.Bytes(), cb.Bytes())
	}
	return bytes.Equal(a, b)
}

func computeJournalSHA256(j SessionBackfillJournal) string {
	j.SHA256 = ""
	raw, _ := json.Marshal(j)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func FinalizeSessionBackfillJournal(j *SessionBackfillJournal) {
	if j != nil {
		j.Version = CurrentJournalVersion
		j.SHA256 = computeJournalSHA256(*j)
	}
}

func ValidateSessionBackfillJournal(j SessionBackfillJournal) error {
	if j.Version != CurrentJournalVersion {
		return fmt.Errorf("unsupported rollback journal version %d (want %d)", j.Version, CurrentJournalVersion)
	}
	if strings.TrimSpace(j.SHA256) == "" {
		return errors.New("rollback journal missing sha256")
	}
	if want := computeJournalSHA256(j); !strings.EqualFold(strings.TrimSpace(j.SHA256), want) {
		return fmt.Errorf("rollback journal sha256 mismatch: got %s, want %s", j.SHA256, want)
	}
	return nil
}

type SessionBackfillAudit struct {
	SessionID    string             `json:"session_id"`
	OldClass     entry.SessionClass `json:"old_class,omitempty"`
	NewClass     entry.SessionClass `json:"new_class,omitempty"`
	OldByPersona bool               `json:"old_by_persona,omitempty"`
	NewByPersona bool               `json:"new_by_persona,omitempty"`
	Reason       string             `json:"reason"`
}

type SessionBackfillReport struct {
	DryRun             bool                    `json:"dry_run"`
	VersionFrom        int                     `json:"version_from"`
	VersionTo          int                     `json:"version_to"`
	Scanned            int                     `json:"scanned"`
	Updated            int                     `json:"updated"`
	CorrectedFromValid int                     `json:"corrected_from_valid"`
	ByTransition       map[string]int          `json:"by_transition,omitempty"`
	ByReason           map[string]int          `json:"by_reason,omitempty"`
	Audits             []SessionBackfillAudit  `json:"audits,omitempty"`
	Journal            *SessionBackfillJournal `json:"-"`
	OwnerQuotesDefault entry.OwnerQuoteCounts  `json:"owner_quotes_default"`
	OwnerQuotesStrict  entry.OwnerQuoteCounts  `json:"owner_quotes_strict"`
}

func BackfillSeenSessions(st *State, opts SessionBackfillOptions) SessionBackfillReport {
	rep := SessionBackfillReport{DryRun: opts.DryRun, ByTransition: map[string]int{}, ByReason: map[string]int{}}
	if st == nil {
		return rep
	}
	rep.VersionFrom, rep.VersionTo = st.SessionBackfillVersion, st.SessionBackfillVersion
	workSessions := st.SeenSessions
	if opts.DryRun {
		workSessions = make(map[string]*SeenSession, len(st.SeenSessions))
		for k, v := range st.SeenSessions {
			if v != nil {
				cp := *v
				workSessions[k] = &cp
			}
		}
	}
	keys := make([]string, 0, len(workSessions))
	for k := range workSessions {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var journalEntries []SessionBackfillJournalEntry
	for _, sid := range keys {
		ss := workSessions[sid]
		if ss == nil {
			continue
		}
		rep.Scanned++
		old := *ss
		changed, reason := applySessionBackfillOne(sid, ss, opts.Observations[sid], opts.Rules)
		if !changed {
			continue
		}
		rep.Updated++
		if old.SessionClass.Valid() && old.SessionClass != ss.SessionClass {
			rep.CorrectedFromValid++
		}
		oldCls, newCls := string(old.SessionClass), string(ss.SessionClass)
		if oldCls == "" {
			oldCls = "unclassified"
		}
		if newCls == "" {
			newCls = "unclassified"
		}
		rep.ByTransition[oldCls+"->"+newCls]++
		if reason != "" {
			rep.ByReason[reason]++
		}
		if old.SessionClass != ss.SessionClass || old.ByPersona != ss.ByPersona {
			rep.Audits = append(rep.Audits, SessionBackfillAudit{
				SessionID: sid, OldClass: old.SessionClass, NewClass: ss.SessionClass,
				OldByPersona: old.ByPersona, NewByPersona: ss.ByPersona, Reason: reason,
			})
		}
		if beforeSnap, afterSnap := snapshotOfSeen(&old), snapshotOfSeen(ss); beforeSnap != afterSnap {
			journalEntries = append(journalEntries, SessionBackfillJournalEntry{SessionID: sid, Before: beforeSnap, After: afterSnap})
		}
	}
	if rep.VersionTo < CurrentSessionBackfillVersion {
		rep.VersionTo = CurrentSessionBackfillVersion
	}
	if !opts.DryRun {
		st.SessionBackfillVersion = rep.VersionTo
	}
	if len(journalEntries) > 0 {
		rep.Journal = &SessionBackfillJournal{VersionFrom: rep.VersionFrom, VersionTo: rep.VersionTo, Entries: journalEntries}
		FinalizeSessionBackfillJournal(rep.Journal)
	}
	rep.OwnerQuotesDefault, rep.OwnerQuotesStrict = countStateOwnerQuotes(st, (&State{SeenSessions: workSessions}).QuoteHintLookup())
	if len(rep.ByTransition) == 0 {
		rep.ByTransition = nil
	}
	if len(rep.ByReason) == 0 {
		rep.ByReason = nil
	}
	return rep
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

func isExplicitOverrideBackfillReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return r == "explicit_override" || strings.HasPrefix(r, "explicit_override:")
}

func normalizeBackfillOverrideReason(reason string) string {
	r := strings.TrimSpace(reason)
	if r == "" || r == "explicit_override" {
		return "explicit_override"
	}
	if strings.HasPrefix(r, "explicit_override:") {
		return r
	}
	return "explicit_override:" + r
}

func applySessionBackfillOne(sid string, ss *SeenSession, obs SessionBackfillObservation, rules *entry.SessionProvenanceRules) (bool, string) {
	before := *ss
	prevProtected := isExplicitOverrideBackfillReason(before.SessionClassReason) || strings.TrimSpace(before.SessionClassReason) == "platform_started_by_persona_false_user_first"
	prevProtectedHuman := prevProtected && !before.ByPersona && before.SessionClass != entry.SessionDispatchedTask && before.SessionClass != entry.SessionScheduled

	if cwd := strings.TrimSpace(obs.Cwd); cwd != "" && ss.Cwd == "" {
		ss.Cwd = cwd
	}
	obsOrigin, hasFirstText, obsRelay := strings.TrimSpace(obs.FirstMsgOrigin), strings.TrimSpace(obs.FirstMsgText) != "", strings.TrimSpace(obs.FirstMsgRelay)
	if obsRelay == "" && hasFirstText {
		obsRelay = relay.FirstMsgRelayTag(obs.FirstMsgText)
	}
	clearAutoRelay := func() {
		if strings.EqualFold(strings.TrimSpace(ss.FirstMsgOrigin), "notice") {
			ss.FirstMsgOrigin = ""
		}
		if r := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay)); r == relay.RelayPersonaStrong || r == relay.Persona {
			ss.FirstMsgRelay = ""
		}
	}

	if obs.ExplicitOverride {
		if obsOrigin != "" {
			ss.FirstMsgOrigin = obsOrigin
		}
		if hasFirstText || obsRelay != "" {
			ss.FirstMsgRelay = obsRelay
		}
		ss.SessionClass, ss.ByPersona, ss.SessionClassReason = obs.ExplicitClass, obs.ExplicitByPersona, normalizeBackfillOverrideReason(obs.ExplicitReason)
		if !ss.ByPersona && ss.SessionClass != entry.SessionDispatchedTask && ss.SessionClass != entry.SessionScheduled {
			clearAutoRelay()
		}
		return *ss != before, ss.SessionClassReason
	}
	effOrigin, effRelay := strings.ToLower(strings.TrimSpace(ss.FirstMsgOrigin)), strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay))
	if obsOrigin != "" {
		effOrigin = strings.ToLower(obsOrigin)
	}
	if hasFirstText || obsRelay != "" {
		effRelay = strings.ToLower(obsRelay)
	}
	if !isExplicitOverrideBackfillReason(before.SessionClassReason) && obs.HasAuthoritativeOrigin && !obs.StartedByPersona &&
		effOrigin == "user" && effRelay != relay.RelayPersonaStrong && effRelay != relay.Persona {
		if before.ByPersona || before.SessionClass == entry.SessionDispatchedTask ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgOrigin), "notice") ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.RelayPersonaStrong) ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.Persona) {
			ss.ByPersona, ss.FirstMsgOrigin = false, "user"
			clearAutoRelay()
			if ss.SessionClass = obs.SuggestedClass; ss.SessionClass == entry.SessionDispatchedTask {
				ss.SessionClass = ""
			}
			ss.SessionClassReason = "platform_started_by_persona_false_user_first"
			return *ss != before, ss.SessionClassReason
		}
	}
	if prevProtected {
		if !prevProtectedHuman {
			ss.FirstMsgOrigin = entry.StrongerFirstMsgOrigin(ss.FirstMsgOrigin, obsOrigin)
			ss.FirstMsgRelay = entry.StrongerFirstMsgRelay(ss.FirstMsgRelay, obsRelay)
		}
		ss.ByPersona, ss.SessionClass, ss.SessionClassReason = before.ByPersona, before.SessionClass, before.SessionClassReason
		if *ss == before {
			return false, ""
		}
		return true, "metadata_enriched"
	}
	ss.FirstMsgOrigin = entry.StrongerFirstMsgOrigin(ss.FirstMsgOrigin, obsOrigin)
	ss.FirstMsgRelay = entry.StrongerFirstMsgRelay(ss.FirstMsgRelay, obsRelay)
	if obs.HasAuthoritativeOrigin && obs.StartedByPersona {
		ss.ByPersona = true
	}
	cls, structReason := entry.ClassifySessionStructural(entry.SessionStructuralInput{
		SessionID: sid, Title: ss.Title, Project: ss.Project, Cwd: ss.Cwd,
		FirstMsgOrigin: ss.FirstMsgOrigin, FirstMsgRelay: ss.FirstMsgRelay, ByPersona: ss.ByPersona,
	}, rules)
	if obs.HasAuthoritativeOrigin && obs.StartedByPersona && cls == entry.SessionDispatchedTask {
		structReason = "platform_registry"
	}
	prevRank, nextRank := entry.SessionClassStrength(ss.SessionClass), entry.SessionClassStrength(cls)
	var reason string
	isLegacyUnverifiedDH := before.SessionClass == entry.SessionDirectHuman && (before.SessionClassReason == "" || before.SessionClassReason == "direct_human")
	switch {
	case nextRank >= 2 && (nextRank > prevRank || (nextRank == prevRank && ss.SessionClassReason == "")):
		ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
	case cls == entry.SessionDirectHuman && structReason == "legacy_personal_flow_space" &&
		(prevRank < entry.SessionClassStrength(entry.SessionMetaDev) || (ss.SessionClass == entry.SessionMetaDev && ss.SessionClassReason == "")) &&
		(ss.SessionClass != entry.SessionDirectHuman || ss.SessionClassReason == ""):
		ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
	case isLegacyUnverifiedDH:
		ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
	}
	if *ss == before {
		return false, ""
	}
	if reason == "" {
		reason = "metadata_enriched"
	}
	return true, reason
}

// ApplySessionBackfillJournal validates journal version+SHA-256 and applies (reverse=false)
// or reverts (reverse=true) recorded session and entry snapshots via CAS checks.
func ApplySessionBackfillJournal(st *State, journal SessionBackfillJournal, reverse, dryRun bool) (SessionRollbackReport, error) {
	rep := SessionRollbackReport{DryRun: dryRun, JournalEntries: len(journal.Entries)}
	if err := ValidateSessionBackfillJournal(journal); err != nil {
		return rep, err
	}
	if st == nil {
		return rep, nil
	}
	for _, je := range journal.Entries {
		ss := st.SeenSessions[je.SessionID]
		if ss == nil {
			rep.SkippedMissing++
			rep.MissingSessionIDs = append(rep.MissingSessionIDs, je.SessionID)
			continue
		}
		expect, target := je.Before, je.After
		if reverse {
			expect, target = je.After, je.Before
		}
		switch snapshotOfSeen(ss) {
		case expect:
			if !dryRun {
				ss.SessionClass, ss.SessionClassReason = target.SessionClass, target.SessionClassReason
				ss.FirstMsgOrigin, ss.FirstMsgRelay, ss.ByPersona = target.FirstMsgOrigin, target.FirstMsgRelay, target.ByPersona
			}
			rep.Restored++
		case target:
			rep.AlreadyRolledBack++
		default:
			rep.SkippedConflict++
			rep.ConflictSessionIDs = append(rep.ConflictSessionIDs, je.SessionID)
		}
	}
	for _, ec := range journal.EntryChanges {
		e := st.Entries[ec.ID]
		if e == nil {
			rep.EntriesSkippedMissing++
			rep.MissingEntryIDs = append(rep.MissingEntryIDs, ec.ID)
			continue
		}
		expect, target := ec.Before, ec.After
		if reverse {
			expect, target = ec.After, ec.Before
		}
		cur := entryProvenanceJSON(st, e)
		switch {
		case JSONBytesEqual(cur, expect):
			if !dryRun {
				applyEntryProvenanceJSON(e, target)
			}
			rep.EntriesRestored++
		case JSONBytesEqual(cur, target):
			rep.EntriesAlreadyRolledBack++
		default:
			rep.EntriesSkippedConflict++
			rep.ConflictEntryIDs = append(rep.ConflictEntryIDs, ec.ID)
		}
	}
	if !dryRun && rep.SkippedConflict == 0 && rep.EntriesSkippedConflict == 0 {
		vFrom, vTo, cFrom, cTo := journal.VersionFrom, journal.VersionTo, journal.StoreCacheFrom, journal.StoreCacheTo
		if reverse {
			vFrom, vTo, cFrom, cTo = vTo, vFrom, cTo, cFrom
		}
		if (rep.Restored > 0 || rep.AlreadyRolledBack > 0) && st.SessionBackfillVersion == vFrom {
			st.SessionBackfillVersion = vTo
		}
		if cFrom != cTo && st.ProvenanceCacheVersion == cFrom {
			st.ProvenanceCacheVersion = cTo
		}
	}
	sort.Strings(rep.ConflictSessionIDs)
	sort.Strings(rep.MissingSessionIDs)
	sort.Strings(rep.ConflictEntryIDs)
	sort.Strings(rep.MissingEntryIDs)
	return rep, nil
}

// RollbackSeenSessions reverts a validated journal via CAS (reverse direction of ApplySessionBackfillJournal).
func RollbackSeenSessions(st *State, journal SessionBackfillJournal, dryRun bool) (SessionRollbackReport, error) {
	return ApplySessionBackfillJournal(st, journal, true, dryRun)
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
