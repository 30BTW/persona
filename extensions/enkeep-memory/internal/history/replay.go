package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Zero-model replay: because every
// raw contract answer is packed in the monthly archive and every projection is
// deterministic, changing a settlement rule (the pure settler, the core slot
// table input, aliases or corrections) and re-settling a pilot month costs
// ZERO model calls. ReplayArchiveMonth streams the archived RawEntries,
// re-projects each answer and re-runs the shared settler with the supplied
// policy. It never calls ContractCaller and never writes state; callers may
// feed the resulting projections to a sink or inspect the decisions.

// ErrStoreMissing is returned by replay/purge entry points without a Store.
var ErrStoreMissing = errors.New("history: store is required")

// VerifiedQuoteDigest returns the non-sensitive SHA-256 hex fingerprint of one
// verified (lineNumber, segmentedCanonicalQuote) citation pair, preserving
// ellipsis segment boundaries to match norm.Match semantics (P1-19).
func VerifiedQuoteDigest(line int, quote string) string {
	segs := norm.CanonicalSegments(quote)
	if line <= 0 || len(segs) == 0 {
		return ""
	}
	h := sha256.New()
	_, _ = h.Write([]byte(strconv.Itoa(line)))
	for _, seg := range segs {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(seg))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// VerifiedQuoteDigestForDay returns the SHA-256 hex fingerprint of one verified
// (day, lineNumber, segmentedCanonicalQuote) citation pair for cross-day evidence
// rows whose day differs from the archive row's primary day.
func VerifiedQuoteDigestForDay(day string, line int, quote string) string {
	day = strings.TrimSpace(day)
	segs := norm.CanonicalSegments(quote)
	if day == "" || line <= 0 || len(segs) == 0 {
		return ""
	}
	h := sha256.New()
	_, _ = h.Write([]byte(day))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(line)))
	for _, seg := range segs {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(seg))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sourceLineKey(day string, line int) string {
	return strings.TrimSpace(day) + "#" + strconv.Itoa(line)
}

