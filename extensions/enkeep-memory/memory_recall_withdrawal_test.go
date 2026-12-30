package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func callMemoryRecallTest(t *testing.T, a *app, req memsrc.RecallRequest) *memsrc.RecallResponse {
	t.Helper()
	if req.Contribution == "" {
		req.Contribution = memorySourceID
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal recall request: %v", err)
	}
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall(%s) error: %v", req.Trigger, err)
	}
	resp, ok := out.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected response type %T", out)
	}
	return resp
}

func recallHasID(resp *memsrc.RecallResponse, id string) bool {
	if resp == nil {
		return false
	}
	for _, it := range resp.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func newWithdrawalTestApp(t *testing.T, state *store.State, openOptions ...store.OpenOptions) (*app, *store.Store, *curate.Curator, string) {
	t.Helper()
	dir := t.TempDir()
	opts := store.OpenOptions{}
	if len(openOptions) > 0 {
		opts = openOptions[0]
	}
	st, err := store.OpenWithOptions(dir, opts)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Replace(state)
	if err := st.Save(); err != nil {
		t.Fatalf("store.Save: %v", err)
	}
	c := &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.ensureLiveDeltaHooks()
	return a, st, c, dir
}

func TestRecallWithdrawal_MarkWrongAndRestoreWhileDailyHoldsLock_AllFourTriggers(t *testing.T) {
	state := &store.State{
		Entries: map[string]*entry.Entry{
			"wf-primary": {
				ID: "wf-primary", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "canary rollout triage", WorkflowKind: "action_flow",
				Text:         "Canary rollout triage workflow for staging latency regressions",
				Steps:        []string{"inspect canary latency metrics first", "capture failing trace samples", "roll back before patching"},
				AntiPatterns: []string{"restart nodes blindly"},
				ActiveDays:   []string{"2026-12-10", "2026-12-15"}, Sessions: 2, Count: 2, Pinned: true,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"wf-fallback": {
				ID: "wf-fallback", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "canary rollout triage", WorkflowKind: "action_flow",
				Text:       "Secondary canary rollout triage checklist for latency diagnostics",
				Steps:      []string{"compare baseline latency p99", "verify canary error budget", "document findings"},
				ActiveDays: []string{"2026-12-11", "2026-12-16"}, Sessions: 2, Count: 2,
				Last: "2026-12-22", Updated: "2026-12-22T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
			},
			"tp-primary": {
				ID: "tp-primary", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Object:  "cli:git",
				Pitfall: "not a git repository in nested submodule directory",
				Fix:     "pass -C pointing at the repository root directory",
				Pinned:  true, ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
			},
			"tp-fallback": {
				ID: "tp-fallback", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Object:     "cli:git",
				Pitfall:    "not a git repository when running inside build output folder",
				Fix:        "verify working directory with git rev-parse before running commands",
				ActiveDays: []string{"2026-12-12", "2026-12-19"}, Sessions: 2, Count: 2,
				Last: "2026-12-21", Updated: "2026-12-21T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"}},
			},
		},
	}

	a, _, c, _ := newWithdrawalTestApp(t, state)
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	origIdx := a.recallIndex.Load()
	if origIdx == nil {
		t.Fatal("expected hot recall index to be built")
	}

	// Verify baseline recall returns primary items across all four triggers.
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "base-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	}); !recallHasID(resp, "wf-primary") {
		t.Fatalf("baseline turn_open missing wf-primary: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "base-phase", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	}); !recallHasID(resp, "wf-primary") {
		t.Fatalf("baseline phase_shift missing wf-primary: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "base-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
	}); !recallHasID(resp, "tp-primary") {
		t.Fatalf("baseline tool_error missing tp-primary: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "base-miss-id", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-primary", "tp-primary"},
	}); !recallHasID(resp, "wf-primary") || !recallHasID(resp, "tp-primary") {
		t.Fatalf("baseline miss_retry(item_ids) missing primary items: %+v", resp.Items)
	}

	// Simulate a real daily curation transaction holding the primary lock with DailyInFlight() == true.
	unlockPrimary, ok := c.TryLockPrimary()
	if !ok {
		t.Fatal("failed to acquire primary lock")
	}
	c.St.BeginTxn()
	defer func() {
		if c.St.TxnActive() {
			c.St.AbortTxn()
		}
		if unlockPrimary != nil {
			unlockPrimary()
		}
	}()
	if !c.DailyInFlight() {
		t.Fatal("expected DailyInFlight() to be true during simulated daily pass")
	}
	if _, ok := c.TryLockPrimary(); ok {
		t.Fatal("expected primary lock to be contended while daily curation holds it")
	}

	// Mark both primary entries wrong via LiveDelta only (no Publish, no hot-index rebuild).
	if _, err := c.MarkWrongLiveDelta([]string{"wf-primary", "tp-primary"}, "user", "outdated"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	if a.recallIndex.Load() != origIdx {
		t.Fatal("hot recall index must not be rebuilt on LiveDelta invalidation")
	}

	// All four triggers must immediately exclude the withdrawn items, and fallback items must fill the freed slots.
	turnResp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "after-wrong-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	})
	if recallHasID(turnResp, "wf-primary") {
		t.Fatalf("turn_open must not return marked-wrong wf-primary: %+v", turnResp.Items)
	}
	if !recallHasID(turnResp, "wf-fallback") {
		t.Fatalf("turn_open should backfill freed slot with wf-fallback: %+v", turnResp.Items)
	}

	phaseResp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "after-wrong-phase", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	})
	if recallHasID(phaseResp, "wf-primary") {
		t.Fatalf("phase_shift must not return marked-wrong wf-primary: %+v", phaseResp.Items)
	}
	if !recallHasID(phaseResp, "wf-fallback") {
		t.Fatalf("phase_shift should backfill freed slot with wf-fallback: %+v", phaseResp.Items)
	}

	toolResp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "after-wrong-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
	})
	if recallHasID(toolResp, "tp-primary") {
		t.Fatalf("tool_error must not return marked-wrong tp-primary: %+v", toolResp.Items)
	}
	if !recallHasID(toolResp, "tp-fallback") {
		t.Fatalf("tool_error should backfill freed slot with tp-fallback: %+v", toolResp.Items)
	}

	missIDResp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "after-wrong-miss-id", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-primary", "tp-primary"},
	})
	if recallHasID(missIDResp, "wf-primary") || recallHasID(missIDResp, "tp-primary") {
		t.Fatalf("miss_retry(item_ids) must not return marked-wrong items: %+v", missIDResp.Items)
	}

	missQueryResp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "after-wrong-miss-query", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	})
	if recallHasID(missQueryResp, "wf-primary") {
		t.Fatalf("miss_retry(query) must not return marked-wrong wf-primary: %+v", missQueryResp.Items)
	}

	// Restore via LiveDelta while primary lock is still held: all four triggers must recall them again.
	if _, err := c.RestoreLiveDelta([]string{"wf-primary", "tp-primary"}, "user", "confirmed valid"); err != nil {
		t.Fatalf("RestoreLiveDelta: %v", err)
	}
	if a.recallIndex.Load() != origIdx {
		t.Fatal("hot recall index must not be rebuilt on LiveDelta restore")
	}

	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "restored-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	}); !recallHasID(resp, "wf-primary") {
		t.Fatalf("restored turn_open should recall wf-primary again: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "restored-phase", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "incident_debug", Query: "canary rollout triage latency",
	}); !recallHasID(resp, "wf-primary") {
		t.Fatalf("restored phase_shift should recall wf-primary again: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "restored-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
	}); !recallHasID(resp, "tp-primary") {
		t.Fatalf("restored tool_error should recall tp-primary again: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "restored-miss-id", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-primary", "tp-primary"},
	}); !recallHasID(resp, "wf-primary") || !recallHasID(resp, "tp-primary") {
		t.Fatalf("restored miss_retry(item_ids) should recall primary items again: %+v", resp.Items)
	}

	// Even if a prior publish removed tp-primary from the hot index while it was marked wrong,
	// restoring via LiveDelta during a later daily pass makes tool_error recall it immediately.
	if _, err := c.MarkWrongLiveDelta([]string{"tp-primary", "tp-fallback"}, "user", "withdraw before rebuild"); err != nil {
		t.Fatalf("MarkWrongLiveDelta before rebuild: %v", err)
	}
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	if _, err := c.RestoreLiveDelta([]string{"tp-primary"}, "user", "restore after rebuild"); err != nil {
		t.Fatalf("RestoreLiveDelta after rebuild: %v", err)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "restored-tool-after-rebuild", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
	}); !recallHasID(resp, "tp-primary") {
		t.Fatalf("tool_error should recall tp-primary restored via LiveDelta even when absent from hot index: %+v", resp.Items)
	}
}

