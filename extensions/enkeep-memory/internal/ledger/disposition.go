package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	DispositionKind   = "supervisor_disposition"
	maxDispositionOps = 30
)

// DispositionRule stores typed whole-rule before/after images.
type DispositionRule struct {
	ID     string      `json:"id"`
	Before *LedgerRule `json:"before,omitempty"`
	After  *LedgerRule `json:"after,omitempty"`
}

// DispositionState is carried by an existing RetirementOperation.
type DispositionState struct {
	Rules           []DispositionRule `json:"rules,omitempty"`
	CorrectionIDs   []string          `json:"correction_ids,omitempty"`
	LedgerRefs      map[string]string `json:"ledger_refs,omitempty"`
	LedgerRefWrites map[string]string `json:"ledger_ref_writes,omitempty"`
}

func cloneDispositionRule(r *LedgerRule) *LedgerRule {
	if r == nil {
		return nil
	}
	b, _ := json.Marshal(r)
	var out LedgerRule
	_ = json.Unmarshal(b, &out)
	return &out
}

func cloneDispositionState(in *DispositionState) *DispositionState {
	if in == nil {
		return nil
	}
	out := &DispositionState{CorrectionIDs: append([]string(nil), in.CorrectionIDs...)}
	if len(in.LedgerRefs) > 0 {
		out.LedgerRefs = make(map[string]string, len(in.LedgerRefs))
		for id, ref := range in.LedgerRefs {
			out.LedgerRefs[id] = ref
		}
	}
	if len(in.LedgerRefWrites) > 0 {
		out.LedgerRefWrites = make(map[string]string, len(in.LedgerRefWrites))
		for id, ref := range in.LedgerRefWrites {
			out.LedgerRefWrites[id] = ref
		}
	}
	for _, r := range in.Rules {
		out.Rules = append(out.Rules, DispositionRule{ID: r.ID, Before: cloneDispositionRule(r.Before), After: cloneDispositionRule(r.After)})
	}
	return out
}

// DispositionOperation returns a cloned supervisor operation.
func (s *State) DispositionOperation(id string) (RetirementOperation, bool) {
	if idx := s.findRetirementOpIndex(strings.TrimSpace(id)); idx >= 0 && s.RetirementOps[idx].Kind == DispositionKind && s.RetirementOps[idx].Disposition != nil {
		return s.RetirementOps[idx].Clone(), true
	}
	return RetirementOperation{}, false
}

// FinishDisposition records changed rules and retains the newest 30 batches.
func (s *State) FinishDisposition(op *RetirementOperation, before *State, correctionIDs []string) {
	if before == nil {
		before = NewState()
	}
	d := &DispositionState{CorrectionIDs: append([]string(nil), correctionIDs...)}
	for id, after := range s.Rules {
		if reflect.DeepEqual(before.Rules[id], after) {
			continue
		}
		d.Rules = append(d.Rules, DispositionRule{ID: id, Before: cloneDispositionRule(before.Rules[id]), After: cloneDispositionRule(after)})
	}
	sort.Slice(d.Rules, func(i, j int) bool { return d.Rules[i].ID < d.Rules[j].ID })
	op.Kind = DispositionKind
	op.MarkedBy = ConfirmedBySupervisor
	op.Disposition = d
	op.ID = s.nextRetirementOpID(op.ID)
	s.RetirementOps = append(s.RetirementOps, *op)
	for {
		count, oldest := 0, -1
		for i := range s.RetirementOps {
			if s.RetirementOps[i].Kind == DispositionKind {
				count++
				if oldest < 0 {
					oldest = i
				}
			}
		}
		if count <= maxDispositionOps {
			break
		}
		s.RetirementOps = append(s.RetirementOps[:oldest], s.RetirementOps[oldest+1:]...)
	}
	s.pruneRetirementOpsExcept(op.ID, true)
}

func dispositionContent(r *LedgerRule) map[string]any {
	if r == nil {
		return nil
	}
	return map[string]any{
		"text": r.Text, "compact_text": r.CompactText, "status": r.Status,
		"confirmed_by": r.ConfirmedBy, "scope": r.Scope, "merged_into": r.MergedInto,
		"user_edited": r.UserEdited, "executors": r.Executors,
		"supervisor_decided_at": r.SupervisorDecidedAt,
	}
}

