package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAutoReviewTruncatedFindingsRefuseTextCoverage pins review P1 #6 end-to-end: a historical ClipMiddle marker
// means an intermediate blocking finding may be hidden, so a follow-up covering only the visible head/tail is
// refused; user_check remains a lawful owner path.
func TestAutoReviewTruncatedFindingsRefuseTextCoverage(t *testing.T) {
	now := time.Now().UTC()
	findings := "P1 head authentication token refresh race\n" + strings.Repeat("middle filler word ", 4000) + "\n…\nP2 tail rollback drill"
	raw := autoReviewSeedFindings(t, "rv_truncated", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", findings, 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	st.todos = append(st.todos, db.TodoRow{
		ID: "todo_ar_follow_trunc", Title: "Fix auth token refresh race and rollback drill", Notes: "head and tail only",
		PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now,
	})
	st.mu.Unlock()
	text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "covered by follow-up",
		"deferred_scope": "auth token refresh race rollback drill", "follow_up_todo_id": "todo_ar_follow_trunc",
		"checks": autoReviewAcceptChecks(),
	})
	if !failed || !strings.Contains(text, "truncated") {
		t.Fatalf("truncated findings must refuse text coverage, failed=%v text=%s", failed, text)
	}
	if autoReviewTodoDone(st) {
		t.Fatal("truncated text coverage closed the task")
	}
	// Owner verification is an explicit non-text disposition and still passes.
	text, failed = acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "owner checked", "user_check": true,
		"checks": autoReviewAcceptChecks(),
	})
	if failed {
		t.Fatalf("user_check must remain available for truncated findings: %s", text)
	}
}

func TestAutoReviewAcceptGateHistoricalUnavailableFailsClosed(t *testing.T) {
	now := time.Now().UTC()
	t.Run("historical readonly_unsupported unavailable refused", func(t *testing.T) {
		raw := autoReviewSeed(t, "rv_unavailable_old", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
			assistantwire.AutoReviewOutcomeUnavailable, "评审员没开起来：launcher does not support enforced read-only reviews", 0) // i18n-ignore: historical persisted error
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is failed") {
			t.Fatalf("historical unavailable failure was exempted: isErr=%v text=%s", failed, text)
		}
	})
	for _, degradation := range []string{codereview.WhyReviewDisabled, codereview.WhyReviewNotConfigured} {
		t.Run("explicit degradation exempt", func(t *testing.T) {
			raw := autoReviewSeed(t, "rv_unavailable_degraded", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
				assistantwire.AutoReviewOutcomeUnavailable, degradation, 0)
			svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
			if text, failed := acceptAutoReview(t, svc, map[string]any{
				"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
			}); failed {
				t.Fatalf("explicit disabled/unconfigured degradation was refused: %s", text)
			}
		})
	}
}