func TestRecallWithdrawal_DeleteExcludeContactAndDomainChange_StaleHotIndex(t *testing.T) {
	baseState := func() *store.State {
		return &store.State{
			Contacts: map[string]*entry.Contact{
				"person:alice": {Person: "person:alice", Name: "Alice Mercer", Aliases: []string{"Alice"}},
			},
			Graph: &store.Graph{
				Nodes: map[string]*store.Node{
					"n-alice":  {ID: "n-alice", Type: "person", Name: "Alice Mercer", Refs: []string{"person:alice"}},
					"n-apollo": {ID: "n-apollo", Type: "project", Name: "Apollo Gateway"},
				},
				Assertions: map[string]*store.Assertion{
					"ga-alice-apollo": {
						ID: "ga-alice-apollo", S: "n-alice", P: "leads", O: "n-apollo",
						Status: "active", Source: "user", Confidence: "high", Observed: "2026-12-20",
					},
				},
			},
			Entries: map[string]*entry.Entry{
				"wf-del": {
					ID: "wf-del", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
					TaskType: "solution_design", TaskHint: "schema migration checklist", WorkflowKind: "action_flow",
					Text:       "Schema migration checklist for backward compatible rollouts",
					Steps:      []string{"add nullable column first", "backfill in bounded batches", "switch readers last"},
					ActiveDays: []string{"2026-12-10", "2026-12-14"}, Sessions: 2, Count: 3, Pinned: true,
					Last: "2026-12-24", Updated: "2026-12-24T08:00:00Z",
					Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
				},
				"tp-dom": {
					ID: "tp-dom", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
					Object:  "cli:docker",
					Pitfall: "daemon socket permission denied on container build",
					Fix:     "verify docker group membership before building container image",
					Pinned:  true, ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 3,
					Last: "2026-12-24", Updated: "2026-12-24T08:00:00Z",
					Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
				},
				"ppl-alice": {
					ID: "ppl-alice", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable, Domain: entry.Work,
					Person:     "person:alice",
					Text:       "Alice Mercer owns release approvals for Apollo Gateway deployments",
					ActiveDays: []string{"2026-12-12", "2026-12-18"}, Sessions: 2, Count: 3, Pinned: true,
					Last: "2026-12-24", Updated: "2026-12-24T08:00:00Z",
					Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"}},
				},
			},
		}
	}

	a, st, c, _ := newWithdrawalTestApp(t, baseState())
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	staleIdx := a.recallIndex.Load()
	if staleIdx == nil {
		t.Fatal("expected initial hot index")
	}

	// Publish a mutated state snapshot WITHOUT rebuilding a.recallIndex (simulating the window before async rebuild).
	publishWithoutIndexRebuild := func(mutate func(*store.State)) {
		next := baseState()
		mutate(next)
		st.Replace(next)
		c.Publish()
		a.invalidateMemoryCaches("test_mutate")
		if a.recallIndex.Load() != staleIdx {
			t.Fatal("test invariant violated: hot index should remain stale")
		}
	}

	// 1. Delete entry: immediately withdrawn across turn_open, phase_shift, miss_retry(item_ids); restored returns it.
	publishWithoutIndexRebuild(func(s *store.State) {
		s.Entries["wf-del"].Deleted = true
	})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "del-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "solution_design", Query: "schema migration checklist",
	}); recallHasID(resp, "wf-del") {
		t.Fatalf("deleted entry must not be returned on turn_open: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "del-phase", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "solution_design", Query: "schema migration checklist",
	}); recallHasID(resp, "wf-del") {
		t.Fatalf("deleted entry must not be returned on phase_shift: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "del-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-del"},
	}); recallHasID(resp, "wf-del") {
		t.Fatalf("deleted entry must not be returned on miss_retry(item_ids): %+v", resp.Items)
	}
	// Restore via LiveDelta while primary lock is held (without republishing or rebuilding index).
	unlockPrimary, ok := c.TryLockPrimary()
	if !ok {
		t.Fatal("failed to lock primary")
	}
	if _, err := c.RestoreLiveDelta([]string{"wf-del"}, "user", "undelete"); err != nil {
		t.Fatalf("RestoreLiveDelta(wf-del): %v", err)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "del-restored", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-del"},
	}); !recallHasID(resp, "wf-del") {
		t.Fatalf("restored deleted entry should be recalled again: %+v", resp.Items)
	}
	unlockPrimary()

	// 2. Block/exclude contact (both people entry and graph assertion): immediately withdrawn, then restored.
	publishWithoutIndexRebuild(func(s *store.State) {
		s.Contacts["person:alice"].PortraitTier = entry.PortraitTierExcluded
	})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "ex-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", Query: "Alice Mercer Apollo Gateway release approvals", Entities: []string{"Alice Mercer"},
	}); recallHasID(resp, "ppl-alice") || recallHasID(resp, "graph:ga-alice-apollo") {
		t.Fatalf("excluded contact must not appear on turn_open: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "ex-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"ppl-alice", "graph:ga-alice-apollo"},
	}); recallHasID(resp, "ppl-alice") || recallHasID(resp, "graph:ga-alice-apollo") {
		t.Fatalf("excluded contact must not appear on miss_retry(item_ids): %+v", resp.Items)
	}
	// Restore contact.
	publishWithoutIndexRebuild(func(s *store.State) {})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "ex-restored", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"ppl-alice", "graph:ga-alice-apollo"},
	}); !recallHasID(resp, "ppl-alice") || !recallHasID(resp, "graph:ga-alice-apollo") {
		t.Fatalf("restored contact items should be recalled again: %+v", resp.Items)
	}

	// 3. Domain changed to health: blocked everywhere (even in owner-private space), across all triggers including tool_error.
	publishWithoutIndexRebuild(func(s *store.State) {
		s.Entries["tp-dom"].Domain = memsrc.WireDomainHealth
		s.Entries["wf-del"].Domain = memsrc.WireDomainHealth
	})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "health-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "life", IsOwnerPrivateSpace: true,
		ToolScopes: []string{"cli:docker"}, ErrorSig: "daemon_socket_permission_denied",
	}); recallHasID(resp, "tp-dom") {
		t.Fatalf("health-domain entry must never be returned on tool_error: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "health-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "life", IsOwnerPrivateSpace: true, ItemIDs: []string{"wf-del", "tp-dom"},
	}); recallHasID(resp, "wf-del") || recallHasID(resp, "tp-dom") {
		t.Fatalf("health-domain entries must never be returned on miss_retry: %+v", resp.Items)
	}

	// 4. Domain changed to life: blocked on work / non-owner-private requests, allowed on owner-private life requests,
	// and restored to work immediately returns it on work requests.
	publishWithoutIndexRebuild(func(s *store.State) {
		s.Entries["tp-dom"].Domain = entry.Life
		s.Entries["wf-del"].Domain = entry.Life
	})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "life-work-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:docker"}, ErrorSig: "daemon_socket_permission_denied",
	}); recallHasID(resp, "tp-dom") {
		t.Fatalf("life-domain entry must not be returned on work tool_error: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "life-work-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "solution_design", Query: "schema migration checklist",
	}); recallHasID(resp, "wf-del") {
		t.Fatalf("life-domain entry must not be returned on work turn_open: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "life-work-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-del", "tp-dom"},
	}); recallHasID(resp, "wf-del") || recallHasID(resp, "tp-dom") {
		t.Fatalf("life-domain entries must not be returned on work miss_retry: %+v", resp.Items)
	}
	// Restore domain back to work.
	publishWithoutIndexRebuild(func(s *store.State) {})
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "dom-restored-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:docker"}, ErrorSig: "daemon_socket_permission_denied",
	}); !recallHasID(resp, "tp-dom") {
		t.Fatalf("work-restored entry should be recalled on tool_error: %+v", resp.Items)
	}

	// 5. Shared lineage tombstone (e.g. ledger/portrait rejected lineage matching by EvidenceIDs/LedgerRef)
	// immediately suppresses the primary entry even when e.Live() is still true in state.
	// Use tp-dom (which has no prior LiveDeltaRestore in this test) so the ledger tombstone is not
	// canceled by the earlier wf-del restore event.
	ledHolder, err := ledger.Open(a.dataDir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	a.ledMu.Lock()
	a.led = ledHolder
	a.ledMu.Unlock()
	if err := ledHolder.Update(func(ls *ledger.State) (bool, error) {
		ls.RejectedLineages = append(ls.RejectedLineages, entry.LineageTombstone{
			EvidenceIDs: []string{"tp-dom"},
			MarkedBy:    "user",
			MarkedAt:    "2026-12-25T00:00:00Z",
		})
		return true, nil
	}); err != nil {
		t.Fatalf("ledger tombstone update: %v", err)
	}
	a.invalidateMemoryCaches("lineage_tombstone")
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "ts-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:docker"}, ErrorSig: "daemon_socket_permission_denied",
	}); recallHasID(resp, "tp-dom") {
		t.Fatalf("shared lineage tombstone must suppress tp-dom on tool_error: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "ts-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"tp-dom"},
	}); recallHasID(resp, "tp-dom") {
		t.Fatalf("shared lineage tombstone must suppress tp-dom on miss_retry: %+v", resp.Items)
	}
}