func dispositionContentDiff(after, current *LedgerRule) []string {
	a, c := dispositionContent(after), dispositionContent(current)
	var fields []string
	for k, av := range a {
		if !reflect.DeepEqual(av, c[k]) {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields
}

func newSightingIDs(current, after []string) []string {
	old := make(map[string]bool, len(after))
	for _, id := range after {
		old[id] = true
	}
	var out []string
	for _, id := range current {
		if !old[id] {
			out = append(out, id)
		}
	}
	return out
}

type replayEvidence struct {
	entry        *entry.Entry
	ev           *entry.Evidence
	quote        string
	rel          string
	day          string
	storedID     string
	targetRuleID string
}

func parseSightingRef(id string) string {
	base := BaseEntryID(id)
	rest := strings.TrimPrefix(strings.TrimSpace(id), base)
	rest = strings.TrimPrefix(rest, "@")
	if day := parseSightingDay(id); day != "" {
		rest = strings.TrimSuffix(rest, "@"+day)
	}
	return strings.TrimSpace(rest)
}

func resolveReplayEvidence(st *store.State, id, rel string) (replayEvidence, error) {
	if st == nil {
		return replayEvidence{}, fmt.Errorf("store unavailable for replay %s", id)
	}
	e := st.Entries[BaseEntryID(id)]
	if e == nil {
		return replayEvidence{}, fmt.Errorf("backing entry for evidence %s not found", id)
	}
	if id == e.ID {
		return replayEvidence{entry: e, rel: rel}, nil
	}
	ref, day := parseSightingRef(id), parseSightingDay(id)
	ev, quote, matched := SelectObservationEvidence(st, e, ref, day)
	if (ref != "" || day != "") && !matched {
		return replayEvidence{}, fmt.Errorf("backing evidence row for %s at ref %q day %q not found", id, ref, day)
	}
	return replayEvidence{entry: e, ev: &ev, quote: quote, rel: rel, day: day}, nil
}

// RestoredDispositionRef applies the same conditional LedgerRef restoration as
// the correction registration layer. Current values changed outside the batch win.
func RestoredDispositionRef(d *DispositionState, cid, current string) string {
	if d == nil {
		return current
	}
	if written, ok := d.LedgerRefWrites[cid]; ok && current == written {
		if previous, ok := d.LedgerRefs[cid]; ok {
			return previous
		}
	}
	return current
}

func dispositionSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value != "" {
			out[value] = struct{}{}
		}
	}
	return out
}

func dispositionTouchedRuleSet(d *DispositionState) map[string]struct{} {
	ids := make([]string, 0, len(d.Rules)+len(d.LedgerRefWrites))
	for _, r := range d.Rules {
		ids = append(ids, r.ID)
	}
	for _, target := range d.LedgerRefWrites {
		ids = append(ids, target)
	}
	return dispositionSet(ids)
}

func dispositionSetsIntersect(a, b map[string]struct{}) bool {
	for value := range a {
		if _, ok := b[value]; ok {
			return true
		}
	}
	return false
}

func dispositionsIntersect(a, b *DispositionState) bool {
	return dispositionSetsIntersect(dispositionTouchedRuleSet(a), dispositionTouchedRuleSet(b)) ||
		dispositionSetsIntersect(dispositionSet(a.CorrectionIDs), dispositionSet(b.CorrectionIDs))
}

