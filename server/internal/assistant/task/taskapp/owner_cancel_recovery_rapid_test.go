package taskapp_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type modelScopeFinding struct {
	parentID       string
	reportVersion  uint64
	findingID      string
	bindingVersion uint64
	reportedAt     time.Time
	summary        string
	next           string
	source         string
	followUps      []string
	recorded       *db.TodoDecisionRow
}

// modelScopeFingerprint computes an independent canonical scope signature directly from
// the test model's finding/binding state without calling taskapp.OwnerCancelIntentScopeHash.
func modelScopeFingerprint(findings []modelScopeFinding) string {
	parentVer := map[string]uint64{}
	for _, f := range findings {
		if f.reportVersion > parentVer[f.parentID] {
			parentVer[f.parentID] = f.reportVersion
		}
	}
	rows := slices.Clone(findings)
	for i := range rows {
		rows[i].followUps = slices.Clone(rows[i].followUps)
		slices.Sort(rows[i].followUps)
	}
	slices.SortFunc(rows, func(a, b modelScopeFinding) int {
		if c := cmp.Compare(a.parentID, b.parentID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.findingID, b.findingID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.bindingVersion, b.bindingVersion); c != 0 {
			return c
		}
		if c := cmp.Compare(a.reportedAt.UTC().Truncate(time.Microsecond).UnixMicro(), b.reportedAt.UTC().Truncate(time.Microsecond).UnixMicro()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.summary, b.summary); c != 0 {
			return c
		}
		if c := cmp.Compare(a.next, b.next); c != 0 {
			return c
		}
		if c := cmp.Compare(a.source, b.source); c != 0 {
			return c
		}
		return slices.Compare(a.followUps, b.followUps)
	})
	parts := make([]string, 0, len(rows))
	for _, f := range rows {
		ver := parentVer[f.parentID]
		parts = append(parts, fmt.Sprintf("%s|%d|%d|%s|%d|%d|%s|%s|%s|%s",
			f.parentID, ver, ver, f.findingID, f.bindingVersion,
			f.reportedAt.UTC().Truncate(time.Microsecond).UnixMicro(),
			f.summary, f.next, f.source, strings.Join(f.followUps, ",")))
	}
	return strings.Join(parts, "\n")
}

// modelLatestOwnerID independently computes the latest active owner-authored decision ID
// without invoking taskapp.LatestOwnerDecisionID.
func modelLatestOwnerID(decisions []db.TodoDecisionRow) string {
	superseded := map[string]bool{}
	for _, d := range decisions {
		if d.SupersededBy != "" {
			superseded[d.ID] = true
		}
		if d.SupersedesID != "" {
			superseded[d.SupersedesID] = true
		}
	}
	for i := len(decisions) - 1; i >= 0; i-- {
		d := decisions[i]
		if superseded[d.ID] {
			continue
		}
		if d.Source == db.DecisionManual || d.Source == db.DecisionCard || d.Source == db.DecisionThread {
			return d.ID
		}
	}
	return ""
}

func buildModelSources(childID string, findings []modelScopeFinding) []db.TodoSupervisionRow {
	byParent := map[string][]modelScopeFinding{}
	var pids []string
	for _, f := range findings {
		if _, ok := byParent[f.parentID]; !ok {
			pids = append(pids, f.parentID)
		}
		byParent[f.parentID] = append(byParent[f.parentID], f)
	}
	slices.Sort(pids)
	out := make([]db.TodoSupervisionRow, 0, len(pids))
	for _, pid := range pids {
		group := byParent[pid]
		items := make([]map[string]any, 0, len(group))
		var repVer uint64
		for _, f := range group {
			if f.reportVersion > repVer {
				repVer = f.reportVersion
			}
			disp := map[string]any{"id": f.findingID}
			if len(f.followUps) == 1 && f.followUps[0] == childID {
				disp["follow_up_todo_id"] = childID
			} else {
				disp["follow_up_todo_ids"] = slices.Clone(f.followUps)
			}
			item := map[string]any{
				"id":              f.findingID,
				"summary":         f.summary,
				"next":            f.next,
				"source":          f.source,
				"reported_at":     f.reportedAt,
				"binding_version": f.bindingVersion,
				"disposition":     disp,
			}
			if f.recorded != nil {
				item["owner_abandoned_follow_ups"] = map[string]any{childID: *f.recorded}
			}
			items = append(items, item)
		}
		raw, _ := json.Marshal(map[string]any{
			"version":   repVer,
			"confirmed": repVer,
			"items":     items,
		})
		out = append(out, db.TodoSupervisionRow{
			TodoID:                pid,
			Supervisor:            "conv_" + pid,
			State:                 "pending_review",
			InvestigationFindings: raw,
		})
	}
	return out
}

