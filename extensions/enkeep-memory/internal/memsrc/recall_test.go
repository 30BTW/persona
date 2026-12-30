package memsrc

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func TestNormalizeRecallKind(t *testing.T) {
	cases := map[string]string{
		"workflow_card":      "workflow_card",
		"interaction_scoped": "rule_scoped",
		"portrait_card":      "person_profile",
		"RULE_SCOPED":        "rule_scoped",
		"unknown_kind":       "unknown_kind",
		"  entity_fact  ":    "entity_fact",
	}
	for in, want := range cases {
		if got := NormalizeRecallKind(in); got != want {
			t.Errorf("NormalizeRecallKind(%q) = %q, want %q", in, got, want)
		}
	}
	if !ValidRecallKind("person_profile") || ValidRecallKind("nope") {
		t.Fatal("ValidRecallKind mismatch")
	}
}

func recentOpts() RecallIndexOptions {
	o := DefaultRecallIndexOptions()
	o.NowDay = "2026-12-24"
	return o
}

func TestSelectRecall_ToolErrorPreciseAndBlacklist(t *testing.T) {
	// Long antidote input (>=248 B) must be hard-capped to <=256 rendered.
	longFix := "run git with the explicit repository root flag and verify the working tree before retrying the nested subdirectory command path; " +
		"also confirm the remote and branch configuration and inspect the exact failing command output before applying any workaround so the " +
		"fix is reproducible across multiple independent sessions and hosts without relying on the current shell directory"
	if len(longFix) < 248 {
		t.Fatalf("test setup: longFix len=%d want >=248", len(longFix))
	}
	idx := BuildRecallIndex([]RecallSource{
		{
			ID: "t1", Kind: RecallKindToolPitfall, Facet: "tools", ToolScope: "cli:git",
			ErrorSigs: []string{"not a git repository"},
			Fix:       "run git with -C <repo-dir>", Pitfall: "git ran outside the worktree",
			LastDay: "2026-12-20", Sessions: 2,
		},
		{
			ID: "tlong", Kind: RecallKindToolPitfall, Facet: "tools", ToolScope: "shell:zsh",
			ErrorSigs: []string{"command not found"},
			Fix:       longFix, Pitfall: "login shell drops PATH",
			LastDay: "2026-12-21", Sessions: 2,
		},
		{
			ID: "t2", Kind: RecallKindToolPitfall, Facet: "tools", ToolScope: "mcp:persona:persona_tool_call",
			ErrorSigs: []string{"missing required argument"},
			Fix:       "platform fixes the schema", Pitfall: "protocol schema error",
			LastDay: "2026-12-20", Sessions: 3, UserCorrected: true,
		},
	}, recentOpts())

	// O(1) precise hit.
	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "not a git repository", SessionID: "s1"}, idx, nil, time.Now())
	if len(resp.Items) != 1 || resp.Items[0].ID != "t1" {
		t.Fatalf("want exactly t1, got %+v warnings=%v", resp.Items, resp.Warnings)
	}
	if resp.TotalBytes > RecallToolErrorItemMaxBytes {
		t.Fatalf("tool error bytes %d exceed hard %d", resp.TotalBytes, RecallToolErrorItemMaxBytes)
	}

	// Long antidote is unconditionally capped.
	respLong := SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"shell:zsh"}, ErrorSig: "command not found"}, idx, nil, time.Now())
	if len(respLong.Items) != 1 || respLong.Items[0].ID != "tlong" {
		t.Fatalf("want tlong, got %+v", respLong.Items)
	}
	for _, it := range respLong.Items {
		if b := RenderRecallItemBytes(it); b > RecallToolErrorItemMaxBytes {
			t.Fatalf("rendered tool item %d B > hard cap %d (doInstead=%d text=%d)", b, RecallToolErrorItemMaxBytes, len(it.DoInstead), len(it.Text))
		}
	}

	// Persona MCP scope is blacklisted even on exact signature.
	resp = SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"mcp:persona:persona_tool_call"}, ErrorSig: "missing required argument"}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("mcp persona error must be suppressed, got %+v", resp.Items)
	}

	// No match -> empty, never fuzzy.
	resp = SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "totally different signature"}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("unmatched tool error must be empty, got %+v", resp.Items)
	}
}