func TestRecallWithdrawal_SidecarSources_PortraitLedgerStanceOverview(t *testing.T) {
	a, _, c, dir := newWithdrawalTestApp(t, &store.State{Entries: map[string]*entry.Entry{}})

	// Seed Portrait snapshot.
	makePortrait := func(status string) *portrait.Portrait {
		pt := portrait.New("en")
		for i := range pt.Sections {
			if pt.Sections[i].Dimension == entry.PortraitDimThinkingDecision {
				pt.Sections[i].Claims = []portrait.PortraitClaim{{
					ID:        "pt-claim-1",
					Dimension: entry.PortraitDimThinkingDecision,
					Text:      "Always verify rollback latency before scaling traffic",
					Status:    status,
					UpdatedAt: "2026-12-24T00:00:00Z",
				}}
			}
		}
		return pt
	}
	a.setPortraitLocal(makePortrait(entry.PortraitStatusConfirmed))

	// Seed Ledger snapshot.
	ledHolder, err := ledger.Open(dir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	a.ledMu.Lock()
	a.led = ledHolder
	a.ledMu.Unlock()
	setLedgerStatus := func(status ledger.RuleStatus) {
		t.Helper()
		if err := ledHolder.Update(func(ls *ledger.State) (bool, error) {
			if ls.Rules == nil {
				ls.Rules = map[string]*ledger.LedgerRule{}
			}
			ls.Rules["lr-rule-1"] = &ledger.LedgerRule{
				ID:             "lr-rule-1",
				Kind:           ledger.KindRule,
				Status:         status,
				Scope:          "project:atlas",
				Situation:      "database migration",
				Text:           "Run dry-run migration against staging snapshot first",
				EvidenceCount:  3,
				DistinctDays:   []string{"2026-12-10", "2026-12-14"},
				LastEvidenceAt: "2026-12-24",
				ConfirmedBy:    "user",
			}
			return true, nil
		}); err != nil {
			t.Fatalf("ledger update: %v", err)
		}
		a.invalidateMemoryCaches("ledger_test")
	}
	setLedgerStatus(ledger.StatusHard)

	// Seed Stance snapshot.
	c.Cfg.StanceLayer = curate.StanceLayerOn
	setStanceStatus := func(status string) {
		t.Helper()
		stState := stance.NewState()
		stState.Records["st-stance-1"] = &stance.Record{
			ID:            "st-stance-1",
			Layer:         stance.LayerDomainPrinciple,
			Domain:        stance.DomainGeneral,
			Topic:         "deployment safety",
			StanceSummary: "Prefer reversible feature flags over one-way database toggles.",
			Confidence:    stance.ConfidenceHigh,
			Status:        status,
			UpdatedAt:     "2026-12-24T00:00:00Z",
			SourceRefs: []stance.SourceRef{{
				Source: "S1", Ref: "chat/1", Day: "2026-12-20",
				Quote: "reversible feature flags", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true,
			}},
		}
		if err := stance.SaveAtomic(dir, stState); err != nil {
			t.Fatalf("stance.SaveAtomic: %v", err)
		}
		c.Publish()
		a.invalidateMemoryCaches("stance_test")
	}
	setStanceStatus(stance.StatusActive)

	// Seed Overview snapshot.
	ovHolder, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	a.ov = ovHolder
	setOverviewWithdrawn := func(withdrawn string) {
		t.Helper()
		if err := ovHolder.Update(func(ov *overview.State) (bool, error) {
			if ov.Patterns == nil {
				ov.Patterns = map[string]*overview.Pattern{}
			}
			ov.Patterns["ov-pat-1"] = &overview.Pattern{
				ID:           "ov-pat-1",
				Kind:         overview.KindContract,
				Lifecycle:    overview.Core,
				Dimension:    "decision",
				Situation:    "postmortem review",
				Choice:       "Attach timeline evidence before proposing root causes",
				Withdrawn:    withdrawn,
				SourcesCount: 3,
				ScenesCount:  3,
				UpdatedAt:    "2026-12-24T00:00:00Z",
				LastEvidence: "2026-12-24",
			}
			return true, nil
		}); err != nil {
			t.Fatalf("overview update: %v", err)
		}
		a.invalidateMemoryCaches("overview_test")
	}
	setOverviewWithdrawn("")

	// Build hot index ONCE with all four sidecar sources active.
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	staleIdx := a.recallIndex.Load()
	if staleIdx == nil {
		t.Fatal("expected hot index with sidecars")
	}

	assertSidecarPresent := func(tag, id string) {
		t.Helper()
		resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: tag + "-id", Trigger: memsrc.RecallTriggerMissRetry,
			Domain: "general", ItemIDs: []string{id},
		})
		if !recallHasID(resp, id) {
			t.Fatalf("[%s] expected %s to be recalled, got %+v", tag, id, resp.Items)
		}
	}
	assertSidecarAbsent := func(tag, id, query string) {
		t.Helper()
		if a.recallIndex.Load() != staleIdx {
			t.Fatalf("[%s] hot index must remain stale without rebuild", tag)
		}
		respID := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: tag + "-miss-id", Trigger: memsrc.RecallTriggerMissRetry,
			Domain: "general", ItemIDs: []string{id},
		})
		if recallHasID(respID, id) {
			t.Fatalf("[%s] withdrawn sidecar %s must not be returned on miss_retry(item_ids): %+v", tag, id, respID.Items)
		}
		respTurn := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: tag + "-turn", Trigger: memsrc.RecallTriggerTurnOpen,
			Domain: "general", Query: query,
		})
		if recallHasID(respTurn, id) {
			t.Fatalf("[%s] withdrawn sidecar %s must not be returned on turn_open: %+v", tag, id, respTurn.Items)
		}
	}

	// Baseline: all four sidecar items are present.
	assertSidecarPresent("base-pt", "pt:pt-claim-1")
	assertSidecarPresent("base-led", "led:lr-rule-1")
	assertSidecarPresent("base-st", "st:st-stance-1")
	assertSidecarPresent("base-ov", "ov:ov-pat-1")

	// A. Direct sidecar snapshot mutations WITHOUT rebuilding hot index:
	a.setPortraitLocal(makePortrait(entry.PortraitStatusRejected))
	assertSidecarAbsent("pt-rejected", "pt:pt-claim-1", "rollback latency scaling traffic")
	a.setPortraitLocal(makePortrait(entry.PortraitStatusConfirmed))
	assertSidecarPresent("pt-restored", "pt:pt-claim-1")

	setLedgerStatus(ledger.StatusRetired)
	assertSidecarAbsent("led-retired", "led:lr-rule-1", "dry-run migration staging snapshot")
	setLedgerStatus(ledger.StatusHard)
	assertSidecarPresent("led-restored", "led:lr-rule-1")

	setStanceStatus(stance.StatusRetired)
	assertSidecarAbsent("st-retired", "st:st-stance-1", "reversible feature flags database toggles")
	setStanceStatus(stance.StatusActive)
	assertSidecarPresent("st-restored", "st:st-stance-1")

	setOverviewWithdrawn("2026-12-25")
	assertSidecarAbsent("ov-withdrawn", "ov:ov-pat-1", "postmortem timeline evidence root causes")
	setOverviewWithdrawn("")
	assertSidecarPresent("ov-restored", "ov:ov-pat-1")

	// B. LiveDelta mark_wrong while primary lock is held (sidecar snapshots untouched):
	unlockPrimary, ok := c.TryLockPrimary()
	if !ok {
		t.Fatal("failed to lock primary")
	}
	defer unlockPrimary()

	if _, err := c.MarkWrongLiveDelta([]string{"pt-claim-1", "lr-rule-1", "st-stance-1", "ov-pat-1"}, "user", "wrong during daily"); err != nil {
		t.Fatalf("MarkWrongLiveDelta sidecars: %v", err)
	}
	assertSidecarAbsent("ld-pt", "pt:pt-claim-1", "rollback latency scaling traffic")
	assertSidecarAbsent("ld-led", "led:lr-rule-1", "dry-run migration staging snapshot")
	assertSidecarAbsent("ld-st", "st:st-stance-1", "reversible feature flags database toggles")
	assertSidecarAbsent("ld-ov", "ov:ov-pat-1", "postmortem timeline evidence root causes")

	if _, err := c.RestoreLiveDelta([]string{"pt-claim-1", "lr-rule-1", "st-stance-1", "ov-pat-1"}, "user", "restored during daily"); err != nil {
		t.Fatalf("RestoreLiveDelta sidecars: %v", err)
	}
	assertSidecarPresent("ld-pt-restored", "pt:pt-claim-1")
	assertSidecarPresent("ld-led-restored", "led:lr-rule-1")
	assertSidecarPresent("ld-st-restored", "st:st-stance-1")
	assertSidecarPresent("ld-ov-restored", "ov:ov-pat-1")
}