// collectVerifiedQuoteDigests hashes verified (day, line, quote) pairs across
// single-day and cross-day evidence rows of freshly projected entries, and
// optionally populates sourceLineWho ("YYYY-MM-DD#N" -> who) for cross-day rows.
func collectVerifiedQuoteDigests(p *UnitProjection, primaryDay string, dayBodies map[string]map[int]string, dayLineWho map[string]map[int]string) ([]string, map[string]string) {
	if p == nil || len(dayBodies) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	var out []string
	var sourceWho map[string]string
	for _, e := range p.Entries {
		if e == nil {
			continue
		}
		for _, ev := range e.Evidence {
			evDay := strings.TrimSpace(ev.Day)
			if evDay == "" {
				evDay = primaryDay
			}
			bodies := dayBodies[evDay]
			if len(bodies) == 0 {
				continue
			}
			body, ok := bodies[ev.N]
			if !ok {
				continue
			}
			if hit, _ := norm.Match(ev.Quote, body); !hit {
				continue
			}
			var d string
			if evDay == primaryDay {
				d = VerifiedQuoteDigest(ev.N, ev.Quote)
			} else {
				d = VerifiedQuoteDigestForDay(evDay, ev.N, ev.Quote)
				if whoMap := dayLineWho[evDay]; whoMap != nil {
					if who, hasWho := whoMap[ev.N]; hasWho {
						if sourceWho == nil {
							sourceWho = make(map[string]string)
						}
						sourceWho[sourceLineKey(evDay, ev.N)] = who
					}
				}
			}
			if d != "" && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	sort.Strings(out)
	return out, sourceWho
}

// restoreVerifiedProjection reconstructs a UnitProjection from a daily-pipeline
// archived RawEntry (PipelineVersion != ""), preserving exact curate.EntryIDs,
// Era=history/Candidate/Count=0 invariants, cross-day evidence, and Supply-added
// evidence without re-running lenient projection over raw rejected items.
func restoreVerifiedProjection(item QueueItem, raw RawEntry, nowRFC string) *UnitProjection {
	p := &UnitProjection{
		Item:             item,
		AsOf:             asOfDay(nowRFC),
		RawAnswer:        raw.Text,
		AnswerBytes:      len(raw.Text),
		NonRealFiltered:  raw.NonRealFiltered,
		ViaDailyPipeline: true,
		Entries:          make([]*entry.Entry, 0, len(raw.VerifiedEntries)),
	}
	if parsed, err := parseContractAnswer(raw.Text); err == nil {
		p.Observations = parsed.TotalObservations
		p.Facts = parsed.TotalFacts
		if p.NonRealFiltered == 0 {
			for _, o := range parsed.Observations {
				if settle.IsNonRealContext(o.Ctx) {
					p.NonRealFiltered++
				}
			}
			for _, f := range parsed.Facts {
				if settle.IsNonRealContext(f.Ctx) {
					p.NonRealFiltered++
				}
			}
		}
	}
	for _, ve := range raw.VerifiedEntries {
		if ve == nil {
			continue
		}
		p.Entries = append(p.Entries, ve.CloneAsHistoryCandidate())
	}
	return p
}

// ReplayOptions controls one month replay.
type ReplayOptions struct {
	// AsOf is the deterministic settlement day (YYYY-MM-DD or RFC3339).
	AsOf string
	// NowRFC stamps projected entries' Updated field; defaults to a fixed
	// deterministic value when empty so replay output is stable.
	NowRFC string
	// Corrections is the correction/tombstone log for settlement.
	Corrections []settle.CorrectionEvent
	// Aliases is the deterministic value-normalization alias map.
	Aliases map[string]string
	// Population is the existing entry population (live + committed) settled
	// alongside each archived unit's records; nil settles each unit alone.
	Population SlotPopulationProvider
	// KB is an optional read-only KBReader used for zero-model line-body quote
	// verification when RequireVerifiedCitations is true and VerifiedQuotes is
	// absent on legacy archives.
	KB KBReader
	// RequireVerifiedIdentity fails closed when extract-done.jsonl cannot be
	// read/parsed cleanly and skips any archived unit lacking a cross-validated
	// done record (ArchiveKey, Chat, Day, Month, Fingerprint) instead of
	// synthesizing "replay-"+Key.
	RequireVerifiedIdentity bool
	// RequireVerifiedCitations enforces strict quote-to-line verification on
	// projected entries (via KB line bodies or extraction-time VerifiedQuotes
	// digests plus LineWho) and skips unverified entries fail-closed.
	RequireVerifiedCitations bool
}

// ReplayMonthReport aggregates a month replay.
type ReplayMonthReport struct {
	Month                          string            `json:"month"`
	RawEntries                     int               `json:"raw_entries"`
	Projections                    int               `json:"projections"`
	Facts                          int               `json:"facts,omitempty"`
	Entries                        int               `json:"entries"`
	SlotResults                    int               `json:"slot_results"`
	CurrentValues                  int               `json:"current_values"`
	Historical                     int               `json:"historical_values"`
	Dropped                        int               `json:"dropped"`
	SkippedUnverifiedIdentityUnits int               `json:"skipped_unverified_identity_units,omitempty"`
	SkippedUnverifiedCitation      int               `json:"skipped_unverified_citation,omitempty"`
	SkippedNoEvidence              int               `json:"skipped_no_evidence,omitempty"`
	ModelCalls                     int               `json:"model_calls"` // always 0
	ProjectionsOut                 []*UnitProjection `json:"-"`
}

func doneRecordMatchesArchive(rec ExtractDoneRecord, e RawEntry, month string) bool {
	if rec.ArchiveKey == "" || rec.Fingerprint == "" || rec.Chat == "" || rec.Day == "" {
		return false
	}
	if rec.ArchiveKey != e.Key {
		return false
	}
	if e.Chat != "" && rec.Chat != e.Chat {
		return false
	}
	if e.Day != "" && rec.Day != e.Day {
		return false
	}
	if month != "" && !strings.HasPrefix(rec.Day, month+"-") {
		return false
	}
	if rec.Month != "" && month != "" && rec.Month != month {
		return false
	}
	if ArchiveKeyFor(rec.Chat, rec.Day, rec.Fingerprint) != e.Key {
		return false
	}
	if rec.Key != "" && rec.Key != QueueKey(rec.Chat, rec.Day, rec.Fingerprint) {
		return false
	}
	// R4-P0-1: when extract-done binds an exact ArchiveDigest, strictly require
	// the selected RawEntry to match that digest (never vouch for another version).
	if rec.ArchiveDigest != "" && ArchiveDigest(e) != rec.ArchiveDigest {
		return false
	}
	return true
}

// ReplayArchiveMonth re-settles every archived answer of one YYYY-MM month.
// A missing month is not an error and yields an empty report.
func ReplayArchiveMonth(ctx context.Context, hs *Store, month string, opts ReplayOptions) (*ReplayMonthReport, error) {
	if hs == nil {
		return nil, ErrStoreMissing
	}
	if opts.AsOf == "" {
		opts.AsOf = "1970-01-01"
	}
	nowRFC := opts.NowRFC
	if nowRFC == "" {
		nowRFC = opts.AsOf + "T00:00:00Z"
	}
	rep := &ReplayMonthReport{Month: month, ModelCalls: 0, ProjectionsOut: []*UnitProjection{}}

	arch, err := hs.RawArchive()
	if err != nil {
		return nil, err
	}
	var population []*entry.Entry
	if opts.Population != nil {
		pop, perr := opts.Population.SlotPopulation(ctx)
		if perr != nil {
			return nil, perr
		}
		population = pop
	}

	// Index extraction-done markers by archive key so replay reconstructs the
	// ORIGINAL queue identity (real Fingerprint), keeping projected Entry IDs
	// byte-identical to the original RunExecute pass. Append order means the
	// last marker for an archive key wins.
	doneByArchiveKey := map[string]ExtractDoneRecord{}
	doneErr := hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			if opts.RequireVerifiedIdentity {
				return errors.New("history: corrupt record in extract-done.jsonl")
			}
			return nil
		}
		if rec.ArchiveKey != "" {
			doneByArchiveKey[rec.ArchiveKey] = rec
		}
		return nil
	})
	if doneErr != nil && opts.RequireVerifiedIdentity {
		return rep, doneErr
	}

	// Collect monthly raw entries and deduplicate by unit Key (last-wins),
	// preserving deterministic first-appearance order. When a unit was retried
	// after an early truncated/malformed answer, keeping the last valid record
	// for that key prevents an obsolete bad line from aborting the month replay.
	type keyGroup struct {
		records []RawEntry
	}
	groups := make([]keyGroup, 0)
	idxByKey := map[string]int{}
	err = arch.StreamMonth(month, func(e RawEntry) error {
		rep.RawEntries++
		if e.Key != "" {
			if idx, ok := idxByKey[e.Key]; ok {
				groups[idx].records = append(groups[idx].records, e)
				return nil
			}
			idxByKey[e.Key] = len(groups)
		}
		groups = append(groups, keyGroup{records: []RawEntry{e}})
		return nil
	})
	if err != nil {
		return rep, err
	}

	popIdx := indexPopulationBySlot(population)
	projectRaw := func(e RawEntry) (*UnitProjection, bool, bool, error) {
		rec, hasRec := doneByArchiveKey[e.Key]
		identityVerified := hasRec && doneRecordMatchesArchive(rec, e, month)
		item := QueueItem{Chat: e.Chat, Day: e.Day, Fingerprint: "replay-" + e.Key}
		promptVersion := e.Prompt
		var recCopy *ExtractDoneRecord
		if hasRec && rec.Fingerprint != "" {
			item.Chat = rec.Chat
			item.Day = rec.Day
			item.Fingerprint = rec.Fingerprint
			if promptVersion == "" {
				promptVersion = rec.Prompt
			}
			rc := rec
			recCopy = &rc
		}
		var (
			lineBody     map[int]string
			kbVerified   bool
			kbMetaPtr    *KBMeta
			kbDayPtr     *KBDay
			sourceKBDays map[string]*KBDay
		)
		if opts.KB != nil && item.Chat != "" && item.Day != "" {
			if day, derr := opts.KB.ReadDay(ctx, item.Chat, item.Day); derr == nil {
				dayCopy := day
				kbDayPtr = &dayCopy
				if meta, merr := opts.KB.GetChatMeta(ctx, item.Chat); merr == nil {
					metaCopy := meta
					kbMetaPtr = &metaCopy
				}
				// R4-P0-05-source & R4-P1-29: verify day source fingerprint
				// against the done marker fingerprint, and match quotes strictly
				// against parsed message bodies (excluding timestamp/speaker prefix).
				gotFP := FingerprintDay(item.Chat, item.Day, CanonicalDayLines(day.Messages), time.Time{}).Fingerprint
				if hasRec && rec.Fingerprint != "" && gotFP == rec.Fingerprint {
					lineBody = make(map[int]string, len(day.Messages))
					for _, m := range day.Messages {
						lineBody[m.N] = norm.Parse(m.N, m.Text).Body
					}
					kbVerified = true
				}
				allSourceDays := e.SourceDays
				if hasRec && len(rec.SourceDays) > 0 {
					allSourceDays = append(append([]string(nil), e.SourceDays...), rec.SourceDays...)
				}
				sourceDayFPs := make(map[string]string, len(e.SourceDayFingerprints))
				if hasRec {
					for k, v := range rec.SourceDayFingerprints {
						sourceDayFPs[k] = v
					}
				}
				for k, v := range e.SourceDayFingerprints {
					sourceDayFPs[k] = v
				}
				if len(allSourceDays) > 0 {
					sourceKBDays = make(map[string]*KBDay, len(allSourceDays))
					sourceKBDays[item.Day] = kbDayPtr
					for _, sd := range allSourceDays {
						sd = strings.TrimSpace(sd)
						if sd == "" || sd == item.Day {
							continue
						}
						if _, already := sourceKBDays[sd]; already {
							continue
						}
						sday, sderr := opts.KB.ReadDay(ctx, item.Chat, sd)
						if sderr != nil {
							// P0-2: missing/unreadable contributing day invalidates
							// KB verification so privacy policy changes fail closed.
							kbVerified = false
							continue
						}
						// P0-2: verify extraction-time content fingerprint for every
						// extra contributing day so edited source days cannot bypass
						// newly added privacy rules on replay.
						wantFP := strings.TrimSpace(sourceDayFPs[sd])
						gotSrcFP := FingerprintDay(item.Chat, sd, CanonicalDayLines(sday.Messages), time.Time{}).Fingerprint
						if wantFP == "" || gotSrcFP != wantFP {
							kbVerified = false
						}
						sdayCopy := sday
						sourceKBDays[sd] = &sdayCopy
					}
				}
			}
		}
		var (
			p    *UnitProjection
			perr error
		)
		if e.PipelineVersion != "" {
			// New daily-pipeline archive: restore exact verified entries (curate.EntryID,
			// cross-day + Supply evidence) without re-admitting rejected raw items.
			p = restoreVerifiedProjection(item, e, nowRFC)
			if kbVerified {
				// Re-verify every restored evidence quote against KB line bodies
				// (covering all contributing SourceDays when present).
				bodiesByDay := map[string]map[int]string{item.Day: lineBody}
				for sd, sday := range sourceKBDays {
					if sd == item.Day || sday == nil {
						continue
					}
					bm := make(map[int]string, len(sday.Messages))
					for _, m := range sday.Messages {
						bm[m.N] = norm.Parse(m.N, m.Text).Body
					}
					bodiesByDay[sd] = bm
				}
				kept := make([]*entry.Entry, 0, len(p.Entries))
				for _, ent := range p.Entries {
					if ent == nil || len(ent.Evidence) == 0 {
						continue
					}
					allOK := true
					for _, ev := range ent.Evidence {
						evDay := strings.TrimSpace(ev.Day)
						if evDay == "" {
							evDay = item.Day
						}
						bm := bodiesByDay[evDay]
						body, ok := bm[ev.N]
						if !ok {
							allOK = false
							break
						}
						if hit, _ := norm.Match(ev.Quote, body); !hit {
							allOK = false
							break
						}
					}
					if allOK {
						kept = append(kept, ent)
					}
				}
				p.Entries = kept
			}
		} else {
			p, perr = ProjectUnitWithOptions(item, e.Text, nowRFC, ProjectOptions{
				PromptVersion:           promptVersion,
				LineWho:                 e.LineWho,
				LineSpeaker:             e.LineSpeaker,
				LineBody:                lineBody,
				VerifyObservationQuotes: kbVerified,
			})
		}
		if p != nil {
			rawCopy := e
			p.ArchivedRaw = &rawCopy
			p.DoneRecord = recCopy
			p.IdentityVerified = identityVerified
			p.KBVerified = kbVerified
			p.KBMeta = kbMetaPtr
			p.KBDay = kbDayPtr
			p.SourceKBDays = sourceKBDays
		}
		return p, identityVerified, kbVerified, perr
	}

	asOf := asOfDay(opts.AsOf)
	for _, g := range groups {
		var chosen RawEntry
		var err error
		// R3-P0-1 & R4-P0-1: when extract-done binds this key to a specific
		// ArchiveDigest, strictly require that exact committed revision. If it
		// is missing from the monthly archive, refuse to fall back to another
		// uncommitted/different RawEntry under the same ArchiveKey. Only legacy
		// records with ArchiveDigest == "" use the last-valid compatibility path.
		if len(g.records) > 0 {
			if rec, hasRec := doneByArchiveKey[g.records[0].Key]; hasRec && rec.ArchiveDigest != "" {
				matched, ok := selectRawEntryByDigest(g.records, rec.ArchiveDigest)
				if !ok {
					rep.SkippedUnverifiedIdentityUnits++
					continue
				}
				chosen = matched
			}
		}
		if chosen.Key == "" {
			chosen, err = selectLastValidRawEntry(g.records)
			if err != nil {
				return rep, err
			}
		}
		p, verifiedID, kbVerified, perr := projectRaw(chosen)
		if perr != nil {
			return rep, perr
		}
		if opts.RequireVerifiedIdentity && !verifiedID {
			rep.SkippedUnverifiedIdentityUnits++
			continue
		}
		if opts.RequireVerifiedCitations && p != nil {
			kept := make([]*entry.Entry, 0, len(p.Entries))
			for _, ent := range p.Entries {
				if ent == nil || len(ent.Evidence) == 0 {
					rep.SkippedNoEvidence++
					continue
				}
				if !EntryCitationsVerified(ent, &chosen, kbVerified) {
					rep.SkippedUnverifiedCitation++
					continue
				}
				kept = append(kept, ent)
			}
			p.Entries = kept
		}
		settleUnitProjectionWithIndex(p, popIdx, opts.Corrections, asOf, opts.Aliases)
		rep.Projections++
		rep.Facts += p.Facts
		rep.Entries += len(p.Entries)
		rep.SlotResults += len(p.SlotResults)
		for _, sr := range p.SlotResults {
			rep.CurrentValues += len(sr.Decision.Current)
			rep.Historical += len(sr.Decision.Historical)
			rep.Dropped += len(sr.Decision.Dropped)
		}
		rep.ProjectionsOut = append(rep.ProjectionsOut, p)
	}
	return rep, nil
}