// buildDissimilarWorkflowSources creates five cards with disjoint vocabulary
// so pairwise bigram Jaccard stays below 0.55 and each card is ~180 B.
func buildDissimilarWorkflowSources() []RecallSource {
	steps := [][]string{
		{"collect read-only telemetry snapshots", "map dependency edges and invariants", "bisect the change window"},
		{"align stakeholder goals and non-goals", "enumerate architecture tradeoffs", "choose reversible rollout boundaries"},
		{"freeze the release candidate artifacts", "run staged migration checks", "verify rollback and sign off"},
		{"interview coordinate owners", "sequence cross-team handoffs", "track dependency blockers"},
		{"facilitate blameless retro timeline", "cluster recurrence patterns", "write actionable follow ups"},
	}
	hints := []string{"incident forensics", "design tradeoff", "ship rollout", "party coordination", "retro review"}
	out := make([]RecallSource, 0, 5)
	for i := 0; i < 5; i++ {
		out = append(out, RecallSource{
			ID: "wf-" + string(rune('a'+i)), Kind: RecallKindWorkflowCard, Facet: "workflow",
			TaskType:      []string{"incident_debug", "solution_design", "build_and_ship", "cross_party_coord", "review_and_retro"}[i],
			TaskHint:      hints[i],
			Steps:         steps[i],
			ActiveDays:    []string{"2026-12-10", "2026-12-12", "2026-12-15"},
			Sessions:      3,
			LastDay:       "2026-12-20",
			UserCorrected: true,
			Entities:      []string{"project:alpha-" + string(rune('a'+i))},
		})
	}
	return out
}

func TestSelectRecall_WorkflowBudgetAndTensionDowngrade(t *testing.T) {
	// Default broad options admit all five distinct task types.
	idxBroad := BuildRecallIndex(buildDissimilarWorkflowSources(), recentOpts())
	if idxBroad.Stats().WorkflowAdmitted != 5 {
		t.Fatalf("want 5 admitted dissimilar cards across task types, got %d reasons=%v", idxBroad.Stats().WorkflowAdmitted, idxBroad.Stats().WorkflowRejected)
	}
	// Pairwise similarity must be below dedup threshold.
	items := idxBroad.Items()
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if Jaccard := jaccardString(items[i].Text, items[j].Text); Jaccard >= RecallDedupJaccard {
				t.Fatalf("cards %d/%d too similar %.2f", i, j, Jaccard)
			}
		}
	}

	// Build five dissimilar cards eligible for the same incident_debug task so
	// budget arbitration itself (not task-type filtering) enforces the 3-item
	// regular ceiling and 1-item tension downgrade.
	sameTask := buildDissimilarWorkflowSources()
	for i := range sameTask {
		sameTask[i].TaskType = "incident_debug"
	}
	idx := BuildRecallIndex(sameTask, recentOpts())

	// Pure task_type recall tests the workflow budget cap (3 regular vs 1 under
	// tension) without free-text query filtering narrowing the 5 dissimilar cards.
	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", SessionID: "s"}, idx, nil, time.Now())
	if len(resp.Items) != RecallWorkflowMaxItems {
		t.Fatalf("regular workflow items = %d, want exactly %d: %+v", len(resp.Items), RecallWorkflowMaxItems, resp.Items)
	}
	if resp.TotalBytes > RecallDefaultTotalBytes {
		t.Fatalf("total %d > %d", resp.TotalBytes, RecallDefaultTotalBytes)
	}
	wb := 0
	for _, it := range resp.Items {
		if NormalizeRecallKind(it.Kind) == RecallKindWorkflowCard {
			wb += RenderRecallItemBytes(it)
		}
	}
	if wb > RecallWorkflowMaxBytes {
		t.Fatalf("workflow bytes %d > %d", wb, RecallWorkflowMaxBytes)
	}

	respT := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", TensionActive: true, SessionID: "s2"}, idx, nil, time.Now())
	wfT := 0
	for _, it := range respT.Items {
		if NormalizeRecallKind(it.Kind) == RecallKindWorkflowCard {
			wfT++
		}
	}
	if wfT != RecallWorkflowTensionMaxItems {
		t.Fatalf("tension workflow items = %d, want exactly 1: %+v", wfT, respT.Items)
	}
	for _, it := range respT.Items {
		if NormalizeRecallKind(it.Kind) == RecallKindWorkflowCard && RenderRecallItemBytes(it) > RecallWorkflowTensionMaxBytes {
			t.Fatalf("tension workflow bytes %d > %d", RenderRecallItemBytes(it), RecallWorkflowTensionMaxBytes)
		}
	}
}