func TestRecallWithdrawal_ConcurrentRebuildAndInvalidationRace(t *testing.T) {
	state := &store.State{
		Entries: map[string]*entry.Entry{
			"wf-race-target": {
				ID: "wf-race-target", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "queue saturation drill", WorkflowKind: "action_flow",
				Text:       "Queue saturation drill for consumer lag spikes",
				Steps:      []string{"check partition lag", "pause noisy producers", "drain backlog safely"},
				ActiveDays: []string{"2026-12-10", "2026-12-15"}, Sessions: 2, Count: 3, Pinned: true,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"wf-race-keep": {
				ID: "wf-race-keep", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "queue saturation drill", WorkflowKind: "action_flow",
				Text:       "Baseline queue saturation checklist for consumer lag alerts",
				Steps:      []string{"verify broker health", "inspect dead-letter volume"},
				ActiveDays: []string{"2026-12-11", "2026-12-16"}, Sessions: 2, Count: 2,
				Last: "2026-12-23", Updated: "2026-12-23T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
			},
			"tp-race-target": {
				ID: "tp-race-target", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Object: "cli:git", Pitfall: "detached head rebase abort needed",
				Fix:    "check git status and abort rebase before switching branches",
				Pinned: true, ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
			},
		},
	}

	a, _, c, _ := newWithdrawalTestApp(t, state)
	snapState := c.Live.Snapshot().State
	a.rebuildRecallIndexAfterPublish(snapState)

	// Part A: Deterministic interleaving proving an in-flight rebuild started BEFORE
	// invalidation cannot store its stale index back over a newer index after invalidation.
	entered := make(chan struct{})
	release := make(chan struct{})
	var paused atomic.Bool
	a.onBeforeStoreRecallIndex = func() {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}

	staleRebuildDone := make(chan struct{})
	go func() {
		defer close(staleRebuildDone)
		a.rebuildRecallIndexAfterPublish(snapState)
	}()

	<-entered
	// Invalidate while stale rebuild is paused right before storeRecallIndex.
	if _, err := c.MarkWrongLiveDelta([]string{"wf-race-target"}, "user", "race withdraw"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	// Run a fresh rebuild at the post-invalidation generation (excludes wf-race-target).
	a.rebuildRecallIndexAfterPublish(snapState)
	freshIdx := a.recallIndex.Load()
	if freshIdx == nil {
		t.Fatal("expected fresh index after post-invalidation rebuild")
	}
	for _, it := range freshIdx.ItemsView() {
		if it.ID == "wf-race-target" {
			t.Fatal("fresh index should already exclude wf-race-target")
		}
	}

	// Now allow the stale in-flight rebuild to attempt storeRecallIndex.
	close(release)
	<-staleRebuildDone
	a.onBeforeStoreRecallIndex = nil

	afterIdx := a.recallIndex.Load()
	if afterIdx != freshIdx {
		t.Fatal("in-flight stale rebuild must not overwrite newer recallIndex after invalidation")
	}
	for _, it := range afterIdx.ItemsView() {
		if it.ID == "wf-race-target" {
			t.Fatal("stale rebuild resurrected wf-race-target into stored recallIndex")
		}
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "race-det-check", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "queue saturation drill consumer lag",
	}); recallHasID(resp, "wf-race-target") {
		t.Fatalf("wf-race-target must not be recalled after stale rebuild finishes: %+v", resp.Items)
	}

	// Part B: Concurrent -race stress across rebuild, invalidation/restore, and all four recall triggers.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			a.rebuildRecallIndexAfterPublish(snapState)
		}
		close(stop)
	}()
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				_, _ = c.RestoreLiveDelta([]string{"wf-race-target", "tp-race-target"}, "user", "cycle")
			} else {
				_, _ = c.MarkWrongLiveDelta([]string{"wf-race-target", "tp-race-target"}, "user", "cycle")
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			sid := fmt.Sprintf("race-s-%d", i)
			switch i % 4 {
			case 0:
				_ = callMemoryRecallTest(t, a, memsrc.RecallRequest{
					SessionID: sid, Trigger: memsrc.RecallTriggerTurnOpen,
					Domain: "work", TaskType: "incident_debug", Query: "queue saturation drill",
				})
			case 1:
				_ = callMemoryRecallTest(t, a, memsrc.RecallRequest{
					SessionID: sid, Trigger: memsrc.RecallTriggerPhaseShift,
					Domain: "work", TaskType: "incident_debug", Query: "queue saturation drill",
				})
			case 2:
				_ = callMemoryRecallTest(t, a, memsrc.RecallRequest{
					SessionID: sid, Trigger: memsrc.RecallTriggerToolError,
					Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "detached_head_rebase_abort_needed",
				})
			case 3:
				_ = callMemoryRecallTest(t, a, memsrc.RecallRequest{
					SessionID: sid, Trigger: memsrc.RecallTriggerMissRetry,
					Domain: "work", ItemIDs: []string{"wf-race-target", "tp-race-target"},
				})
			}
		}
	}()
	wg.Wait()

	// After a final withdrawal, subsequent recalls across all four triggers must never return the withdrawn targets.
	if _, err := c.MarkWrongLiveDelta([]string{"wf-race-target", "tp-race-target"}, "user", "final withdraw"); err != nil {
		t.Fatalf("final MarkWrongLiveDelta: %v", err)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "final-turn", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "queue saturation drill",
	}); recallHasID(resp, "wf-race-target") {
		t.Fatalf("final turn_open returned withdrawn wf-race-target: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "final-tool", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "detached_head_rebase_abort_needed",
	}); recallHasID(resp, "tp-race-target") {
		t.Fatalf("final tool_error returned withdrawn tp-race-target: %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "final-miss", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-race-target", "tp-race-target"},
	}); recallHasID(resp, "wf-race-target") || recallHasID(resp, "tp-race-target") {
		t.Fatalf("final miss_retry returned withdrawn items: %+v", resp.Items)
	}
}

