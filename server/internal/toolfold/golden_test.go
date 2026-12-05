package toolfold

import (
	"slices"
	"testing"
)

// TestLegacyTablesPinned pins the tables moved verbatim from assistant/tool_loading.go at the ST1 base
// (origin/main 5773b594c3). Adding or dropping a name is a reviewed policy change; the root package's
// TestCoreToolsPinned additionally pins the shared core list through its alias.
func TestLegacyTablesPinned(t *testing.T) {
	wantCore := []string{
		"agent_archive", "agent_interrupt", "agent_read", "agent_send", "agent_start", "agent_supervise", "agents_list",
		"ask_user", "cancel_followup", "conversation_read", "conversation_send", "conversations_list", "interaction_answer",
		"kb_get", "kb_list", "kb_search", "kb_update", "lark_chats", "lark_image", "lark_messages", "lark_search", "larkcli_chats",
		"larkcli_messages", "larkcli_search", "list_followups", "machines_list", "model_profiles_list", "notify_user",
		"persona_settings", "schedule_followup", "schedule_routine", "supervision_finish", "task_plan", "task_review",
		"task_scope", "todo_get", "todo_list", "todo_update",
	}
	if !slices.Equal(LegacyCoreTools, wantCore) {
		t.Fatalf("LegacyCoreTools changed:\n got %v\nwant %v", LegacyCoreTools, wantCore)
	}
	wantLeader := []string{"agent_transfer", "leader_progress", "todo_create", "ask_escalate", "direction_name"}
	if !slices.Equal(LegacyLeaderCoreTools, wantLeader) {
		t.Fatalf("LegacyLeaderCoreTools changed:\n got %v\nwant %v", LegacyLeaderCoreTools, wantLeader)
	}
	wantKernel := []string{
		"task_list", "task_get", "task_create", "task_update", "task_complete", "task_reopen", "task_delete",
		"task_gates", "task_links", "task_decisions", "task_external_run",
	}
	if !slices.Equal(TaskKernelToolNames, wantKernel) {
		t.Fatalf("TaskKernelToolNames changed:\n got %v\nwant %v", TaskKernelToolNames, wantKernel)
	}
	wantGrant := map[string]bool{
		"machines_list": true, "repositories_list": true, "repository_get": true, "todo_repositories_get": true, "notify_user": true,
	}
	if !mapsEqual(GrantSafeTools, wantGrant) {
		t.Fatalf("GrantSafeTools changed: got %v want %v", GrantSafeTools, wantGrant)
	}
}

func mapsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if a[k] != v {
			return false
		}
	}
	return true
}

// legacyFacts are the derived booleans the assistant adapter passes to Decide on the switch-off path.
type legacyFacts struct {
	deferring   bool // post load_all clearing, as the old loop used
	leader      bool
	pageRoutine bool
	guide       bool
	cleanRound  bool
	taskKernel  bool
	settingsV2  bool
}

// referenceLegacyMarks is the pre-ST1 withToolLoading per-tool rule copied verbatim (server/internal/assistant/
// tool_loading.go at the ST1 base), over the same migrated tables. It is the golden oracle for the migration.
func referenceLegacyMarks(names []string, f legacyFacts) (deferMark, guideMark []bool) {
	deferMark = make([]bool, len(names))
	guideMark = make([]bool, len(names))
	for i, name := range names {
		workGuide := f.guide && (slices.Contains(WorkGuideTools, name) || (f.taskKernel && slices.Contains(TaskKernelToolNames, name))) &&
			!(f.cleanRound && (name == "task_plan" || GrantSafeTools[name]))
		eager := slices.Contains(LegacyCoreTools, name) || (f.leader && slices.Contains(LegacyLeaderCoreTools, name)) ||
			(f.pageRoutine && name == PageToolName)
		if name == SettingsToolName && f.settingsV2 {
			eager = false
		}
		if f.deferring && f.taskKernel {
			switch name {
			case "task_list", "task_get", "task_create", "task_update":
				eager = true
			case "agent_archive", "agent_supervise", "agent_transfer", "direction_name",
				"task_scope", "todo_get", "todo_list", "todo_update", "todo_create":
				eager = false
			}
		}
		deferMark[i] = f.deferring && !eager
		guideMark[i] = workGuide
	}
	return deferMark, guideMark
}

