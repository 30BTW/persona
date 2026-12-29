package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// readonlyRoles end in what they are: an "ro" role is read-only itself, an "rw" one only on a review stage, and a "plan"
// one is limited to plan mode without being told that its work is read-only.
var readonlyRoles = map[string]assistantwire.ModelTier{
	"dev":         {Launcher: "claude", DisplayName: "Developer"},
	"claude-ro":   {Launcher: "claude", DisplayName: "Claude reviewer", Readonly: true},
	"claude-rw":   {Launcher: "claude", DisplayName: "Claude developer"},
	"codex-ro":    {Launcher: "codex", DisplayName: "Codex reviewer", Readonly: true},
	"codex-rw":    {Launcher: "codex", DisplayName: "Codex developer"},
	"claude-plan": {Launcher: "claude", DisplayName: "Claude planner", PermissionMode: proto.ModePlan},
	"codex-plan":  {Launcher: "codex", DisplayName: "Codex planner", PermissionMode: proto.ModePlan},
}

func newReadonlyModeEnv(t *testing.T, mode string) *rolePermEnv {
	t.Helper()
	env := newRolePermEnv(t, dispatchcap.TierFullAccess, readonlyRoles, nil)
	env.hub.mu.Lock()
	env.hub.codexLauncher = true
	env.hub.mu.Unlock()
	if mode != "" {
		env.setReadonlyMode(t, mode)
	}
	return env
}

// setReadonlyMode is the owner's edit in Settings.
func (e *rolePermEnv) setReadonlyMode(t *testing.T, mode string) {
	t.Helper()
	e.setting(t, `{"readonly_mode":"`+mode+`"}`)
}

func (e *rolePermEnv) setting(t *testing.T, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	e.svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("set %s: %d %s", body, w.Code, w.Body)
	}
}

func (e *rolePermEnv) startPipeline(t *testing.T, stages ...map[string]any) {
	t.Helper()
	e.start(e.planPipeline(t, stages...))
}

func (e *rolePermEnv) planPipeline(t *testing.T, stages ...map[string]any) string {
	t.Helper()
	return e.plan(t, "conv1", pipelineTask(stages...))
}

func pipelineTask(stages ...map[string]any) map[string]any {
	return map[string]any{
		"title": "Reviewed work", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "why": "box has the repo", "user_requested": true, "prompt": "Investigate, implement, and review.",
		"done_when":     []string{"Fixed and reviewed"},
		"role_pipeline": map[string]any{"enabled": true, "stages": stages},
	}
}

// readonlyStage is a stage of role that is read-only: by the role itself, or by its review kind.
func readonlyStage(role, prompt string) map[string]any {
	stage := map[string]any{"role": "@" + role, "prompt": prompt}
	if !readonlyRoles[role].Readonly {
		stage["kind"] = "review"
	}
	return stage
}

// readonlyReport ends a stage of role: a review passes a commit, any other read-only stage hands on what it found.
func readonlyReport(role string) map[string]any {
	report := map[string]any{"kind": "done", "text": "Looked into it.", "findings": []string{}}
	if readonlyRoles[role].Readonly {
		report["artifact_ref"] = "findings.md"
	} else {
		report["head"], report["verdict"] = strings.Repeat("a", 40), "pass"
	}
	return report
}

// waitStage returns the start parameters of the n-th Agent (from 1) once the task links it.
func (e *rolePermEnv) waitStage(t *testing.T, n int) map[string]any {
	t.Helper()
	e.hub.waitStarts(t, n)
	waitLinkedSession(t, e.svc, e.hub, "rp-sess-"+string(rune('0'+n)))
	return e.hub.startAt(n - 1)
}

func assertReadonlyStage(t *testing.T, stage string, start map[string]any, enforced bool, wantMode string) {
	t.Helper()
	flag, sent := start["enforce_readonly"]
	if sent != enforced || sent && flag != true || start["permission_mode"] != wantMode {
		t.Errorf("%s: enforce_readonly = %v, permission_mode = %v, want enforced %t in %s", stage, flag, start["permission_mode"], enforced, wantMode)
	}
	if prompt, _ := start["prompt"].(string); !strings.Contains(prompt, "Read only. Do not edit files or commit.") {
		t.Errorf("%s: the message does not say the stage is read-only: %q", stage, prompt)
	}
}