// MF-1 regression: unrelated concurrent invalidateMemoryCaches (such as async
// wirePlaces refresh or post-Publish invalidations) during hot-index build must
// NOT drop the built index or leave a.recallIndex nil.
func TestRecallWithdrawal_UnrelatedInvalidationDoesNotDropHotIndex(t *testing.T) {
	state := &store.State{
		Entries: map[string]*entry.Entry{
			"wf-mf1": {
				ID: "wf-mf1", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "hot index persistence check", WorkflowKind: "action_flow",
				Steps:      []string{"check startup publish", "retain hot index"},
				ActiveDays: []string{"2026-12-10", "2026-12-15"}, Sessions: 2, Count: 2, Pinned: true,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		},
	}
	a, _, c, _ := newWithdrawalTestApp(t, state)
	snapState := c.Live.Snapshot().State
	if a.recallIndex.Load() != nil {
		t.Fatal("expected recallIndex to start nil before rebuild")
	}

	// Simulate an unrelated invalidation (e.g. async wirePlaces refresh) landing
	// right before storeRecallIndex commits the initial startup build.
	var invalidated atomic.Bool
	a.onBeforeStoreRecallIndex = func() {
		if invalidated.CompareAndSwap(false, true) {
			a.invalidateMemoryCaches("wire_places")
		}
	}
	a.rebuildRecallIndexAfterPublish(snapState)
	a.onBeforeStoreRecallIndex = nil

	if a.recallIndex.Load() == nil {
		t.Fatal("MF-1: unrelated cache invalidation during build must not leave recallIndex nil")
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "mf1-after-startup", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "hot index persistence check",
	}); !recallHasID(resp, "wf-mf1") {
		t.Fatalf("expected wf-mf1 from retained hot index: %+v", resp.Items)
	}

	// Also verify fail-closed behavior when derived is nil.
	if _, ok := validateHotRecallItem(RecallProjectionInputs{State: snapState}, nil, false, memsrc.RecallItem{ID: "wf-mf1"}); ok {
		t.Fatal("validateHotRecallItem must fail closed when derived is nil")
	}
}

// MF-2 regression: when idle (daily curation NOT running), restoring or marking
// right a previously withdrawn tool_pitfall via act:restore, mark->right, or
// mem:confirm must immediately make tool_error recall it BEFORE any async
// hot-index rebuild runs.
func TestRecallWithdrawal_IdleToolErrorRestoreBeforeIndexRebuild(t *testing.T) {
	makeState := func(deleted, wrong bool) *store.State {
		var verdicts []entry.Verdict
		if wrong {
			verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-12-24T10:00:00Z", By: "user", Note: "temp"}}
		}
		return &store.State{
			Entries: map[string]*entry.Entry{
				"tp-idle": {
					ID: "tp-idle", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
					Object:     "cli:git",
					Pitfall:    "lock file exists in git directory",
					Fix:        "confirm no active git process and remove index.lock",
					Pinned:     true,
					Deleted:    deleted,
					ActiveDays: []string{"2026-12-11", "2026-12-18"},
					Sessions:   2,
					Count:      2, // count=2 so 1 wrong verdict would hit 1/3=0.33 >= 0.3 if AgainstCount were not reset
					Last:       "2026-12-24",
					Updated:    "2026-12-24T09:00:00Z",
					Verdicts:   verdicts,
					Evidence:   []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
				},
			},
		}
	}

	runCase := func(t *testing.T, name string, deleted, wrong bool, restoreFn func(a *app, c *curate.Curator)) {
		t.Helper()
		a, _, c, _ := newWithdrawalTestApp(t, makeState(deleted, wrong))
		// Build hot index while tp-idle is withdrawn so tp-idle is absent from hot index.
		a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
		staleIdx := a.recallIndex.Load()
		if staleIdx == nil {
			t.Fatal("expected hot index")
		}
		for _, it := range staleIdx.ItemsView() {
			if it.ID == "tp-idle" {
				t.Fatalf("[%s] tp-idle should not be in withdrawn hot index", name)
			}
		}

		// Suppress async warm/rebuild workers so we deterministically exercise the window
		// BEFORE hot-index rebuild completes.
		a.pubMu.Lock()
		a.pubClosed = true
		a.pubMu.Unlock()

		// Perform idle restore/confirm WITHOUT running async hot-index rebuild.
		restoreFn(a, c)
		if a.recallIndex.Load() != staleIdx {
			t.Fatalf("[%s] hot index should still be the pre-rebuild index", name)
		}

		resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: "idle-restore-" + name, Trigger: memsrc.RecallTriggerToolError,
			Domain: "work", ToolScopes: []string{"cli:git"}, ErrorSig: "lock_file_exists_in_git_directory",
		})
		if !recallHasID(resp, "tp-idle") {
			t.Fatalf("[%s] MF-2: tool_error must immediately recall tp-idle after idle restore before hot-index rebuild, got %+v", name, resp.Items)
		}
	}

	t.Run("act_restore_idle", func(t *testing.T) {
		runCase(t, "act_restore_idle", true, false, func(a *app, _ *curate.Curator) {
			pg := page{}
			if _, handled, err := a.v4Action(context.Background(), &pg, "act:restore:tp-idle", nil, tr{}); err != nil || !handled {
				t.Fatalf("act:restore: handled=%v err=%v", handled, err)
			}
		})
	})

	t.Run("mark_right_idle", func(t *testing.T) {
		runCase(t, "mark_right_idle", false, true, func(a *app, _ *curate.Curator) {
			pg := page{}
			if _, handled, err := a.v4Action(context.Background(), &pg, "mark", map[string]string{"m:tp-idle": curate.ActRight}, tr{}); err != nil || !handled {
				t.Fatalf("mark right: handled=%v err=%v", handled, err)
			}
		})
	})

	t.Run("mem_confirm_idle", func(t *testing.T) {
		runCase(t, "mem_confirm_idle", false, true, func(a *app, _ *curate.Curator) {
			res, err := a.homeAction(context.Background(), &ext.UIRequest{
				UIParams: wire.UIParams{
					Action:    "mem:confirm",
					State:     ext.EncodeState(page{Open: "e:tp-idle"}),
					UIVersion: 6,
				},
			})
			if err != nil {
				t.Fatalf("mem:confirm homeAction: %v", err)
			}
			if res == nil {
				t.Fatal("mem:confirm returned nil ActionResult")
			}
		})
	})
}