func TestSelectRecall_AntiRepeatAndDedup(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{ID: "a", Kind: RecallKindWorkflowCard, Facet: "workflow", TaskType: "solution_design", TaskHint: "design",
			Steps: []string{"align goals", "map constraints", "draft options"}, ActiveDays: []string{"d1", "d2"}, Sessions: 2, LineageKey: "lin-1"},
		{ID: "b", Kind: RecallKindRuleScoped, Facet: "interaction", TaskType: "solution_design",
			Text: "align goals map constraints draft options", Choice: "align goals map constraints draft options",
			ActiveDays: []string{"d1", "d2"}, Sessions: 2, LineageKey: "lin-1"},
	}, recentOpts())

	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "solution_design"}, idx, nil, time.Now())
	ids := map[string]bool{}
	for _, it := range resp.Items {
		ids[it.ID] = true
	}
	if ids["a"] && ids["b"] {
		t.Fatalf("lineage duplicates both survived: %+v", resp.Items)
	}

	injected := map[string]struct{}{"a": {}}
	resp2 := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "solution_design", ExcludeIDs: []string{"b"}}, idx, injected, time.Now())
	for _, it := range resp2.Items {
		if it.ID == "a" || it.ID == "b" {
			t.Fatalf("injected/excluded item %s leaked", it.ID)
		}
	}
}

func TestDedup_HigherPriorityReplacesLowerBase(t *testing.T) {
	// Lower-priority entity first, higher-priority workflow second sharing a lineage.
	items := []RecallItem{
		{ID: "low", Kind: RecallKindEntityFact, Text: "shared lineage description alpha", LineageKey: "L", Rank: 700},
		{ID: "high", Kind: RecallKindWorkflowCard, Text: "shared lineage description alpha", LineageKey: "L", Rank: 700, Steps: []string{"one", "two"}},
	}
	tr := &RecallTrace{RejectReasons: map[string]int{}}
	out := dedupRecallItems(items, tr)
	if len(out) != 1 {
		t.Fatalf("want one survivor, got %d", len(out))
	}
	if out[0].ID != "high" || NormalizeRecallKind(out[0].Kind) != RecallKindWorkflowCard {
		t.Fatalf("higher-priority workflow must be the base, got %+v", out[0])
	}
	if len(out[0].Steps) != 2 {
		t.Fatalf("steps should be retained from winner")
	}
}

func TestRuleScore_NilTriggersWithProjects(t *testing.T) {
	it := RecallItem{ID: "x", Kind: RecallKindEntityFact, Rank: 700} // Triggers nil
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ruleScore panicked on nil Triggers: %v", r)
		}
	}()
	s := ruleScore(it, "", nil, nil, nil, []string{"alpha"})
	if s < 0 {
		t.Fatalf("score should be non-negative, got %d", s)
	}
}

func TestSelectRecall_DomainWall(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{ID: "h", Kind: RecallKindStanceTension, Facet: "judgement", Domain: "health", Text: "health observation card", Confirmed: true, ActiveDays: []string{"d1", "d2"}},
		{ID: "l", Kind: RecallKindPersonProfile, Facet: "persona", Domain: "life", Text: "private life preference card", Confirmed: true, ActiveDays: []string{"d1", "d2"}},
		{ID: "w", Kind: RecallKindWorkflowCard, Facet: "workflow", Domain: "work", TaskType: "incident_debug", Steps: []string{"s1", "s2"}, ActiveDays: []string{"d1", "d2"}},
	}, recentOpts())

	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, Domain: "work"}, idx, nil, time.Now())
	for _, it := range resp.Items {
		if it.Domain == "health" {
			t.Fatal("health item leaked")
		}
		if it.Domain == "life" {
			t.Fatal("life item leaked into work request")
		}
	}
	respPriv := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, Domain: "life", IsOwnerPrivateSpace: true}, idx, nil, time.Now())
	for _, it := range respPriv.Items {
		if it.Domain == "health" {
			t.Fatal("health leaked even in private space")
		}
	}
}

