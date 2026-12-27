package dispatchmatch_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func testIsHost(_ string, dir string) bool {
	return dispatchmatch.HostDir(dir, "/home/dev", "/home/dev")
}

func testSameMachine(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func baseIdleSession() proto.Session {
	reqModel := "claude-opus-4-6"
	return proto.Session{
		MachineID:      "box",
		SessionID:      "wrk00001",
		Agent:          "claude",
		Launcher:       "claude-pro",
		Model:          "claude-opus-4-6",
		RequestedModel: &reqModel,
		Cwd:            "/code/dashboard",
		WorkspaceCwd:   "/code/dashboard",
		Status:         proto.StatusIdle,
		State:          proto.StateIdle,
		PermissionMode: proto.ModeBypass,
		Capabilities:   &proto.SessionCapabilities{Send: true},
	}
}

func baseSource(now time.Time, sess proto.Session) dispatchmatch.RecentWorkerSource {
	return dispatchmatch.NewRecentWorkerSource(
		wireids.TodoID("todo_prior"), "Redesign metrics dashboard", now.Add(-3*time.Minute), false,
		"box", false, "/home/dev", sess, "/code/dashboard", nil, false, false, true,
	)
}

func TestSelectRecentWorkersPositiveAndRanking(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	older := baseIdleSession()
	older.SessionID = "wrk00001"
	newer := baseIdleSession()
	newer.SessionID = "wrk00002"
	dupOlderTodo := baseSource(now, newer)
	// Same session on two accepted to-dos should deduplicate keeping the most recent acceptance.
	sources := []dispatchmatch.RecentWorkerSource{
		dispatchmatch.NewRecentWorkerSource("todo_1", "Older task", now.Add(-8*time.Minute), false,
			"box", false, "/home/dev", older, "/code/dashboard", nil, false, false, true),
		dispatchmatch.NewRecentWorkerSource("todo_2", "Newest task", now.Add(-1*time.Minute), false,
			"box", false, "/home/dev", newer, "/code/dashboard", nil, false, false, true),
		dupOlderTodo,
	}
	task := dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard/ui", "existing", "", "").
		WithExecution(false, "claude", "claude-pro", "", "claude-opus-4-6", "", proto.ModeBypass, "full", nil)

	got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, task, sources, testIsHost, testSameMachine)
	if len(got) != 2 {
		t.Fatalf("got %d candidates (%+v), want 2", len(got), got)
	}
	if got[0].TodoID != "todo_2" || got[0].SessionID != "wrk00002" || got[0].Launcher != "claude-pro" || got[0].Model != "claude-opus-4-6" {
		t.Fatalf("first candidate = %+v, want todo_2/wrk00002", got[0])
	}
	if got[1].TodoID != "todo_1" || got[1].SessionID != "wrk00001" {
		t.Fatalf("second candidate = %+v, want todo_1/wrk00001", got[1])
	}

	// Leading ~/ expands against device home.
	tildeSess := baseIdleSession()
	tildeSess.Cwd, tildeSess.WorkspaceCwd = "/home/dev/repo", "/home/dev/repo"
	tildeTask := dispatchmatch.NewRecentWorkerTask("box", "~/repo/sub", "", "", "")
	tildeGot := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, tildeTask, []dispatchmatch.RecentWorkerSource{
		dispatchmatch.NewRecentWorkerSource("todo_home", "Repo task", now.Add(-2*time.Minute), false,
			"box", false, "/home/dev", tildeSess, "/home/dev/repo", nil, false, false, true),
	}, testIsHost, testSameMachine)
	if len(tildeGot) != 1 || tildeGot[0].TodoID != "todo_home" {
		t.Fatalf("tilde expansion failed: %+v", tildeGot)
	}
}