func TestAutoReviewAcceptGateOwnerDecisionMustBindCurrentReview(t *testing.T) {
	now := time.Now().UTC()
	seed := func(t *testing.T, decisions ...db.TodoDecisionRow) (*assistant.Service, *autoReviewStore) {
		t.Helper()
		raw := autoReviewSeedFindings(t, "rv_owner_bind", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
			assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0)
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
		st.mu.Lock()
		st.decisions = append(st.decisions, decisions...)
		st.mu.Unlock()
		return svc, st
	}
	card := func(id, choice string, at time.Time) db.TodoDecisionRow {
		return db.TodoDecisionRow{ID: id, TodoID: arTodoID, Question: "Accept and close?", Choice: choice,
			Source: db.DecisionCard, SourceMachine: "box", SourceSession: arMainConv, CreatedAt: at}
	}
	t.Run("decision predating the review cannot override it", func(t *testing.T) {
		svc, _ := seed(t, card("dec_before_review", "通过，结项", now.Add(-10*time.Minute)))
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_before_review",
			"note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("decision predating the review bypassed the gate: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("deployment-only decision after the review is not an acceptance override", func(t *testing.T) {
		svc, _ := seed(t, card("dec_deploy", "确认部署", now.Add(-time.Minute)))
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_deploy",
			"note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("deployment-only decision bypassed the gate: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("delivery-form reclassification after the review is not an acceptance override", func(t *testing.T) {
		svc, st := seed(t, card("dec_links", "把两个 MR 改成参考链接", now.Add(-time.Minute)))
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_links",
			"note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("delivery-form reclassification bypassed the gate: isErr=%v text=%s", failed, text)
		}
		if autoReviewTodoDone(st) {
			t.Fatal("refused delivery-form decision closed the task")
		}
	})
	t.Run("close decision after the review is accepted and persisted", func(t *testing.T) {
		svc, st := seed(t, card("dec_close", "通过，结项", now.Add(-time.Minute)))
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_close",
			"note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed {
			t.Fatalf("review-bound close decision was refused: %s", text)
		}
		wantDisposition(t, st, "owner_decision", "rv_owner_bind", "")
	})
}

func TestAutoReviewAcceptGateFollowUpMustCoverReviewFindings(t *testing.T) {
	now := time.Now().UTC()
	raw := autoReviewSeedFindings(t, "rv_follow_coverage", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	st.todos = append(st.todos, db.TodoRow{
		ID: "todo_ar_follow", Title: "Update README documentation", Notes: "Documentation polish",
		PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now,
	})
	st.mu.Unlock()
	text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "split to follow-up",
		"deferred_scope": "Documentation polish", "follow_up_todo_id": "todo_ar_follow", "checks": autoReviewAcceptChecks(),
	})
	if !failed || !strings.Contains(text, "do not cover the independent auto-review findings") {
		t.Fatalf("unrelated follow-up bypassed blocking review: isErr=%v text=%s", failed, text)
	}
	text, failed = acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "scope names finding but carrier does not",
		"deferred_scope": "Fix auth token refresh race", "follow_up_todo_id": "todo_ar_follow", "checks": autoReviewAcceptChecks(),
	})
	if !failed || !strings.Contains(text, "do not cover the independent auto-review findings") {
		t.Fatalf("scope-only follow-up bypassed blocking review: isErr=%v text=%s", failed, text)
	}
	if autoReviewTodoDone(st) {
		t.Fatal("refused unrelated follow-up closed the task")
	}
}

func TestAutoReviewAcceptGateOtherSessionDoesNotClearReworkBlock(t *testing.T) {
	now := time.Now().UTC()
	doc := map[string]any{
		"id": "rv_rework_guard", "state": "blocking", "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		"round": 0, "rework_round": 1, "machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
		"started_at": now.Add(-9 * time.Minute), "ended_at": now.Add(-5 * time.Minute),
		"outcome": assistantwire.AutoReviewOutcomeBlocking, "worker_session_id": arWorkerSess,
		"rework_dispatched_at": now.Add(-time.Minute), "rework_target_session": arWorkerSess, "rework_target_machine": "box",
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	svc, st, hub := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	for i := range st.supervision {
		if st.supervision[i].TodoID == arTodoID {
			st.supervision[i].State = "rework"
			st.supervision[i].Round = 1
		}
	}
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID: arTodoID, MachineID: "box", SessionID: "other-sess", Title: "Other linked session",
		Cwd: arWorktree, Agent: "claude", LinkedAt: now.Add(-20 * time.Minute),
	})
	st.mu.Unlock()
	hub.mu.Lock()
	hub.sessions["box"] = append(hub.sessions["box"], proto.Session{
		SessionID: "other-sess", MachineID: "box", Cwd: arWorktree, Status: proto.StatusIdle, UpdatedAt: now,
	})
	hub.mu.Unlock()

	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "other-sess"})
	if ar, ok := st.persistedAutoReview(arTodoID); !ok {
		t.Fatal("missing persisted auto-review")
	} else if _, has := ar["rework_started_at"]; has {
		t.Fatalf("unrelated linked session stamped rework_started_at: %+v", ar)
	}
	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
	waitAutoReview(t, hub, "worker session stamps rework_started_at", func() bool {
		ar, ok := st.persistedAutoReview(arTodoID)
		_, has := ar["rework_started_at"]
		return ok && has
	})
}