// PRE-1 regression: calling enkeep_mark_wrong while idle with prefixed sidecar
// recall IDs (pt:, led:, st:, ov:, graph:) must persist tombstones so they stay
// withdrawn after Publish/Truncate, and unsupported/unknown IDs must return an
// error instead of silently succeeding and truncating LiveDelta.
func TestRecallWithdrawal_MarkWrongTool_IdleSidecarsAndUnknownIDs(t *testing.T) {
	state := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:dana": {Person: "person:dana", Name: "Dana Brooks"},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-dana":  {ID: "n-dana", Type: "person", Name: "Dana Brooks", Refs: []string{"person:dana"}},
				"n-orion": {ID: "n-orion", Type: "project", Name: "Orion Mesh"},
			},
			Assertions: map[string]*store.Assertion{
				"ga-dana-orion": {
					ID: "ga-dana-orion", S: "n-dana", P: "maintains", O: "n-orion",
					Status: "active", Source: "user", Confidence: "high", Observed: "2026-12-20",
				},
			},
		},
		Entries: map[string]*entry.Entry{},
	}
	a, _, c, dir := newWithdrawalTestApp(t, state)

	// Portrait claim.
	pt := portrait.New("en")
	for i := range pt.Sections {
		if pt.Sections[i].Dimension == entry.PortraitDimThinkingDecision {
			pt.Sections[i].Claims = []portrait.PortraitClaim{{
				ID: "pt-idle-1", Dimension: entry.PortraitDimThinkingDecision,
				Text: "Verify canary rollback duration before expanding rollout scope", Status: entry.PortraitStatusConfirmed,
				UpdatedAt: "2026-12-24T00:00:00Z",
			}}
		}
	}
	if _, _, _, err := portrait.SaveBytes(dir, pt); err != nil {
		t.Fatalf("portrait.SaveBytes: %v", err)
	}
	a.setPortraitLocal(pt)

	// Ledger rule.
	ledHolder, err := ledger.Open(dir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	a.ledMu.Lock()
	a.led = ledHolder
	a.ledMu.Unlock()
	if err := ledHolder.Update(func(ls *ledger.State) (bool, error) {
		if ls.Rules == nil {
			ls.Rules = map[string]*ledger.LedgerRule{}
		}
		ls.Rules["lr-idle-1"] = &ledger.LedgerRule{
			ID: "lr-idle-1", Kind: ledger.KindRule, Status: ledger.StatusActive,
			Scope: "project:orion", Situation: "schema rollout",
			Text: "Run staging backfill dry-run before applying migration", EvidenceCount: 3,
			DistinctDays: []string{"2026-12-10", "2026-12-15"}, LastEvidenceAt: "2026-12-24", ConfirmedBy: "user",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ledger update: %v", err)
	}

	// Stance.
	c.Cfg.StanceLayer = curate.StanceLayerOn
	stState := stance.NewState()
	stState.Records["st-idle-1"] = &stance.Record{
		ID: "st-idle-1", Layer: stance.LayerDomainPrinciple, Domain: stance.DomainGeneral,
		Topic: "release gating", StanceSummary: "Prefer staged feature flags over irreversible cutovers.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-24T00:00:00Z",
		SourceRefs: []stance.SourceRef{{
			Source: "S1", Ref: "chat/1", Day: "2026-12-20",
			Quote: "staged feature flags", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true,
		}},
	}
	if err := stance.SaveAtomic(dir, stState); err != nil {
		t.Fatalf("stance.SaveAtomic: %v", err)
	}
	c.Publish()

	// Overview pattern.
	ovHolder, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	a.ov = ovHolder
	if err := ovHolder.Update(func(ov *overview.State) (bool, error) {
		if ov.Patterns == nil {
			ov.Patterns = map[string]*overview.Pattern{}
		}
		ov.Patterns["ov-idle-1"] = &overview.Pattern{
			ID: "ov-idle-1", Kind: overview.KindContract, Lifecycle: overview.Core, Dimension: "decision",
			Situation: "incident review", Choice: "Record root cause timeline before closing tickets",
			SourcesCount: 3, ScenesCount: 3, UpdatedAt: "2026-12-24T00:00:00Z", LastEvidence: "2026-12-24",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("overview update: %v", err)
	}
	a.invalidateMemoryCaches("seed_pre1")
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	staleIdx := a.recallIndex.Load()

	// Baseline: all five prefixed sidecar IDs are recallable via miss_retry(item_ids).
	allSidecarIDs := []string{"pt:pt-idle-1", "led:lr-idle-1", "st:st-idle-1", "ov:ov-idle-1", "graph:ga-dana-orion"}
	for _, sid := range allSidecarIDs {
		resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: "pre1-base-" + sid, Trigger: memsrc.RecallTriggerMissRetry,
			Domain: "general", ItemIDs: []string{sid},
		})
		if !recallHasID(resp, sid) {
			t.Fatalf("baseline missing sidecar %s: %+v", sid, resp.Items)
		}
	}

	// Mark all five sidecar IDs wrong via enkeep_mark_wrong while idle (no hot-index rebuild).
	rawArgs, _ := json.Marshal(map[string]any{"ids": allSidecarIDs, "reason": "stale sidecar fact"})
	outText, err := a.markWrongTool(context.Background(), rawArgs)
	if err != nil {
		t.Fatalf("markWrongTool idle sidecars failed: %v (out=%q)", err, outText)
	}
	if a.recallIndex.Load() != staleIdx {
		t.Fatal("hot index should remain unchanged while verifying immediate withdrawal")
	}
	for _, sid := range allSidecarIDs {
		resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
			SessionID: "pre1-after-" + sid, Trigger: memsrc.RecallTriggerMissRetry,
			Domain: "general", ItemIDs: []string{sid},
		})
		if recallHasID(resp, sid) {
			t.Fatalf("PRE-1: idle markWrongTool must keep sidecar %s withdrawn after publish/truncate, got %+v", sid, resp.Items)
		}
	}

	// Unsupported / unknown ID must return an explicit error and must NOT be marked applied or truncated.
	rawUnknown, _ := json.Marshal(map[string]any{"ids": []string{"unknown-item-xyz"}, "reason": "does not exist"})
	if text, err := a.markWrongTool(context.Background(), rawUnknown); err == nil {
		t.Fatalf("PRE-1: unsupported/unknown ID must return error, got text=%q", text)
	}
	pending, _ := c.St.LiveDelta().PendingUpTo()
	foundPending := false
	for _, ev := range pending {
		for _, tid := range ev.TargetIDs {
			if tid == "unknown-item-xyz" {
				foundPending = true
				if c.St.S.AppliedLiveDelta[ev.EventID] != "" {
					t.Fatalf("PRE-1: unpersisted event %s must not be marked applied in AppliedLiveDelta", ev.EventID)
				}
			}
		}
	}
	if !foundPending {
		t.Fatal("PRE-1: unpersisted LiveDelta event must not be truncated")
	}
}