// FilterVerifiedReplayEntries separates freshly projected replay entries into
// verified entries, skipped-no-evidence count, and skipped-unverified-citation count.
func FilterVerifiedReplayEntries(p *UnitProjection) (kept []*entry.Entry, skippedNoEv, skippedUnverified int) {
	if p == nil {
		return nil, 0, 0
	}
	kept = make([]*entry.Entry, 0, len(p.Entries))
	for _, ent := range p.Entries {
		if ent == nil || len(ent.Evidence) == 0 {
			skippedNoEv++
			continue
		}
		if !EntryCitationsVerified(ent, p.ArchivedRaw, p.KBVerified) {
			skippedUnverified++
			continue
		}
		kept = append(kept, ent)
	}
	return kept, skippedNoEv, skippedUnverified
}

// EntryCitationsVerified checks whether every evidence row on ent is backed by
// verified LineWho (or SourceLineWho for cross-day evidence) plus either
// zero-model KB line-body verification or an extraction-time VerifiedQuotes
// digest on raw.
func EntryCitationsVerified(ent *entry.Entry, raw *RawEntry, kbVerified bool) bool {
	if ent == nil || len(ent.Evidence) == 0 || raw == nil || raw.LineWho == nil {
		return false
	}
	var verifiedSet map[string]bool
	if !kbVerified {
		if len(raw.VerifiedQuotes) == 0 {
			return false
		}
		verifiedSet = make(map[string]bool, len(raw.VerifiedQuotes))
		for _, h := range raw.VerifiedQuotes {
			verifiedSet[h] = true
		}
	}
	for _, ev := range ent.Evidence {
		if ev.N <= 0 || strings.TrimSpace(ev.Quote) == "" {
			return false
		}
		evDay := strings.TrimSpace(ev.Day)
		crossDay := evDay != "" && raw.Day != "" && evDay != raw.Day
		if crossDay {
			if raw.SourceLineWho == nil {
				return false
			}
			if _, hasLine := raw.SourceLineWho[sourceLineKey(evDay, ev.N)]; !hasLine {
				return false
			}
		} else {
			if _, hasLine := raw.LineWho[ev.N]; !hasLine {
				return false
			}
		}
		if !kbVerified {
			var dig string
			if crossDay {
				dig = VerifiedQuoteDigestForDay(evDay, ev.N, ev.Quote)
			} else {
				dig = VerifiedQuoteDigest(ev.N, ev.Quote)
			}
			if dig == "" || !verifiedSet[dig] {
				return false
			}
		}
	}
	return true
}