// A read-only stage starts as a plain read-only task of the same role does, whether it opens the pipeline or follows
// a writable stage (#46122).
func TestReadonlyStagesFollowReadonlyMode(t *testing.T) {
	for _, tc := range []struct {
		mode, role  string
		enforced    bool
		first, next string // permission_mode of the first stage and of a later one
	}{
		{mode: "", role: "claude-ro", enforced: true, first: proto.ModeBypass, next: proto.ModePlan},
		{mode: "sandbox", role: "claude-ro", enforced: true, first: proto.ModeBypass, next: proto.ModePlan},
		{mode: "sandbox", role: "claude-rw", enforced: true, first: proto.ModeBypass, next: proto.ModePlan},
		{mode: "sandbox", role: "codex-ro", enforced: true, first: proto.ModePlan, next: proto.ModePlan},
		{mode: "sandbox", role: "codex-rw", enforced: true, first: proto.ModePlan, next: proto.ModePlan},
		{mode: "prompt", role: "claude-ro", first: proto.ModeBypass, next: proto.ModeBypass},
		{mode: "prompt", role: "claude-rw", first: proto.ModeBypass, next: proto.ModeBypass},
		{mode: "prompt", role: "codex-ro", first: proto.ModePlan, next: proto.ModePlan},
		{mode: "prompt", role: "codex-rw", first: "default", next: "default"},
	} {
		t.Run(tc.mode+"/"+tc.role, func(t *testing.T) {
			t.Parallel()
			env := newReadonlyModeEnv(t, tc.mode)
			env.startPipeline(t,
				readonlyStage(tc.role, "Look into the bug."),
				map[string]any{"role": "@dev", "prompt": "Implement the fix."},
				readonlyStage(tc.role, "Review the fix."),
			)
			first := env.waitStage(t, 1)
			env.reportStageDone(t, "rp-sess-1", readonlyReport(tc.role))
			writer := env.waitStage(t, 2)
			env.reportStageDone(t, "rp-sess-2", map[string]any{"kind": "done", "text": "Fix implemented.", "head": strings.Repeat("b", 40), "findings": []string{}})
			next := env.waitStage(t, 3)

			assertReadonlyStage(t, "first stage", first, tc.enforced, tc.first)
			assertReadonlyStage(t, "later stage", next, tc.enforced, tc.next)
			if writer["readonly"] == true || writer["enforce_readonly"] == true || writer["permission_mode"] != proto.ModeBypass {
				t.Errorf("writable stage = %v, want it to keep the task's full access", writer)
			}
		})
	}
}

// The setting loosens only work that is told to be read-only. A stage whose role is merely limited to plan mode is not,
// so an enforced Agent takes it under either setting (#46122): a new one, or the one before it when that is enforced
// too. The last stage writes: without one the whole task would be read-only.
func TestPlanOnlyStagesStayEnforced(t *testing.T) {
	for _, mode := range []string{"sandbox", "prompt"} {
		for _, before := range []string{"claude-ro", "codex-ro"} {
			for _, role := range []string{"claude-plan", "codex-plan"} {
				for _, kind := range []string{"design", "investigate", "implement"} {
					t.Run(strings.Join([]string{mode, before, role, kind}, "/"), func(t *testing.T) {
						t.Parallel()
						env := newReadonlyModeEnv(t, mode)
						env.startPipeline(t,
							readonlyStage(before, "Look into the bug."),
							map[string]any{"role": "@" + role, "kind": kind, "prompt": "Work out the fix."},
							map[string]any{"role": "@claude-rw", "kind": "implement", "prompt": "Implement the fix."},
						)
						env.waitStage(t, 1)
						env.reportStageDone(t, "rp-sess-1", readonlyReport(before))
						if start := env.waitTaker(t, "Work out the fix."); start["enforce_readonly"] != true {
							t.Errorf("the stage runs without the guard: %v", start)
						}
					})
				}
			}
		}
	}
}