// Guard against regression of storeRecallDerived generation check.
func TestRecallWithdrawal_StaleDerivedDoesNotOverwriteAfterInvalidation(t *testing.T) {
	state := &store.State{
		Entries: map[string]*entry.Entry{
			"wf-der": {
				ID: "wf-der", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "derived cache race", WorkflowKind: "action_flow",
				Steps:      []string{"check cache gen", "drop stale derived"},
				ActiveDays: []string{"2026-12-10", "2026-12-15"}, Sessions: 2, Count: 2, Pinned: true,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		},
	}
	a, _, c, _ := newWithdrawalTestApp(t, state)
	snap := c.Live.Snapshot()
	in, stancesGen := a.recallProjectionInputs(a.effectiveState(snap.State))
	oldGen := a.memCacheGeneration()

	var invalidated atomic.Bool
	a.onBeforeStoreRecallDerived = func() {
		if invalidated.CompareAndSwap(false, true) {
			a.invalidateMemoryCaches("derived_race")
		}
	}
	_ = a.recallDerivedFor(in, stancesGen, oldGen)
	a.onBeforeStoreRecallDerived = nil

	if a.recallDerived.Load() != nil {
		t.Fatal("stale recallDerived must not be stored after memCache.gen advanced")
	}
}

// Regression: rules/pitfalls backed solely by bot-role evidence (regardless of
// casing/whitespace) must be treated as AssistantOnly and excluded across all
// four recall triggers; once a user self-evidence item is present alongside the
// bot evidence, they become recallable as usual.
func TestRecallWithdrawal_BotOnlyEvidenceBlockedUntilUserSelfAdded(t *testing.T) {
	makeState := func(includeUserSelf bool) *store.State {
		wfEvs := []entry.Evidence{
			{Role: " Bot ", Day: "2026-12-10"},
			{Role: "bot", Day: "2026-12-16"},
		}
		tpEvs := []entry.Evidence{
			{Role: " BOT ", Day: "2026-12-11"},
			{Role: "bot", Day: "2026-12-17"},
		}
		if includeUserSelf {
			wfEvs = append(wfEvs, entry.Evidence{Role: "user", Who: entry.WhoSelf, Day: "2026-12-18"})
			tpEvs = append(tpEvs, entry.Evidence{Role: "user", Who: entry.WhoSelf, Day: "2026-12-18"})
		}
		return &store.State{
			Entries: map[string]*entry.Entry{
				"wf-bot-only": {
					ID: "wf-bot-only", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
					TaskType: "incident_debug", TaskHint: "staging rollout checklist", WorkflowKind: "action_flow",
					Steps:      []string{"check staging pod logs", "verify canary metrics before rollout"},
					ActiveDays: []string{"2026-12-10", "2026-12-16"},
					Sessions:   2,
					Count:      3,
					Last:       "2026-12-24",
					Updated:    "2026-12-24T09:00:00Z",
					Evidence:   wfEvs,
				},
				"tp-bot-only": {
					ID: "tp-bot-only", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
					Object:     "cli:kubectl",
					Pitfall:    "context deadline exceeded during cluster rollout",
					Fix:        "verify kubeconfig context before retrying rollout",
					ActiveDays: []string{"2026-12-11", "2026-12-17"},
					Sessions:   2,
					Count:      3,
					Last:       "2026-12-24",
					Updated:    "2026-12-24T09:00:00Z",
					Evidence:   tpEvs,
				},
			},
		}
	}

	// Phase 1: bot-only evidence -> must NOT be returned across all four triggers.
	a, _, c, _ := newWithdrawalTestApp(t, makeState(false))
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "bot-only-1", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "staging rollout checklist",
	}); recallHasID(resp, "wf-bot-only") {
		t.Fatalf("turn_open must not return bot-only rule, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "bot-only-2", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "incident_debug", Query: "verify canary metrics before rollout",
	}); recallHasID(resp, "wf-bot-only") {
		t.Fatalf("phase_shift must not return bot-only rule, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "bot-only-3", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", TaskType: "incident_debug", Query: "staging rollout checklist",
		ItemIDs: []string{"wf-bot-only"},
	}); recallHasID(resp, "wf-bot-only") {
		t.Fatalf("miss_retry must not return bot-only rule, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a, memsrc.RecallRequest{
		SessionID: "bot-only-4", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:kubectl"}, ErrorSig: "context_deadline_exceeded_during_cluster_rollout",
	}); recallHasID(resp, "tp-bot-only") {
		t.Fatalf("tool_error must not return bot-only pitfall, got %+v", resp.Items)
	}

	// Phase 2: add user self evidence alongside bot evidence -> all four triggers must return them.
	a2, _, c2, _ := newWithdrawalTestApp(t, makeState(true))
	a2.rebuildRecallIndexAfterPublish(c2.Live.Snapshot().State)

	if resp := callMemoryRecallTest(t, a2, memsrc.RecallRequest{
		SessionID: "bot-plus-user-1", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "staging rollout checklist",
	}); !recallHasID(resp, "wf-bot-only") {
		t.Fatalf("turn_open must return rule once user self evidence is added, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a2, memsrc.RecallRequest{
		SessionID: "bot-plus-user-2", Trigger: memsrc.RecallTriggerPhaseShift,
		Domain: "work", TaskType: "incident_debug", Query: "verify canary metrics before rollout",
	}); !recallHasID(resp, "wf-bot-only") {
		t.Fatalf("phase_shift must return rule once user self evidence is added, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a2, memsrc.RecallRequest{
		SessionID: "bot-plus-user-3", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", TaskType: "incident_debug", Query: "staging rollout checklist",
		ItemIDs: []string{"wf-bot-only"},
	}); !recallHasID(resp, "wf-bot-only") {
		t.Fatalf("miss_retry must return rule once user self evidence is added, got %+v", resp.Items)
	}
	if resp := callMemoryRecallTest(t, a2, memsrc.RecallRequest{
		SessionID: "bot-plus-user-4", Trigger: memsrc.RecallTriggerToolError,
		Domain: "work", ToolScopes: []string{"cli:kubectl"}, ErrorSig: "context_deadline_exceeded_during_cluster_rollout",
	}); !recallHasID(resp, "tp-bot-only") {
		t.Fatalf("tool_error must return pitfall once user self evidence is added, got %+v", resp.Items)
	}
}

