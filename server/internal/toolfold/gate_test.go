package toolfold

import (
	"slices"
	"testing"
)

// TestDecideFoldingWithoutSizesStillFolds is the supervisor's gate fix: when the caller does not supply per-tool
// sizes (in.sizes == nil), the budget exemption must not fire on a zero total; the scene core policy still folds.
func TestDecideFoldingWithoutSizesStillFolds(t *testing.T) {
	names := namesWithExtras(Core(SceneMain), "inbox_move", "computer_run", "mail_send", "secret_run")
	plan := Decide(NewInput(SceneMain, names, WithFolding(true))) // no WithSizes
	if !plan.Fold() {
		t.Fatal("missing sizes must not exempt the list from folding")
	}
	coreSet := toSet(Core(SceneMain))
	for i, name := range names {
		if got := plan.DeferAt(i); got == coreSet[name] {
			t.Errorf("without sizes: %s defer=%v, want defer=%v", name, got, !coreSet[name])
		}
	}
}

// TestDecideFoldingPartialSizesStillFolds: a size map that covers only some names cannot prove the list fits, so the
// list folds even if the measured total is small.
func TestDecideFoldingPartialSizesStillFolds(t *testing.T) {
	names := namesWithExtras(Core(SceneOrdinary), "inbox_move", "mail_send")
	sizes := map[string]int{}
	for _, n := range names[:3] { // only the first three names measured
		sizes[n] = 10
	}
	plan := Decide(NewInput(SceneOrdinary, names, WithFolding(true), WithSizes(sizes)))
	if !plan.Fold() {
		t.Fatal("partial size coverage must not exempt folding")
	}
}

// TestDecideFoldingFullCoverageWithinBudgetExempts: complete sizes whose total is at or under the scene budget
// keep every tool direct with Fold=false.
func TestDecideFoldingFullCoverageWithinBudgetExempts(t *testing.T) {
	names := []string{"ask_user", "todo_list", SettingsToolName}
	sizes := sizesMap(names, 100) // 300 bytes << Ordinary budget
	plan := Decide(NewInput(SceneOrdinary, names, WithFolding(true), WithDeferring(true), WithSizes(sizes)))
	if plan.Fold() {
		t.Fatal("fully covered list within budget must not fold")
	}
	for i := range names {
		if plan.DeferAt(i) {
			t.Errorf("within-budget list: %s deferred", names[i])
		}
	}
}

// TestDecideFoldingFullCoverageOverBudgetFolds: complete sizes over the budget engage the core policy.
func TestDecideFoldingFullCoverageOverBudgetFolds(t *testing.T) {
	names := namesWithExtras(Core(SceneAgent), "todo_repositories_get", "inbox_move", "computer_run")
	plan := Decide(NewInput(SceneAgent, names, WithFolding(true), WithSizes(sizesMap(names, 5000))))
	if !plan.Fold() {
		t.Fatal("fully covered list over budget must fold")
	}
}