func TestSelectRecentWorkersExclusions(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	baseTask := dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard", "", "", "")

	t.Run("window expiry", func(t *testing.T) {
		expired := dispatchmatch.NewRecentWorkerSource("todo_old", "Old", now.Add(-15*time.Minute-time.Second), false,
			"box", false, "/home/dev", baseIdleSession(), "/code/dashboard", nil, false, false, true)
		if got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, baseTask, []dispatchmatch.RecentWorkerSource{expired}, testIsHost, testSameMachine); len(got) != 0 {
			t.Fatalf("expired candidate should be excluded: %+v", got)
		}
	})

	t.Run("session restrictions", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(s *proto.Session, exhausted, stopped, canSend *bool)
		}{
			{"cannot send", func(_ *proto.Session, _, _, canSend *bool) { *canSend = false }},
			{"archived", func(s *proto.Session, _, _, _ *bool) { s.Archived = true }},
			{"stopped", func(_ *proto.Session, _, stopped, _ *bool) { *stopped = true }},
			{"owner stop cause", func(s *proto.Session, _, _, _ *bool) {
				s.Capabilities = &proto.SessionCapabilities{Send: true, StopCause: proto.StopUser}
			}},
			{"view only capabilities", func(s *proto.Session, _, _, _ *bool) {
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: false}
			}},
			{"working status", func(s *proto.Session, _, _, _ *bool) { s.Status = proto.StatusWorking }},
			{"working state", func(s *proto.Session, _, _, _ *bool) { s.State = proto.StateWorking }},
			{"needs_you state", func(s *proto.Session, _, _, _ *bool) { s.State = proto.StateNeedsYou }},
			{"background working", func(s *proto.Session, _, _, _ *bool) { s.BackgroundWorking = true }},
			{"pending interactions", func(s *proto.Session, _, _, _ *bool) { s.PendingInteractions = 1 }},
			{"context exhausted", func(_ *proto.Session, exhausted, _, _ *bool) { *exhausted = true }},
			{"context restart recommended", func(s *proto.Session, _, _, _ *bool) { s.ContextRestartRecommended = true }},
			{"assistant session", func(s *proto.Session, _, _, _ *bool) { s.Assistant = true }},
			{"subagent session", func(s *proto.Session, _, _, _ *bool) { s.IsSubagent = true }},
			{"different checkout", func(s *proto.Session, _, _, _ *bool) { s.Cwd, s.WorkspaceCwd = "/code/other", "/code/other" }},
			{"nested linked worktree does not match repo root", func(s *proto.Session, _, _, _ *bool) {
				s.Cwd, s.WorkspaceCwd, s.Worktree = "/code/dashboard/.worktrees/wt1", "/code/dashboard/.worktrees/wt1", "/code/dashboard/.worktrees/wt1"
			}},
			{"host dir session", func(s *proto.Session, _, _, _ *bool) { s.Cwd, s.WorkspaceCwd = "/home/dev", "/home/dev" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sess := baseIdleSession()
				exhausted, stopped, canSend := false, false, true
				tc.mutate(&sess, &exhausted, &stopped, &canSend)
				src := dispatchmatch.NewRecentWorkerSource("todo_p", "Prior", now.Add(-2*time.Minute), false,
					"box", false, "/home/dev", sess, sess.Cwd, nil, exhausted, stopped, canSend)
				if got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, baseTask, []dispatchmatch.RecentWorkerSource{src}, testIsHost, testSameMachine); len(got) != 0 {
					t.Fatalf("%s should be excluded: %+v", tc.name, got)
				}
			})
		}
	})

	t.Run("task and runtime/access exclusions", func(t *testing.T) {
		src := baseSource(now, baseIdleSession())
		roSess := baseIdleSession()
		roSess.PermissionMode = proto.ModePlan
		roSrc := dispatchmatch.NewRecentWorkerSource("todo_ro", "Audit", now.Add(-2*time.Minute), true,
			"box", false, "/home/dev", roSess, "/code/dashboard", nil, false, false, true)

		devTier := &assistantwire.ModelTier{Launcher: "claude-pro", Model: "claude-opus-4-6"}
		otherTier := &assistantwire.ModelTier{Launcher: "codex-pro", Model: "gpt-5.4"}
		roTier := &assistantwire.ModelTier{Readonly: true}

		// Matching tier succeeds.
		if got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, baseTask.WithTier("dev-pro", devTier), []dispatchmatch.RecentWorkerSource{src}, testIsHost, testSameMachine); len(got) != 1 {
			t.Fatalf("matching tier should select candidate: %+v", got)
		}

		rejected := []struct {
			name string
			task dispatchmatch.RecentWorkerTask
			src  dispatchmatch.RecentWorkerSource
		}{
			{"different machine", dispatchmatch.NewRecentWorkerTask("mac2", "/code/dashboard", "", "", ""), src},
			{"host dir task", dispatchmatch.NewRecentWorkerTask("box", "/home/dev", "", "", ""), src},
			{"workspace new", dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard", "new", "", ""), src},
			{"workspace scratch", dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard", "scratch", "", ""), src},
			{"independent review", baseTask.WithLifecycle("worker", "review", "", "", "", 0, false, false), src},
			{"role pipeline", baseTask.WithLifecycle("worker", "", "", "", "", 0, true, false), src},
			{"leader role", baseTask.WithLifecycle("leader", "", "", "", "", 0, false, false), src},
			{"owner_step gate", baseTask.WithLifecycle("worker", "", "irreversible", "", "", 0, false, false), src},
			{"after prerequisite", baseTask.WithLifecycle("worker", "", "", "", "", 1, false, false), src},
			{"delegated read scopes", baseTask.WithLifecycle("worker", "", "", "", "", 0, false, true), src},
			{"writable task on readonly worker", baseTask, roSrc},
			{"readonly task on writable worker", baseTask.WithExecution(true, "", "", "", "", "", "", "", nil), src},
			{"different runtime", baseTask.WithExecution(false, "codex", "", "", "", "", "", "", nil), src},
			{"different launcher", baseTask.WithExecution(false, "", "claude-other", "", "", "", "", "", nil), src},
			{"different model", baseTask.WithExecution(false, "", "", "", "claude-sonnet-4-6", "", "", "", nil), src},
			{"different permission", baseTask.WithExecution(false, "", "", "", "", "", "acceptEdits", "", nil), src},
			{"workspace capability on bypass session", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), src},
			{"boundary constraints mismatch", baseTask.WithExecution(false, "", "", "", "", "", "", "", &proto.BoundaryConstraints{NoGitPushMerge: true}), src},
			{"mismatched tier", baseTask.WithTier("codex-pro", otherTier), src},
			{"readonly tier on writable worker", baseTask.WithTier("review", roTier), src},
			{"unknown tier fails closed", baseTask.WithTier("unknown-tier", nil), src},
		}
		for _, tc := range rejected {
			t.Run(tc.name, func(t *testing.T) {
				if got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, tc.task, []dispatchmatch.RecentWorkerSource{tc.src}, testIsHost, testSameMachine); len(got) != 0 {
					t.Fatalf("%s should be excluded: %+v", tc.name, got)
				}
			})
		}
	})
}