// TestAutoReviewReworkReplacementWorkerBUnlocksWhenOldWorkerAStartsFirst pins review P1 #4: the rework is bound to
// the concrete delivery target worker-B. An early turn from the old reviewed worker A must not unlock it, while B's
// later turn does even though worker_session_id still names A.
func TestAutoReviewReworkReplacementWorkerBUnlocksWhenOldWorkerAStartsFirst(t *testing.T) {
	now := time.Now().UTC()
	const workerA = "worker-a-old"
	const workerB = "worker-b-new"
	doc := map[string]any{
		"id": "rv_replace_worker", "state": "blocking", "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		"round": 0, "rework_round": 1, "machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
		"started_at": now.Add(-9 * time.Minute), "ended_at": now.Add(-5 * time.Minute),
		"outcome": assistantwire.AutoReviewOutcomeBlocking,
		// The review originally ran against worker A; the escalation/handoff moved delivery to B.
		"worker_session_id":    workerA,
		"rework_dispatched_at": now.Add(-time.Minute), "rework_target_session": workerB, "rework_target_machine": "box",
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	svc, st, hub := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	for i := range st.supervision {
		if st.supervision[i].TodoID == arTodoID {
			st.supervision[i].State = "rework"
			st.supervision[i].Round = 1
		}
	}
	for _, sess := range []string{workerA, workerB} {
		st.agents = append(st.agents, db.TodoAgentRow{
			TodoID: arTodoID, MachineID: "box", SessionID: sess, Title: "Worker " + sess,
			Cwd: arWorktree, Agent: "claude", LinkedAt: now.Add(-20 * time.Minute),
		})
	}
	st.mu.Unlock()
	hub.mu.Lock()
	for _, sess := range []string{workerA, workerB} {
		hub.sessions["box"] = append(hub.sessions["box"], proto.Session{
			SessionID: sess, MachineID: "box", Cwd: arWorktree, Status: proto.StatusIdle, UpdatedAt: now,
		})
	}
	hub.mu.Unlock()

	// Old worker A starts first: it is not the bound target B and must not stamp the new round.
	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: workerA})
	if ar, ok := st.persistedAutoReview(arTodoID); !ok {
		t.Fatal("missing persisted auto-review")
	} else if _, has := ar["rework_started_at"]; has {
		t.Fatalf("old worker A unlocked a rework bound to B: %+v", ar)
	}
	// Replacement worker B starts and confirms the new round despite the stale worker_session_id=A.
	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: workerB})
	waitAutoReview(t, hub, "replacement worker B stamps rework_started_at", func() bool {
		ar, ok := st.persistedAutoReview(arTodoID)
		_, has := ar["rework_started_at"]
		return ok && has
	})
}

// TestAutoReviewPendingReworkEarlyTurnFromTargetIsJoinsReceipt is the Service-level companion to the codereview
// tuple tests: an early turn from the bound pending target is retained until the receipt confirms.
func TestAutoReviewPendingReworkEarlyTurnOnlyFromBoundTarget(t *testing.T) {
	now := time.Now().UTC()
	const workerA = "worker-a-old"
	const workerB = "worker-b-new"
	doc := map[string]any{
		"id": "rv_pending_identity", "state": "blocking", "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		"round": 0, "rework_round": 1, "machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
		"started_at": now.Add(-9 * time.Minute), "ended_at": now.Add(-5 * time.Minute),
		"outcome": assistantwire.AutoReviewOutcomeBlocking, "worker_session_id": workerA,
		"rework_dispatch": map[string]any{
			"pending_at": now.Add(-30 * time.Second), "pending_session": workerB, "pending_machine": "box",
			"review_id": "rv_pending_identity", "review_round": 0, "attempt_seq": 1, "attempt_token": "tok-1",
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	svc, st, hub := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	for i := range st.supervision {
		if st.supervision[i].TodoID == arTodoID {
			st.supervision[i].State = "rework"
			st.supervision[i].Round = 1
		}
	}
	for _, sess := range []string{workerA, workerB} {
		st.agents = append(st.agents, db.TodoAgentRow{
			TodoID: arTodoID, MachineID: "box", SessionID: sess, Title: "Worker " + sess,
			Cwd: arWorktree, Agent: "claude", LinkedAt: now.Add(-20 * time.Minute),
		})
	}
	st.mu.Unlock()
	hub.mu.Lock()
	for _, sess := range []string{workerA, workerB} {
		hub.sessions["box"] = append(hub.sessions["box"], proto.Session{
			SessionID: sess, MachineID: "box", Cwd: arWorktree, Status: proto.StatusIdle, UpdatedAt: now,
		})
	}
	hub.mu.Unlock()

	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: workerA})
	if ar, ok := st.persistedAutoReview(arTodoID); !ok {
		t.Fatal("missing persisted auto-review")
	} else if d, _ := ar["rework_dispatch"].(map[string]any); d != nil {
		if _, has := d["turn_session"]; has {
			t.Fatalf("non-target A early turn was stored: %+v", d)
		}
	}
	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: workerB})
	waitAutoReview(t, hub, "bound B early turn is recorded", func() bool {
		ar, ok := st.persistedAutoReview(arTodoID)
		if !ok {
			return false
		}
		d, _ := ar["rework_dispatch"].(map[string]any)
		return d != nil && d["turn_session"] == workerB
	})
}