// No launch is settled before the first stage starts, so the receipt of a read-only pipeline names no mode: plan, which
// it used to name, is not what Claude Code runs in under either setting (#46122).
func TestReadonlyPipelineReceiptNamesNoMode(t *testing.T) {
	for _, mode := range []string{"sandbox", "prompt"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			env := newReadonlyModeEnv(t, mode)
			env.setting(t, `{"prompt_direct":true}`)
			task := pipelineTask(readonlyStage("claude-ro", "Look into the bug."))
			task["readonly"] = true
			receipt := env.planReceipt(t, "conv1", task)
			if !strings.Contains(receipt, "(dispatching) [capability=readonly]\n") {
				t.Errorf("receipt does not end the task's line with its capability alone:\n%s", receipt)
			}
			assertReadonlyStage(t, "first stage", env.waitStage(t, 1), mode == "sandbox", proto.ModeBypass)
		})
	}
}

// A read-only pipeline that waits on a card starts once its owner confirms it, when a read-only role opens it (#46122).
func TestConfirmedReadonlyPipelineStarts(t *testing.T) {
	for _, mode := range []string{"sandbox", "prompt"} {
		for _, role := range []string{"claude-ro", "codex-ro"} {
			t.Run(mode+"/"+role, func(t *testing.T) {
				t.Parallel()
				env := newReadonlyModeEnv(t, mode)
				task := pipelineTask(readonlyStage(role, "Look into the bug."))
				task["readonly"], task["goal"] = true, "Learn why the build fails"
				task["owner_step"] = "outward" // the owner's to start, except under full access
				env.setting(t, `{"default_permission_mode":"acceptEdits"}`)
				env.confirm(t, env.plan(t, "conv1", task))
				assertReadonlyStage(t, "first stage", env.waitStage(t, 1), mode == "sandbox", proto.ModePlan) // as the card said
			})
		}
	}
}

