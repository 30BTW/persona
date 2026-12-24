package integration_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func closeoutReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func toolResultText(res proto.ToolResult) string {
	parts := make([]string, 0, len(res.Content))
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (f *dispositionFixture) setPolicy(policy string) {
	f.t.Helper()
	if err := f.store.PutSetting(f.t.Context(), "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"tasks_kernel":         true,
		"orchestration_policy": policy,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dispositionFixture) seedParentWithReport(todoID, sessionID, notes string, doneWhen []string, report string) {
	f.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	f.seedTodo(db.TodoRow{
		ID:        todoID,
		Title:     "Parent delivery task",
		Notes:     notes,
		Origin:    "conv1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}, &db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: "conv1",
		State:      "pending_review",
		DoneWhen:   doneWhen,
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now,
	})
	if _, err := f.store.LinkTodoAgentWithSource(
		f.t.Context(), todoID, "box", sessionID, "Parent worker", "/code/app", "codex", "", "", "", now.Add(-time.Minute),
	); err != nil {
		f.t.Fatal(err)
	}
	f.hub.setSessions("box", proto.Session{
		SessionID: sessionID,
		MachineID: "box",
		Status:    proto.StatusDone,
		Cwd:       "/code/app",
	})
	f.hub.setConvItems(sessionID,
		proto.Item{Role: "user", Kind: proto.KindText, Text: notes, TS: now.Add(-30 * time.Second)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: report, TS: now},
	)
}

func (f *dispositionFixture) savedReviews(todoID string) []struct {
	Verdict        string `json:"verdict"`
	Note           string `json:"note"`
	Reason         string `json:"reason"`
	DeferredScope  string `json:"deferred_scope"`
	FollowUpTodoID string `json:"follow_up_todo_id"`
	Checks         []struct {
		Criterion string `json:"criterion"`
		Met       bool   `json:"met"`
		Evidence  string `json:"evidence"`
	} `json:"checks"`
} {
	f.t.Helper()
	f.store.mu.Lock()
	sup, ok := f.store.sups[todoID]
	f.store.mu.Unlock()
	if !ok {
		f.t.Fatalf("missing supervision for %s", todoID)
	}
	var reviews []struct {
		Verdict        string `json:"verdict"`
		Note           string `json:"note"`
		Reason         string `json:"reason"`
		DeferredScope  string `json:"deferred_scope"`
		FollowUpTodoID string `json:"follow_up_todo_id"`
		Checks         []struct {
			Criterion string `json:"criterion"`
			Met       bool   `json:"met"`
			Evidence  string `json:"evidence"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(sup.Reviews, &reviews); err != nil {
		f.t.Fatalf("unmarshal reviews: %v", err)
	}
	return reviews
}

func TestAcceptanceGapFollowUpConvergence(t *testing.T) {
	policies := []string{"guided", "autonomous"}

	t.Run("follow_up_title_scope_covers_gap_in_notes_across_missing_and_waiting", func(t *testing.T) {
		for _, policy := range policies {
			for _, linkKind := range []string{"part_of", "after"} {
				for _, closeoutCase := range []struct {
					name  string
					field string
					value string
				}{
					{"missing_cluster_validation", "Missing", "Production validation on a real release cluster"},
					{"waiting_telemetry_pipeline", "Waiting", "Staging telemetry alert pipeline verification"},
				} {
					t.Run(policy+"/"+linkKind+"/"+closeoutCase.name, func(t *testing.T) {
						fx := newDispositionFixture(t)
						fx.setPolicy(policy)
						const c1 = "Ship code fix"
						fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and complete post-merge validation", []string{c1}, closeoutReport(closeoutCase.field, closeoutCase.value))
						followRow := db.TodoRow{
							ID:     "todo_follow",
							Title:  "Post-merge release follow-up",
							Notes:  "Complete production validation on a real release cluster.\nVerify staging telemetry alert pipeline.",
							Origin: "conv1",
						}
						if linkKind == "part_of" {
							followRow.PartOf = "todo_parent"
						} else {
							followRow.After = []string{"todo_parent"}
						}
						fx.seedTodo(followRow, nil)

						res := fx.tool("conv1", "task_review", map[string]any{
							"todo_id":           "todo_parent",
							"verdict":           "accepted",
							"note":              "Code fix verified; remaining post-merge items split to linked follow-up.",
							"deferred_scope":    closeoutCase.value,
							"follow_up_todo_id": "todo_follow",
							"checks": []map[string]any{{
								"criterion": c1,
								"met":       true,
								"evidence":  "Unit tests passed and PR merged.",
							}},
						})
						if res.IsError {
							t.Fatalf("expected acceptance when deferred_scope and follow-up both cover the gap, got error: %s", toolResultText(res))
						}
						row, err := fx.store.GetTodo(t.Context(), "todo_parent")
						if err != nil || row == nil || row.DoneAt == nil {
							t.Fatalf("parent task was not closed: row=%+v err=%v", row, err)
						}
					})
				}
			}
		}
	})

	t.Run("criterion_scope_covers_source_switch_between_check_and_reworded_closeout", func(t *testing.T) {
		longEvidence := strings.Repeat("Local unit tests and staging smoke observations are recorded in detail. ", 6) + "production canary validation pending"
		if len(longEvidence) <= 300 {
			t.Fatal("test evidence must exceed 300 runes")
		}
		for _, policy := range policies {
			for _, tc := range []struct {
				name     string
				met      bool
				evidence string
				field    string
				gapLine  string
			}{
				{
					name:     "unmet_check_plus_closeout_missing",
					met:      false,
					evidence: "Deferred until release window",
					field:    "Missing",
					gapLine:  "Production canary validation was not yet run on live cluster",
				},
				{
					name:     "long_evidence_check_plus_closeout_waiting",
					met:      true,
					evidence: longEvidence,
					field:    "Waiting",
					gapLine:  "Production canary validation pending live release window",
				},
			} {
				t.Run(policy+"/"+tc.name, func(t *testing.T) {
					fx := newDispositionFixture(t)
					fx.setPolicy(policy)
					const c1 = "Ship code fix"
					const c2 = "Run production canary validation"
					fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and run production canary validation", []string{c1, c2}, closeoutReport(tc.field, tc.gapLine))
					fx.seedTodo(db.TodoRow{
						ID:     "todo_follow",
						Title:  "Run production canary validation",
						Notes:  tc.gapLine,
						PartOf: "todo_parent",
						Origin: "conv1",
					}, nil)

					res := fx.tool("conv1", "task_review", map[string]any{
						"todo_id":           "todo_parent",
						"verdict":           "accepted",
						"note":              "Code fix verified; canary validation split to linked follow-up.",
						"deferred_scope":    c2 + " " + tc.gapLine,
						"follow_up_todo_id": "todo_follow",
						"checks": []map[string]any{
							{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
							{"criterion": c2, "met": tc.met, "evidence": tc.evidence},
						},
					})
					if res.IsError {
						t.Fatalf("expected acceptance when criterion covers check and reworded closeout, got error: %s", toolResultText(res))
					}
					reviews := fx.savedReviews("todo_parent")
					if len(reviews) == 0 || len(reviews[0].Checks) != 2 {
						t.Fatalf("expected saved review with 2 checks, got %+v", reviews)
					}
					if reviews[0].Checks[1].Met != tc.met || reviews[0].Checks[1].Evidence != tc.evidence {
						t.Fatalf("review audit did not preserve original check state: %+v", reviews[0].Checks[1])
					}
				})
			}
		}
	})

	t.Run("cross_language_covered_check_bridges_matching_closeout_only", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy+"/matching_closeout_accepted", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "代码合入主干"
				const c2 = "完成线上灰度验收"
				fx.seedParentWithReport("todo_parent", "sess_parent", "完成代码合入和线上灰度验收", []string{c1, c2}, closeoutReport("Missing", "Production canary validation on live release"))
				fx.seedTodo(db.TodoRow{
					ID:    "todo_follow",
					Title: c2 + "跟进",
					// The carrier itself carries the English closeout wording: unverified check evidence can no
					// longer bridge a cross-language Closeout gap, so the follow-up text must bind it directly.
					Notes:  "负责" + c2 + "的收尾与证据归档。Production canary validation on live release.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "主干代码已合入，线上灰度验收拆分至跟进任务。",
					"deferred_scope":    c2 + " Production canary validation on live release",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": "Production canary validation is pending live release"},
					},
				})
				if res.IsError {
					t.Fatalf("expected scope and carrier to bind the cross-language closeout, got error: %s", toolResultText(res))
				}
			})

			t.Run(policy+"/unrelated_closeout_refused_without_disposition", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "代码合入主干"
				const c2 = "完成线上灰度验收"
				fx.seedParentWithReport("todo_parent", "sess_parent", "完成代码合入和线上灰度验收", []string{c1, c2}, closeoutReport("Waiting", "Database migration rollback drill"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "跟进剩余验收项",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "主干代码已合入，线上灰度验收拆分至跟进任务。",
					"deferred_scope":    c2,
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": "Production canary validation is pending live release"},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("unrelated closeout gap without disposition must be refused, got result=%+v", res)
				}
				row, err := fx.store.GetTodo(t.Context(), "todo_parent")
				if err != nil || row == nil || row.DoneAt != nil {
					t.Fatalf("refused acceptance mutated parent task: row=%+v err=%v", row, err)
				}
			})

			t.Run(policy+"/unrelated_closeout_explicit_no_follow_up_accepted", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "代码合入主干"
				const c2 = "完成线上灰度验收"
				fx.seedParentWithReport("todo_parent", "sess_parent", "完成代码合入和线上灰度验收", []string{c1, c2}, closeoutReport("Waiting", "Database migration rollback drill"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "跟进剩余验收项",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "主干代码已合入，线上灰度验收拆分至跟进任务。\nNo follow-up: Database migration rollback drill. Reason: This scenario is outside the release scope.",
					"deferred_scope":    c2,
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": "Production canary validation is pending live release"},
					},
				})
				if res.IsError {
					t.Fatalf("explicit No follow-up rationale must settle the unrelated closeout gap, got error: %s", toolResultText(res))
				}
				row, err := fx.store.GetTodo(t.Context(), "todo_parent")
				if err != nil || row == nil || row.DoneAt == nil {
					t.Fatalf("parent task was not closed: row=%+v err=%v", row, err)
				}
			})
		}
	})

	t.Run("multi_clause_deferred_scope_covers_multiple_gaps", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy, func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				report := "Done locally.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: Production canary validation was not run on live release cluster\n- Waiting: Telemetry alert pipeline verification pending real traffic\n\n---" // i18n-ignore: real report headings
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and verify rollout", []string{c1}, report)
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge rollout verification",
					Notes:  "Production canary validation was not run on live release cluster.\nTelemetry alert pipeline verification pending real traffic.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Code fix verified; remaining checks moved to follow-up.",
					"deferred_scope":    "Production canary validation was not run on live release cluster; Telemetry alert pipeline verification pending real traffic",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Tests passed."},
					},
				})
				if res.IsError {
					t.Fatalf("expected multi-clause deferred_scope to cover both gaps, got error: %s", toolResultText(res))
				}
			})
		}
	})

	t.Run("no_follow_up_by_criterion_for_long_evidence_and_rejects_invalid", func(t *testing.T) {
		longEvidence := strings.Repeat("Detailed investigation notes and test logs are captured in the transcript. ", 6) + "production sign-off pending"
		if len(longEvidence) <= 300 {
			t.Fatal("test evidence must exceed 300 runes")
		}
		for _, policy := range policies {
			t.Run(policy+"/valid_criterion_decline", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: Production validation. Reason: owner retired this verification check.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if res.IsError {
					t.Fatalf("expected No follow-up naming criterion to settle unmet check with >300-rune evidence, got error: %s", toolResultText(res))
				}
				reviews := fx.savedReviews("todo_parent")
				if len(reviews) == 0 || reviews[0].Checks[1].Evidence != longEvidence {
					t.Fatalf("review audit lost original evidence: %+v", reviews)
				}
			})

			t.Run(policy+"/wrong_criterion_decline_refused", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: PR merged to main. Reason: retired.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("wrong criterion decline must be refused, got result=%+v", res)
				}
			})

			t.Run(policy+"/missing_rationale_decline_refused", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: Production validation.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("rationale-free criterion decline must be refused, got result=%+v", res)
				}
			})
		}
	})

	t.Run("follow_up_done_when_covers_gap_when_title_named_with_follow_up_mode", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy, func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and verify cluster", []string{c1}, closeoutReport("Missing", "Production validation on real release cluster"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge follow-up",
					PartOf: "todo_parent",
					Origin: "conv1",
					PlanID: "plan_follow",
				}, &db.TodoSupervisionRow{
					TodoID:     "todo_follow",
					Supervisor: "conv1",
					State:      "working",
					DoneWhen:   []string{"Complete production validation on real release cluster"},
				})

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Code fix verified; cluster validation handed to active follow-up.",
					"deferred_scope":    "Complete production validation on real release cluster",
					"follow_up_todo_id": "todo_follow",
					"follow_up_mode":    taskapp.FollowUpModeFixNow,
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
					},
				})
				if res.IsError {
					t.Fatalf("expected follow-up done_when and scope to cover the gap, got error: %s", toolResultText(res))
				}
			})
		}
	})

	t.Run("fail_closed_for_sibling_note_scope_and_unrelated_follow_up", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy+"/sibling_note_scope_cannot_cover_other_gap", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				const c2 = "Production validation on real release cluster"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1, c2}, closeoutReport("Missing", "Production validation on real release cluster"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge release follow-up",
					Notes:  "Complete production validation on real release cluster.\nDocumentation polish for README examples.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				// Scope names only the unrelated README bullet in Notes, NOT the follow-up title and NOT the production validation gap.
				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Trying to defer with unrelated note bullet.",
					"deferred_scope":    "Documentation polish for README examples",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
						{"criterion": c2, "met": false, "evidence": "Not run on the release cluster."},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("sibling note scope must fail closed for unrelated gap, got result=%+v", res)
				}
			})

			t.Run(policy+"/follow_up_title_scope_still_refuses_uncovered_gap", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				const c2 = "Database migration rollback drill"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1, c2}, closeoutReport("Missing", "Database migration rollback drill"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge release follow-up",
					Notes:  "Complete production validation on real release cluster.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Trying to cover unrelated gap via follow-up title.",
					"deferred_scope":    "Post-merge release follow-up",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
						{"criterion": c2, "met": false, "evidence": "Not run."},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("follow-up title scope must fail closed when neither title nor notes cover the gap, got result=%+v", res)
				}
			})

			t.Run(policy+"/unlinked_closed_and_missing_scope_still_refused", func(t *testing.T) {
				const c1 = "Ship code fix"
				for _, bad := range []string{"unlinked", "closed", "missing_scope"} {
					t.Run(bad, func(t *testing.T) {
						fx := newDispositionFixture(t)
						fx.setPolicy(policy)
						fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1}, closeoutReport("Missing", "Production validation on real release cluster"))
						now := time.Now().UTC().Truncate(time.Second)
						follow := db.TodoRow{
							ID:     "todo_follow",
							Title:  "Post-merge release follow-up",
							Notes:  "Complete production validation on real release cluster.",
							Origin: "conv1",
						}
						if bad != "unlinked" {
							follow.PartOf = "todo_parent"
						}
						if bad == "closed" {
							follow.DoneAt = &now
							follow.DoneBy = db.DoneByReview
							follow.DoneReason = "Closed early"
						}
						fx.seedTodo(follow, nil)

						args := map[string]any{
							"todo_id":           "todo_parent",
							"verdict":           "accepted",
							"note":              "Trying invalid follow-up disposition.",
							"follow_up_todo_id": "todo_follow",
							"checks": []map[string]any{
								{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
							},
						}
						if bad != "missing_scope" {
							args["deferred_scope"] = "Post-merge release follow-up"
						}
						res := fx.tool("conv1", "task_review", args)
						if !res.IsError {
							t.Fatalf("%s follow-up must fail closed, got result=%+v", bad, res)
						}
						row, err := fx.store.GetTodo(t.Context(), "todo_parent")
						if err != nil || row == nil || row.DoneAt != nil {
							t.Fatalf("refused %s acceptance mutated parent task: %+v, %v", bad, row, err)
						}
					})
				}
			})
		}
	})
}

func TestAcceptanceGapCloseoutRejectsUnrelatedCarrierTasks(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	const gap = "Production validation on real release cluster"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, closeoutReport("Missing", gap))
	fx.seedTodo(db.TodoRow{
		ID: "todo_docs_follow", Title: "Update README documentation", Notes: "Documentation polish",
		PartOf: "todo_parent", Origin: "conv1",
	}, nil)
	checks := []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}}
	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted", "note": "split to follow-up",
		"deferred_scope": gap, "follow_up_todo_id": "todo_docs_follow", "checks": checks,
	})
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
		t.Fatalf("scope-only unrelated follow-up settled Closeout gap: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
		t.Fatalf("refused follow-up acceptance mutated parent: %+v err=%v", row, err)
	}

	if err := fx.store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "conv1", "tasks_kernel": true,
		"orchestration_policy": "autonomous", "covered_by_task": true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	fx.seedTodo(db.TodoRow{ID: "todo_docs_cover", Title: "Update README documentation", Notes: "Documentation polish", Origin: "conv1"}, nil)
	if _, err := fx.store.LinkTodoAgentWithSource(t.Context(), "todo_docs_cover", "box", "docs-cover-sess", "Docs", "/code/app", "codex", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	res = fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted", "note": "carried by docs task",
		"covered_by_todo_id": "todo_docs_cover", "checks": checks,
	})
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
		t.Fatalf("unrelated covered-by carrier settled Closeout gap: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
		t.Fatalf("refused covered-by acceptance mutated parent: %+v err=%v", row, err)
	}

	res = fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted",
		"note": "No follow-up: " + gap + ". Reason: Retired by owner decision.", "checks": checks,
	})
	if res.IsError {
		t.Fatalf("explicit rationale disposition refused: %s", toolResultText(res))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt == nil {
		t.Fatalf("disposed Closeout gap did not close parent: %+v err=%v", row, err)
	}
}

func TestAcceptanceGapsReadAllDuplicateCloseoutLines(t *testing.T) {
	for _, field := range []string{"Missing", "Waiting"} {
		t.Run(field, func(t *testing.T) {
			fx := newDispositionFixture(t)
			fx.setPolicy("autonomous")
			const c1 = "Ship code fix"
			report := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " +
				field + ": Production validation\n- " + field + ": Platform approval\n\n---" // i18n-ignore: real report headings
			fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, report)
			checks := []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}}

			res := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": "todo_parent", "verdict": "accepted", "checks": checks,
				"note": "No follow-up: Production validation. Reason: Retired.",
			})
			if !res.IsError || !strings.Contains(toolResultText(res), "Platform approval") {
				t.Fatalf("second %s line was not enforced: %+v", field, res)
			}
			if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row.DoneAt != nil {
				t.Fatalf("refused duplicate closeout gap closed task: row=%+v err=%v", row, err)
			}

			res = fx.tool("conv1", "task_review", map[string]any{
				"todo_id": "todo_parent", "verdict": "accepted", "checks": checks,
				"note": "No follow-up: Production validation. Reason: Retired.\nNo follow-up: Platform approval. Reason: Not required.",
			})
			if res.IsError {
				t.Fatalf("disposing both %s lines was refused: %s", field, toolResultText(res))
			}
			if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row.DoneAt == nil {
				t.Fatalf("disposed duplicate closeout gap did not close task: row=%+v err=%v", row, err)
			}
		})
	}
}

func TestAcceptanceGapClippedCloseoutRefetchFailureIsRetryable(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	const fullID = "clipped-final"
	full := closeoutReport("Missing", "Production validation")
	preview := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Miss"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, preview)
	now := time.Now().UTC().Truncate(time.Second)
	fx.hub.setConvItems("sess_parent",
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Ship code fix", TS: now.Add(-time.Minute)},
		proto.Item{ID: fullID, Role: "assistant", Kind: proto.KindText, Text: preview, FullSize: len(full), TS: now},
	)
	checks := []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}}

	fx.hub.itemsMu.Lock()
	fx.hub.itemErr = errors.New("session.item timeout")
	fx.hub.itemsMu.Unlock()
	res := fx.tool("conv1", "task_review", map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "checks": checks, "note": "Done"})
	if !res.IsError || !strings.Contains(toolResultText(res), "could not be read in full") {
		t.Fatalf("clipped closeout refetch failure was not refused retryably: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row.DoneAt != nil {
		t.Fatalf("unverifiable clipped report closed task: row=%+v err=%v", row, err)
	}

	fx.hub.itemsMu.Lock()
	fx.hub.itemErr = nil
	fx.hub.fullItems = map[string]proto.Item{fullID: {ID: fullID, Role: "assistant", Kind: proto.KindText, Text: full}}
	fx.hub.itemsMu.Unlock()
	res = fx.tool("conv1", "task_review", map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "checks": checks, "note": "Done"})
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") || !strings.Contains(toolResultText(res), "Production validation") {
		t.Fatalf("retry after refetch failure did not enforce the full clipped report: %+v", res)
	}
}

func TestAcceptanceGapClippedCloseoutWithoutItemIDIsRetryable(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	preview := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Miss"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, preview)
	now := time.Now().UTC().Truncate(time.Second)
	// FullSize marks the preview clipped, but the item carries no id so the full report cannot be re-fetched.
	fx.hub.setConvItems("sess_parent",
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Ship code fix", TS: now.Add(-time.Minute)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: preview, FullSize: 4000, TS: now},
	)
	checks := []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}}
	res := fx.tool("conv1", "task_review", map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "checks": checks, "note": "Done"})
	if !res.IsError || !strings.Contains(toolResultText(res), "could not be read in full") {
		t.Fatalf("clipped preview without item id must fail closed retryably, got %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row.DoneAt != nil {
		t.Fatalf("unverifiable clipped report closed task: row=%+v err=%v", row, err)
	}
}

func TestLeaderReviewChecksWorkerStructuredCloseout(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return fx.store },
		Logf:    func(string, ...any) {},
	})
	now := time.Now().UTC().Truncate(time.Second)
	fx.hub.setSessions("box",
		proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
		proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"},
	)
	fx.seedTodo(db.TodoRow{ID: "todo_leader", Title: "Coordinate rollout", Origin: "conv1", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
		&db.TodoSupervisionRow{TodoID: "todo_leader", Supervisor: "conv1", SupervisorSource: "manual", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Hour)})
	fx.seedTodo(db.TodoRow{ID: "todo_worker", Title: "Ship code fix", Notes: "Ship code fix", Origin: "box/lead_sess", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
		&db.TodoSupervisionRow{TodoID: "todo_worker", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"Ship code fix"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-30 * time.Minute)})
	fx.store.mu.Lock()
	fx.store.agents = append(fx.store.agents,
		db.TodoAgentRow{TodoID: "todo_leader", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
		db.TodoAgentRow{TodoID: "todo_worker", MachineID: "box", SessionID: "worker_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
	)
	fx.store.mu.Unlock()
	fx.hub.setConvItems("worker_sess",
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Ship code fix", TS: now.Add(-time.Minute)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: closeoutReport("Missing", "Production validation"), TS: now},
	)
	checks := json.RawMessage(`[{"criterion":"Ship code fix","met":true,"evidence":"Tests pass"}]`)
	res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
		`{"todo_id":"todo_worker","verdict":"accepted","note":"Done","checks":`+string(checks)+`}`))
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
		t.Fatalf("leader bare accepted bypassed worker Closeout gap: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_worker"); err != nil || row.DoneAt != nil {
		t.Fatalf("refused leader acceptance closed worker: row=%+v err=%v", row, err)
	}
	leaderReason := "No follow-up: Production validation. Reason: Retired."
	res = callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
		`{"todo_id":"todo_worker","verdict":"accepted","note":"Done","reason":`+mustJSON(t, leaderReason)+`,"checks":`+string(checks)+`}`))
	if res.IsError {
		t.Fatalf("leader acceptance with explicit closeout disposition refused: %s", toolResultText(res))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_worker"); err != nil || row.DoneAt == nil {
		t.Fatalf("disposed leader acceptance did not close worker: row=%+v err=%v", row, err)
	}
	if reviews := fx.savedReviews("todo_worker"); len(reviews) == 0 || reviews[len(reviews)-1].Reason != leaderReason {
		t.Fatalf("leader acceptance audit lost closeout reason: %+v", reviews)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAcceptanceGapInitialCloseoutReadFailureIsRetryable(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, closeoutReport("Missing", "Production validation"))
	checks := []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}}

	fx.hub.itemsMu.Lock()
	fx.hub.itemsErr = errors.New("session.items timeout")
	fx.hub.itemsMu.Unlock()
	res := fx.tool("conv1", "task_review", map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "checks": checks, "note": "Done"})
	if !res.IsError || !strings.Contains(toolResultText(res), "could not be read in full") || !strings.Contains(toolResultText(res), "retry task_review") {
		t.Fatalf("initial closeout read failure was not refused retryably: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
		t.Fatalf("unverifiable initial read closed task: row=%+v err=%v", row, err)
	}

	fx.hub.itemsMu.Lock()
	fx.hub.itemsErr = nil
	fx.hub.itemsMu.Unlock()
	res = fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted", "checks": checks,
		"note": "No follow-up: Production validation. Reason: Retired by owner decision.",
	})
	if res.IsError {
		t.Fatalf("retry after initial read failure was refused: %s", toolResultText(res))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt == nil {
		t.Fatalf("retried acceptance did not close task: row=%+v err=%v", row, err)
	}
}

func TestAcceptanceGapWriteBoundaryRevalidatesRefreshedFollowUp(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and verify cluster", []string{c1}, closeoutReport("Missing", "Production validation on real release cluster"))
	fx.seedTodo(db.TodoRow{
		ID: "todo_follow", Title: "Post-merge follow-up", PartOf: "todo_parent", Origin: "conv1", PlanID: "plan_follow",
	}, &db.TodoSupervisionRow{
		TodoID: "todo_follow", Supervisor: "conv1", State: "working",
		DoneWhen: []string{"Complete production validation on real release cluster"},
	})
	var scopeErr error
	fx.hub.itemsMu.Lock()
	fx.hub.beforeItems = func() {
		res := fx.tool("conv1", "task_scope", map[string]any{
			"todo_id": "todo_follow", "change": "Narrow the follow-up to documentation polish",
			"why": "Owner narrowed the follow-up scope", "done_when": []string{"Update README documentation"},
		})
		if res.IsError {
			scopeErr = errors.New(toolResultText(res))
		}
	}
	fx.hub.itemsMu.Unlock()
	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted",
		"note":              "Code fix verified; cluster validation handed to active follow-up.",
		"deferred_scope":    "Post-merge follow-up",
		"follow_up_todo_id": "todo_follow", "follow_up_mode": taskapp.FollowUpModeFixNow,
		"checks": []map[string]any{{"criterion": c1, "met": true, "evidence": "Unit tests passed."}},
	})
	if scopeErr != nil {
		t.Fatalf("follow-up scope refresh failed: %v", scopeErr)
	}
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
		t.Fatalf("write boundary accepted after follow-up dropped gap coverage: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
		t.Fatalf("refused write-boundary recheck closed parent task: row=%+v err=%v", row, err)
	}
}

func TestAcceptanceGapReasonOnlyDispositionPersistedInReviewAudit(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, closeoutReport("Missing", "Production validation"))
	reason := "No follow-up: Production validation. Reason: Retired by owner decision."
	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted", "reason": reason,
		"checks": []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}},
	})
	if res.IsError {
		t.Fatalf("reason-only closeout disposition refused: %s", toolResultText(res))
	}
	reviews := fx.savedReviews("todo_parent")
	if len(reviews) == 0 || reviews[len(reviews)-1].Reason != reason {
		t.Fatalf("regular acceptance audit lost the closeout reason: %+v", reviews)
	}
}

func TestAcceptanceGapLongSharedPrefixCloseoutGapsRemainDistinct(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	const c1 = "Ship code fix"
	prefix := strings.Repeat("a", 300)
	first, second := prefix+"alpha tail", prefix+"beta tail"
	report := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: " + first + "\n- Missing: " + second + "\n\n---" // i18n-ignore: real report headings
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix", []string{c1}, report)
	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted",
		"note":   "No follow-up: " + first + ". Reason: Retired.",
		"checks": []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}},
	})
	if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
		t.Fatalf("disposing only one long same-prefix gap settled its sibling: %+v", res)
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
		t.Fatalf("refused same-prefix gap closed task: row=%+v err=%v", row, err)
	}
	res = fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted",
		"note":   "No follow-up: " + first + ". Reason: Retired.\nNo follow-up: " + second + ". Reason: Not required.",
		"checks": []map[string]any{{"criterion": c1, "met": true, "evidence": "Tests pass"}},
	})
	if res.IsError {
		t.Fatalf("disposing both long same-prefix gaps refused: %s", toolResultText(res))
	}
}

// TestAcceptanceCloseoutBridgeRequiresMatchingCarrier runs the full failure chain through the
// real task_review tool: a structured Closeout Missing gap, an unmet check sharing its wording, a
// scope that matches but an unrelated carrier follow-up with a swapped word, and finally a
// genuine carrier that carries the work. Every shortcut must fail closed.
func TestAcceptanceCloseoutBridgeRequiresMatchingCarrier(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")

	const c1 = "Ship code fix"
	const gap = "Run production smoke tests"
	fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and run production smoke tests",
		[]string{c1, gap}, closeoutReport("Missing", gap+"."))

	checks := []map[string]any{
		{"criterion": c1, "met": true, "evidence": "PR merged."},
		{"criterion": gap, "met": false, "evidence": "Not run yet"},
	}

	// Both carriers are seeded before any tool call so the service's loaded snapshot sees them.
	fx.seedTodo(db.TodoRow{ID: "todo_wrong_follow", Title: "Run staging smoke tests", Notes: "Execute the staging suite.", PartOf: "todo_parent"}, nil)
	fx.seedTodo(db.TodoRow{ID: "todo_real_follow", Title: "Production smoke verification",
		Notes: "Run production smoke tests against the release cluster.", PartOf: "todo_parent"}, nil)

	attempts := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "bare accepted",
			args: map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "note": "done", "checks": checks},
			want: "outstanding acceptance gap",
		},
		{
			name: "matching scope with swapped-word follow-up",
			args: map[string]any{
				"todo_id": "todo_parent", "verdict": "accepted", "note": "split",
				"deferred_scope": gap, "follow_up_todo_id": "todo_wrong_follow", "checks": checks,
			},
			want: "outstanding acceptance gap",
		},
	}
	for _, tc := range attempts {
		t.Run(tc.name, func(t *testing.T) {
			res := fx.tool("conv1", "task_review", tc.args)
			if !res.IsError || !strings.Contains(toolResultText(res), tc.want) {
				t.Fatalf("%s: expected refusal containing %q, got %+v", tc.name, tc.want, res)
			}
			if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt != nil {
				t.Fatalf("%s: refusal mutated parent: row=%+v err=%v", tc.name, row, err)
			}
		})
	}

	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_parent", "verdict": "accepted", "note": "production checks split to real follow-up",
		"deferred_scope": gap, "follow_up_todo_id": "todo_real_follow", "checks": checks,
	})
	if res.IsError {
		t.Fatalf("genuine production carrier must settle the gap: %s", toolResultText(res))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_parent"); err != nil || row == nil || row.DoneAt == nil {
		t.Fatalf("genuine disposition did not close parent: row=%+v err=%v", row, err)
	}
}