func TestParentPreviewReceiptSingleLineHeaderAndGuidance(t *testing.T) {
	plain, err := dispatchmatch.ParentPreviewReceipt([]assistantwire.ParentPreview{{TaskNumber: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "recent_workers") {
		t.Fatalf("plain preview unexpectedly mentioned recent_workers: %s", plain)
	}

	withWorker, err := dispatchmatch.ParentPreviewReceipt([]assistantwire.ParentPreview{{
		TaskNumber: 1,
		PartOf:     "todo_root",
		RecentWorkers: []assistantwire.RecentWorkerCandidate{{
			TodoID:    "todo_prior",
			TodoTitle: "Redesign metrics dashboard",
			MachineID: "box",
			SessionID: "wrk00001",
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	header, raw, found := strings.Cut(withWorker, "\n")
	if !found {
		t.Fatalf("missing JSON payload line: %q", withWorker)
	}
	for _, want := range []string{"recent_workers", "agent_send", "create_only: true", "part_of", "prior accepted to-do closed"} {
		if !strings.Contains(header, want) {
			t.Errorf("preview receipt header missing %q: %s", want, header)
		}
	}
	var rows []assistantwire.ParentPreview
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 || len(rows[0].RecentWorkers) != 1 {
		t.Fatalf("failed to parse preview JSON after first newline: err=%v rows=%+v", err, rows)
	}
}

func TestSelectRecentWorkersCanonicalCapabilitiesAndPermissions(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	baseTask := dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard", "", "", "")

	makeSource := func(todoID string, todoReadonly bool, perm string) dispatchmatch.RecentWorkerSource {
		sess := baseIdleSession()
		sess.PermissionMode = perm
		return dispatchmatch.NewRecentWorkerSource(
			wireids.TodoID(todoID), "Prior", now.Add(-2*time.Minute), todoReadonly,
			"box", false, "/home/dev", sess, "/code/dashboard", nil, false, false, true,
		)
	}

	workspacePlanSrc := makeSource("todo_ws_plan", false, proto.ModePlan)
	readonlyPlanSrc := makeSource("todo_ro_plan", true, proto.ModePlan)
	defaultSrc := makeSource("todo_default", false, proto.ModeDefault)
	acceptEditsSrc := makeSource("todo_accept", false, "acceptEdits")
	autoSrc := makeSource("todo_auto", false, "auto")
	bypassSrc := makeSource("todo_bypass", false, proto.ModeBypass)
	emptyPermSrc := makeSource("todo_empty", false, "")

	cases := []struct {
		name string
		task dispatchmatch.RecentWorkerTask
		src  dispatchmatch.RecentWorkerSource
		want bool
	}{
		// Workspace-plan sessions (!todoReadonly && perm==plan).
		{"capability=plan matches workspace-plan session", baseTask.WithExecution(false, "", "", "", "", "", "", "plan", nil), workspacePlanSrc, true},
		{"capability=plan permission=plan matches workspace-plan session", baseTask.WithExecution(false, "", "", "", "", "", "plan", "plan", nil), workspacePlanSrc, true},
		{"capability=workspace permission=plan matches workspace-plan session", baseTask.WithExecution(false, "", "", "", "", "", "plan", "workspace", nil), workspacePlanSrc, true},
		{"capability=plan rejects readonly plan session", baseTask.WithExecution(false, "", "", "", "", "", "", "plan", nil), readonlyPlanSrc, false},
		{"capability=plan rejects writable non-plan session", baseTask.WithExecution(false, "", "", "", "", "", "", "plan", nil), acceptEditsSrc, false},
		{"ordinary writable task rejects workspace-plan session", baseTask, workspacePlanSrc, false},

		// Readonly tasks (readonly=true, capability=readonly, or legacy bare permission=plan).
		{"readonly=true matches readonly plan session", baseTask.WithExecution(true, "", "", "", "", "", "", "", nil), readonlyPlanSrc, true},
		{"capability=readonly matches readonly plan session", baseTask.WithExecution(false, "", "", "", "", "", "", "readonly", nil), readonlyPlanSrc, true},
		{"legacy permission=plan matches readonly plan session", baseTask.WithExecution(false, "", "", "", "", "", "plan", "", nil), readonlyPlanSrc, true},
		{"readonly=true rejects workspace-plan session", baseTask.WithExecution(true, "", "", "", "", "", "", "", nil), workspacePlanSrc, false},
		{"capability=readonly rejects workspace-plan session", baseTask.WithExecution(false, "", "", "", "", "", "", "readonly", nil), workspacePlanSrc, false},
		{"legacy permission=plan rejects workspace-plan session", baseTask.WithExecution(false, "", "", "", "", "", "plan", "", nil), workspacePlanSrc, false},
		{"readonly=true with capability=workspace fails closed", baseTask.WithExecution(true, "", "", "", "", "", "plan", "workspace", nil), readonlyPlanSrc, false},

		// Workspace capability aligns with default, acceptEdits, and auto unless permission narrows it.
		{"capability=workspace admits default", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), defaultSrc, true},
		{"capability=workspace admits acceptEdits", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), acceptEditsSrc, true},
		{"capability=workspace admits auto", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), autoSrc, true},
		{"capability=workspace rejects bypassPermissions", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), bypassSrc, false},
		{"capability=workspace rejects empty permission mode", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), emptyPermSrc, false},
		{"capability=workspace rejects workspace-plan when permission unset", baseTask.WithExecution(false, "", "", "", "", "", "", "workspace", nil), workspacePlanSrc, false},
		{"capability=workspace with permission=acceptEdits rejects auto", baseTask.WithExecution(false, "", "", "", "", "", "acceptEdits", "workspace", nil), autoSrc, false},
		{"capability=workspace with permission=acceptEdits admits acceptEdits", baseTask.WithExecution(false, "", "", "", "", "", "acceptEdits", "workspace", nil), acceptEditsSrc, true},

		// Full capability requires bypassPermissions and never admits auto.
		{"capability=full admits bypassPermissions", baseTask.WithExecution(false, "", "", "", "", "", "", "full", nil), bypassSrc, true},
		{"capability=full rejects auto", baseTask.WithExecution(false, "", "", "", "", "", "", "full", nil), autoSrc, false},
		{"capability=full rejects acceptEdits", baseTask.WithExecution(false, "", "", "", "", "", "", "full", nil), acceptEditsSrc, false},
		{"capability=full rejects default", baseTask.WithExecution(false, "", "", "", "", "", "", "full", nil), defaultSrc, false},
		{"capability=full rejects empty permission mode", baseTask.WithExecution(false, "", "", "", "", "", "", "full", nil), emptyPermSrc, false},
		{"capability=full with permission=plan fails closed", baseTask.WithExecution(false, "", "", "", "", "", "plan", "full", nil), workspacePlanSrc, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, tc.task, []dispatchmatch.RecentWorkerSource{tc.src}, testIsHost, testSameMachine)
			if (len(got) == 1) != tc.want {
				t.Fatalf("matched=%v (%+v), want %v", len(got) == 1, got, tc.want)
			}
		})
	}
}

