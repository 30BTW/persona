package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// EvidenceVerdict is the audited sender class of one old evidence row.
type EvidenceVerdict string

const (
	EvidenceOwner      EvidenceVerdict = "owner"
	EvidenceUnverified EvidenceVerdict = "unverified"
	EvidenceNonOwner   EvidenceVerdict = "non_owner"
)

// EvidenceAttribution is exactly the per-message attribution persisted on Evidence.
type EvidenceAttribution struct {
	Speaker      string `json:"speaker"`
	Who          string `json:"who"`
	Role         string `json:"role"`
	Authority    string `json:"authority"`
	SessionClass string `json:"session_class"`
}

// EvidenceBackfillRow is one content-free row of the external classification input.
type EvidenceBackfillRow struct {
	EntryID  string               `json:"entry_id"`
	QuoteRef string               `json:"qr"`
	Source   string               `json:"source"`
	Ref      string               `json:"ref"`
	Day      string               `json:"day"`
	N        int                  `json:"n"`
	Verdict  EvidenceVerdict      `json:"verdict"`
	Reason   string               `json:"reason"`
	Expect   *EvidenceAttribution `json:"expect"`
}

// EvidenceChange is one row mutation. Before is also the per-row restore manifest.
type EvidenceChange struct {
	EntryID  string              `json:"entry_id"`
	Index    int                 `json:"index"`
	QuoteRef string              `json:"qr"`
	Source   string              `json:"source"`
	Ref      string              `json:"ref"`
	Day      string              `json:"day"`
	N        int                 `json:"n"`
	Verdict  EvidenceVerdict     `json:"verdict"`
	Reason   string              `json:"reason"`
	Before   EvidenceAttribution `json:"before"`
	After    EvidenceAttribution `json:"after"`
}

// EvidenceBackfillPlan is the validated whole-batch plan.
type EvidenceBackfillPlan struct {
	InputRows       int              `json:"input_rows"`
	MatchedEvidence int              `json:"matched_evidence"`
	OwnerEvidence   int              `json:"owner_evidence"`
	Unverified      int              `json:"unverified"`
	NonOwner        int              `json:"non_owner"`
	S1Evidence      int              `json:"s1_evidence"`
	S1Covered       int              `json:"s1_covered"`
	Changes         []EvidenceChange `json:"changes,omitempty"`
	AllExpected     bool             `json:"all_expected"`
	AllTarget       bool             `json:"all_target"`
	AffectedEntries map[string]bool  `json:"-"`
}

func validEvidenceVerdict(v EvidenceVerdict) bool {
	return v == EvidenceOwner || v == EvidenceUnverified || v == EvidenceNonOwner
}

// ParseEvidenceBackfillInput parses and validates JSONL classification rows. It never accepts quote text.
func ParseEvidenceBackfillInput(raw []byte) ([]EvidenceBackfillRow, string, error) {
	sum := sha256.Sum256(raw)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	seen := map[string]bool{}
	var rows []EvidenceBackfillRow
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var row EvidenceBackfillRow
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			return nil, "", fmt.Errorf("evidence-backfill input line %d: %w", lineNo, err)
		}
		if err := ensureJSONEOF(dec); err != nil {
			return nil, "", fmt.Errorf("evidence-backfill input line %d: %w", lineNo, err)
		}
		row.EntryID = strings.TrimSpace(row.EntryID)
		row.QuoteRef = strings.TrimSpace(row.QuoteRef)
		row.Source = strings.TrimSpace(row.Source)
		row.Ref = strings.TrimSpace(row.Ref)
		row.Day = strings.TrimSpace(row.Day)
		row.Reason = strings.TrimSpace(row.Reason)
		switch {
		case row.EntryID == "":
			return nil, "", fmt.Errorf("evidence-backfill input line %d: entry_id is required", lineNo)
		case row.Ref == "" || row.Day == "" || row.Source == "":
			return nil, "", fmt.Errorf("evidence-backfill input line %d: source, ref and day are required", lineNo)
		case !validEvidenceVerdict(row.Verdict):
			return nil, "", fmt.Errorf("evidence-backfill input line %d: invalid verdict %q", lineNo, row.Verdict)
		case row.Reason == "":
			return nil, "", fmt.Errorf("evidence-backfill input line %d: reason is required", lineNo)
		case row.Expect == nil:
			return nil, "", fmt.Errorf("evidence-backfill input line %d: expect is required", lineNo)
		}
		key := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", row.EntryID, row.QuoteRef, row.Source, row.Ref, row.N, row.Day)
		if seen[key] {
			return nil, "", fmt.Errorf("evidence-backfill input line %d: duplicate evidence key", lineNo)
		}
		seen[key] = true
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		return nil, "", err
	}
	if len(rows) == 0 {
		return nil, "", errors.New("evidence-backfill input is empty")
	}
	return rows, hex.EncodeToString(sum[:]), nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values on one line")
		}
		return err
	}
	return nil
}