func TestOwnerCancelIntentStateMachineModelRapid(t *testing.T) {
	// Unconditional fixed boundary scenarios always run regardless of rapid.checks or -short.
	base := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)
	fixedCases := []struct {
		name         string
		doneBy       string
		startErr     string
		wantEligible bool
	}{
		{name: "open", wantEligible: true},
		{name: "failed_start", startErr: "launch failed", wantEligible: true},
		{name: "reviewed_with_leftover_start_error", doneBy: db.DoneByReview, startErr: "stale error", wantEligible: false},
		{name: "auto_done_with_leftover_start_error", doneBy: db.DoneByAuto, startErr: "stale error", wantEligible: false},
		{name: "cancelled_backfill", doneBy: db.DoneByCancelled, wantEligible: true},
	}
	for _, tc := range fixedCases {
		cur := db.TodoRow{ID: "child", CreatedAt: base, UpdatedAt: base.Add(5 * time.Second)}
		if tc.doneBy != "" || tc.startErr != "" {
			doneAt := base.Add(4 * time.Second)
			cur.DoneAt = &doneAt
			cur.DoneBy = tc.doneBy
			cur.StartError = tc.startErr
		}
		sources := buildModelSources(cur.ID, []modelScopeFinding{{
			parentID: "p1", reportVersion: 1, findingID: "f1", reportedAt: base.Add(time.Second),
			summary: "Summary f1", next: "Action f1", source: "audit#f1", followUps: []string{cur.ID},
		}})
		row, ins, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_fixed", "", "", "", "", "", base.Add(2*time.Second))
		if tc.wantEligible && (err != nil || !ins || !row.CreatedAt.After(cur.UpdatedAt)) {
			t.Fatalf("%s: expected eligible monotonic mint, got row=%+v ins=%v err=%v", tc.name, row, ins, err)
		}
		if !tc.wantEligible && err == nil {
			t.Fatalf("%s: expected rejection, got nil error", tc.name)
		}
	}

	// Unconditional fixed check: legacy owner-cancel-intent prefix without :scope: never falls back
	// to verifiedAsk/verifiedChat in FindOwnerCancellationDecision or passes VerifyDirectOwnerCancelRecovery.
	legacyCur := db.TodoRow{ID: "child", CreatedAt: base, UpdatedAt: base.Add(5 * time.Second)}
	legacySources := buildModelSources("child", []modelScopeFinding{{
		parentID: "p1", reportVersion: 1, findingID: "f1", reportedAt: base.Add(time.Second),
		summary: "Summary f1", next: "Action f1", source: "audit#f1", followUps: []string{"child"},
	}})
	legacyDec := db.TodoDecisionRow{
		ID: "dec_legacy_fixed", TodoID: "child",
		Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
		Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentPrefix + "dec_legacy_fixed",
		CreatedAt: base.Add(10 * time.Second),
	}
	alwaysMatch := func(db.TodoDecisionRow) bool { return true }
	if _, ok := taskapp.FindOwnerCancellationDecision([]db.TodoDecisionRow{legacyDec}, "child", legacyDec.ID, "todo:decision@", time.RFC3339Nano, legacyCur.CreatedAt, nil, alwaysMatch, alwaysMatch); ok {
		t.Fatal("fixed legacy check: FindOwnerCancellationDecision fell back to verifiedAsk")
	}
	if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(legacyCur, nil, []db.TodoDecisionRow{legacyDec}, nil, legacySources, legacyDec.ID, "todo:decision@", time.RFC3339Nano); err == nil {
		t.Fatal("fixed legacy check: VerifyDirectOwnerCancelRecovery accepted legacy prefix")
	}

	rapid.Check(t, func(rt *rapid.T) {
		const childID = "todo_child"
		cur := db.TodoRow{
			ID:        childID,
			ItemType:  db.ItemTypeTask,
			CreatedAt: base,
			UpdatedAt: base.Add(2 * time.Second),
		}
		initMode := rapid.IntRange(0, 4).Draw(rt, "init_mode")
		switch initMode {
		case 1:
			doneAt := base.Add(time.Second)
			cur.DoneAt, cur.StartError = &doneAt, "launch failed"
		case 2:
			doneAt := base.Add(time.Second)
			cur.DoneAt, cur.DoneBy, cur.StartError = &doneAt, db.DoneByReview, "leftover start error"
		case 3:
			doneAt := base.Add(time.Second)
			cur.DoneAt, cur.DoneBy, cur.StartError = &doneAt, db.DoneByAuto, "leftover start error"
		case 4:
			doneAt := base.Add(time.Second)
			cur.DoneAt, cur.DoneBy = &doneAt, db.DoneByCancelled
		}

		findings := []modelScopeFinding{{
			parentID: "p1", reportVersion: 1, findingID: "f1", bindingVersion: 0,
			reportedAt: base.Add(time.Second), summary: "Summary f1", next: "Action f1", source: "audit#f1",
			followUps: []string{childID},
		}}
		var decisions []db.TodoDecisionRow
		var cardAskRaw json.RawMessage
		var cardID string
		var cardReopenGen uint64
		var reopenGen uint64
		var seq int
		clock := base.Add(10 * time.Second)

		// Independent model state: tracks scope fingerprints, reopen generations, keys, and
		// active/superseded intents without calling taskapp.OwnerCancelIntentScopeHash or LatestOwnerDecisionID.
		type modelIntent struct {
			id           string
			scopeFP      string
			reopenGen    uint64
			reason       string
			key          string
			supersedesID string
			createdAt    time.Time
			superseded   bool
		}
		modelIntents := map[string]*modelIntent{}
		usedKeys := map[string]string{} // idempotency_key -> intent ID

		activeOnly := func() []db.TodoDecisionRow {
			sup := map[string]bool{}
			for _, d := range decisions {
				if d.SupersededBy != "" {
					sup[d.ID] = true
				}
				if d.SupersedesID != "" {
					sup[d.SupersedesID] = true
				}
			}
			out := make([]db.TodoDecisionRow, 0, len(decisions))
			for _, d := range decisions {
				if !sup[d.ID] {
					out = append(out, d)
				}
			}
			return out
		}
		eligibleTarget := func() bool {
			if cur.DoneAt == nil {
				return true
			}
			if cur.DoneBy == db.DoneByCancelled {
				return true
			}
			return cur.DoneBy == "" && cur.StartError != ""
		}
		minValidAt := func() time.Time {
			m := cur.CreatedAt.UTC().Truncate(time.Microsecond)
			if cur.ReopenedAt != nil {
				if r := cur.ReopenedAt.UTC().Truncate(time.Microsecond); r.After(m) {
					m = r
				}
			}
			for _, f := range findings {
				if r := f.reportedAt.UTC().Truncate(time.Microsecond); r.After(m) {
					m = r
				}
			}
			return m
		}
		recordedSummary := func() (recordedID string, hasAny bool, allMatch bool, activeOK bool) {
			if cur.DoneAt == nil || cur.DoneBy != db.DoneByCancelled {
				return "", false, false, false
			}
			act := activeOnly()
			allMatch = true
			activeOK = true
			for _, f := range findings {
				if f.recorded == nil {
					allMatch = false
					continue
				}
				hasAny = true
				if recordedID == "" {
					recordedID = f.recorded.ID
				} else if recordedID != f.recorded.ID {
					activeOK = false
					allMatch = false
				}
				rec := *f.recorded
				foundLive := false
				for _, live := range act {
					if live.ID == rec.ID && live.SupersededBy == "" {
						foundLive = true
						break
					}
				}
				if !foundLive || rec.CreatedAt.Before(f.reportedAt.Truncate(time.Microsecond)) ||
					(cur.ReopenedAt != nil && rec.CreatedAt.Before(cur.ReopenedAt.Truncate(time.Microsecond))) {
					activeOK = false
				}
			}
			return recordedID, hasAny, hasAny && allMatch, activeOK
		}
		predictPlan := func(reason, supersedes, key, curScopeFP string) (wantErr bool, wantInsert bool, wantID string, wantSupersedes string) {
			if !eligibleTarget() {
				return true, false, "", ""
			}
			mValid := minValidAt()
			recID, hasRec, allRec, recActive := recordedSummary()
			if hasRec && !recActive {
				return true, false, "", ""
			}
			latestID := modelLatestOwnerID(decisions)
			if key != "" {
				if prevID, exists := usedKeys[key]; exists {
					prev := modelIntents[prevID]
					if prev.superseded || prev.scopeFP != curScopeFP || prev.createdAt.Truncate(time.Microsecond).Before(mValid) ||
						prev.reason != reason || (supersedes != "" && prev.supersedesID != supersedes) {
						return true, false, "", ""
					}
					if allRec && recID == prevID {
						return false, false, prevID, ""
					}
					if !hasRec && latestID == prevID {
						return false, false, prevID, ""
					}
					return true, false, "", ""
				}
			}
			if cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled && hasRec {
				if rec, ok := modelIntents[recID]; ok && !rec.superseded && allRec &&
					rec.scopeFP == curScopeFP && !rec.createdAt.Truncate(time.Microsecond).Before(mValid) &&
					rec.reason == reason &&
					((key == "" && rec.key == "") || (key != "" && key == rec.key)) &&
					(supersedes == "" || supersedes == rec.supersedesID) {
					return false, false, recID, ""
				}
				return true, false, "", ""
			}
			if latestID != "" {
				if lat, ok := modelIntents[latestID]; ok && !lat.superseded && !lat.createdAt.Truncate(time.Microsecond).Before(mValid) {
					if lat.scopeFP == curScopeFP {
						if lat.reason == reason &&
							((key == "" && lat.key == "") || (key != "" && key == lat.key)) &&
							(supersedes == "" || supersedes == lat.supersedesID) {
							return false, false, latestID, ""
						}
						if supersedes == latestID {
							return false, true, "", latestID
						}
						return true, false, "", ""
					}
					if supersedes != "" && supersedes != latestID {
						return true, false, "", ""
					}
					return false, true, "", latestID
				}
			}
			if supersedes != "" {
				return true, false, "", ""
			}
			return false, true, "", ""
		}

		steps := rapid.IntRange(8, 22).Draw(rt, "steps")
		for step := range steps {
			sources := buildModelSources(childID, findings)
			curScopeFP := modelScopeFingerprint(findings)

			op := rapid.SampledFrom([]string{
				"issue",
				"manual_decision",
				"agent_note",
				"supersede_latest",
				"bind_old_finding",
				"bump_binding_version",
				"add_sibling_followup",
				"edit_finding_summary",
				"add_card",
				"cancel_with_intent",
				"reopen",
				"legacy_prefix_attack",
			}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "issue":
				seq++
				newID := fmt.Sprintf("dec_i_%d", seq)
				reason := rapid.SampledFrom([]string{"", "Reason A", "Reason B"}).Draw(rt, fmt.Sprintf("reason_%d", step))
				key := rapid.SampledFrom([]string{"", "k1", "k2", "k3"}).Draw(rt, fmt.Sprintf("key_%d", step))
				supersedes := ""
				if rapid.Bool().Draw(rt, fmt.Sprintf("use_sup_%d", step)) && len(decisions) > 0 {
					supersedes = decisions[rapid.IntRange(0, len(decisions)-1).Draw(rt, fmt.Sprintf("sup_idx_%d", step))].ID
				}
				callNow := clock
				if rapid.Bool().Draw(rt, fmt.Sprintf("rollback_%d", step)) {
					callNow = cur.UpdatedAt.Add(-5 * time.Second)
				} else {
					clock = clock.Add(time.Second)
					callNow = clock
				}
				wantErr, wantInsert, wantReuseID, wantSup := predictPlan(reason, supersedes, key, curScopeFP)
				prevUpdated := cur.UpdatedAt
				row, inserted, err := taskapp.PlanOwnerCancelIntent(cur, decisions, sources, newID, "", "", reason, supersedes, key, callNow)
				if wantErr {
					if err == nil {
						rt.Fatalf("step %d: model expected PlanOwnerCancelIntent error (reason=%q sup=%q key=%q), got row=%+v ins=%v", step, reason, supersedes, key, row, inserted)
					}
					continue
				}
				if err != nil {
					rt.Fatalf("step %d: model expected PlanOwnerCancelIntent success (wantInsert=%v reuse=%q), got err=%v", step, wantInsert, wantReuseID, err)
				}
				if inserted != wantInsert {
					rt.Fatalf("step %d: inserted=%v want %v (row=%+v)", step, inserted, wantInsert, row)
				}
				if inserted {
					if row.ID != newID || row.SupersedesID != wantSup {
						rt.Fatalf("step %d: inserted row=(id=%q sup=%q) want (%q, %q)", step, row.ID, row.SupersedesID, newID, wantSup)
					}
					if !row.CreatedAt.After(prevUpdated.UTC().Truncate(time.Microsecond)) {
						rt.Fatalf("step %d: CreatedAt %v did not advance past UpdatedAt %v", step, row.CreatedAt, prevUpdated)
					}
					if !taskapp.OwnerCancelIntentDecision(row) || !taskapp.OwnerCancelIntentMatchesScope(row, childID, sources) {
						rt.Fatalf("step %d: minted intent failed own provenance/scope checks", step)
					}
					if taskapp.OwnerFindingDrop(row, row.ID, "f1", base) {
						rt.Fatalf("step %d: cancel intent satisfied OwnerFindingDrop", step)
					}
					if key != "" {
						if prevID, exists := usedKeys[key]; exists {
							rt.Fatalf("step %d: reused idempotency key %q (prev=%s) minted a second row %s", step, key, prevID, row.ID)
						}
						usedKeys[key] = row.ID
					}
					if row.SupersedesID != "" {
						for i := range decisions {
							if decisions[i].ID == row.SupersedesID {
								decisions[i].SupersededBy = row.ID
							}
						}
						if prev, ok := modelIntents[row.SupersedesID]; ok {
							prev.superseded = true
						}
					}
					decisions = append(decisions, row)
					cur.UpdatedAt = row.CreatedAt
					if row.CreatedAt.After(clock) {
						clock = row.CreatedAt
					}
					modelIntents[row.ID] = &modelIntent{
						id: row.ID, scopeFP: curScopeFP, reopenGen: reopenGen,
						reason: reason, key: key, supersedesID: row.SupersedesID, createdAt: row.CreatedAt,
					}
				} else if row.ID != wantReuseID {
					rt.Fatalf("step %d: reused ID=%q want %q", step, row.ID, wantReuseID)
				}

			case "manual_decision":
				seq++
				clock = clock.Add(time.Second)
				if !clock.After(cur.UpdatedAt) {
					clock = cur.UpdatedAt.Add(time.Second)
				}
				d := db.TodoDecisionRow{
					ID: fmt.Sprintf("dec_m_%d", seq), TodoID: childID,
					Question: "Note?", Choice: "Keep context", Source: db.DecisionManual, CreatedAt: clock,
				}
				decisions = append(decisions, d)
				cur.UpdatedAt = clock

			case "agent_note":
				seq++
				clock = clock.Add(time.Second)
				if !clock.After(cur.UpdatedAt) {
					clock = cur.UpdatedAt.Add(time.Second)
				}
				d := db.TodoDecisionRow{
					ID: fmt.Sprintf("dec_a_%d", seq), TodoID: childID,
					Question: "Progress", Choice: "Running", Source: db.DecisionAgent, CreatedAt: clock,
				}
				decisions = append(decisions, d)
				cur.UpdatedAt = clock

			case "supersede_latest":
				latestID := modelLatestOwnerID(decisions)
				if latestID == "" {
					continue
				}
				seq++
				clock = clock.Add(time.Second)
				if !clock.After(cur.UpdatedAt) {
					clock = cur.UpdatedAt.Add(time.Second)
				}
				revoker := db.TodoDecisionRow{
					ID: fmt.Sprintf("dec_s_%d", seq), TodoID: childID,
					Question: "Revoke?", Choice: "Continue", Source: db.DecisionManual,
					SupersedesID: latestID, CreatedAt: clock,
				}
				for i := range decisions {
					if decisions[i].ID == latestID {
						decisions[i].SupersededBy = revoker.ID
					}
				}
				if prev, ok := modelIntents[latestID]; ok {
					prev.superseded = true
				}
				decisions = append(decisions, revoker)
				cur.UpdatedAt = clock

			case "bind_old_finding":
				if len(findings) >= 3 {
					continue
				}
				idx := len(findings) + 1
				// Deliberately give the newly bound finding an OLD ReportedAt predating all intents.
				findings = append(findings, modelScopeFinding{
					parentID: fmt.Sprintf("p%d", idx), reportVersion: 1, findingID: fmt.Sprintf("f%d", idx),
					reportedAt: base.Add(500 * time.Millisecond),
					summary:    fmt.Sprintf("Summary f%d", idx), next: fmt.Sprintf("Action f%d", idx), source: fmt.Sprintf("audit#f%d", idx),
					followUps: []string{childID},
				})

			case "bump_binding_version":
				findings[0].bindingVersion++

			case "add_sibling_followup":
				sib := fmt.Sprintf("todo_sib_%d", len(findings[0].followUps))
				if len(findings[0].followUps) < 3 {
					findings[0].followUps = append(findings[0].followUps, sib)
				}

			case "edit_finding_summary":
				seq++
				findings[0].summary = fmt.Sprintf("Updated summary %d", seq)

			case "add_card":
				seq++
				clock = clock.Add(time.Second)
				if !clock.After(cur.UpdatedAt) {
					clock = cur.UpdatedAt.Add(time.Second)
				}
				askedAt := clock
				answeredAt := clock.Add(time.Millisecond)
				askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)
				card := db.TodoDecisionRow{
					ID: fmt.Sprintf("dec_c_%d", seq), TodoID: childID,
					Question: "Continue?", Choice: "Stop work", Source: db.DecisionCard,
					SourceMessage: askID, AskID: askID, CreatedAt: answeredAt,
				}
				cardAskRaw, _ = json.Marshal(map[string]any{
					"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": answeredAt,
					"reason": card.Question, "chosen": card.Choice,
					"answer_receipt": map[string]any{"decision_asked_at": askedAt, "choice": card.Choice, "source_message": askID},
				})
				cardID = card.ID
				cardReopenGen = reopenGen
				decisions = append(decisions, card)
				cur.UpdatedAt = answeredAt
				clock = answeredAt

			case "cancel_with_intent":
				act := activeOnly()
				latestID := modelLatestOwnerID(decisions)
				recID, hasRec, allRec, recActive := recordedSummary()
				mValid := minValidAt()
				var verifiedID string
				for id, rec := range modelIntents {
					wantOK := eligibleTarget() &&
						!rec.superseded &&
						rec.reopenGen == reopenGen &&
						rec.scopeFP == curScopeFP &&
						!rec.createdAt.Truncate(time.Microsecond).Before(mValid) &&
						(!hasRec || (recActive && recID == id)) &&
						((allRec && recID == id) || latestID == id)
					_, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, act, cardAskRaw, sources, id, "todo:decision@", time.RFC3339Nano)
					if (err == nil) != wantOK {
						rt.Fatalf("step %d: VerifyDirectOwnerCancelRecovery(%s) err=%v wantOK=%v (recScopeMatch=%v reopenMatch=%v latest=%s allRec=%v recID=%s)",
							step, id, err, wantOK, rec.scopeFP == curScopeFP, rec.reopenGen == reopenGen, latestID, allRec, recID)
					}
					if wantOK && verifiedID == "" {
						verifiedID = id
					}
				}
				if verifiedID != "" && cur.DoneBy != db.DoneByCancelled {
					doneAt := db.MonotonicTodoRecoveryTimestamp(clock.Add(-time.Minute), cur, decisions, db.TodoDecisionRow{CreatedAt: modelIntents[verifiedID].createdAt})
					cur.DoneAt, cur.DoneBy, cur.StartError = &doneAt, db.DoneByCancelled, ""
					cur.UpdatedAt = doneAt
					if doneAt.After(clock) {
						clock = doneAt
					}
					for _, d := range act {
						if d.ID == verifiedID {
							cp := d
							for fi := range findings {
								findings[fi].recorded = &cp
							}
							break
						}
					}
				}

			case "reopen":
				clock = clock.Add(time.Second)
				if !clock.After(cur.UpdatedAt) {
					clock = cur.UpdatedAt.Add(time.Second)
				}
				reopenAt := clock
				reopenGen++
				cur.DoneAt, cur.DoneBy, cur.StartError = nil, "", ""
				cur.ReopenedAt = &reopenAt
				cur.UpdatedAt = reopenAt

			case "legacy_prefix_attack":
				// Probe a malformed/legacy owner-cancel-intent row appended to a temporary view;
				// it must NEVER pass FindOwnerCancellationDecision (even with alwaysMatch ask/chat)
				// or VerifyDirectOwnerCancelRecovery.
				probe := db.TodoDecisionRow{
					ID: "dec_legacy_probe", TodoID: childID,
					Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
					Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentPrefix + "dec_legacy_probe",
					CreatedAt: clock.Add(time.Second),
				}
				withProbe := append(activeOnly(), probe)
				if _, ok := taskapp.FindOwnerCancellationDecision(withProbe, childID, probe.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, alwaysMatch, alwaysMatch); ok {
					rt.Fatalf("step %d: FindOwnerCancellationDecision accepted legacy prefix via ask/chat fallback", step)
				}
				if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, withProbe, cardAskRaw, sources, probe.ID, "todo:decision@", time.RFC3339Nano); err == nil {
					rt.Fatalf("step %d: VerifyDirectOwnerCancelRecovery accepted legacy prefix", step)
				}
				if taskapp.OwnerAbandonedDecisionActive(probe, withProbe, findings[0].reportedAt, cur.ReopenedAt) {
					rt.Fatalf("step %d: OwnerAbandonedDecisionActive accepted legacy prefix", step)
				}
			}

			// Cross-path invariant checks after every state transition using independent model expectations.
			act := activeOnly()
			sources = buildModelSources(childID, findings)
			latestID := modelLatestOwnerID(decisions)

			// 1. Old-card invalidation parity between HTTP verify, task_review FindOwnerCancellationDecision, and independent model.
			if cardID != "" && eligibleTarget() && cur.DoneBy != db.DoneByCancelled {
				wantCardOK := cardReopenGen == reopenGen && latestID == cardID
				_, _, httpErr := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, act, cardAskRaw, sources, cardID, "todo:decision@", time.RFC3339Nano)
				_, reviewOK := taskapp.FindOwnerCancellationDecision(act, childID, cardID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, nil, nil)
				if (httpErr == nil) != wantCardOK || reviewOK != wantCardOK {
					rt.Fatalf("step %d: card %s parity mismatch: httpErr=%v reviewOK=%v want=%v latest=%s", step, cardID, httpErr, reviewOK, wantCardOK, latestID)
				}
			}

			// 2. Recorded abandonment credential survives ordinary non-superseding decisions unless reopened or superseded.
			if cur.DoneBy == db.DoneByCancelled && findings[0].recorded != nil {
				rec := *findings[0].recorded
				var liveRow *db.TodoDecisionRow
				for i := range act {
					if act[i].ID == rec.ID {
						liveRow = &act[i]
						break
					}
				}
				wantActive := liveRow != nil &&
					!rec.CreatedAt.Before(findings[0].reportedAt.Truncate(time.Microsecond)) &&
					(cur.ReopenedAt == nil || !rec.CreatedAt.Before(cur.ReopenedAt.Truncate(time.Microsecond)))
				gotActive := taskapp.OwnerAbandonedDecisionActive(rec, act, findings[0].reportedAt, cur.ReopenedAt)
				if gotActive != wantActive {
					rt.Fatalf("step %d: OwnerAbandonedDecisionActive=%v, want %v (rec=%s latest=%s)", step, gotActive, wantActive, rec.ID, latestID)
				}
			}
		}
	})
}