// UndoDisposition restores whole before-images only after every rule's decided
// content still matches its after-image. Evidence that arrived later is then
// replayed through the normal ledger accounting entry point.
func (s *State) UndoDisposition(id, at string, st *store.State) ([]string, error) {
	idx := s.findRetirementOpIndex(strings.TrimSpace(id))
	if idx < 0 || s.RetirementOps[idx].Kind != DispositionKind || s.RetirementOps[idx].Disposition == nil {
		return nil, fmt.Errorf("disposition operation not found")
	}
	op := &s.RetirementOps[idx]
	if op.UndoneAt != "" {
		return nil, nil
	}
	var blockers []string
	for j := len(s.RetirementOps) - 1; j > idx; j-- {
		later := &s.RetirementOps[j]
		if later.Kind != DispositionKind || later.Disposition == nil || later.UndoneAt != "" {
			continue
		}
		if dispositionsIntersect(op.Disposition, later.Disposition) {
			blockers = append(blockers, fmt.Sprintf("%s (%s)", later.ID, later.At))
		}
	}
	if len(blockers) > 0 {
		return nil, fmt.Errorf("undo blocked: undo later batches first: %s", strings.Join(blockers, ", "))
	}
	for _, obj := range op.Disposition.Rules {
		current := s.Rules[obj.ID]
		if current == nil {
			return nil, fmt.Errorf("undo blocked: %s is missing", obj.ID)
		}
		if fields := dispositionContentDiff(obj.After, current); len(fields) > 0 {
			return nil, fmt.Errorf("undo blocked: %s changed fields %s", obj.ID, strings.Join(fields, ","))
		}
	}
	type replay struct {
		items []replayEvidence
	}
	beforeByID := map[string]*LedgerRule{}
	for _, obj := range op.Disposition.Rules {
		if obj.Before != nil {
			beforeByID[obj.ID] = obj.Before
		}
	}
	futureRule := func(id string) *LedgerRule {
		cur := id
		for i := 0; i < 5; i++ {
			var r *LedgerRule
			if before, ok := beforeByID[cur]; ok {
				r = before
			} else {
				r = s.Rules[cur]
			}
			if r == nil {
				return nil
			}
			if r.MergedInto == "" || r.MergedInto == cur {
				return r
			}
			cur = r.MergedInto
		}
		return nil
	}
	var replays []replay
	for _, obj := range op.Disposition.Rules {
		current, after := s.Rules[obj.ID], obj.After
		violations := map[string]bool{}
		for _, id := range newSightingIDs(current.ViolationIDs, after.ViolationIDs) {
			violations[id] = true
		}
		var ids []struct{ id, rel string }
		for _, id := range newSightingIDs(current.EvidenceIDs, after.EvidenceIDs) {
			if !violations[id] {
				ids = append(ids, struct{ id, rel string }{id, RelReinforce})
			}
		}
		for id := range violations {
			ids = append(ids, struct{ id, rel string }{id, RelViolation})
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i].id < ids[j].id })
		for _, id := range newSightingIDs(current.CounterIDs, after.CounterIDs) {
			ids = append(ids, struct{ id, rel string }{id, RelCounter})
		}
		if obj.Before == nil && len(ids) > 0 {
			return nil, fmt.Errorf("undo blocked: new rule %s has later evidence; route or catalog it instead", obj.ID)
		}
		rp := replay{}
		for _, id := range ids {
			item, err := resolveReplayEvidence(st, id.id, id.rel)
			if err != nil {
				return nil, err
			}
			item.targetRuleID = obj.ID
			item.storedID = id.id
			effectiveRef := RestoredDispositionRef(op.Disposition, item.entry.ID, item.entry.LedgerRef)
			if effectiveRef != "" {
				if target := futureRule(effectiveRef); target != nil && target.Status != StatusRetired && target.MergedInto == "" {
					item.targetRuleID = target.ID
				}
			}
			if futureRule(item.targetRuleID) == nil {
				return nil, fmt.Errorf("undo blocked: replay target rule %s is missing", item.targetRuleID)
			}
			rp.items = append(rp.items, item)
		}
		replays = append(replays, rp)
	}
	trial := s.Clone()
	var restored []string
	for _, obj := range op.Disposition.Rules {
		if obj.Before == nil {
			delete(trial.Rules, obj.ID)
		} else {
			restoredRule := cloneDispositionRule(obj.Before)
			if current := s.Rules[obj.ID]; current != nil && current.Revision > restoredRule.Revision {
				restoredRule.Revision = current.Revision
			}
			// Revision is optimistic concurrency metadata, not part of dispositionContent.
			restoredRule.Revision++
			trial.Rules[obj.ID] = restoredRule
		}
		restored = append(restored, obj.ID)
	}
	for _, rp := range replays {
		for _, item := range rp.items {
			if item.ev == nil {
				AccountEntryToRuleWithPolicy(trial, st, item.entry, item.rel, at, DefaultPolicy(), item.targetRuleID)
			} else {
				accountFromEntryWithPolicyOpts(trial, st, item.entry, item.rel, at, DefaultPolicy(), true,
					entryObservationOverride{evidence: item.ev, quote: item.quote, ruleID: item.targetRuleID, day: item.day})
			}
			target := trial.Rules[item.targetRuleID]
			if target == nil {
				return nil, fmt.Errorf("undo blocked: replay target rule %s is missing", item.targetRuleID)
			}
			var ids []string
			switch item.rel {
			case RelViolation:
				ids = target.ViolationIDs
			case RelCounter:
				ids = target.CounterIDs
			default:
				ids = target.EvidenceIDs
			}
			if !slices.Contains(ids, item.storedID) {
				return nil, fmt.Errorf("undo blocked: replay id %s was not reproduced on rule %s", item.storedID, item.targetRuleID)
			}
		}
	}
	trialOp := &trial.RetirementOps[idx]
	trialOp.LedgerUndoneAt = at
	trialOp.UndoneAt = at
	trialOp.UndoResult = &UndoSummary{OperationID: op.ID, UndoneAt: at, RestoredRules: restored}
	*s = *trial
	return restored, nil
}