// confirm is the owner's Start on a plan's card, with the permissions the card shows. It returns the mode the card
// named for the plan's only task.
func (e *rolePermEnv) confirm(t *testing.T, planID string) string {
	t.Helper()
	post := func(op, body string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-"+op, strings.NewReader(body))
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		e.svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("permission-%s: %d %s", op, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var card struct {
		Permissions json.RawMessage `json:"permissions"`
	}
	var shown []assistantwire.TaskPermissionPreview
	if err := json.Unmarshal(post("preview", `{}`), &card); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(card.Permissions, &shown); err != nil || len(shown) != 1 {
		t.Fatalf("the card shows %s, %v", card.Permissions, err)
	}
	post("start", `{"permissions":`+string(card.Permissions)+`}`)
	return shown[0].Effective
}

// The owner's card names one mode for the whole pipeline: that of its first stage. No read-only stage runs in a wider
// one without the guard, whatever the setting says, whether the pipeline only reads, writes first or reads first
// (#46122). Only the first stage of one that is read-only as a whole starts as its card said, in plan.
func TestReadonlyStagesOfAConfirmedPipelineStayWithinItsCard(t *testing.T) {
	const look, write, check = "Look into the bug.", "Implement the fix.", "Check the result."
	for _, mode := range []string{"sandbox", "prompt"} {
		for _, role := range []string{"claude-ro", "claude-rw", "codex-ro", "codex-rw"} {
			last := map[string]any{"role": "@" + role, "kind": "investigate", "readonly": true, "prompt": check}
			for _, tc := range []struct {
				name, card string
				readonly   bool // the task as a whole
				stages     []map[string]any
			}{
				{name: "reads", card: proto.ModePlan, readonly: true, stages: []map[string]any{readonlyStage("claude-ro", look), last}},
				{name: "writes first", card: "acceptEdits", stages: []map[string]any{{"role": "@claude-rw", "kind": "custom", "prompt": write}, last}},
				{name: "reads first", card: proto.ModePlan, stages: []map[string]any{readonlyStage("claude-ro", look), {"role": "@claude-rw", "prompt": write}, last}},
			} {
				t.Run(strings.Join([]string{mode, role, tc.name}, "/"), func(t *testing.T) {
					t.Parallel()
					env := newReadonlyModeEnv(t, mode)
					task := pipelineTask(tc.stages...)
					task["owner_step"] = "outward" // the owner's to start, except under full access
					if tc.readonly {
						task["readonly"], task["goal"] = true, "Learn why the build fails"
					}
					env.setting(t, `{"default_permission_mode":"acceptEdits"}`)
					if named := env.confirm(t, env.plan(t, "conv1", task)); named != tc.card {
						t.Fatalf("the card names %s, want %s", named, tc.card)
					}
					for n, stage := range tc.stages {
						start := env.waitTaker(t, stage["prompt"].(string))
						if stage["prompt"] == write {
							if start["enforce_readonly"] == true || start["permission_mode"] != "acceptEdits" {
								t.Errorf("writable stage = %v, want it in acceptEdits", start)
							}
						} else if enforced := start["enforce_readonly"] == true; !enforced && (n > 0 || !tc.readonly || mode == "sandbox") {
							t.Errorf("read-only stage %d runs in %v without the guard", n+1, start["permission_mode"])
						} else if !enforced && start["permission_mode"] != tc.card {
							t.Errorf("read-only stage %d runs in %v, want the %s its card named", n+1, start["permission_mode"], tc.card)
						}
						if n+1 < len(tc.stages) {
							report := readonlyReport("claude-ro")
							if stage["prompt"] == write {
								report = map[string]any{"kind": "done", "text": "Fix implemented.", "head": strings.Repeat("b", 40), "findings": []string{}}
							}
							env.reportStageDone(t, fmt.Sprintf("rp-sess-%d", n+1), report)
						}
					}
				})
			}
		}
	}
}

// A read-only stage that waited in the queue for its computer follows the setting when it starts at last (#46122).
func TestQueuedReadonlyStageFollowsReadonlyMode(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		enforced bool
	}{{mode: "sandbox", enforced: true}, {mode: "prompt"}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			env := newReadonlyModeEnv(t, tc.mode)
			env.hub.startReceipts = true
			env.st.planSaved = func() {
				env.setBoxOffline(true)
				env.svc.NodeDetached("box")
			}
			env.waitQueued(t, env.planPipeline(t, readonlyStage("claude-ro", "Look into the bug.")))
			if n := env.hub.startCount(); n != 0 {
				t.Fatalf("%d Agents started on an offline computer", n)
			}
			env.setBoxOffline(false)
			env.svc.NodeConnected(t.Context(), "box")
			assertReadonlyStage(t, "queued stage", env.waitStage(t, 1), tc.enforced, proto.ModeBypass)
		})
	}
}

// waitQueued returns once the store holds the plan's only task as queued.
func (e *rolePermEnv) waitQueued(t *testing.T, planID string) {
	t.Helper()
	tick, timeout := time.NewTicker(5*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for {
		row, err := e.st.TaskPlan(t.Context(), planID)
		if err != nil {
			t.Fatal(err)
		}
		var tasks []assistant.PlanTask
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
			t.Fatal(err)
		}
		if tasks[0].Queue != nil {
			return
		}
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("the task was never queued: %s", row.Tasks)
		}
	}
}

func (e *rolePermEnv) setBoxOffline(offline bool) {
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	e.hub.boxOffline = offline
}