func TestAutoReviewAcceptGateCombinedFailureSequence(t *testing.T) {
	now := time.Now().UTC()
	raw := autoReviewSeedFindings(t, "rv_combined", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	card := func(id, choice string, at time.Time) db.TodoDecisionRow {
		return db.TodoDecisionRow{ID: id, TodoID: arTodoID, Question: "Accept and close?", Choice: choice,
			Source: db.DecisionCard, SourceMachine: "box", SourceSession: arMainConv, CreatedAt: at}
	}
	st.mu.Lock()
	st.todos = append(st.todos, db.TodoRow{
		ID: "todo_combined_follow", Title: "Update README documentation", PartOf: arTodoID, Origin: arMainConv,
		CreatedAt: now, UpdatedAt: now,
	})
	st.decisions = append(st.decisions,
		card("dec_old", "通过，结项", now.Add(-10*time.Minute)),
		card("dec_deploy", "确认部署", now.Add(-time.Minute)),
		card("dec_valid", "通过，结项", now.Add(-time.Minute)),
	)
	st.mu.Unlock()

	attempts := []struct {
		name string
		args map[string]any
		want string
	}{
		{"bare accepted", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"ordinary reason", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "reason": "Result delivered", "note": "Result delivered", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"forged owner decision", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_forged", "note": "ok", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"decision predating review", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_old", "note": "ok", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"deployment-only decision", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_deploy", "note": "ok", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"unrelated follow-up", map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "split",
			"deferred_scope": "Documentation polish", "follow_up_todo_id": "todo_combined_follow", "checks": autoReviewAcceptChecks(),
		}, "do not cover the independent auto-review findings"},
	}
	for _, attempt := range attempts {
		text, failed := acceptAutoReview(t, svc, attempt.args)
		if !failed || !strings.Contains(text, attempt.want) {
			t.Fatalf("%s: expected refusal containing %q, isErr=%v text=%s", attempt.name, attempt.want, failed, text)
		}
		if autoReviewTodoDone(st) {
			t.Fatalf("%s closed the task", attempt.name)
		}
		if ar, ok := st.persistedAutoReview(arTodoID); !ok || ar["state"] != "blocking" {
			t.Fatalf("%s mutated auto-review: %+v", attempt.name, ar)
		}
	}
	if text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_valid",
		"note": "owner approved close after review", "checks": autoReviewAcceptChecks(),
	}); failed {
		t.Fatalf("valid review-bound owner decision was refused: %s", text)
	}
	if !autoReviewTodoDone(st) {
		t.Fatal("valid owner decision did not close the task")
	}
	wantDisposition(t, st, "owner_decision", "rv_combined", "")
}

