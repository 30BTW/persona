package taskapp_test

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func testDirectCancelFixture(t *testing.T) (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, time.Time) {
	t.Helper()
	base := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	askedAt := base.Add(10 * time.Second).Add(123456 * time.Microsecond)
	decAt := askedAt.Add(5 * time.Second)
	askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)

	cur := db.TodoRow{
		ID:            "todo_child",
		Title:         "Inspect webhook retries",
		Origin:        "conv_child",
		ItemType:      db.ItemTypeTask,
		StateRevision: 3,
		CreatedAt:     base,
		UpdatedAt:     base.Add(time.Second),
	}
	childSup := &db.TodoSupervisionRow{
		TodoID:     cur.ID,
		Supervisor: "conv_child",
		State:      "needs_user",
		Reviews:    json.RawMessage(`[{"verdict":"needs_user"}]`),
		UpdatedAt:  askedAt,
	}
	decisions := []db.TodoDecisionRow{{
		ID:            "dec_stop",
		TodoID:        cur.ID,
		Question:      "Continue this follow-up?",
		Choice:        "Stop work",
		Source:        db.DecisionCard,
		SourceMessage: askID,
		AskID:         askID,
		CreatedAt:     decAt,
	}}
	askRaw, err := json.Marshal(map[string]any{
		"conclusion":  true,
		"outcome":     "decide",
		"asked_at":    askedAt,
		"accepted_at": decAt,
		"reason":      "Continue this follow-up?",
		"recommend":   "Continue",
		"chosen":      "Stop work",
		"answer_receipt": map[string]any{
			"decision_asked_at": askedAt,
			"choice":            "Stop work",
			"source_message":    askID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	invRaw, err := json.Marshal(map[string]any{
		"version":   1,
		"confirmed": 1,
		"items": []map[string]any{{
			"id":          "finding_1",
			"summary":     "Missing retry audit",
			"next":        "Inspect webhook retries",
			"source":      "audit#1",
			"reported_at": base.Add(2 * time.Second),
			"disposition": map[string]any{
				"id":                "finding_1",
				"follow_up_todo_id": cur.ID,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sources := []db.TodoSupervisionRow{{
		TodoID:                "todo_parent",
		Supervisor:            "conv_parent",
		State:                 "pending_review",
		InvestigationFindings: invRaw,
		UpdatedAt:             base.Add(3 * time.Second),
	}}
	return cur, childSup, decisions, askRaw, sources, askedAt
}

func TestVerifyDirectOwnerCancelRecoveryHappyPaths(t *testing.T) {
	t.Run("agentless_exact_round", func(t *testing.T) {
		cur, childSup, decisions, askRaw, sources, _ := testDirectCancelFixture(t)
		d, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if d.ID != "dec_stop" || len(items) != 1 || len(items["todo_parent"]) != 1 || items["todo_parent"][0] != 0 {
			t.Fatalf("unexpected result: d=%+v items=%+v", d, items)
		}
	})

	t.Run("settled_card_text_delivery_variants", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			textDelivery string
			delivery     string
		}{
			{name: "delivered_to_agent", textDelivery: "agent", delivery: "sent"},
			{name: "recorded_for_supervisor", textDelivery: "recorded_for_supervisor", delivery: "none"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cur, childSup, decisions, _, sources, askedAt := testDirectCancelFixture(t)
				askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)
				askRaw, _ := json.Marshal(map[string]any{
					"conclusion":    true,
					"outcome":       "decide",
					"asked_at":      askedAt,
					"accepted_at":   decisions[0].CreatedAt,
					"reason":        decisions[0].Question,
					"recommend":     "Continue",
					"chosen":        "Stop work",
					"option_taken":  true,
					"text_delivery": tc.textDelivery,
					"answer_receipt": map[string]any{
						"decision_asked_at": askedAt,
						"choice":            "Stop work",
						"answer":            "Stop work",
						"source_message":    askID,
						"delivery":          tc.delivery,
					},
				})
				d, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano)
				if err != nil {
					t.Fatalf("settled %s card answer rejected: %v", tc.textDelivery, err)
				}
				if d.ID != "dec_stop" || len(items["todo_parent"]) != 1 {
					t.Fatalf("unexpected result: d=%+v items=%+v", d, items)
				}
			})
		}
	})

	t.Run("rfc3339_offset_and_fractional_equivalence", func(t *testing.T) {
		cur, childSup, decisions, askRaw, sources, askedAt := testDirectCancelFixture(t)
		loc := time.FixedZone("UTC+8", 8*3600)
		offsetReceipt := "todo:decision@" + askedAt.In(loc).Format(time.RFC3339Nano)
		decisions[0].SourceMessage = offsetReceipt
		askRaw, _ = json.Marshal(map[string]any{
			"conclusion":  true,
			"outcome":     "decide",
			"asked_at":    askedAt.In(loc),
			"accepted_at": decisions[0].CreatedAt,
			"reason":      decisions[0].Question,
			"recommend":   "Stop work",
		})
		d, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano)
		if err != nil {
			t.Fatalf("equivalent RFC3339 receipt rejected: %v", err)
		}
		if d.ID != "dec_stop" || len(items["todo_parent"]) != 1 {
			t.Fatalf("unexpected result: d=%+v items=%+v", d, items)
		}
	})

	t.Run("multi_parent_and_multi_item_and_agent_backed_card", func(t *testing.T) {
		cur, childSup, decisions, askRaw, sources, askedAt := testDirectCancelFixture(t)
		decisions[0].SourceMachine = "host-1"
		decisions[0].SourceSession = "sess-1"
		p2Raw, _ := json.Marshal(map[string]any{
			"version":   1,
			"confirmed": 1,
			"items": []map[string]any{
				{
					"id":          "other",
					"summary":     "Unrelated",
					"next":        "Other work",
					"reported_at": askedAt.Add(-time.Second),
					"disposition": map[string]any{"id": "other", "follow_up_todo_id": "todo_other"},
				},
				{
					"id":          "split_a",
					"summary":     "Split A",
					"next":        "Inspect A",
					"reported_at": askedAt.Add(-time.Second),
					"disposition": map[string]any{"id": "split_a", "follow_up_todo_ids": []string{"todo_other", cur.ID}},
				},
				{
					"id":          "split_b",
					"summary":     "Split B",
					"next":        "Inspect B",
					"reported_at": askedAt.Add(-time.Second),
					"disposition": map[string]any{"id": "split_b", "follow_up_todo_id": cur.ID},
				},
			},
		})
		sources = append(sources, db.TodoSupervisionRow{
			TodoID:                "todo_parent_2",
			Supervisor:            "conv_parent_2",
			InvestigationFindings: p2Raw,
		})
		d, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano)
		if err != nil {
			t.Fatalf("multi-parent recovery failed: %v", err)
		}
		if d.ID != "dec_stop" || len(items) != 2 || len(items["todo_parent_2"]) != 2 || items["todo_parent_2"][0] != 1 || items["todo_parent_2"][1] != 2 {
			t.Fatalf("unexpected item mapping: %+v", items)
		}
	})

	t.Run("already_cancelled_backfill_and_matching_replay", func(t *testing.T) {
		cur, childSup, decisions, askRaw, sources, _ := testDirectCancelFixture(t)
		doneAt := decisions[0].CreatedAt.Add(time.Second)
		cur.DoneAt = &doneAt
		cur.DoneBy = db.DoneByCancelled
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("backfill after prior cancel failed: %v", err)
		}
		// Matching active abandonment snapshot also allows idempotent replay / delete.
		invRaw, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":          "finding_1",
				"reported_at": cur.CreatedAt.Add(time.Second),
				"disposition": map[string]any{"id": "finding_1", "follow_up_todo_id": cur.ID},
				"owner_abandoned_follow_ups": map[string]any{
					cur.ID: decisions[0],
				},
			}},
		})
		sources[0].InvestigationFindings = invRaw
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, "dec_stop", "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("idempotent matching replay failed: %v", err)
		}
	})
}