func TestSixGates_WorkflowRejectsWeakAndNoise(t *testing.T) {
	opts := recentOpts()
	bad := []RecallSource{
		{ID: "no-steps", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"only one"}, ActiveDays: []string{"d1", "d2"}},
		{ID: "bad-type", Kind: RecallKindWorkflowCard, TaskType: "unknown_bucket", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}},
		{ID: "single", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, Count: 1},
		{ID: "cron", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Flags: []string{"reason:v04_cron_prompt"}},
		{ID: "meta", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, SessionClasses: []string{"meta_dev"}},
		{ID: "dispatched", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, SessionClasses: []string{"dispatched_task"}},
		{ID: "scheduled", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, SessionClasses: []string{"scheduled"}},
		{ID: "ai-only", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, AssistantOnly: true},
		{ID: "health-cat", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Categories: []string{"health"}},
		{ID: "health-domain", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Domain: "health"},
		{ID: "counter-ratio", Kind: RecallKindWorkflowCard, TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Count: 1, CounterCount: 3},
	}
	idx := BuildRecallIndex(bad, opts)
	if idx.Stats().WorkflowAdmitted != 0 {
		t.Fatalf("all bad sources must be rejected, admitted=%d reasons=%v", idx.Stats().WorkflowAdmitted, idx.Stats().WorkflowRejected)
	}

	good := RecallSource{ID: "good", Kind: RecallKindWorkflowCard, TaskType: "solution_design", TaskHint: "design review",
		Steps: []string{"clarify goal", "enumerate constraints", "compare options"}, ActiveDays: []string{"2026-12-10", "2026-12-12"}, LastDay: "2026-12-20"}
	idx2 := BuildRecallIndex([]RecallSource{good}, opts)
	if idx2.Stats().WorkflowAdmitted != 1 {
		t.Fatalf("good card rejected: %v", idx2.Stats().WorkflowRejected)
	}
}

func TestSixGates_ToolScopeTTLConflictAndSecret(t *testing.T) {
	opts := recentOpts()
	bad := []RecallSource{
		{ID: "no-scope", Kind: RecallKindToolPitfall, Facet: "tools", Fix: "do x", Sessions: 2},
		{ID: "mcp", Kind: RecallKindToolPitfall, ToolScope: "mcp:persona:x", Fix: "do x", UserCorrected: true, LastDay: "2026-12-20"},
		{ID: "transient", Kind: RecallKindToolPitfall, ToolScope: "cli:git", Fix: "retry", Pitfall: "429 rate limit", LastDay: "2026-12-20", Sessions: 2},
		{ID: "weak", Kind: RecallKindToolPitfall, ToolScope: "shell:zsh", Fix: "use quotes", LastDay: "2026-12-20"},
		{ID: "stale", Kind: RecallKindToolPitfall, ToolScope: "host:remote", Fix: "use login shell", Sessions: 2, LastDay: "2026-09-01"},
		{ID: "secret", Kind: RecallKindToolPitfall, ToolScope: "cli:curl", Fix: "token=abc123secret value here", UserCorrected: true, LastDay: "2026-12-20"},
		{ID: "conflict", Kind: RecallKindToolPitfall, ToolScope: "cli:git", Fix: "use -C", Sessions: 3, LastDay: "2026-12-20", Count: 1, AgainstCount: 3},
	}
	idx := BuildRecallIndex(bad, opts)
	if idx.Stats().ToolAdmitted != 0 {
		t.Fatalf("bad tool pitfalls admitted=%d reasons=%v", idx.Stats().ToolAdmitted, idx.Stats().ToolRejected)
	}
}

func TestAgainstRatioFormula(t *testing.T) {
	cases := []struct {
		name string
		s    RecallSource
		want float64
	}{
		{"verdict wrong only", RecallSource{Count: 7, AgainstCount: 3}, 0.3},
		{"counters are opposition", RecallSource{Count: 1, CounterCount: 3}, 0.75},
		{"combined", RecallSource{Count: 6, AgainstCount: 1, CounterCount: 1}, 0.25},
		{"no samples", RecallSource{}, 0},
	}
	for _, c := range cases {
		if got := againstRatio(c.s); absFloat(got-c.want) > 1e-9 {
			t.Errorf("%s: ratio=%v want %v", c.name, got, c.want)
		}
	}
}

