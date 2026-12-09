//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The two tiers Persona seeded under strength names read back under the kind of work, the old name kept as an alias
// and nothing else changed; a tier the user made, and a seeded one whose new name is taken, keep their names (#14700).
func TestSeededTierNamesMigrateWithAliases(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	strong := models.ModelTier{Launcher: "claude", Model: "test-big", Effort: "high", Speed: "fast", PermissionMode: "plan", Description: "Design"}
	standard := models.ModelTier{Launcher: "codex", Model: "test-coding", Effort: "medium"}
	bulk := models.ModelTier{Launcher: "claude", Model: "test-small"}
	storeProfiles(t, st,
		models.ModelProfile{ID: "performance", Name: "Performance", Tiers: map[string]models.ModelTier{"strong": strong, "standard": standard, "bulk": bulk}},
		models.ModelProfile{ID: "economy", Name: "Economy", Tiers: map[string]models.ModelTier{"standard": standard, "dev": bulk}})
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "performance"}); err != nil {
		t.Fatal(err)
	}
	ps, _ := storedTiers(t, s)
	perf, econ := ps.Profiles[0].Tiers, ps.Profiles[1].Tiers
	if len(perf) != 3 || !slices.Equal(slices.Sorted(maps.Keys(perf)), []string{"bulk", "core", "dev"}) {
		t.Fatalf("performance tiers: %+v", perf)
	}
	wantCore, wantDev := strong, standard
	wantCore.Aliases, wantDev.Aliases = []string{"strong"}, []string{"standard"}
	if !perf["core"].Equal(wantCore) || !perf["dev"].Equal(wantDev) || !perf["bulk"].Equal(bulk) {
		t.Fatalf("migration changed what the tiers run on: %+v", perf)
	}
	if _, ok := econ["standard"]; !ok || !econ["dev"].Equal(bulk) || len(econ["standard"].Aliases) != 0 {
		t.Fatalf("a seeded tier whose new name is taken was renamed: %+v", econ)
	}
	// The old names keep resolving, to the same launcher and model as before.
	for name, want := range map[string]models.ModelTier{"strong": strong, "core": strong, "standard": standard, "dev": standard, "bulk": bulk} {
		pick, err := s.models().PickTierCandidate(ctx, name, models.TierFacts{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !pick.Tier.Equal(want) || pick.Reason != models.TierReasonOnly || pick.Of != 1 || pick.Candidate != 0 || len(pick.Checks) != 0 {
			t.Fatalf("%s picked %+v", name, pick)
		}
	}
	if pick, _ := s.models().PickTierCandidate(ctx, "strong", models.TierFacts{}); pick.Name != "core" {
		t.Fatalf("an alias did not resolve to its tier's own name: %+v", pick)
	}
	// The next write stores the new names; a read again changes nothing more.
	if _, err := s.models().SaveModelProfile(ctx, nil, "performance", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Description = "saved"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var raw models.ModelProfiles
	if _, err := st.Setting(ctx, models.ModelProfilesKey, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.Profiles[0].Tiers["core"]; !ok || !slices.Equal(raw.Profiles[0].Tiers["core"].Aliases, []string{"strong"}) {
		t.Fatalf("stored after a save: %+v", raw.Profiles[0].Tiers)
	}
}

// An older client's PUT sends a tier's flat fields only: they replace the first candidate, and the other candidates
// and the aliases stay. A body with candidates and aliases says them itself; an empty list clears them.
func TestModelProfilePutMergesOldShapeTiers(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	if _, err := s.models().SaveModelProfile(ctx, nil, "custom", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Name = "Custom"
		p.Tiers = map[string]models.ModelTier{"dev": {Description: "Development",
			Candidates: []models.TierCandidate{{Launcher: "first", Model: "m-first"}, {Launcher: "second", Model: "m-second"}, {Launcher: "third"}},
			Aliases:    []string{"standard"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tier := func() models.ModelTier {
		t.Helper()
		ps, _ := storedTiers(t, s)
		got, ok := tierOf(ps, "custom", "dev")
		if !ok {
			t.Fatal("tier dev is gone")
		}
		return got
	}
	if got := tier(); got.Launcher != "first" || got.Model != "m-first" || len(got.Candidates) != 3 {
		t.Fatalf("flat fields do not mirror the first candidate: %+v", got)
	}
	revision := func() int64 { ps, _ := storedTiers(t, s); return ps.Revision }
	put := func(tiers string) {
		t.Helper()
		body := `{"revision":` + jsonInt(revision()) + `,"name":"Custom","tiers":` + tiers + `}`
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/custom", body); r.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", tiers, r.Code, r.Body.String())
		}
	}
	put(`{"dev":{"launcher":"replaced","model":"m-new","effort":"high","description":"Development"}}`)
	got := tier()
	want := []models.TierCandidate{{Launcher: "replaced", Model: "m-new", Effort: "high"}, {Launcher: "second", Model: "m-second"}, {Launcher: "third"}}
	if !slices.Equal(got.Candidates, want) || got.Launcher != "replaced" || got.Effort != "high" || !slices.Equal(got.Aliases, []string{"standard"}) {
		t.Fatalf("old-shape PUT lost candidates or aliases: %+v", got)
	}
	put(`{"dev":{"launcher":"ignored","candidates":[{"launcher":"second"},{"launcher":"replaced","model":"m-new"}],"aliases":["standard","bulk"]}}`)
	got = tier()
	if got.Launcher != "second" || got.Model != "" || len(got.Candidates) != 2 || !slices.Equal(got.Aliases, []string{"standard", "bulk"}) {
		t.Fatalf("new-shape PUT: %+v", got)
	}
	put(`{"dev":{"launcher":"only","candidates":[],"aliases":[]}}`)
	if got = tier(); got.Launcher != "only" || got.Candidates != nil || got.Aliases != nil {
		t.Fatalf("empty lists did not clear: %+v", got)
	}
	// A body that sends seven candidates is refused.
	seven := strings.Repeat(`{"launcher":"x"},`, models.MaxTierCandidates) + `{"launcher":"x"}`
	body := `{"revision":` + jsonInt(revision()) + `,"name":"Custom","tiers":{"dev":{"launcher":"x","candidates":[` + seven + `]}}}`
	if r := request(s, http.MethodPut, "/api/v1/model-profiles/custom", body); r.Code != http.StatusBadRequest {
		t.Fatalf("seven candidates: %d %s", r.Code, r.Body.String())
	}
}

// One candidate starts exactly as a tier did before candidates: the same launcher, model, effort, speed and permission
// mode, nothing read of the computer, and the reason "only".
func TestSingleCandidateTierStartsAsBefore(t *testing.T) {
	tier := models.ModelTier{Launcher: "absent", Model: "m-one", Effort: "high", Speed: "fast", PermissionMode: "plan", Description: "Dev"}
	s, _ := pickerService(t, map[string]models.ModelTier{"dev": tier})
	r, pick, err := s.testResolve(context.Background(), assistantwire.LaunchDraftInput{Machine: "server", Preset: "dev"}, true)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{}
	s.models().ApplyResolvedToParams(context.Background(), r, params)
	for key, want := range map[string]string{"launcher": "absent", "model": "m-one", "effort": "high", "speed": "fast", "permission_mode": "plan"} {
		if got, _ := params[key].(string); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	if _, ok := params["tier"]; ok {
		t.Fatal("tier leaked to the node")
	}
	if pick == nil || pick.Reason != models.TierReasonOnly || pick.Of != 1 || pick.Candidate != 0 {
		t.Fatalf("pick: %+v", pick)
	}
	d := pick.Dispatch()
	if d.Tier != "dev" || d.Launcher != "absent" || d.Model != "m-one" || d.Reason != "only" || d.Of != 1 || d.Args != nil {
		t.Fatalf("dispatch: %+v", d)
	}
	if _, pick, err := s.testResolve(context.Background(), assistantwire.LaunchDraftInput{Machine: "server", Preset: "dev", Launcher: "claude"}, false); err != nil || pick != nil {
		t.Fatalf("own launcher: %v %+v", err, pick)
	}
}

// Several candidates: one this computer lacks or whose health check failed is passed over, the first usable one in
// order is taken, and with none usable the first; nothing outside the list is ever chosen.
func TestTierCandidatesFilterInOrder(t *testing.T) {
	s, _ := pickerService(t, map[string]models.ModelTier{
		"dev":  {Launcher: "missing", Candidates: []models.TierCandidate{{Launcher: "missing", Model: "m0"}, {Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}},
		"none": {Launcher: "gone", Candidates: []models.TierCandidate{{Launcher: "gone", Model: "g0"}, {Launcher: "away", Model: "g1"}}},
	})
	ctx := context.Background()
	pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 1 || pick.Tier.Launcher != "fast" || pick.Tier.Model != "m1" || pick.Of != 3 || pick.Reason != models.TierReasonUnavailable ||
		len(pick.Checks) != 3 || pick.Checks[0].Available || !pick.Checks[1].Available || !pick.Checks[2].Available {
		t.Fatalf("pick: %+v", pick)
	}
	if d := pick.Dispatch(); d.Candidate != 1 || d.Of != 3 || d.Reason != "unavailable" || !slices.Equal(d.Args["passed_over"].([]string), []string{"missing"}) {
		t.Fatalf("dispatch: %+v", d)
	}
	// A failed health check passes fast over too.
	s.models().RecordStartFailure(ctx, "server", "fast", terminalRefusal(proto.CodeLauncherMissing, "fast"))
	if pick, _ = s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"}); pick.Candidate != 2 || pick.Tier.Launcher != "claude" {
		t.Fatalf("an unhealthy candidate was taken: %+v", pick)
	}
	// None usable: the first, for the start's own refusal to say why.
	if pick, _ = s.models().PickTierCandidate(ctx, "none", models.TierFacts{Machine: "server"}); pick.Candidate != 0 || pick.Tier.Launcher != "gone" || pick.Reason != models.TierReasonFirst {
		t.Fatalf("none usable: %+v", pick)
	}
	// The ranker (#14701) may take another usable one, never an unusable or unlisted one.
	s.models().SetTierRank(func(_ context.Context, in models.TierRankInput) (int, string, bool) { return 0, "score", true })
	if pick, _ = s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"}); pick.Candidate != 2 {
		t.Fatalf("the ranker took an unusable candidate: %+v", pick)
	}
	s.models().SetTierRank(func(_ context.Context, in models.TierRankInput) (int, string, bool) { return 2, "score", true })
	s.models().RecordStartSuccess(ctx, "server", "fast")
	if pick, _ = s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"}); pick.Candidate != 2 || pick.Reason != "score" {
		t.Fatalf("the ranker's pick: %+v", pick)
	}
	s.models().SetTierRank(nil)
	// The start-defaults source and the New Agent form take the same first usable candidate.
	got, err := s.candidateSource().candidates(ctx, "server", []string{"dev", "none"})
	if err != nil || !got["dev"].Available || got["dev"].Launcher != "fast" || got["none"].Available || got["none"].Launcher != "gone" {
		t.Fatalf("start-defaults candidates: %+v %v", got, err)
	}
	_, tiers := s.models().PickerTiers(ctx, "server", []ConfiguredLauncher{{Launcher: proto.Launcher{Name: "claude"}}, {Launcher: proto.Launcher{Name: "fast"}}})
	if len(tiers) != 1 || tiers[0].Name != "dev" || tiers[0].Launcher != "fast" || tiers[0].Candidate != 1 || tiers[0].Candidates != nil {
		t.Fatalf("picker tiers: %+v", tiers)
	}
}

// A plan task's start on a tier records its dispatch on the plan and one model_routing row for the profile in use.
func TestTaskStartRecordsTheDispatch(t *testing.T) {
	s, f, st := newProfileTaskService(t)
	requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "performance"}, nil)
	p := dispatchProfilePlan(t, s, st, profilePlanTask())
	if p.Tasks[0].Dispatch != nil {
		t.Fatalf("a plan not started has a dispatch: %+v", p.Tasks[0].Dispatch)
	}
	if w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", ""); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	waitFor(t, "the dispatch record and linked agent", func() bool {
		return len(st.memStore.ModelRoutings()) >= 2 && len(onlyTodo(s).Agents) == 1
	})
	rows := st.memStore.ModelRoutings()
	todo := onlyTodo(s)
	if len(rows) != 2 || len(todo.Agents) != 1 {
		t.Fatalf("rows %+v todo %+v", rows, todo)
	}
	r := rows[0]
	if !r.Active || r.ProfileID != "performance" || r.Tier != "dev" || r.Candidate != 0 || r.Of != 1 || r.Launcher != "codex" ||
		r.Model != "test-performance" || r.Effort != "high" || r.Reason != models.TierReasonOnly || r.TodoID != todo.ID || r.PlanID != p.ID ||
		r.SessionID != todo.Agents[0].SessionID || r.SessionID == "" {
		t.Fatalf("model_routing active row: %+v", r)
	}
	// Inactive profile economy (which has tier standard → dev) gets a trial row; empty (no tiers) writes nothing.
	tr := rows[1]
	if tr.Active || tr.ProfileID != "economy" || tr.Tier != "dev" || tr.Candidate != 0 || tr.Of != 1 || tr.Launcher != "claude" ||
		tr.Model != "test-economy" || tr.Effort != "low" || tr.Reason != models.TierReasonOnly || tr.TodoID != todo.ID || tr.PlanID != p.ID ||
		tr.SessionID != r.SessionID {
		t.Fatalf("model_routing trial row: %+v", tr)
	}
	waitFor(t, "the plan's dispatch", func() bool {
		current, err := s.loadPlan(context.Background(), p.ID)
		return err == nil && current.Tasks[0].Dispatch != nil
	})
	current, _ := s.loadPlan(context.Background(), p.ID)
	if d := current.Tasks[0].Dispatch; d.Tier != "dev" || d.Launcher != "codex" || d.Reason != "only" || current.Tasks[0].Tier != "standard" {
		t.Fatalf("plan dispatch: %+v (task tier %q)", d, current.Tasks[0].Tier)
	}
	if calls := profileNodeStarts(f); len(calls) != 1 {
		t.Fatalf("starts: %d", len(calls))
	}
	// A task_plan call cannot set the hub's dispatch.
	task := profilePlanTask()
	task.Dispatch = &models.TaskDispatch{Tier: "forged", Launcher: "x", Reason: "score"}
	res := profileMCPCall(t, s, "main", "task_plan", map[string]any{"tasks": []PlanTask{task}}, true, false)
	if !res.IsError && len(res.Content) > 0 && strings.Contains(res.Content[0].Text, "forged") {
		t.Fatalf("task_plan: %+v", res)
	}
	st.planMu.Lock()
	defer st.planMu.Unlock()
	for _, row := range st.plans {
		if strings.Contains(string(row.Tasks), "forged") {
			t.Fatalf("a tool call stored a dispatch: %s", row.Tasks)
		}
	}
}