// Each parallel review seat follows the setting on its own launcher (#46122).
func TestParallelReviewSeatsFollowReadonlyMode(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		enforced bool
		modes    map[string]string // by launcher
	}{
		{mode: "sandbox", enforced: true, modes: map[string]string{"claude": proto.ModePlan, "codex": proto.ModePlan}},
		{mode: "prompt", modes: map[string]string{"claude": proto.ModeBypass, "codex": "default"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			env := newReadonlyModeEnv(t, tc.mode)
			env.startPipeline(t,
				map[string]any{"role": "@dev", "kind": "implement", "prompt": "Implement the fix."},
				map[string]any{"role": "@claude-ro", "kind": "verify", "prompt": "Verify the fix.", "parallel_roles": []string{"@claude-ro", "@codex-rw"}},
			)
			env.waitStage(t, 1)
			env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Fix implemented.", "head": strings.Repeat("b", 40), "findings": []string{}})
			env.hub.waitStarts(t, 3)
			seen := map[string]bool{}
			for i := 1; i < 3; i++ {
				start := env.hub.startAt(i)
				launcher, _ := start["launcher"].(string)
				seen[launcher] = true
				flag, sent := start["enforce_readonly"]
				if sent != tc.enforced || sent && flag != true || start["permission_mode"] != tc.modes[launcher] {
					t.Errorf("%s seat: enforce_readonly = %v, permission_mode = %v, want enforced %t in %s", launcher, flag, start["permission_mode"], tc.enforced, tc.modes[launcher])
				}
				if prompt, _ := start["prompt"].(string); !strings.Contains(prompt, "never edit files") {
					t.Errorf("%s seat: the message does not say the seat is read-only: %q", launcher, prompt)
				}
			}
			if !seen["claude"] || !seen["codex"] {
				t.Errorf("seats started on %v, want one per launcher", seen)
			}
		})
	}
}

// Two read-only stages of one role share a session. One that runs on instructions alone cannot gain the guard, so
// turning the protection back on in between starts the next stage on its own enforced Agent (#46122).
func TestReadonlyStageLeavesAnUnguardedSessionOnceProtectionIsBack(t *testing.T) {
	for _, tc := range []struct {
		first, then string
		reused      bool
	}{
		{first: "prompt", then: "prompt", reused: true},
		{first: "sandbox", then: "sandbox", reused: true},
		{first: "sandbox", then: "prompt", reused: true}, // a running Agent keeps its guard
		{first: "prompt", then: "sandbox"},
	} {
		t.Run(tc.first+" then "+tc.then, func(t *testing.T) {
			t.Parallel()
			env := newReadonlyModeEnv(t, tc.first)
			env.startPipeline(t, readonlyStage("claude-ro", "Look into the bug."), readonlyStage("claude-ro", "Check the findings."))
			env.waitStage(t, 1)
			env.setReadonlyMode(t, tc.then)
			env.reportStageDone(t, "rp-sess-1", readonlyReport("claude-ro"))
			if !tc.reused {
				assertReadonlyStage(t, "second stage", env.waitStage(t, 2), true, proto.ModePlan)
				return
			}
			waitStageMessage(t, env, "rp-sess-1", "Check the findings.")
			if n := env.hub.startCount(); n != 1 {
				t.Errorf("%d Agents started, want the running one to take the second stage", n)
			}
		})
	}
}

// waitTaker returns the start parameters of the Agent that takes the stage saying text, be it a new one or one that is
// running already.
func (e *rolePermEnv) waitTaker(t *testing.T, text string) map[string]any {
	t.Helper()
	tick, timeout := time.NewTicker(5*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for {
		for n := range e.hub.startCount() {
			start := e.hub.startAt(n)
			prompt, _ := start["prompt"].(string)
			if strings.Contains(prompt, text) || slices.ContainsFunc(e.hub.sent(), func(m roleSentMessage) bool {
				return m.SessionID == fmt.Sprintf("rp-sess-%d", n+1) && strings.Contains(m.Text, text)
			}) {
				return start
			}
		}
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("no Agent took the stage %q; %d starts, sent %+v", text, e.hub.startCount(), e.hub.sent())
		}
	}
}

func waitStageMessage(t *testing.T, env *rolePermEnv, session, text string) {
	t.Helper()
	tick, timeout := time.NewTicker(5*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for {
		for _, m := range env.hub.sent() {
			if m.SessionID == session && strings.Contains(m.Text, text) {
				return
			}
		}
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("%s never received %q; sent %+v, %d starts", session, text, env.hub.sent(), env.hub.startCount())
		}
	}
}