func TestDecideFoldingAgentCommunicationConditionalInSceneAgent(t *testing.T) {
	names := namesWithExtras(Core(SceneAgent), "agent_communication", "todo_bind_thread", "todo_visual", "todo_repositories_get", "inbox_move")
	// Without peer/communication context, specialized tools including agent_communication stay folded.
	defaultPlan := Decide(NewInput(SceneAgent, names, WithFolding(true), WithSizes(sizesMap(names, 5000))))
	if !defaultPlan.Fold() {
		t.Fatal("default SceneAgent fixture should fold")
	}
	for _, name := range []string{"report_to_supervisor", "todo_decisions", "todo_decision_add"} {
		if defaultPlan.DeferAt(slices.Index(names, name)) {
			t.Errorf("default SceneAgent core tool %s must stay direct", name)
		}
	}
	for _, name := range []string{"agent_communication", "todo_bind_thread", "todo_visual", "todo_repositories_get", "inbox_move"} {
		if !defaultPlan.DeferAt(slices.Index(names, name)) {
			t.Errorf("default SceneAgent must fold %s", name)
		}
	}
	// With active peer/communication context, agent_communication is promoted direct while other specialized tools stay folded.
	peerPlan := Decide(NewInput(SceneAgent, names, WithFolding(true), WithPeerCommunication(true), WithSizes(sizesMap(names, 5000))))
	if !peerPlan.Fold() {
		t.Fatal("peer-context SceneAgent fixture should still fold non-core tools")
	}
	if peerPlan.DeferAt(slices.Index(names, "agent_communication")) {
		t.Fatal("agent_communication must stay direct in SceneAgent when WithPeerCommunication(true) is set")
	}
	for _, name := range []string{"todo_bind_thread", "todo_visual", "todo_repositories_get"} {
		if !peerPlan.DeferAt(slices.Index(names, name)) {
			t.Errorf("peer-context SceneAgent must keep %s folded", name)
		}
	}
	// Explicit fold override still wins over WithPeerCommunication(true).
	overridden := Decide(NewInput(SceneAgent, names, WithFolding(true), WithPeerCommunication(true),
		WithPinOverrides(nil, []string{"agent_communication"}), WithSizes(sizesMap(names, 5000))))
	if !overridden.DeferAt(slices.Index(names, "agent_communication")) {
		t.Fatal("explicit fold pin override must override WithPeerCommunication(true)")
	}
	// WithPeerCommunication(true) never fabricates agent_communication when it is absent from permitted names.
	withoutComm := namesWithExtras(Core(SceneAgent), "todo_bind_thread", "todo_visual", "inbox_move")
	noCommPlan := Decide(NewInput(SceneAgent, withoutComm, WithFolding(true), WithPeerCommunication(true), WithSizes(sizesMap(withoutComm, 5000))))
	if slices.Contains(noCommPlan.EagerNames(), "agent_communication") {
		t.Fatal("WithPeerCommunication must not fabricate an unpermitted agent_communication tool")
	}
}

// TestDecideFoldingHighSensitivityNeverEagerEvenWithAllSwitches: the hard invariant — a
// high-sensitivity tool is never direct in a folding
// plan even when TaskKernel/PageRoutine/Leader overrides are all on and a declaration callback is absent.
func TestDecideFoldingHighSensitivityNeverEagerEvenWithAllSwitches(t *testing.T) {
	s2 := []string{"secret_run", "computer_run", "browser_run", "iphone_do", "cloud_host_action",
		"model_probe", "machine_redeploy", "launcher_import", "skill_import"}
	names := namesWithExtras(Core(SceneMain), append(s2, "task_list", "task_create", SettingsToolName, "page")...)
	plan := Decide(NewInput(SceneMain, names,
		WithFolding(true), WithTaskKernel(true), WithPageRoutine(true), WithLeader(true),
		WithSizes(sizesMap(names, 3000))))
	if !plan.Fold() {
		t.Fatal("fixture should fold")
	}
	for _, name := range s2 {
		i := slices.Index(names, name)
		if i < 0 {
			t.Fatalf("fixture missing high-sensitivity tool %s", name)
		}
		if !plan.DeferAt(i) {
			t.Errorf("high-sensitivity tool %s must be deferred in the folding plan regardless of experiment switches", name)
		}
	}
	// The kernel's frequent task operations may be eager; that is unaffected by the high-sensitivity guard.
	for _, name := range []string{"task_list", "task_create"} {
		i := slices.Index(names, name)
		if plan.DeferAt(i) {
			t.Errorf("TaskKernel %s should remain eager", name)
		}
	}
}

// TestSearchEmptyQueryLimitContract pins the fixed sentinel behavior: limit <= 0 returns the full index; an
// explicit positive limit truncates the sorted rows to min(limit, len).
func TestSearchEmptyQueryLimitContract(t *testing.T) {
	entries := searchFixture() // 11 entries across groups
	all := Search(entries, "", nil, 0)
	if len(all) != len(entries) {
		t.Fatalf("limit 0 must return the full index: got %d want %d", len(all), len(entries))
	}
	three := Search(entries, "", nil, 3)
	if len(three) != 3 {
		t.Fatalf("explicit limit 3: got %d rows", len(three))
	}
	// Truncation keeps the deterministic group/name order of the full index.
	for i := range three {
		if three[i].Name() != all[i].Name() {
			t.Fatalf("truncated row %d = %s, want prefix of full index %s", i, three[i].Name(), all[i].Name())
		}
	}
	// A limit larger than the index returns all rows.
	if got := Search(entries, "  ", nil, 100); len(got) != len(entries) {
		t.Fatalf("limit 100 must not truncate below %d rows, got %d", len(entries), len(got))
	}
}