// A capture gives core and dev their legacy aliases, so stored plans and older clients still resolve them (#15010).
func TestCapturedTiersAnswerToOldNames(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { checkCapturedTierAliases(t, "core", []string{"strong"}) })
	t.Run("roles", func(t *testing.T) { checkCapturedTierAliases(t, "daily", []string{"core", "strong"}) })
}

func checkCapturedTierAliases(t *testing.T, tier string, aliases []string) {
	t.Helper()
	s, _, st := modelService(t)
	if tier == "daily" {
		setCollaborationRoles(t, s, true)
	}
	ctx := context.Background()
	sealed, err := s.models().SealKey("test-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "current", Model: "test-current",
		BaseURL: "https://example.invalid"}, KeySealed: sealed})
	for id, binding := range map[string]ModelBinding{
		"assistant": {Provider: "launcher.current", Model: "test-chat"},
		"agent.new": {Provider: "launcher.current", Model: "test-agents"},
	} {
		if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 3, Binding: binding}); err != nil {
			t.Fatal(err)
		}
	}
	oldNames := func(where string, tiers map[string]models.ModelTier) {
		t.Helper()
		if !slices.Equal(tiers[tier].Aliases, aliases) || !slices.Equal(tiers["dev"].Aliases, []string{"standard"}) {
			t.Fatalf("%s: tiers do not answer to their older names: %+v", where, tiers)
		}
	}
	resolves := func(where string) {
		t.Helper()
		for name, want := range map[string][2]string{"strong": {tier, "test-chat"}, "standard": {"dev", "test-agents"}} {
			pick, err := s.models().PickTierCandidate(ctx, name, models.TierFacts{})
			if err != nil {
				t.Fatalf("%s: %s: %v", where, name, err)
			}
			if pick.Name != want[0] || pick.Tier.Launcher != "current" || pick.Tier.Model != want[1] || pick.Reason != models.TierReasonOnly {
				t.Fatalf("%s: %s picked %+v", where, name, pick)
			}
		}
	}
	raw := func() models.ModelProfiles {
		t.Helper()
		var ps models.ModelProfiles
		if _, err := st.Setting(ctx, models.ModelProfilesKey, &ps); err != nil {
			t.Fatal(err)
		}
		return ps
	}
	capturedTiers := func() map[string]models.ModelTier {
		t.Helper()
		for _, p := range raw().Profiles {
			if p.ID == "captured" {
				return p.Tiers
			}
		}
		t.Fatal("no profile captured stored")
		return nil
	}
	capture := func() {
		t.Helper()
		body := `{"revision":` + jsonInt(raw().Revision) + `,"name":"Captured","capture":true}`
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/captured", body); r.Code != http.StatusOK {
			t.Fatalf("capture: %d %s", r.Code, r.Body.String())
		}
	}
	// A capture into a new profile stores the aliases.
	capture()
	tiers := capturedTiers()
	oldNames("captured, as stored", tiers)
	if err := models.CheckModelTiers(maps.Clone(tiers)); err != nil {
		t.Fatalf("captured tiers fail the save check: %v", err)
	}
	if _, err := s.models().ApplyModelProfile(ctx, "captured", models.ProfileActor{Kind: "hub"}); err != nil {
		t.Fatal(err)
	}
	if _, state := storedTiers(t, s); state.Active != "captured" {
		t.Fatalf("captured is not in use: %+v", state)
	}
	resolves("captured in use")
	// Recapturing preserves the aliases.
	capture()
	oldNames("recaptured", capturedTiers())
}