func TestVerifyDirectOwnerCancelRecoveryFailClosed(t *testing.T) {
	cases := []string{
		"empty_decision_id",
		"open_concern",
		"closed_concern",
		"already_completed_review",
		"already_completed_manual",
		"no_sources",
		"empty_ask",
		"unanswered_ask",
		"non_decide_ask",
		"by_default_ask",
		"by_assistant_ask",
		"by_supervisor_ask",
		"superseded_ask",
		"owner_response_ask",
		"text_delivery_without_chosen",
		"handled_agent_reply_ask",
		"legacy_owner_priority_park",
		"reopened_after_ask",
		"reopened_after_decision",
		"agent_decision",
		"manual_decision",
		"manual_inline_answer",
		"thread_decision",
		"partial_agent_provenance",
		"wrong_todo_decision",
		"superseded_decision",
		"older_ask_round_replay",
		"newer_owner_decision_exists",
		"choice_mismatch",
		"question_mismatch",
		"receipt_choice_mismatch",
		"receipt_round_mismatch",
		"decision_before_finding_report",
		"already_cancelled_different_existing_snapshot",
		"self_referential_source",
	}

	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			cur, childSup, decisions, askRaw, sources, askedAt := testDirectCancelFixture(t)
			decID := "dec_stop"
			wantErr := db.ErrTodoStateConflict

			switch tc {
			case "empty_decision_id":
				decID = "   "
			case "open_concern":
				cur.Kind = db.KindConcern
				wantErr = db.ErrConcernUnreported
			case "closed_concern":
				cur.Kind = db.KindConcern
				done := askedAt.Add(time.Minute)
				cur.DoneAt, cur.DoneBy = &done, db.DoneByReported
			case "already_completed_review":
				done := askedAt.Add(time.Minute)
				cur.DoneAt, cur.DoneBy = &done, db.DoneByReview
			case "already_completed_manual":
				done := askedAt.Add(time.Minute)
				cur.DoneAt, cur.DoneBy = &done, ""
			case "no_sources":
				sources = nil
			case "empty_ask":
				askRaw = nil
			case "unanswered_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "non_decide_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "done", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "by_default_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "by_default": true, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "by_assistant_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "by_assistant": true, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "by_supervisor_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "by_supervisor": true, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "superseded_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "superseded": true, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "owner_response_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "response": "decide_yourself", "reason": decisions[0].Question, "chosen": "Stop work"})
			case "text_delivery_without_chosen":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "text_delivery": "agent", "reason": decisions[0].Question, "recommend": "Stop work"})
			case "handled_agent_reply_ask":
				askRaw, _ = json.Marshal(map[string]any{"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt, "agent_reply": map[string]any{"handled": true}, "reason": decisions[0].Question, "chosen": "Stop work"})
			case "legacy_owner_priority_park":
				childSup.Reviews = json.RawMessage(`[{"verdict":"parked","waiting_on":"owner_priority"}]`)
			case "reopened_after_ask":
				reopened := askedAt.Add(time.Second)
				cur.ReopenedAt = &reopened
			case "reopened_after_decision":
				reopened := decisions[0].CreatedAt.Add(time.Second)
				cur.ReopenedAt = &reopened
			case "agent_decision":
				decisions[0].Source = db.DecisionAgent
			case "manual_decision":
				decisions[0].Source = db.DecisionManual
				decisions[0].SourceMessage = ""
				decisions[0].AskID = ""
			case "manual_inline_answer":
				decisions[0].Source = db.DecisionManual
				decisions[0].SourceMessage = "inline-answer:chat"
			case "thread_decision":
				decisions[0].Source = db.DecisionThread
			case "partial_agent_provenance":
				decisions[0].SourceSession = "only-session"
			case "wrong_todo_decision":
				decisions[0].TodoID = "todo_other"
			case "superseded_decision":
				decisions[0].SupersededBy = "dec_next"
			case "older_ask_round_replay":
				laterAsk := askedAt.Add(time.Minute)
				askRaw, _ = json.Marshal(map[string]any{
					"conclusion": true, "outcome": "decide", "asked_at": laterAsk,
					"accepted_at": laterAsk.Add(time.Second), "reason": decisions[0].Question, "chosen": "Stop work",
				})
			case "newer_owner_decision_exists":
				decisions = append(decisions, db.TodoDecisionRow{
					ID: "dec_later", TodoID: cur.ID, Question: "Continue?", Choice: "Continue",
					Source: db.DecisionManual, CreatedAt: decisions[0].CreatedAt.Add(time.Second),
				})
			case "choice_mismatch":
				decisions[0].Choice = "Continue"
			case "question_mismatch":
				decisions[0].Question = "Different question?"
			case "receipt_choice_mismatch":
				askRaw, _ = json.Marshal(map[string]any{
					"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt,
					"reason": decisions[0].Question, "chosen": "Stop work",
					"answer_receipt": map[string]any{"decision_asked_at": askedAt, "choice": "Continue"},
				})
			case "receipt_round_mismatch":
				askRaw, _ = json.Marshal(map[string]any{
					"conclusion": true, "outcome": "decide", "asked_at": askedAt, "accepted_at": decisions[0].CreatedAt,
					"reason": decisions[0].Question, "chosen": "Stop work",
					"answer_receipt": map[string]any{"decision_asked_at": askedAt.Add(time.Second), "choice": "Stop work"},
				})
			case "decision_before_finding_report":
				p2Raw, _ := json.Marshal(map[string]any{
					"version": 1, "confirmed": 1,
					"items": []map[string]any{{
						"id":          "finding_2",
						"reported_at": decisions[0].CreatedAt.Add(time.Second),
						"disposition": map[string]any{"id": "finding_2", "follow_up_todo_id": cur.ID},
					}},
				})
				sources = append(sources, db.TodoSupervisionRow{TodoID: "todo_parent_2", InvestigationFindings: p2Raw})
			case "already_cancelled_different_existing_snapshot":
				done := decisions[0].CreatedAt.Add(time.Second)
				cur.DoneAt, cur.DoneBy = &done, db.DoneByCancelled
				other := decisions[0]
				other.ID = "dec_other"
				invRaw, _ := json.Marshal(map[string]any{
					"version": 1, "confirmed": 1,
					"items": []map[string]any{{
						"id":                         "finding_1",
						"reported_at":                cur.CreatedAt.Add(time.Second),
						"disposition":                map[string]any{"id": "finding_1", "follow_up_todo_id": cur.ID},
						"owner_abandoned_follow_ups": map[string]any{cur.ID: other},
					}},
				})
				sources[0].InvestigationFindings = invRaw
			case "self_referential_source":
				sources[0].TodoID = cur.ID
			}

			_, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, decID, "todo:decision@", time.RFC3339Nano)
			if !errors.Is(err, wantErr) {
				t.Fatalf("%s: got err=%v, want %v", tc, err, wantErr)
			}
		})
	}
}