func absFloat(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func TestIndexCapacityHardCapsExact(t *testing.T) {
	// Opt-in FocusOnly mode enforces exact 20 workflow / 15 tool; default broad
	// options enforce exact 60 workflow / 40 tool.
	var wf, tl []RecallSource
	for i := 0; i < 80; i++ {
		wf = append(wf, RecallSource{
			ID: "wf" + itoaBench(i), Kind: RecallKindWorkflowCard, Facet: "workflow",
			TaskType: "incident_debug", Steps: []string{"alpha step", "beta step"},
			ActiveDays: []string{"d1", "d2"}, Sessions: 2, LastDay: "2026-12-20",
		})
	}
	for i := 0; i < 60; i++ {
		tl = append(tl, RecallSource{
			ID: "tp" + itoaBench(i), Kind: RecallKindToolPitfall, Facet: "tools",
			ToolScope: "cli:git", ErrorSigs: []string{"sig_" + itoaBench(i)},
			Fix: "fix it", Sessions: 2, LastDay: "2026-12-20",
		})
	}
	focus := recentOpts()
	focus.FocusOnly = true
	idx := BuildRecallIndex(append(wf, tl...), focus)
	if idx.Stats().WorkflowAdmitted != 20 {
		t.Fatalf("focus workflow admitted=%d want exactly 20", idx.Stats().WorkflowAdmitted)
	}
	if idx.Stats().ToolAdmitted != 15 {
		t.Fatalf("focus tool admitted=%d want exactly 15", idx.Stats().ToolAdmitted)
	}

	idxHard := BuildRecallIndex(append(wf, tl...), recentOpts())
	if idxHard.Stats().WorkflowAdmitted != 60 {
		t.Fatalf("default broad workflow admitted=%d want exactly 60", idxHard.Stats().WorkflowAdmitted)
	}
	if idxHard.Stats().ToolAdmitted != 40 {
		t.Fatalf("default broad tool admitted=%d want exactly 40", idxHard.Stats().ToolAdmitted)
	}
}

func TestOtherKindsHaveHardCapsAndGates(t *testing.T) {
	var srcs []RecallSource
	for i := 0; i < 40; i++ {
		srcs = append(srcs, RecallSource{ID: "st" + itoaBench(i), Kind: RecallKindStanceTension, Facet: "judgement",
			Text: "stance principle body " + itoaBench(i), Confirmed: true, ActiveDays: []string{"a", "b"}})
	}
	for i := 0; i < 40; i++ {
		srcs = append(srcs, RecallSource{ID: "en" + itoaBench(i), Kind: RecallKindEntityFact, Facet: "world",
			Text: "entity fact body " + itoaBench(i), Confirmed: true, ActiveDays: []string{"a", "b"}})
	}
	srcs = append(srcs, RecallSource{ID: "secret-other", Kind: RecallKindEntityFact, Facet: "world",
		Text: "password=hunter2 hidden", Confirmed: true, ActiveDays: []string{"a", "b"}})
	srcs = append(srcs, RecallSource{ID: "health-other", Kind: RecallKindRuleScoped, Facet: "interaction",
		Text: "health rule body", Domain: "health", Confirmed: true, ActiveDays: []string{"a", "b"}})
	idx := BuildRecallIndex(srcs, recentOpts())
	if idx.Stats().OtherAdmitted > RecallStanceHardCap+RecallRuleScopedHardCap+RecallEntityHardCap+RecallPersonHardCap {
		t.Fatalf("others %d exceed sum caps", idx.Stats().OtherAdmitted)
	}
	for _, it := range idx.Items() {
		if strings.Contains(strings.ToLower(it.Text), "hunter2") {
			t.Fatal("secret other-kind item leaked")
		}
		if it.Domain == "health" {
			t.Fatal("health other-kind item leaked")
		}
	}
}

func TestSceneParamHashIncludesNewFields(t *testing.T) {
	base := Params{Space: "work", Domain: "work", Query: "q"}
	h1 := sceneParamHash(base)
	h2 := sceneParamHash(Params{Space: "work", Domain: "work", Query: "q", TaskType: "incident_debug"})
	if h1 == h2 || h1 == "" || len(h1) != 12 {
		t.Fatalf("legacy hash=%q new=%q", h1, h2)
	}
	h3 := sceneParamHash(Params{Space: "work", TaskType: "incident_debug", Kinds: []string{"workflow_card"}})
	h4 := sceneParamHash(Params{Space: "work", TaskType: "incident_debug", Kinds: []string{"tool_pitfall"}})
	if h3 == h4 {
		t.Fatal("kinds must participate in hash")
	}
}

func TestSanitizeRoute_OFamilyTokens(t *testing.T) {
	for _, bad := range []string{"o1", "o3-mini", "openai/o5", "x/o2", "azure-o4", "gpt-4o", "claude-x"} {
		if _, ok := SanitizeRecallRefineRoute(bad); ok {
			t.Fatalf("route %q must be rejected", bad)
		}
	}
	for _, good := range []string{"gemini-2.5-flash", "local-flash", "auto_model/fast-model"} {
		if _, ok := SanitizeRecallRefineRoute(good); !ok {
			t.Fatalf("route %q should be allowed", good)
		}
	}
}

func jaccardString(a, b string) float64 {
	return norm.Jaccard(a, b)
}