func TestSelectRecentWorkersExplicitHostMatching(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	baseTask := dispatchmatch.NewRecentWorkerTask("box", "/code/dashboard", "", "", "")

	makeSessionSource := func(todoID string, mutate func(*proto.Session)) dispatchmatch.RecentWorkerSource {
		sess := baseIdleSession()
		mutate(&sess)
		return dispatchmatch.NewRecentWorkerSource(
			wireids.TodoID(todoID), "Prior", now.Add(-2*time.Minute), false,
			"box", false, "/home/dev", sess, "/code/dashboard", nil, false, false, true,
		)
	}

	herdrSrc := makeSessionSource("todo_herdr", func(s *proto.Session) { s.Host = proto.EngineHerdr; s.PaneID = "%1" })
	herdrCoreSrc := makeSessionSource("todo_hcore", func(s *proto.Session) { s.Host = proto.EngineHerdrCore; s.PaneID = "herdr-core:%1" })
	orcaSrc := makeSessionSource("todo_orca", func(s *proto.Session) { s.Host = proto.EngineOrca; s.PaneID = "orca:%1" })
	paseoSrc := makeSessionSource("todo_paseo", func(s *proto.Session) {
		s.Host = proto.EnginePaseo
		s.SourceKind = proto.SourceRuntime
		s.SourceInstanceID = proto.EnginePaseo
	})
	hostlessSrc := makeSessionSource("todo_nohost", func(s *proto.Session) { s.Host = "" })
	agyCompanionSrc := makeSessionSource("todo_agy", func(s *proto.Session) {
		s.Agent = "agy"
		s.Launcher = "agy"
		s.Host = ""
		s.PaneID = ""
		s.SourceKind = proto.SourceRuntime
		s.SourceInstanceID = proto.HostAgy
	})
	agyInHerdrSrc := makeSessionSource("todo_agy_herdr", func(s *proto.Session) {
		s.Agent = "agy"
		s.Launcher = "agy"
		s.Host = proto.EngineHerdr
		s.PaneID = "%2"
	})

	orcaTierHost := proto.EngineOrca
	orcaTier := &assistantwire.ModelTier{Launcher: "claude-pro", Model: "claude-opus-4-6", Host: &orcaTierHost}

	cases := []struct {
		name string
		task dispatchmatch.RecentWorkerTask
		src  dispatchmatch.RecentWorkerSource
		want bool
	}{
		{"host=orca matches orca session", baseTask.WithExecution(false, "", "", "", "", proto.EngineOrca, "", "", nil), orcaSrc, true},
		{"host=orca rejects herdr session", baseTask.WithExecution(false, "", "", "", "", proto.EngineOrca, "", "", nil), herdrSrc, false},
		{"host=orca rejects paseo session", baseTask.WithExecution(false, "", "", "", "", proto.EngineOrca, "", "", nil), paseoSrc, false},
		{"host=orca rejects session with empty host", baseTask.WithExecution(false, "", "", "", "", proto.EngineOrca, "", "", nil), hostlessSrc, false},
		{"host=paseo matches paseo session", baseTask.WithExecution(false, "", "", "", "", proto.EnginePaseo, "", "", nil), paseoSrc, true},
		{"host=paseo rejects orca session", baseTask.WithExecution(false, "", "", "", "", proto.EnginePaseo, "", "", nil), orcaSrc, false},
		{"host=herdr matches herdr session", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdr, "", "", nil), herdrSrc, true},
		{"host=herdr matches agy running in herdr", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdr, "", "", nil), agyInHerdrSrc, true},
		{"host=herdr rejects herdr-core session", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdr, "", "", nil), herdrCoreSrc, false},
		{"host=herdr-both matches herdr session", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdrBoth, "", "", nil), herdrSrc, true},
		{"host=herdr-both matches herdr-core session", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdrBoth, "", "", nil), herdrCoreSrc, true},
		{"host=herdr-both rejects orca session", baseTask.WithExecution(false, "", "", "", "", proto.EngineHerdrBoth, "", "", nil), orcaSrc, false},
		{"host=engine matches orca session", baseTask.WithExecution(false, "", "", "", "", "engine", "", "", nil), orcaSrc, true},
		{"host=engine rejects agy companion session", baseTask.WithExecution(false, "", "", "", "", "engine", "", "", nil), agyCompanionSrc, false},
		{"host=engine rejects session with empty host", baseTask.WithExecution(false, "", "", "", "", "engine", "", "", nil), hostlessSrc, false},
		{"host=agy matches agy companion session", baseTask.WithExecution(false, "", "", "", "", proto.HostAgy, "", "", nil), agyCompanionSrc, true},
		{"host=companion matches agy companion session", baseTask.WithExecution(false, "", "", "", "", "companion", "", "", nil), agyCompanionSrc, true},
		{"host=companion rejects herdr session", baseTask.WithExecution(false, "", "", "", "", "companion", "", "", nil), herdrSrc, false},
		{"host=companion rejects agy CLI in herdr", baseTask.WithExecution(false, "", "", "", "", "companion", "", "", nil), agyInHerdrSrc, false},
		{"host=agy rejects orca session", baseTask.WithExecution(false, "", "", "", "", proto.HostAgy, "", "", nil), orcaSrc, false},
		{"unknown host fails closed against herdr", baseTask.WithExecution(false, "", "", "", "", "unknown-host", "", "", nil), herdrSrc, false},
		{"unknown host fails closed against agy companion", baseTask.WithExecution(false, "", "", "", "", "unknown-host", "", "", nil), agyCompanionSrc, false},
		{"tier host=orca matches orca session", baseTask.WithTier("orca-tier", orcaTier), orcaSrc, true},
		{"tier host=orca rejects herdr session", baseTask.WithTier("orca-tier", orcaTier), herdrSrc, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dispatchmatch.SelectRecentWorkers(now, 15*time.Minute, tc.task, []dispatchmatch.RecentWorkerSource{tc.src}, testIsHost, testSameMachine)
			if (len(got) == 1) != tc.want {
				t.Fatalf("matched=%v (%+v), want %v", len(got) == 1, got, tc.want)
			}
		})
	}
}