func attributionOf(ev entry.Evidence) EvidenceAttribution {
	return EvidenceAttribution{
		Speaker:      ev.Speaker,
		Who:          ev.Who,
		Role:         ev.Role,
		Authority:    string(ev.Authority),
		SessionClass: string(ev.SessionClass),
	}
}

func applyAttribution(ev *entry.Evidence, a EvidenceAttribution) {
	ev.Speaker = a.Speaker
	ev.Who = a.Who
	ev.Role = a.Role
	ev.Authority = entry.SpeakerAuthority(a.Authority)
	ev.SessionClass = entry.SessionClass(a.SessionClass)
}

func targetAttribution(row EvidenceBackfillRow, before EvidenceAttribution) EvidenceAttribution {
	switch row.Verdict {
	case EvidenceOwner:
		return before
	case EvidenceUnverified:
		return EvidenceAttribution{Speaker: norm.UnverifiedSpeaker}
	case EvidenceNonOwner:
		after := before
		after.Who = ""
		after.Role = "other"
		after.Authority = string(entry.AuthAutomatedDispatch)
		if after.SessionClass == string(entry.SessionDirectHuman) {
			after.SessionClass = ""
		}
		return after
	default:
		return before
	}
}

// PlanEvidenceBackfill validates every row with whole-batch CAS semantics. Either every matched row is at its
// expected old value (first apply), or every matched row is already at its target (idempotent rerun).
func PlanEvidenceBackfill(st *State, rows []EvidenceBackfillRow) (*EvidenceBackfillPlan, error) {
	if st == nil {
		return nil, errors.New("nil state")
	}
	plan := &EvidenceBackfillPlan{InputRows: len(rows), AllExpected: true, AllTarget: true, AffectedEntries: map[string]bool{}}
	byEntry := map[string][]int{}
	for i, row := range rows {
		byEntry[row.EntryID] = append(byEntry[row.EntryID], i)
	}
	rowMatches := make([]int, len(rows))
	coveredS1 := map[string]bool{}
	var missing []string
	var mismatches []string
	seenEntries := map[string]bool{}

	process := func(e *entry.Entry) error {
		if e == nil || e.ID == "" || seenEntries[e.ID] {
			return nil
		}
		seenEntries[e.ID] = true
		indices := byEntry[e.ID]
		for i, ev := range st.EntryEvidence(e) {
			if ev.Source == entry.SrcAssistant {
				plan.S1Evidence++
			}
			if len(indices) == 0 {
				continue
			}
			for _, ri := range indices {
				row := rows[ri]
				if ev.Source != row.Source || ev.Ref != row.Ref || day10(ev.Day) != day10(row.Day) {
					continue
				}
				// A row without a quote hash can gain one when Save externalizes its inline quote.
				// Source/ref/day/line still identify it; a non-empty input hash must match exactly.
				if row.QuoteRef != "" && ev.QuoteRef != row.QuoteRef {
					continue
				}
				if ev.N != row.N {
					continue
				}
				rowMatches[ri]++
				if ev.Source == entry.SrcAssistant {
					coveredS1[fmt.Sprintf("%s#%d", e.ID, i)] = true
				}
				before := attributionOf(ev)
				expected := *row.Expect
				target := targetAttribution(row, expected)
				if before != expected {
					plan.AllExpected = false
					if len(mismatches) < 12 {
						mismatches = append(mismatches, fmt.Sprintf("%s#%d fields drifted", e.ID, i))
					}
				}
				if before != target {
					plan.AllTarget = false
				}
				plan.MatchedEvidence++
				switch row.Verdict {
				case EvidenceOwner:
					plan.OwnerEvidence++
				case EvidenceUnverified:
					plan.Unverified++
				case EvidenceNonOwner:
					plan.NonOwner++
				}
				if before != target {
					plan.Changes = append(plan.Changes, EvidenceChange{
						EntryID: e.ID, Index: i, QuoteRef: row.QuoteRef, Source: row.Source, Ref: row.Ref,
						Day: day10(ev.Day), N: ev.N, Verdict: row.Verdict, Reason: row.Reason,
						Before: before, After: target,
					})
				}
			}
		}
		return nil
	}

	for _, e := range st.Entries {
		if err := process(e); err != nil {
			return nil, err
		}
	}
	if st.coldStore != nil {
		if err := st.StreamColdEntries(true, process); err != nil {
			return nil, fmt.Errorf("scan cold entries: %w", err)
		}
	}
	for i, row := range rows {
		if rowMatches[i] == 0 {
			missing = append(missing, row.EntryID+" "+row.QuoteRef)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("evidence-backfill rejected: %d input row(s) not found; first: %s", len(missing), strings.Join(missing[:min(5, len(missing))], ", "))
	}
	plan.S1Covered = len(coveredS1)
	if !plan.AllExpected && !plan.AllTarget {
		return nil, fmt.Errorf("evidence-backfill rejected: mixed old/target state or drift; first: %s", strings.Join(mismatches, "; "))
	}
	sort.Slice(plan.Changes, func(i, j int) bool {
		a, b := plan.Changes[i], plan.Changes[j]
		if a.EntryID != b.EntryID {
			return a.EntryID < b.EntryID
		}
		return a.Index < b.Index
	})
	for _, ch := range plan.Changes {
		plan.AffectedEntries[ch.EntryID] = true
	}
	return plan, nil
}

func day10(day string) string {
	day = strings.TrimSpace(day)
	if len(day) >= 10 {
		return day[:10]
	}
	return day
}

// ApplyEvidenceBackfill mutates only planned unverified/non-owner rows. The caller holds the store lock and has
// already created the whole-directory backup and pre-write manifest.
func ApplyEvidenceBackfill(st *Store, plan *EvidenceBackfillPlan) (int, error) {
	if st == nil || st.S == nil || plan == nil {
		return 0, errors.New("nil store or plan")
	}
	byEntry := map[string][]EvidenceChange{}
	for _, ch := range plan.Changes {
		byEntry[ch.EntryID] = append(byEntry[ch.EntryID], ch)
	}
	ids := make([]string, 0, len(byEntry))
	for id := range byEntry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	updated := 0
	for _, id := range ids {
		e := st.MutateEntry(id)
		if e == nil {
			return updated, fmt.Errorf("entry %s missing during apply", id)
		}
		for _, ch := range byEntry[id] {
			if ch.Index < 0 || ch.Index >= len(e.Evidence) {
				return updated, fmt.Errorf("%s#%d out of bounds during apply", id, ch.Index)
			}
			ev := &e.Evidence[ch.Index]
			if attributionOf(*ev) != ch.Before {
				return updated, fmt.Errorf("%s#%d changed before apply", id, ch.Index)
			}
			applyAttribution(ev, ch.After)
			updated++
		}
	}
	allIDs := make([]string, 0, len(st.S.Entries))
	for id := range st.S.Entries {
		allIDs = append(allIDs, id)
	}
	sort.Strings(allIDs)
	for _, id := range allIDs {
		e := st.S.Entries[id]
		if e == nil || e.Claims == nil {
			continue
		}
		claims := e.Claims.Clone()
		if entry.RefreshClaimOwnerProofs(claims, e.Evidence) {
			st.MutateEntry(id).Claims = claims
		}
	}
	return updated, nil
}
