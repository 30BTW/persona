package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type progressiveMemoryHub struct {
	*noReportChannelHub
	locale string
}

func (h *progressiveMemoryHub) Hello(ctx context.Context) (assistantwire.Hello, error) {
	out, err := h.noReportChannelHub.Hello(ctx)
	if err != nil {
		return out, err
	}
	out.Locale = h.locale
	out.KB = &assistantwire.KBSettings{}
	return out, nil
}

// TestSlimWorkerProgressiveProjectMemoryDisclosure verifies end-to-end that:
//  1. Under prompt_worker_slim=false, task_plan workers keep full project memory (long summary, historical outcomes,
//     project decisions, unverified pitfalls) byte-compatible with legacy dispatch.
//  2. Under prompt_worker_slim=true, routine task_plan workers receive progressive index disclosure across en,
//     zh-Hans, and ja: concise OneLine overview, verified pitfalls only (accepted/owner), this to-do's own recorded
//     decisions, and an on-demand WorkerLookup index line, while omitting the 2,500-rune summary, 5 historical
//     outcomes, project-wide decisions, and unverified agent_reported pitfalls.
//  3. Explicit per-task project_memory_mode="full" restores full rendering under slim; "none" (or
//     skip_project_memory=true) omits project background while preserving this to-do's own decisions; and
//     role="leader" keeps full project memory even when prompt_worker_slim=true.
//  4. agent_start honors prompt_worker_slim progressive disclosure as well.
func TestSlimWorkerProgressiveProjectMemoryDisclosure(t *testing.T) {
	const (
		projectSlug       = "atlas-core"
		projectOneLine    = "Shared routing core for self-hosted hubs."
		longSummaryMarker = "LONG_ARCHITECTURE_SUMMARY_BODY"
		historicalOutcome = "HISTORICAL_TASK_OUTCOME_5"
		projectDecision   = "PROJECT_WIDE_DECISION_4"
		verifiedPitfall   = "VERIFIED_PITFALL_REDLINE"
		unverifiedPitfall = "UNVERIFIED_AGENT_REPORTED_PITFALL"
		ownTodoDecision   = "OWN_TODO_RECORDED_DECISION_CHOICE"
	)

	setupEnv := func(t *testing.T, locale string, slim bool, publishedNote bool) (*assistant.Service, *readonlyFollowupHub, *dispositionTestStore, string) {
		t.Helper()
		ctx := t.Context()
		kbDir := t.TempDir()
		kbStore, err := kb.NewStore(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: kbStore, Owner: "Owner", Logf: func(string, ...any) {}}
		proj := &kb.Project{
			Slug:    projectSlug,
			Name:    "Atlas Core",
			Kind:    "long",
			Status:  "active",
			OneLine: projectOneLine,
			Dirs:    []string{"box:/code/atlas"},
		}
		if err := kbStore.PutProject(proj); err != nil {
			t.Fatal(err)
		}
		if err := kbStore.PutSummary(kb.KindProject, projectSlug, longSummaryMarker+" "+strings.Repeat("Deep architecture context. ", 80)); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 5; i++ {
			if err := eng.AppendProjectMemory(projectSlug, kb.ProjectMemoryRecord{
				ID: fmt.Sprintf("outcome-%d", i), Type: kb.ProjectMemoryOutcome,
				Conclusion: fmt.Sprintf("HISTORICAL_TASK_OUTCOME_%d", i), Verification: kb.ProjectMemoryAccepted,
				RecordedAt: fmt.Sprintf("2026-12-0%dT01:00:00Z", i),
			}); err != nil {
				t.Fatal(err)
			}
		}
		for i := 1; i <= 4; i++ {
			if err := eng.AppendProjectMemory(projectSlug, kb.ProjectMemoryRecord{
				ID: fmt.Sprintf("decision-%d", i), Type: kb.ProjectMemoryDecision,
				Question: "Interface contract?", Decision: fmt.Sprintf("PROJECT_WIDE_DECISION_%d", i),
				Reason: "Backward compatibility", Verification: kb.ProjectMemoryAccepted,
				RecordedAt: fmt.Sprintf("2026-12-0%dT02:00:00Z", i),
			}); err != nil {
				t.Fatal(err)
			}
		}
		for _, r := range []kb.ProjectMemoryRecord{
			{ID: "pit-verified", Type: kb.ProjectMemoryPitfall, Conclusion: verifiedPitfall, Verification: kb.ProjectMemoryAccepted, RecordedAt: "2026-12-06T03:00:00Z"},
			{ID: "pit-unverified", Type: kb.ProjectMemoryPitfall, Conclusion: unverifiedPitfall, Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-12-07T03:00:00Z"},
		} {
			if err := eng.AppendProjectMemory(projectSlug, r); err != nil {
				t.Fatal(err)
			}
		}
		if publishedNote {
			notePath := filepath.Join(kbDir, kb.KindProject, projectSlug, "agent-notes.md")
			if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(notePath, []byte("Published shared worker rules."), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		sTmp, baseHub := newReadonlyFollowupService(t)
		sTmp.Close()
		hub := &progressiveMemoryHub{
			noReportChannelHub: &noReportChannelHub{
				readonlyFollowupHub: baseHub,
				launchers:           []proto.Launcher{{Name: "claude", Agent: "claude"}},
				nodeExec:            "/opt/persona/personad",
			},
			locale: locale,
		}
		store := newDispositionTestStore()
		if err := store.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Add(-time.Minute)
		const todoID = "todo_prog_mem"
		const todoID2 = "todo_prog_mem_2"
		for _, id := range []string{todoID, todoID2} {
			if err := store.CreateTodo(ctx, db.TodoRow{
				ID: id, Title: "Progressive memory task " + id, Origin: "conv1", Project: projectSlug,
				ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.InsertTodoDecision(ctx, db.TodoDecisionRow{
				ID: "dec_own_" + id, TodoID: id, Question: "Which serializer?", Choice: ownTodoDecision,
				Reason: "Pinned by owner", Source: db.DecisionManual, CreatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
		}

		devs := &noReportChannelDevices{
			legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: baseHub},
			hub:                   hub.noReportChannelHub,
		}
		svc := newService(assistant.Options{
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return store },
			KB:      &knowledge.Options{Dir: kbDir},
			Logf:    safeTestLogf(t),
		})
		t.Cleanup(svc.Close)

		requireCleanupHTTP(t, svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{
			"prompt_worker_slim": slim,
		})
		return svc, baseHub, store, todoID
	}

	dispatch := func(t *testing.T, svc *assistant.Service, baseHub *readonlyFollowupHub, taskPayload map[string]any) string {
		t.Helper()
		before := baseHub.cleanupStarts()
		out, err := runToolJSON(t, svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{taskPayload}})
		if err != nil {
			t.Fatalf("task_plan: %s (%v)", out, err)
		}
		waitWorkspaceCond(t, "dispatched agent", func() bool { return baseHub.cleanupStarts() == before+1 })
		baseHub.wsMu.Lock()
		req := baseHub.backendStarts[len(baseHub.backendStarts)-1]
		baseHub.wsMu.Unlock()
		p, _ := req["prompt"].(string)
		return p
	}

	// 1. Trilingual slim worker progressive index disclosure vs full non-slim mode.
	for _, tc := range []struct {
		locale     string
		wantIndex  string
		wantPitLbl string
	}{
		{"en", "On-demand index (project atlas-core): 4 active decisions, 5 recent outcomes, full project summary available", "Verified pitfalls (newest first):"},
		{"zh-Hans", "按需检索索引（项目 atlas-core）：4 条有效决策、5 条近期产出、完整项目摘要可查", "已验证踩坑红线（新的在前）："},
		{"ja", "オンデマンド索引（プロジェクト atlas-core）：有効な決定 4 件、最近の結果 5 件、完全なプロジェクト要約あり", "確認済みの注意点（新しい順）："},
	} {
		t.Run("slim_"+tc.locale, func(t *testing.T) {
			svcFull, hubFull, _, todoFull := setupEnv(t, tc.locale, false, true)
			fullPrompt := dispatch(t, svcFull, hubFull, map[string]any{
				"title": "Check module", "goal": "Audit the routing layer for regressions.", "todo_id": todoFull, "readonly": true, "role": "worker",
				"machine": "box", "cwd": "/code/atlas", "workspace": "none",
				"why": "Code is on box", "user_requested": true,
				"prompt": "Audit the routing layer.", "done_when": []string{"Report findings."},
			})

			svcSlim, hubSlim, _, todoSlim := setupEnv(t, tc.locale, true, true)
			slimPrompt := dispatch(t, svcSlim, hubSlim, map[string]any{
				"title": "Check module", "goal": "Audit the routing layer for regressions.", "todo_id": todoSlim, "readonly": true, "role": "worker",
				"machine": "box", "cwd": "/code/atlas", "workspace": "none",
				"why": "Code is on box", "user_requested": true,
				"prompt": "Audit the routing layer.", "done_when": []string{"Report findings."},
			})

			// Non-slim keeps full summary, outcomes, project decisions, unverified pitfalls, and own decisions.
			for _, want := range []string{longSummaryMarker, historicalOutcome, projectDecision, verifiedPitfall, unverifiedPitfall, ownTodoDecision} {
				if !strings.Contains(fullPrompt, want) {
					t.Fatalf("%s non-slim prompt missing %q:\n%s", tc.locale, want, fullPrompt)
				}
			}

			// Slim switches to progressive index disclosure while preserving OneLine, verified pitfalls, own decisions, and WorkerLookup.
			for _, want := range []string{
				projectOneLine,
				tc.wantPitLbl,
				verifiedPitfall,
				tc.wantIndex,
				"kb_agent_search",
				`kb_agent_read {"path":"projects/atlas-core/agent-notes.md"}`,
				ownTodoDecision,
			} {
				if !strings.Contains(slimPrompt, want) {
					t.Fatalf("%s slim prompt missing %q:\n%s", tc.locale, want, slimPrompt)
				}
			}
			for _, forbidden := range []string{longSummaryMarker, historicalOutcome, projectDecision, unverifiedPitfall, "kb_get", "kb_search"} {
				if strings.Contains(slimPrompt, forbidden) {
					t.Fatalf("%s slim prompt must omit %q:\n%s", tc.locale, forbidden, slimPrompt)
				}
			}
			if len(slimPrompt) >= len(fullPrompt) {
				t.Fatalf("%s expected slim prompt (%d B) < full prompt (%d B)", tc.locale, len(slimPrompt), len(fullPrompt))
			}
		})
	}

	// 2. Explicit per-task overrides (full / none) and task leader full retention under prompt_worker_slim=true.
	t.Run("overrides_and_leader", func(t *testing.T) {
		svc, hub, _, todoID := setupEnv(t, "en", true, false)

		fullOverride := dispatch(t, svc, hub, map[string]any{
			"title": "Deep refactor", "goal": "Audit full history for refactoring.", "todo_id": todoID, "readonly": true, "role": "worker",
			"machine": "box", "cwd": "/code/atlas", "workspace": "none",
			"project_memory_mode": "full",
			"why":                 "Needs full history", "user_requested": true,
			"prompt": "Audit full history.", "done_when": []string{"Report findings."},
		})
		for _, want := range []string{longSummaryMarker, historicalOutcome, projectDecision, ownTodoDecision} {
			if !strings.Contains(fullOverride, want) {
				t.Fatalf("project_memory_mode=full override missing %q:\n%s", want, fullOverride)
			}
		}

		noneOverride := dispatch(t, svc, hub, map[string]any{
			"title": "Isolated check", "goal": "Inspect one isolated file.", "todo_id": "todo_prog_mem_2", "readonly": true, "role": "worker",
			"machine": "box", "cwd": "/code/atlas", "workspace": "none",
			"project_memory_mode": "none",
			"why":                 "Self-contained", "user_requested": true,
			"prompt": "Check one file.", "done_when": []string{"Report findings."},
		})
		for _, forbidden := range []string{projectOneLine, verifiedPitfall, longSummaryMarker, historicalOutcome} {
			if strings.Contains(noneOverride, forbidden) {
				t.Fatalf("project_memory_mode=none leaked %q:\n%s", forbidden, noneOverride)
			}
		}
		if !strings.Contains(noneOverride, ownTodoDecision) {
			t.Fatalf("project_memory_mode=none must retain to-do own decisions:\n%s", noneOverride)
		}

		leaderPrompt := dispatch(t, svc, hub, map[string]any{
			"title": "Lead direction", "readonly": false, "role": "leader",
			"machine": "box", "cwd": "/code/atlas", "workspace": "none", "permission": "bypassPermissions",
			"why": "Coordinates workers", "user_requested": true,
			"prompt": "Coordinate sub-tasks.", "done_when": []string{"Sub-tasks complete."},
		})
		for _, want := range []string{longSummaryMarker, historicalOutcome, projectDecision} {
			if !strings.Contains(leaderPrompt, want) {
				t.Fatalf("task leader must keep full project memory even when prompt_worker_slim=true; missing %q:\n%s", want, leaderPrompt)
			}
		}
		if strings.Contains(leaderPrompt, "kb_agent_read") {
			t.Fatalf("unpublished project must not advertise kb_agent_read:\n%s", leaderPrompt)
		}
	})

	// 3. agent_start also applies progressive index disclosure when prompt_worker_slim=true.
	t.Run("agent_start_slim", func(t *testing.T) {
		svc, hub, _, _ := setupEnv(t, "en", true, false)
		before := hub.cleanupStarts()
		out, err := runToolJSON(t, svc, "conv1", "agent_start", map[string]any{
			"machine": "box", "cwd": "/code/atlas", "prompt": "Check routing table.", "capability": "readonly",
		})
		if err != nil {
			t.Fatalf("agent_start: %s (%v)", out, err)
		}
		waitWorkspaceCond(t, "agent_start session", func() bool { return hub.cleanupStarts() == before+1 })
		hub.wsMu.Lock()
		req := hub.backendStarts[len(hub.backendStarts)-1]
		hub.wsMu.Unlock()
		p, _ := req["prompt"].(string)
		for _, want := range []string{projectOneLine, verifiedPitfall, "On-demand index (project atlas-core):", "kb_agent_search"} {
			if !strings.Contains(p, want) {
				t.Fatalf("agent_start slim prompt missing %q:\n%s", want, p)
			}
		}
		for _, forbidden := range []string{longSummaryMarker, historicalOutcome, projectDecision, unverifiedPitfall, "kb_agent_read"} {
			if strings.Contains(p, forbidden) {
				t.Fatalf("agent_start slim prompt must omit %q:\n%s", forbidden, p)
			}
		}
	})

	// 4. Invalid project_memory_mode spellings are explicitly rejected on task_plan and card edits;
	// unrecognized persisted values from newer peers decode to unknown and fail closed at dispatch.
	t.Run("typed_project_memory_mode_validation_and_unknown_fail_closed", func(t *testing.T) {
		svc, hub, store, todoID := setupEnv(t, "en", true, false)

		for _, badMode := range []string{"fulll", "bogus", "unknown"} {
			before := hub.cleanupStarts()
			out, err := runToolJSON(t, svc, "conv1", "task_plan", map[string]any{
				"tasks": []map[string]any{{
					"title": "Bad mode", "goal": "Audit routing.", "todo_id": todoID, "readonly": true, "role": "worker",
					"machine": "box", "cwd": "/code/atlas", "workspace": "none",
					"project_memory_mode": badMode,
					"why":                 "Test validation", "user_requested": true,
					"prompt": "Audit.", "done_when": []string{"Report."},
				}},
			})
			if err == nil {
				t.Fatalf("task_plan accepted invalid project_memory_mode=%q: %s", badMode, out)
			}
			if !strings.Contains(err.Error(), "project_memory_mode") {
				t.Fatalf("invalid project_memory_mode=%q returned unexpected error: %v", badMode, err)
			}
			if hub.cleanupStarts() != before {
				t.Fatalf("invalid project_memory_mode=%q started an agent unexpectedly", badMode)
			}
		}

		// A persisted plan from a newer peer carrying an unknown mode decodes cleanly and fails closed
		// (omitting automatic project background rather than falling back to full or index), while keeping
		// this to-do's own recorded decisions.
		persistedTasks, err := json.Marshal([]map[string]any{{
			"title": "Newer peer plan", "goal": "Audit routing with newer peer mode.", "reuse_todo": todoID, "readonly": true, "role": "worker",
			"machine": "box", "cwd": "/code/atlas", "workspace": "none",
			"project_memory_mode": "compact_future_v2",
			"why":                 "Persisted by newer peer", "user_requested": true,
			"prompt": "Audit routing.", "done_when": []string{"Report."},
		}})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := store.CreateTaskPlan(t.Context(), db.TaskPlanRow{
			ID: "plan_unknown_mode", Conversation: "conv1", Tasks: persistedTasks, State: "open", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		// Reject invalid edit to project_memory_mode with HTTP 400.
		if code, body := resumeHTTPJSON(t, svc, http.MethodPost, "/api/v1/task-plans/plan_unknown_mode/start", map[string]any{
			"tasks": []map[string]any{{"project_memory_mode": "typo_mode"}},
		}); code != http.StatusBadRequest {
			t.Fatalf("expected 400 on invalid project_memory_mode edit, got %d: %s", code, body)
		}

		// Starting the persisted plan with no edit dispatches fail-closed on the unknown mode.
		before := hub.cleanupStarts()
		if code, body := resumeHTTPJSON(t, svc, http.MethodPost, "/api/v1/task-plans/plan_unknown_mode/start", map[string]any{}); code != http.StatusOK {
			t.Fatalf("start persisted newer-peer plan = %d: %s", code, body)
		}
		waitWorkspaceCond(t, "dispatched newer-peer plan", func() bool { return hub.cleanupStarts() == before+1 })
		hub.wsMu.Lock()
		req := hub.backendStarts[len(hub.backendStarts)-1]
		hub.wsMu.Unlock()
		p, _ := req["prompt"].(string)
		for _, forbidden := range []string{projectOneLine, verifiedPitfall, longSummaryMarker, historicalOutcome, projectDecision, "On-demand index"} {
			if strings.Contains(p, forbidden) {
				t.Fatalf("unknown persisted project_memory_mode must fail closed without falling back to full/index; leaked %q:\n%s", forbidden, p)
			}
		}
		if !strings.Contains(p, ownTodoDecision) {
			t.Fatalf("unknown persisted project_memory_mode must still preserve to-do own decisions:\n%s", p)
		}
	})
}