func TestAutoReviewAcceptGateRejectsSameWordsDifferentWorkItem(t *testing.T) {
	now := time.Now().UTC()
	raw := autoReviewSeedFindings(t, "rv_same_words", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", "Add integration tests for task acceptance", 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.mu.Lock()
	st.todos = append(st.todos, db.TodoRow{
		ID: "todo_ar_follow", Title: "Add integration tests for task cancellation",
		PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now,
	})
	st.mu.Unlock()
	text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "split to follow-up",
		"deferred_scope":    "Add integration tests for task cancellation",
		"follow_up_todo_id": "todo_ar_follow", "checks": autoReviewAcceptChecks(),
	})
	if !failed || !strings.Contains(text, "do not cover the independent auto-review findings") {
		t.Fatalf("same-word different-work follow-up bypassed blocking review: isErr=%v text=%s", failed, text)
	}
	if autoReviewTodoDone(st) {
		t.Fatal("same-word different-work follow-up closed the task")
	}
}

func TestAutoReviewAcceptGateCombinedBoundaryFailureSequence(t *testing.T) {
	now := time.Now().UTC()
	raw := autoReviewSeedFindings(t, "rv_boundary", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", "Add integration tests for task acceptance", 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.seedSetting("assistant", map[string]any{
		"machine_id": "server", "main": arMainConv, "main_machine_id": "server",
		"auto_supervision_mode": "all", "covered_by_task": true,
	})
	st.mu.Lock()
	st.todos = append(st.todos,
		db.TodoRow{ID: "todo_boundary_follow", Title: "Add integration tests for task cancellation", PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now},
		db.TodoRow{ID: "todo_boundary_docs", Title: "Update README documentation", Notes: "Documentation polish", PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now},
		db.TodoRow{ID: "todo_boundary_cover", Title: "Update README documentation", Notes: "Documentation polish", PartOf: arTodoID, Origin: arMainConv, CreatedAt: now, UpdatedAt: now},
	)
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID: "todo_boundary_cover", MachineID: "box", SessionID: "boundary-cover-sess",
		Title: "Docs carrier", Cwd: arWorktree, Agent: "claude", LinkedAt: now.Add(-time.Minute),
	})
	st.mu.Unlock()
	attempts := []struct {
		name string
		args map[string]any
		want string
	}{
		{"bare accepted", map[string]any{"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks()}, "independent auto-review is blocking"},
		{"same words different work follow-up", map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "split",
			"deferred_scope": "Add integration tests for task cancellation", "follow_up_todo_id": "todo_boundary_follow", "checks": autoReviewAcceptChecks(),
		}, "do not cover the independent auto-review findings"},
		{"unrelated docs follow-up", map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "split",
			"deferred_scope": "Add integration tests for task acceptance", "follow_up_todo_id": "todo_boundary_docs", "checks": autoReviewAcceptChecks(),
		}, "do not cover the independent auto-review findings"},
		{"unrelated covered-by carrier", map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "carried",
			"covered_by_todo_id": "todo_boundary_cover", "checks": autoReviewAcceptChecks(),
		}, "does not cover the independent auto-review findings"},
	}
	for _, attempt := range attempts {
		text, failed := acceptAutoReview(t, svc, attempt.args)
		if !failed || !strings.Contains(text, attempt.want) {
			t.Fatalf("%s: expected refusal containing %q, isErr=%v text=%s", attempt.name, attempt.want, failed, text)
		}
		if autoReviewTodoDone(st) {
			t.Fatalf("%s closed the task", attempt.name)
		}
		if ar, ok := st.persistedAutoReview(arTodoID); !ok || ar["state"] != "blocking" {
			t.Fatalf("%s mutated auto-review: %+v", attempt.name, ar)
		}
	}
	if text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "user_check": true, "note": "owner verifies", "checks": autoReviewAcceptChecks(),
	}); failed {
		t.Fatalf("explicit user_check disposition was refused: %s", text)
	}
	wantDisposition(t, st, "user_check", "rv_boundary", "")
}

func autoReviewTodoDone(st *autoReviewStore) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, row := range st.todos {
		if row.ID == arTodoID {
			return row.DoneAt != nil
		}
	}
	return false
}