func TestModelProfileTierSettingsRejectExplicitAliasCollision(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := t.Context()
	if _, err := s.models().SaveModelProfile(ctx, nil, "custom", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Name = "Custom"
		p.Tiers = map[string]models.ModelTier{
			"core": {Launcher: "first", Description: "Core", Aliases: []string{"strong", "lead"}},
			"dev":  {Launcher: "codex", Description: "Dev", Aliases: []string{"standard"}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"core","aliases":["dev"],"profiles":["custom"]}}`)})
	if !r.IsError || len(s.pendingQuestions()) != 0 {
		t.Fatalf("tier edit setting alias dev on core: %+v", r)
	}
}

// agent_start resolves its tier before the card, which says what the agent runs on (Model Settings' Agents laid over a
// tier that leaves the model to it, as the start does); an unknown tier asks nothing.
func TestAgentStartCardShowsTheTier(t *testing.T) {
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{"review": {Launcher: "claude", Model: "gw/model-x", Effort: "high"}, "plain": {Launcher: "claude"}}, nil)
	if err := s.store().PutSetting(context.Background(), models.ModelRecordKey("agent.new"), models.ModelRecord{Revision: 1,
		Binding: ModelBinding{Provider: "launcher.claude", Model: "opus-x", Effort: "max"}}); err != nil {
		t.Fatal(err)
	}
	for tier, runs := range map[string]string{"review": "claude · gw/model-x · high", "plain": "claude · opus-x · max"} {
		says := i18n.T(s.lang(context.Background()), "assistant-tools.with_tier", i18n.Args{"tier": tier, "runs": runs})
		answerOutbound(t, s, "sleep-000-0000", "agent_start", says, false)
		out, _ := spaceTool(t, s, "sleep-000-0000", "agent_start", `{"machine":"server","cwd":"/home/me/src/app","prompt":"整理体检报告","tier":"`+tier+`"}`)
		if !strings.Contains(out, "declined") || len(f.starts) != 0 {
			t.Fatalf("agent_start %s: %s, starts %v", tier, out, f.starts)
		}
	}
	out, isErr := spaceTool(t, s, "sleep-000-0000", "agent_start", `{"machine":"server","cwd":"/home/me/src/app","prompt":"x","tier":"missing"}`)
	if !isErr || !strings.Contains(out, "no tier missing") || len(s.pendingQuestions()) != 0 || len(f.starts) != 0 {
		t.Fatalf("unknown tier: %s", out)
	}
}

// The New Agent form's presets: the profile in use's tiers this machine can start, for the Agents' picker only.
func TestPickerTiers(t *testing.T) {
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "fast", Model: "m-fast"}}
	s := newTestService(t, f)
	get := func(path string) map[string]json.RawMessage {
		t.Helper()
		w := request(s, http.MethodGet, path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := get("/api/v1/machines/server/launchers"); out["tiers"] != nil {
		t.Fatalf("tiers with no profile: %s", out["tiers"])
	}
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{
		"review": {Launcher: "fast", Model: "m-review", Effort: "high", Description: "Code review"},
		"gone":   {Launcher: "deleted"}, // a launcher this machine does not have: never offered
		"quick":  {Launcher: "claude"},
	}, nil)
	out := get("/api/v1/machines/server/launchers")
	var tiers []map[string]string
	if err := json.Unmarshal(out["tiers"], &tiers); err != nil {
		t.Fatal(err)
	}
	if len(tiers) != 2 || tiers[0]["name"] != "quick" || tiers[1]["name"] != "review" || tiers[1]["launcher"] != "fast" ||
		tiers[1]["model"] != "m-review" || tiers[1]["effort"] != "high" || tiers[1]["description"] != "Code review" {
		t.Fatalf("tiers: %s", out["tiers"])
	}
	if string(out["tiers_profile"]) != `{"id":"economy","name":"Economy"}` {
		t.Fatalf("tiers_profile: %s", out["tiers_profile"])
	}
	// Hidden in Model providers, fast still runs (#4661): its tier stays among the presets, though fast leaves the list.
	if err := s.models().PutSetting(context.Background(), models.LaunchersHiddenKey, []string{"fast"}); err != nil {
		t.Fatal(err)
	}
	if out := get("/api/v1/machines/server/launchers"); !strings.Contains(string(out["tiers"]), `"review"`) || strings.Contains(string(out["launchers"]), `"fast"`) {
		t.Fatalf("hidden fast: tiers %s launchers %s", out["tiers"], out["launchers"])
	}
	if err := s.models().PutSetting(context.Background(), models.LaunchersHiddenKey, []string{}); err != nil {
		t.Fatal(err)
	}
	if out := get("/api/v1/machines/server/launchers?purpose=assistant"); out["tiers"] != nil {
		t.Fatal("the main chat's picker got the Agents' presets")
	}
	putTierProfiles(t, s, "", map[string]models.ModelTier{"quick": {Launcher: "claude"}}, nil)
	if out := get("/api/v1/machines/server/launchers"); out["tiers"] != nil {
		t.Fatalf("tiers after deactivation: %s", out["tiers"])
	}
	setCollaborationRoles(t, s, true)
	if out := get("/api/v1/machines/server/launchers"); !strings.Contains(string(out["tiers"]), `"name":"dev"`) ||
		!strings.Contains(string(out["tiers"]), `"name":"supervise"`) || strings.Contains(string(out["tiers"]), `"name":"quick"`) {
		t.Fatalf("standalone roles after deactivation: %s", out["tiers"])
	}
}

func TestDeletedProfileInUse(t *testing.T) {
	s, _, _ := modelService(t)
	putTierProfiles(t, s, "gone", map[string]models.ModelTier{"quick": {Launcher: "claude"}}, nil)
	if _, err := s.models().PickTierCandidate(context.Background(), "quick", models.TierFacts{}); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("tier: %v", err)
	}
	if got := s.modelProfileContext(context.Background()); got == nil || !got.Gone || got.ID != "gone" {
		t.Fatalf("snapshot: %+v", got)
	}
	setCollaborationRoles(t, s, true)
	if pick, err := s.models().PickTierCandidate(t.Context(), models.SuperviseRole, models.TierFacts{}); err != nil || pick.Tier.Launcher == "" {
		t.Fatalf("supervision role cannot start: %+v, %v", pick, err)
	}
}