func build60kBenchmarkFixture(b *testing.B) (*store.State, RecallProjectionInputs, *recallSnapshotDerived, *memsrc.RecallIndex) {
	b.Helper()
	const totalEntries = 60000
	entries := make(map[string]*entry.Entry, totalEntries)
	contacts := map[string]*entry.Contact{
		"person:p-0": {Person: "person:p-0", Name: "Jordan Lee"},
		"person:p-1": {Person: "person:p-1", Name: "Taylor Kim"},
	}

	// Populate enough high-quality items to fill every hot-index bucket to capacity:
	// 60 workflow + 40 tool + 32 stance + 24 rule + 40 entity + 32 person = 228 items.
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("wf-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: fmt.Sprintf("service_%03d triage", i), WorkflowKind: "action_flow",
			Steps:      []string{fmt.Sprintf("check service_%03d metrics", i), "isolate root cause"},
			ActiveDays: []string{"2026-12-10", "2026-12-15"}, Sessions: 2, Count: 3, Pinned: true,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("tp-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
			Object:     "cli:git",
			Pitfall:    fmt.Sprintf("not a git repository error_case_%03d", i),
			Fix:        fmt.Sprintf("run git -C repo_root for case_%03d", i),
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 3, Pinned: true,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
		}
	}
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("ef-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
			Object:     fmt.Sprintf("project:proj_%03d", i),
			Text:       fmt.Sprintf("Project proj_%03d deploys through regional pipeline_%03d", i, i),
			ActiveDays: []string{"2026-12-12", "2026-12-18"}, Sessions: 2, Count: 3, Pinned: true,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"}},
		}
	}
	for i := 0; i < 32; i++ {
		id := fmt.Sprintf("pp-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.People, Part: entry.PartFact, Status: entry.Stable, Domain: entry.Work,
			Person:     "person:p-0",
			Text:       fmt.Sprintf("Jordan Lee coordinates release train_%03d", i),
			ActiveDays: []string{"2026-12-12", "2026-12-18"}, Sessions: 2, Count: 3, Pinned: true,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"}},
		}
	}
	for i := len(entries); i < totalEntries; i++ {
		id := fmt.Sprintf("bg-%05d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Candidate, Domain: entry.Work,
			Text: fmt.Sprintf("Background synthetic record %05d for store sizing", i),
			Last: "2026-12-01",
		}
	}

	led := &ledger.State{Rules: make(map[string]*ledger.LedgerRule, 24)}
	for i := 0; i < 24; i++ {
		id := fmt.Sprintf("lr-%03d", i)
		led.Rules[id] = &ledger.LedgerRule{
			ID: id, Kind: ledger.KindRule, Status: ledger.StatusHard, Scope: "project:core",
			Situation: fmt.Sprintf("review_%03d", i), Text: fmt.Sprintf("Verify automated checks for rule_%03d", i),
			EvidenceCount: 3, DistinctDays: []string{"2026-12-10", "2026-12-15"}, LastEvidenceAt: "2026-12-24", ConfirmedBy: "user",
		}
	}
	stances := make([]entry.StanceExportView, 0, 32)
	for i := 0; i < 32; i++ {
		stances = append(stances, entry.StanceExportView{
			ID: fmt.Sprintf("st-%03d", i), Layer: "domain_principle", Domain: "general",
			Topic: fmt.Sprintf("architecture_%03d", i), Text: fmt.Sprintf("Prefer modular boundaries for topic_%03d", i),
			Confidence: "high", Status: "active", RecordStatus: "active", SpeakerVerified: true, UpdatedAt: "2026-12-24T00:00:00Z",
		})
	}

	st := &store.State{Entries: entries, Contacts: contacts}
	in := RecallProjectionInputs{State: st, Ledger: led, Stances: stances}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st, ledger: led, stancesLen: len(stances)})
	opts := memsrc.DefaultRecallIndexOptions()
	opts.IncludesSidecars = true
	opts.NowDay = "2026-12-25"
	idx := buildRecallIndexWithDerived(in, derived, opts)
	return st, in, derived, idx
}

func BenchmarkRecallHotValidation_60kStateFullIndex(b *testing.B) {
	_, in, derived, idx := build60kBenchmarkFixture(b)
	hotItems := idx.ItemsView()
	b.Logf("60k state benchmark: entries=%d hot_items=%d est_bytes=%d", len(in.State.Entries), len(hotItems), idx.Stats().EstimatedBytes)

	inWithTS := in
	inWithTS.Tombstones = []entry.LineageTombstone{{
		LedgerRef:       "lr-nonmatch",
		EvidenceIDs:     []string{"nonmatch-id"},
		TextFingerprint: "synthetic withdrawn fingerprint",
		MarkedAt:        "2026-12-25T00:00:00Z",
	}}

	b.Run("ValidateHotOnly_0Tombstones", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			kept := 0
			for _, it := range hotItems {
				if _, ok := validateHotRecallItem(in, derived, false, it); ok {
					kept++
				}
			}
			if kept == 0 {
				b.Fatal("unexpected empty validation result")
			}
		}
	})

	b.Run("ValidateHotOnly_With1Tombstone", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			kept := 0
			for _, it := range hotItems {
				if _, ok := validateHotRecallItem(inWithTS, derived, false, it); ok {
					kept++
				}
			}
			if kept == 0 {
				b.Fatal("unexpected empty validation result")
			}
		}
	})

	toolReq := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerToolError, Domain: "work",
		ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository_error_case_000",
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	b.Run("SelectToolError_Baseline_NoFilter", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp := memsrc.SelectRecallWithFilter(toolReq, idx, nil, nil, nil, nil, now)
			if len(resp.Items) == 0 {
				b.Fatal("expected tool_error hit")
			}
		}
	})

	b.Run("SelectToolError_WithLiveValidation", func(b *testing.B) {
		filterHot := func(it memsrc.RecallItem) (memsrc.RecallItem, bool) {
			return validateHotRecallItem(in, derived, false, it)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp := memsrc.SelectRecallWithFilter(toolReq, idx, filterHot, nil, nil, nil, now)
			if len(resp.Items) == 0 {
				b.Fatal("expected tool_error hit")
			}
		}
	})

	b.Run("SelectToolError_WithLiveValidation_1Tombstone", func(b *testing.B) {
		filterHot := func(it memsrc.RecallItem) (memsrc.RecallItem, bool) {
			return validateHotRecallItem(inWithTS, derived, false, it)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp := memsrc.SelectRecallWithFilter(toolReq, idx, filterHot, nil, nil, nil, now)
			if len(resp.Items) == 0 {
				b.Fatal("expected tool_error hit")
			}
		}
	})

	turnReq := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: "work",
		TaskType: "incident_debug", Query: "service_000 metrics isolate root cause",
	}
	b.Run("SelectTurnOpen_Baseline_NoFilter", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp := memsrc.SelectRecallWithFilter(turnReq, idx, nil, nil, nil, nil, now)
			if len(resp.Items) == 0 {
				b.Fatal("expected turn_open hit")
			}
		}
	})

	b.Run("SelectTurnOpen_WithLiveValidation", func(b *testing.B) {
		filterHot := func(it memsrc.RecallItem) (memsrc.RecallItem, bool) {
			return validateHotRecallItem(in, derived, false, it)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp := memsrc.SelectRecallWithFilter(turnReq, idx, filterHot, nil, nil, nil, now)
			if len(resp.Items) == 0 {
				b.Fatal("expected turn_open hit")
			}
		}
	})
}