// selectRawEntryByDigest scans archived records for a single key in reverse
// append order and returns the last parseable record whose ArchiveDigest
// matches wantDigest (R3-P0-1).
func selectRawEntryByDigest(records []RawEntry, wantDigest string) (RawEntry, bool) {
	wantDigest = strings.TrimSpace(wantDigest)
	if wantDigest == "" {
		return RawEntry{}, false
	}
	for i := len(records) - 1; i >= 0; i-- {
		if ArchiveDigest(records[i]) == wantDigest {
			if _, err := parseContractAnswer(records[i].Text); err == nil {
				return records[i], true
			}
		}
	}
	return RawEntry{}, false
}

// selectLastValidRawEntry scans archived records for a single key in reverse
// append order and returns the last record whose answer text parses cleanly
// under the history extraction contract. When every record is malformed, it
// returns the last record's parse error. Both ReplayArchiveMonth (CLI) and
// loadArchivedAnswer (daemon pilot replay) share this helper so they always
// choose the exact same record for a retried unit key.
func selectLastValidRawEntry(records []RawEntry) (RawEntry, error) {
	var lastErr error
	for i := len(records) - 1; i >= 0; i-- {
		if _, err := parseContractAnswer(records[i].Text); err == nil {
			return records[i], nil
		} else if lastErr == nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return RawEntry{}, lastErr
	}
	return RawEntry{}, errors.New("history: no archived records")
}

// ReplaySettlementAt re-projects and re-settles one archived answer text with
// no model call and no existing population (unit-local settlement). It is the
// smallest zero-model replay primitive used by rule-change tests.
func ReplaySettlementAt(item QueueItem, rawAnswer, asOf string, corrections []settle.CorrectionEvent, aliases map[string]string) (*UnitProjection, error) {
	nowRFC := asOf + "T00:00:00Z"
	p, err := ProjectUnit(item, rawAnswer, nowRFC)
	if err != nil {
		return nil, err
	}
	SettleUnitProjection(p, nil, corrections, asOfDay(asOf), aliases)
	return p, nil
}