func waitGroupBoundedTaskApp(t *testing.T, wg *sync.WaitGroup, timeout time.Duration, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s timed out after %v", label, timeout)
	}
}

func TestVerifyDirectOwnerCancelRecoveryConcurrentRace(t *testing.T) {
	cur, childSup, decisions, askRaw, sources, _ := testDirectCancelFixture(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := "dec_stop"
			if idx%2 == 1 {
				id = "dec_forged"
			}
			d, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, id, "todo:decision@", time.RFC3339Nano)
			if idx%2 == 0 {
				if err != nil || d.ID != "dec_stop" || len(items["todo_parent"]) != 1 {
					t.Errorf("valid concurrent verify failed: d=%+v items=%+v err=%v", d, items, err)
				}
			} else if !errors.Is(err, db.ErrTodoStateConflict) {
				t.Errorf("forged concurrent verify returned %v, want state conflict", err)
			}
		}(i)
	}
	waitGroupBoundedTaskApp(t, &wg, 10*time.Second, "concurrent verify direct owner cancel")
}

func testCardlessCancelFixture(t *testing.T) (db.TodoRow, []db.TodoSupervisionRow, time.Time) {
	t.Helper()
	base := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	cur := db.TodoRow{
		ID:            "todo_child",
		Title:         "Inspect webhook retries",
		Origin:        "conv_child",
		ItemType:      db.ItemTypeTask,
		StateRevision: 3,
		CreatedAt:     base,
		UpdatedAt:     base.Add(time.Second),
	}
	invRaw, err := json.Marshal(map[string]any{
		"version":   1,
		"confirmed": 1,
		"items": []map[string]any{{
			"id":          "finding_1",
			"summary":     "Missing retry audit",
			"next":        "Inspect webhook retries",
			"source":      "audit#1",
			"reported_at": base.Add(2 * time.Second),
			"disposition": map[string]any{
				"id":                "finding_1",
				"follow_up_todo_id": cur.ID,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sources := []db.TodoSupervisionRow{{
		TodoID:                "todo_parent",
		Supervisor:            "conv_parent",
		State:                 "accepted",
		InvestigationFindings: invRaw,
		UpdatedAt:             base.Add(3 * time.Second),
	}}
	return cur, sources, base
}

func TestOwnerCancelIntentPlanVerifyAndGuardSeparation(t *testing.T) {
	t.Run("mint_idempotent_verify_and_find_without_card_ask", func(t *testing.T) {
		cur, sources, base := testCardlessCancelFixture(t)
		now := base.Add(10 * time.Second)
		wantScope, err := taskapp.OwnerCancelIntentScopeHash(cur.ID, sources)
		if err != nil || len(wantScope) != 64 {
			t.Fatalf("OwnerCancelIntentScopeHash = (%q, %v)", wantScope, err)
		}

		row, insert, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_intent_1", "", "", "Owner confirmed stop", "", "", now)
		if err != nil || !insert {
			t.Fatalf("PlanOwnerCancelIntent = (%+v, %v, %v), want insert=true nil err", row, insert, err)
		}
		if row.ID != "dec_intent_1" || row.Source != db.DecisionManual ||
			row.SourceMessage != taskapp.OwnerCancelIntentSourceMessage("dec_intent_1", wantScope, "") ||
			row.Question != taskapp.DefaultOwnerCancelIntentQuestion || row.Choice != taskapp.DefaultOwnerCancelIntentChoice ||
			row.Reason != "Owner confirmed stop" || !taskapp.OwnerCancelIntentDecision(row) ||
			!taskapp.OwnerCancelIntentMatchesScope(row, cur.ID, sources) {
			t.Fatalf("unexpected minted row: %+v", row)
		}

		// Idempotent replay with matching fields reuses dec_intent_1 without inserting a duplicate.
		reused, insert2, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{row}, sources, "dec_intent_2", "", "", "Owner confirmed stop", "", "", now.Add(time.Second))
		if err != nil || insert2 || reused.ID != row.ID {
			t.Fatalf("idempotent replay = (%+v, %v, %v), want reused %s insert=false", reused, insert2, err, row.ID)
		}

		// Agent note written after cancel intent does not block idempotent reuse or verification.
		agentNote := db.TodoDecisionRow{
			ID: "dec_agent", TodoID: cur.ID, Question: "Progress", Choice: "Retrying",
			Source: db.DecisionAgent, SourceMachine: "origin-primary", SourceSession: "session-alpha", CreatedAt: now.Add(2 * time.Second),
		}
		withAgent := []db.TodoDecisionRow{row, agentNote}
		reusedAfterAgent, insert3, err := taskapp.PlanOwnerCancelIntent(cur, withAgent, sources, "dec_intent_3", "", "", "Owner confirmed stop", "", "", now.Add(3*time.Second))
		if err != nil || insert3 || reusedAfterAgent.ID != row.ID {
			t.Fatalf("idempotent replay after agent note = (%+v, %v, %v), want reused %s", reusedAfterAgent, insert3, err, row.ID)
		}

		// VerifyDirectOwnerCancelRecovery accepts server-minted intent even with nil childSup and nil askRaw.
		verified, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, withAgent, nil, sources, row.ID, "todo:decision@", time.RFC3339Nano)
		if err != nil || verified.ID != row.ID || len(items["todo_parent"]) != 1 || items["todo_parent"][0] != 0 {
			t.Fatalf("VerifyDirectOwnerCancelRecovery = (%+v, %+v, %v)", verified, items, err)
		}

		// Supervisor FindOwnerCancellationDecision also accepts the server-minted intent.
		found, ok := taskapp.FindOwnerCancellationDecision(withAgent, cur.ID, row.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, nil, nil)
		if !ok || found.ID != row.ID {
			t.Fatalf("FindOwnerCancellationDecision = (%+v, %v), want %s", found, ok, row.ID)
		}

		// Changing text without explicit supersedes_id is rejected so a late retry cannot overwrite an active intent.
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{row}, sources, "dec_intent_no_fence", "", "", "Duplicate issue", "", "", now); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("implicit overwrite without supersedes_id = %v, want state conflict", err)
		}

		// Explicit supersedes_id matching the current active cancel-intent replaces it with a strictly later timestamp.
		updated, insert4, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{row}, sources, "dec_intent_4", "", "", "Duplicate issue", row.ID, "req-replace", now)
		if err != nil || !insert4 || updated.ID != "dec_intent_4" || updated.SupersedesID != row.ID || !updated.CreatedAt.After(row.CreatedAt) {
			t.Fatalf("updated reason = (%+v, %v, %v), want supersede %s", updated, insert4, err, row.ID)
		}

		// Retrying the exact same replacement (same supersedes_id + idempotency_key) is idempotent.
		rowSuperseded := row
		rowSuperseded.SupersededBy = updated.ID
		replayedReplace, insert5, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{rowSuperseded, updated}, sources, "dec_intent_5", "", "", "Duplicate issue", row.ID, "req-replace", now.Add(time.Second))
		if err != nil || insert5 || replayedReplace.ID != updated.ID {
			t.Fatalf("replayed replacement = (%+v, %v, %v), want reused %s", replayedReplace, insert5, err, updated.ID)
		}
	})

	t.Run("scope_lock_rejects_late_bound_older_finding_and_binding_version_change", func(t *testing.T) {
		cur, sources, base := testCardlessCancelFixture(t)
		now := base.Add(10 * time.Second)

		intent, insert, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_scoped_1", "", "", "Stop", "", "key-scope-1", now)
		if err != nil || !insert {
			t.Fatalf("PlanOwnerCancelIntent = (%+v, %v, %v)", intent, insert, err)
		}

		// Case 1: Second parent binds an OLDER finding (reported BEFORE intent.CreatedAt) after issuance.
		olderFindingRaw, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":          "old_finding_2",
				"summary":     "Older finding bound later",
				"next":        "Inspect webhook retries",
				"source":      "audit#old",
				"reported_at": base.Add(time.Second),
				"disposition": map[string]any{"id": "old_finding_2", "follow_up_todo_id": cur.ID},
			}},
		})
		expandedSources := append(append([]db.TodoSupervisionRow(nil), sources...), db.TodoSupervisionRow{
			TodoID: "todo_parent_2", Supervisor: "conv_parent_2", InvestigationFindings: olderFindingRaw,
		})
		if taskapp.OwnerCancelIntentMatchesScope(intent, cur.ID, expandedSources) {
			t.Fatal("scope matched after late-bound older finding on second parent")
		}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, []db.TodoDecisionRow{intent}, nil, expandedSources, intent.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("late-bound older finding accepted: %v, want state conflict", err)
		}

		// Replaying old idempotency_key on the expanded scope must fail closed rather than silently approving the new scope.
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{intent}, expandedSources, "dec_scoped_retry", "", "", "Stop", "", "key-scope-1", now.Add(time.Second)); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("stale idempotency_key approved expanded scope: %v, want state conflict", err)
		}

		// Fresh confirmation (new key or no key) mints a replacement bound to the expanded scope.
		refreshed, ins2, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{intent}, expandedSources, "dec_scoped_2", "", "", "Stop", "", "key-scope-2", now.Add(2*time.Second))
		if err != nil || !ins2 || refreshed.ID != "dec_scoped_2" || refreshed.SupersedesID != intent.ID {
			t.Fatalf("fresh confirmation after scope change = (%+v, %v, %v)", refreshed, ins2, err)
		}
		if _, items, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, []db.TodoDecisionRow{refreshed}, nil, expandedSources, refreshed.ID, "todo:decision@", time.RFC3339Nano); err != nil || len(items) != 2 {
			t.Fatalf("verified refreshed intent = (%+v, %v)", items, err)
		}

		// Case 2: Same parent increments binding_version (unbind + rebind) with identical reported_at and version=1.
		reboundRaw, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":              "finding_1",
				"summary":         "Missing retry audit",
				"next":            "Inspect webhook retries",
				"source":          "audit#1",
				"reported_at":     base.Add(2 * time.Second),
				"binding_version": 2,
				"disposition":     map[string]any{"id": "finding_1", "follow_up_todo_id": cur.ID},
			}},
		})
		reboundSources := []db.TodoSupervisionRow{{TodoID: "todo_parent", Supervisor: "conv_parent", InvestigationFindings: reboundRaw}}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, []db.TodoDecisionRow{intent}, nil, reboundSources, intent.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("rebound binding_version accepted old intent: %v, want state conflict", err)
		}
	})

	t.Run("clock_rollback_and_legacy_completed_with_leftover_start_error", func(t *testing.T) {
		cur, sources, base := testCardlessCancelFixture(t)
		cur.UpdatedAt = base.Add(30 * time.Second)

		// Clock rollback: now is earlier than cur.UpdatedAt -> CreatedAt must stay strictly greater than cur.UpdatedAt.
		minted, ins, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_mono", "", "", "", "", "", base.Add(5*time.Second))
		if err != nil || !ins || !minted.CreatedAt.After(cur.UpdatedAt) {
			t.Fatalf("clock rollback mint = (%+v, %v, %v), want CreatedAt > %v", minted, ins, err, cur.UpdatedAt)
		}

		// Accepted (done_by=review) and auto-completed (done_by=auto) legacy rows that still carry a leftover
		// start_error are completed per state.ParseLegacyCompletion and must be rejected by both plan and verify.
		doneAt := base.Add(20 * time.Second)
		for _, doneBy := range []string{db.DoneByReview, db.DoneByAuto, db.DoneByReported} {
			completed := cur
			completed.DoneAt = &doneAt
			completed.DoneBy = doneBy
			completed.StartError = "stale launch error"
			if _, _, err := taskapp.PlanOwnerCancelIntent(completed, nil, sources, "dec_bad", "", "", "", "", "", base.Add(40*time.Second)); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("PlanOwnerCancelIntent(done_by=%q with start_error) = %v, want state conflict", doneBy, err)
			}
			if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(completed, nil, []db.TodoDecisionRow{minted}, nil, sources, minted.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("VerifyDirectOwnerCancelRecovery(done_by=%q with start_error) = %v, want state conflict", doneBy, err)
			}
		}

		// Genuine failed start (done_at set, done_by empty, start_error non-empty) remains open and eligible.
		failedStart := cur
		failedStart.DoneAt = &doneAt
		failedStart.DoneBy = ""
		failedStart.StartError = "launch failed"
		fsIntent, fsIns, err := taskapp.PlanOwnerCancelIntent(failedStart, nil, sources, "dec_fs", "", "", "", "", "", base.Add(40*time.Second))
		if err != nil || !fsIns {
			t.Fatalf("failed-start PlanOwnerCancelIntent = (%+v, %v, %v)", fsIntent, fsIns, err)
		}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(failedStart, nil, []db.TodoDecisionRow{fsIntent}, nil, sources, fsIntent.ID, "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("failed-start VerifyDirectOwnerCancelRecovery = %v", err)
		}
	})

	t.Run("recorded_credential_vs_unconsumed_intent_and_old_card_parity", func(t *testing.T) {
		cur, childSup, cardDecisions, askRaw, sources, _ := testDirectCancelFixture(t)
		card := cardDecisions[0]

		// Existing valid card works directly on both HTTP verify and task_review FindOwnerCancellationDecision.
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, cardDecisions, askRaw, sources, card.ID, "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("existing card HTTP verify failed: %v", err)
		}
		if _, ok := taskapp.FindOwnerCancellationDecision(cardDecisions, cur.ID, card.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, nil, nil); !ok {
			t.Fatal("existing card FindOwnerCancellationDecision failed")
		}

		// Issuing owner_cancel_intent after an existing card creates a newer decision without superseding the card.
		intent, insert, err := taskapp.PlanOwnerCancelIntent(cur, cardDecisions, sources, "dec_intent_new", "", "", "Direct stop", "", "", card.CreatedAt)
		if err != nil || !insert || intent.SupersedesID != "" || !intent.CreatedAt.After(card.CreatedAt) {
			t.Fatalf("intent after card = (%+v, %v, %v)", intent, insert, err)
		}
		combined := []db.TodoDecisionRow{card, intent}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, combined, askRaw, sources, intent.ID, "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("verify intent after card failed: %v", err)
		}
		// Older card fails closed consistently in BOTH HTTP verify and task_review FindOwnerCancellationDecision.
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, combined, askRaw, sources, card.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("stale card HTTP verify = %v, want state conflict", err)
		}
		if _, ok := taskapp.FindOwnerCancellationDecision(combined, cur.ID, card.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, nil, nil); ok {
			t.Fatal("FindOwnerCancellationDecision accepted stale card after newer owner_cancel_intent")
		}

		// A newer ordinary manual decision invalidates an UNCONSUMED cancel intent in both verifiers.
		later := db.TodoDecisionRow{
			ID: "dec_later_manual", TodoID: cur.ID, Question: "Proceed?", Choice: "Continue",
			Source: db.DecisionManual, CreatedAt: intent.CreatedAt.Add(time.Second),
		}
		withLater := append(append([]db.TodoDecisionRow(nil), combined...), later)
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, withLater, askRaw, sources, intent.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("unconsumed intent after newer manual decision = %v, want state conflict", err)
		}
		if _, ok := taskapp.FindOwnerCancellationDecision(withLater, cur.ID, intent.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, nil, nil); ok {
			t.Fatal("FindOwnerCancellationDecision accepted unconsumed intent after newer manual decision")
		}

		// Once recorded on a cancelled follow-up, an ordinary non-superseding manual decision does NOT revoke
		// the recorded abandonment credential (only explicit supersession, reopen, or source change does).
		cancelled := cur
		doneAt := intent.CreatedAt.Add(500 * time.Millisecond)
		cancelled.DoneAt, cancelled.DoneBy = &doneAt, db.DoneByCancelled
		recordedRaw, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":                         "finding_1",
				"summary":                    "Missing retry audit",
				"next":                       "Inspect webhook retries",
				"source":                     "audit#1",
				"reported_at":                cur.CreatedAt.Add(2 * time.Second),
				"disposition":                map[string]any{"id": "finding_1", "follow_up_todo_id": cur.ID},
				"owner_abandoned_follow_ups": map[string]any{cur.ID: intent},
			}},
		})
		recordedSources := []db.TodoSupervisionRow{{TodoID: "todo_parent", Supervisor: "conv_parent", InvestigationFindings: recordedRaw}}
		if !taskapp.OwnerAbandonedDecisionActive(intent, withLater, cur.CreatedAt.Add(2*time.Second), cur.ReopenedAt) {
			t.Fatal("ordinary non-superseding decision revoked recorded intent credential")
		}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cancelled, childSup, withLater, askRaw, recordedSources, intent.ID, "todo:decision@", time.RFC3339Nano); err != nil {
			t.Fatalf("recorded intent replay/delete rejected after ordinary manual decision: %v", err)
		}

		// Explicit supersession revokes the recorded credential.
		supersededIntent := intent
		supersededIntent.SupersededBy = "dec_revoke"
		revoker := db.TodoDecisionRow{
			ID: "dec_revoke", TodoID: cur.ID, Question: "Keep?", Choice: "Keep",
			Source: db.DecisionManual, SupersedesID: intent.ID, CreatedAt: intent.CreatedAt.Add(2 * time.Second),
		}
		revokedRows := []db.TodoDecisionRow{card, supersededIntent, revoker}
		if taskapp.OwnerAbandonedDecisionActive(intent, revokedRows, cur.CreatedAt.Add(2*time.Second), cur.ReopenedAt) {
			t.Fatal("explicitly superseded recorded intent stayed active")
		}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cancelled, childSup, revokedRows, askRaw, recordedSources, intent.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("explicitly superseded recorded intent verified: %v", err)
		}
	})

	t.Run("parent_finding_drop_guard_isolation_and_forged_provenance_rejected", func(t *testing.T) {
		cur, sources, base := testCardlessCancelFixture(t)
		now := base.Add(10 * time.Second)
		scopeHash, err := taskapp.OwnerCancelIntentScopeHash(cur.ID, sources)
		if err != nil {
			t.Fatal(err)
		}

		// Even with finding-drop question text and Drop choice, owner_cancel_intent mints
		// owner-cancel-intent provenance and can NEVER satisfy OwnerFindingDrop.
		dropLookalike, insert, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_drop_fake", "Drop investigation finding finding_1?", "Drop", "Trying bypass", "", "", now)
		if err != nil || !insert {
			t.Fatalf("PlanOwnerCancelIntent = (%+v, %v, %v)", dropLookalike, insert, err)
		}
		if dropLookalike.SourceMessage != taskapp.OwnerCancelIntentSourceMessage("dec_drop_fake", scopeHash, "") {
			t.Fatalf("unexpected SourceMessage: %q", dropLookalike.SourceMessage)
		}
		if taskapp.OwnerFindingDrop(dropLookalike, dropLookalike.ID, "finding_1", base) {
			t.Fatal("owner_cancel_intent decision must never satisfy OwnerFindingDrop")
		}

		// Conversely, a real owner-finding-drop decision must never satisfy OwnerCancelIntentDecision or cancel recovery.
		realDrop := db.TodoDecisionRow{
			ID: "dec_real_drop", TodoID: cur.ID, Question: "Drop investigation finding finding_1?",
			Choice: "Drop", Reason: "Obsolete", Source: db.DecisionManual,
			SourceMessage: taskapp.FindingOwnerDecisionPrefix + "dec_real_drop", CreatedAt: now,
		}
		if taskapp.OwnerCancelIntentDecision(realDrop) {
			t.Fatal("owner-finding-drop decision must never satisfy OwnerCancelIntentDecision")
		}
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, []db.TodoDecisionRow{realDrop}, nil, sources, realDrop.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("realDrop accepted for cancel recovery: %v", err)
		}

		// Forged/corrupted provenance variants all fail closed across both HTTP verify and task_review FindOwnerCancellationDecision
		// (never falling back to verifiedAsk or verifiedChat when SourceMessage carries the owner-cancel-intent prefix).
		alwaysTrue := func(db.TodoDecisionRow) bool { return true }
		for _, tc := range []struct {
			name       string
			expectPref bool
			mutate     func(*db.TodoDecisionRow)
		}{
			{name: "legacy_missing_scope_suffix", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SourceMessage = taskapp.OwnerCancelIntentPrefix + d.ID }},
			{name: "leading_space_legacy_prefix", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SourceMessage = " " + taskapp.OwnerCancelIntentPrefix + d.ID }},
			{name: "mismatched_id_in_prefix", expectPref: true, mutate: func(d *db.TodoDecisionRow) {
				d.SourceMessage = taskapp.OwnerCancelIntentSourceMessage("dec_other", scopeHash, "")
			}},
			{name: "uppercase_hex_scope", expectPref: true, mutate: func(d *db.TodoDecisionRow) {
				d.SourceMessage = taskapp.OwnerCancelIntentPrefix + d.ID + ":scope:" + strings.ToUpper(scopeHash)
			}},
			{name: "short_hex_scope", expectPref: true, mutate: func(d *db.TodoDecisionRow) {
				d.SourceMessage = taskapp.OwnerCancelIntentPrefix + d.ID + ":scope:deadbeef"
			}},
			{name: "bad_key_suffix", expectPref: true, mutate: func(d *db.TodoDecisionRow) {
				d.SourceMessage = taskapp.OwnerCancelIntentPrefix + d.ID + ":scope:" + scopeHash + ":key:nothex"
			}},
			{name: "wrong_scope_hash", expectPref: true, mutate: func(d *db.TodoDecisionRow) {
				d.SourceMessage = taskapp.OwnerCancelIntentPrefix + d.ID + ":scope:" + strings.Repeat("0", 64)
			}},
			{name: "empty_source_message", mutate: func(d *db.TodoDecisionRow) { d.SourceMessage = "" }},
			{name: "inline_answer_prefix", mutate: func(d *db.TodoDecisionRow) { d.SourceMessage = "inline-answer:chat" }},
			{name: "non_empty_machine", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SourceMachine = "origin-primary" }},
			{name: "non_empty_session", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SourceSession = "session-alpha" }},
			{name: "non_empty_machine_and_session", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SourceMachine = "origin-primary"; d.SourceSession = "session-alpha" }},
			{name: "non_empty_ask_id", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.AskID = "todo:decision@1" }},
			{name: "drops_findings_set", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.DropsFindings = []string{"finding_1"} }},
			{name: "grants_execute_set", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.GrantsExecute = true }},
			{name: "superseded", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.SupersededBy = "dec_next" }},
			{name: "agent_source", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.Source = db.DecisionAgent }},
			{name: "card_source", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.Source = db.DecisionCard }},
			{name: "blank_question", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.Question = "   " }},
			{name: "blank_choice", expectPref: true, mutate: func(d *db.TodoDecisionRow) { d.Choice = "   " }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := db.TodoDecisionRow{
					ID: "dec_forged", TodoID: cur.ID,
					Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
					Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentSourceMessage("dec_forged", scopeHash, ""),
					CreatedAt: now,
				}
				tc.mutate(&d)
				if tc.name != "wrong_scope_hash" && taskapp.OwnerCancelIntentDecision(d) {
					t.Fatalf("%s: OwnerCancelIntentDecision unexpectedly returned true", tc.name)
				}
				if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(cur, nil, []db.TodoDecisionRow{d}, nil, sources, d.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
					t.Fatalf("%s: VerifyDirectOwnerCancelRecovery = %v, want state conflict", tc.name, err)
				}
				if tc.expectPref {
					if !taskapp.HasOwnerCancelIntentPrefix(d) {
						t.Fatalf("%s: HasOwnerCancelIntentPrefix = false, want true", tc.name)
					}
					if err := taskapp.VerifyOwnerCancelIntentScope(d, cur.ID, sources); !errors.Is(err, db.ErrTodoStateConflict) {
						t.Fatalf("%s: VerifyOwnerCancelIntentScope = %v, want state conflict", tc.name, err)
					}
					if tc.name != "wrong_scope_hash" {
						if _, ok := taskapp.FindOwnerCancellationDecision([]db.TodoDecisionRow{d}, cur.ID, d.ID, "todo:decision@", time.RFC3339Nano, cur.CreatedAt, cur.ReopenedAt, alwaysTrue, alwaysTrue); ok {
							t.Fatalf("%s: FindOwnerCancellationDecision fell back to verifiedAsk/verifiedChat", tc.name)
						}
						if taskapp.OwnerAbandonedDecisionActive(d, []db.TodoDecisionRow{d}, base.Add(2*time.Second), nil) {
							t.Fatalf("%s: OwnerAbandonedDecisionActive accepted malformed/legacy intent", tc.name)
						}
						if taskapp.DeletedOwnerAbandonmentValid(d, d.ID, base.Add(2*time.Second)) {
							t.Fatalf("%s: DeletedOwnerAbandonmentValid accepted malformed/legacy intent", tc.name)
						}
					}
				}
			})
		}
	})

	t.Run("plan_fail_closed_states_reopen_and_late_retry_protection", func(t *testing.T) {
		cur, sources, base := testCardlessCancelFixture(t)
		now := base.Add(10 * time.Second)
		scopeHash, err := taskapp.OwnerCancelIntentScopeHash(cur.ID, sources)
		if err != nil {
			t.Fatal(err)
		}

		// Non-follow-up rejected.
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, nil, nil, "dec_1", "", "", "", "", "", now); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("no sources: got %v, want state conflict", err)
		}
		// Open concern rejected with ErrConcernUnreported.
		concern := cur
		concern.Kind = db.KindConcern
		if _, _, err := taskapp.PlanOwnerCancelIntent(concern, nil, sources, "dec_1", "", "", "", "", "", now); !errors.Is(err, db.ErrConcernUnreported) {
			t.Fatalf("open concern: got %v, want ErrConcernUnreported", err)
		}
		// Already completed todo rejected.
		doneAt := now
		completed := cur
		completed.DoneAt, completed.DoneBy = &doneAt, db.DoneByReview
		if _, _, err := taskapp.PlanOwnerCancelIntent(completed, nil, sources, "dec_1", "", "", "", "", "", now); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("completed todo: got %v, want state conflict", err)
		}
		// Late retry after another device replaced dec_A with dec_B must fail closed.
		devA, insA, err := taskapp.PlanOwnerCancelIntent(cur, nil, sources, "dec_A", "", "", "Reason A", "", "key-A", now)
		if err != nil || !insA {
			t.Fatalf("devA = (%+v, %v, %v)", devA, insA, err)
		}
		devB, insB, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{devA}, sources, "dec_B", "", "", "Reason B", devA.ID, "key-B", now.Add(time.Second))
		if err != nil || !insB || devB.SupersedesID != devA.ID {
			t.Fatalf("devB = (%+v, %v, %v)", devB, insB, err)
		}
		devASup := devA
		devASup.SupersededBy = devB.ID
		history := []db.TodoDecisionRow{devASup, devB}
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, history, sources, "dec_A_retry", "", "", "Reason A", "", "key-A", now.Add(2*time.Second)); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("late retry with key-A overwrote dec_B: %v", err)
		}
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, history, sources, "dec_A_retry2", "", "", "Reason A", "", "", now.Add(2*time.Second)); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("late retry without key overwrote dec_B: %v", err)
		}
		// Late retry of key-A after dec_A was revoked by a manual decision cannot resurrect cancel intent.
		revoker := db.TodoDecisionRow{
			ID: "dec_manual_revoke", TodoID: cur.ID, Question: "Keep?", Choice: "Keep",
			Source: db.DecisionManual, SupersedesID: devA.ID, CreatedAt: now.Add(time.Second),
		}
		revokedA := devA
		revokedA.SupersededBy = revoker.ID
		if _, _, err := taskapp.PlanOwnerCancelIntent(cur, []db.TodoDecisionRow{revokedA, revoker}, sources, "dec_resurrect", "", "", "Reason A", "", "key-A", now.Add(2*time.Second)); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("revoked key-A resurrected cancel intent: %v", err)
		}

		// Already cancelled todo with recorded abandonment refuses conflicting mint and allows exact idempotent reuse.
		cancelled := cur
		cancelled.DoneAt, cancelled.DoneBy = &doneAt, db.DoneByCancelled
		existingIntent := db.TodoDecisionRow{
			ID: "dec_recorded", TodoID: cur.ID,
			Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
			Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentSourceMessage("dec_recorded", scopeHash, ""),
			CreatedAt: base.Add(5 * time.Second),
		}
		invWithRecorded, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":                         "finding_1",
				"summary":                    "Missing retry audit",
				"next":                       "Inspect webhook retries",
				"source":                     "audit#1",
				"reported_at":                base.Add(2 * time.Second),
				"disposition":                map[string]any{"id": "finding_1", "follow_up_todo_id": cur.ID},
				"owner_abandoned_follow_ups": map[string]any{cur.ID: existingIntent},
			}},
		})
		recSources := []db.TodoSupervisionRow{{TodoID: "todo_parent", InvestigationFindings: invWithRecorded}}
		if reused, ins, err := taskapp.PlanOwnerCancelIntent(cancelled, []db.TodoDecisionRow{existingIntent}, recSources, "dec_new", "", "", "", "", "", now); err != nil || ins || reused.ID != existingIntent.ID {
			t.Fatalf("idempotent cancelled reuse = (%+v, %v, %v)", reused, ins, err)
		}
		if _, _, err := taskapp.PlanOwnerCancelIntent(cancelled, []db.TodoDecisionRow{existingIntent}, recSources, "dec_new", "", "", "Different reason", "", "", now); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("conflicting cancelled intent = %v, want state conflict", err)
		}

		// After reopen, pre-reopen intent is invalid and a fresh intent is minted without superseding history.
		reopenedAt := now.Add(5 * time.Second)
		reopened := cur
		reopened.ReopenedAt = &reopenedAt
		if _, _, err := taskapp.VerifyDirectOwnerCancelRecovery(reopened, nil, []db.TodoDecisionRow{existingIntent}, nil, sources, existingIntent.ID, "todo:decision@", time.RFC3339Nano); !errors.Is(err, db.ErrTodoStateConflict) {
			t.Fatalf("pre-reopen intent verified: %v", err)
		}
		fresh, ins, err := taskapp.PlanOwnerCancelIntent(reopened, []db.TodoDecisionRow{existingIntent}, sources, "dec_fresh", "", "", "", "", "", reopenedAt.Add(time.Second))
		if err != nil || !ins || fresh.ID != "dec_fresh" || fresh.SupersedesID != "" || fresh.CreatedAt.Before(reopenedAt) {
			t.Fatalf("post-reopen mint = (%+v, %v, %v)", fresh, ins, err)
		}
	})
}