// goldenNames is the broad fixture: every migrated table name, every new scene core, every S2 name and a set of
// ordinary extension/connector names.
func goldenNames() []string {
	names := []string{
		"inbox_move", "view_show", "task_plan_withdraw", "lark_agent_reply", "conn_read", "computer_run",
		"mail_send", "mail_read", "phone_notify", "calendar_create", "extension_foo", "connector_bar",
		"secret_run", "browser_run", "iphone_do", "cloud_host_action", "model_probe", "machine_redeploy",
		"launcher_import", "skill_import", "browser_run",
		"todo_repositories_get", "todo_repository_links_add", "a2a_send", "a2a_report",
		"personal_todo_create", "conversation_rename", "repositories_list", "repository_add",
		"task_start_screen", "concern_report", "agent_autoname", "agent_modes",
	}
	names = append(names, LegacyCoreTools...)
	names = append(names, LegacyLeaderCoreTools...)
	names = append(names, WorkGuideTools...)
	names = append(names, TaskKernelToolNames...)
	for _, sc := range AllScenes() {
		names = append(names, CoreList(sc)...)
	}
	// de-duplicate while preserving order
	seen := map[string]bool{}
	out := names[:0]
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// TestDecideLegacyGoldenAllBranches pins Decide(folding=false) mark-for-mark against the copied old rule for every
// withToolLoading branch the task matrix lists: main, leader, pageRoutine, TaskKernel, SettingsV2, load_all, guest,
// Work Guide and clean-round grant.
func TestDecideLegacyGoldenAllBranches(t *testing.T) {
	names := goldenNames()
	branches := map[string]legacyFacts{
		"main default":              {deferring: true},
		"leader":                    {deferring: true, leader: true},
		"pageRoutine":               {deferring: true, pageRoutine: true},
		"taskKernel main":           {deferring: true, taskKernel: true},
		"taskKernel leader":         {deferring: true, leader: true, taskKernel: true},
		"settingsV2":                {deferring: true, settingsV2: true},
		"settingsV2 taskKernel":     {deferring: true, settingsV2: true, taskKernel: true},
		"load_all clears deferring": {deferring: false},
		"guest no deferral":         {deferring: false},
		"agent no deferral":         {deferring: false},
		"workGuide on":              {deferring: true, guide: true},
		"workGuide taskKernel":      {deferring: true, guide: true, taskKernel: true},
		"cleanRound grant":          {deferring: true, guide: true, cleanRound: true},
		"cleanRound without guide":  {deferring: true, cleanRound: true},
		"leader pageRoutine kernel settingsV2 guide clean": {
			deferring: true, leader: true, pageRoutine: true, taskKernel: true,
			settingsV2: true, guide: true, cleanRound: true,
		},
	}
	for branch, f := range branches {
		t.Run(branch, func(t *testing.T) {
			in := NewInput(SceneMain, names,
				WithDeferring(f.deferring), WithLeader(f.leader), WithPageRoutine(f.pageRoutine),
				WithGuide(f.guide), WithCleanRound(f.cleanRound), WithTaskKernel(f.taskKernel),
				WithSettingsV2(f.settingsV2))
			plan := Decide(in)
			if plan.Fold() {
				t.Fatal("legacy mode must report Fold=false")
			}
			wantDefer, wantGuide := referenceLegacyMarks(names, f)
			for i, name := range names {
				if got := plan.DeferAt(i); got != wantDefer[i] {
					t.Errorf("%s: %s DeferLoading = %v, want golden %v", branch, name, got, wantDefer[i])
				}
				if got := plan.WorkGuideAt(i); got != wantGuide[i] {
					t.Errorf("%s: %s WorkGuideTool = %v, want golden %v", branch, name, got, wantGuide[i])
				}
			}
			// The ordered name lists must agree with the per-index marks.
			var wantEager, wantFolded []string
			for i, name := range names {
				if wantDefer[i] {
					wantFolded = append(wantFolded, name)
				} else {
					wantEager = append(wantEager, name)
				}
			}
			if !slices.Equal(plan.EagerNames(), wantEager) {
				t.Errorf("%s: EagerNames order/content mismatch", branch)
			}
			if !slices.Equal(plan.FoldedNames(), wantFolded) {
				t.Errorf("%s: FoldedNames order/content mismatch", branch)
			}
		})
	}
}

// TestLegacyBranchKeyNames gives explicit golden outcomes for the branch-defining names, independent of the
// reference implementation.
func TestLegacyBranchKeyNames(t *testing.T) {
	names := []string{
		"agent_read", "ask_user", "lark_chats", "task_plan", "persona_settings", // legacy core
		"agent_transfer", "leader_progress", "todo_create", "ask_escalate", "direction_name", // leader only
		"page",                                                // page routine
		"task_list", "task_get", "task_create", "task_update", // kernel eager
		"agent_archive", "agent_supervise", "task_scope", "todo_get", "todo_list", "todo_update", "todo_create", // kernel forces deferred
		"inbox_move", "computer_run", // never core
		"todo_get", "task_plan", "grantSafe-probe",
	}
	// grantSafe-probe is not a real tool; the clean-round check uses real grant names below.
	names = slices.DeleteFunc(names, func(n string) bool { return n == "grantSafe-probe" })
	names = append(names, "machines_list", "notify_user") // grantSafeTools members

	decide := func(f legacyFacts) Plan {
		return Decide(NewInput(SceneMain, names,
			WithDeferring(f.deferring), WithLeader(f.leader), WithPageRoutine(f.pageRoutine),
			WithGuide(f.guide), WithCleanRound(f.cleanRound), WithTaskKernel(f.taskKernel),
			WithSettingsV2(f.settingsV2)))
	}
	mark := func(p Plan, name string) (defer_, guide bool) {
		i := slices.Index(names, name)
		if i < 0 {
			t.Fatalf("fixture missing %s", name)
		}
		return p.DeferAt(i), p.WorkGuideAt(i)
	}

	// Main default: core eager, leader-only and unknown deferred.
	p := decide(legacyFacts{deferring: true})
	for _, name := range []string{"agent_read", "ask_user", "lark_chats", "task_plan", "persona_settings"} {
		if d, _ := mark(p, name); d {
			t.Errorf("main: core %s must be eager", name)
		}
	}
	for _, name := range []string{"agent_transfer", "todo_create", "page", "task_list", "inbox_move", "computer_run"} {
		if d, _ := mark(p, name); !d {
			t.Errorf("main: non-core %s must be deferred", name)
		}
	}

	// Leader: the five leader tools eager.
	p = decide(legacyFacts{deferring: true, leader: true})
	for _, name := range LegacyLeaderCoreTools {
		if d, _ := mark(p, name); d {
			t.Errorf("leader: %s must be eager", name)
		}
	}

	// Page routine keeps page direct.
	p = decide(legacyFacts{deferring: true, pageRoutine: true})
	if d, _ := mark(p, PageToolName); d {
		t.Error("pageRoutine: page must be eager")
	}

	// Task Kernel swaps the eager task operations and moves the legacy planning/to-do tools to discovery.
	p = decide(legacyFacts{deferring: true, taskKernel: true})
	for _, name := range []string{"task_list", "task_get", "task_create", "task_update"} {
		if d, _ := mark(p, name); d {
			t.Errorf("taskKernel: %s must be eager", name)
		}
	}
	for _, name := range []string{"agent_archive", "agent_supervise", "agent_transfer", "direction_name",
		"task_scope", "todo_get", "todo_list", "todo_update", "todo_create"} {
		if d, _ := mark(p, name); !d {
			t.Errorf("taskKernel: %s must be deferred", name)
		}
	}

	// Settings v2 defers persona_settings even though it is a legacy core tool.
	p = decide(legacyFacts{deferring: true, settingsV2: true})
	if d, _ := mark(p, SettingsToolName); !d {
		t.Error("settingsV2: persona_settings must be deferred")
	}
	p = decide(legacyFacts{deferring: true})
	if d, _ := mark(p, SettingsToolName); d {
		t.Error("settingsV2 off: persona_settings must stay eager")
	}

	// load_all / guest / agent: the adapter clears deferring before Decide, so every mark is eager.
	for _, f := range []legacyFacts{{deferring: false}, {deferring: false, taskKernel: true, settingsV2: true}} {
		p = decide(f)
		for i := range names {
			if p.DeferAt(i) {
				t.Errorf("deferring=false: %s unexpectedly deferred", names[i])
			}
		}
	}

	// Work Guide flags the catalog members; a clean round removes task_plan and grant-safe tools from the flag.
	p = decide(legacyFacts{deferring: true, guide: true})
	if _, g := mark(p, "todo_get"); !g {
		t.Error("workGuide: todo_get must be WorkGuideTool")
	}
	if _, g := mark(p, "inbox_move"); g {
		t.Error("workGuide: inbox_move must not be WorkGuideTool")
	}
	p = decide(legacyFacts{deferring: true, guide: true, cleanRound: true})
	if _, g := mark(p, "task_plan"); g {
		t.Error("cleanRound: task_plan must lose the WorkGuideTool flag")
	}
	if _, g := mark(p, "notify_user"); g {
		t.Error("cleanRound: grantSafe notify_user must lose the WorkGuideTool flag")
	}
	if _, g := mark(p, "todo_get"); !g {
		t.Error("cleanRound: non-grant todo_get keeps the WorkGuideTool flag")
	}
}
