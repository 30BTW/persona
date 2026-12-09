//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func enableWaitUntilForTest(t *testing.T, s *Service) {
	t.Helper()
	on := true
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.WaitUntil = &on; return nil }); err != nil {
		t.Fatal(err)
	}
}

func waitUntilTestArgs(until string) json.RawMessage {
	return json.RawMessage(`{"reason":"PR 42 merges","until":` + mustJSONString(until) + `,"url":"https://github.com/acme/widgets/pull/42","pr_event":"merged"}`)
}

func mustJSONString(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestWaitUntilDisabledAndCallerBound(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	raw := waitUntilTestArgs("1h")
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); !res.IsError || !strings.Contains(resultText(res), "disabled") {
		t.Fatalf("disabled wait = %+v", res)
	}
	enableWaitUntilForTest(t, s)
	if res := s.agentTool(ctx, "box", "other-session", "wait_until", raw); !res.IsError || !strings.Contains(resultText(res), "own open") {
		t.Fatalf("unbound wait = %+v", res)
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); res.IsError {
		t.Fatalf("own wait: %+v", res)
	}
	got := todoNow(s, task.ID)
	p := got.Supervision.parking()
	if p == nil || p.AgentWait == nil || p.AgentWait.Session != "s1" || got.WaitingKind != db.WaitingKindExternal {
		t.Fatalf("wait was not persisted: %+v", got)
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); res.IsError || !strings.Contains(resultText(res), "already_waiting") {
		t.Fatalf("repeated wait = %+v", res)
	}
}

func TestWaitUntilResolvesWatchMachineAndDefaultsToCaller(t *testing.T) {
	s, _, _ := newSupervisedService(t)
	d := newFleetDevs()
	d.add("cfg-box", "Dev Box")
	d.add("other-box", "Other Box")
	s.devs = d
	ctx := context.Background()
	for input, want := range map[string]string{"": "cfg-box", "cfg-box": "cfg-box", "Dev Box": "cfg-box"} {
		got, err := s.resolveWaitMachine(ctx, "cfg-box", input)
		if err != nil || got != want {
			t.Fatalf("resolve %q = %q, %v; want %q", input, got, err, want)
		}
	}
	_, err := s.resolveWaitMachine(ctx, "cfg-box", "missing-box")
	if err == nil || !strings.Contains(err.Error(), "cfg-box") || !strings.Contains(err.Error(), "Dev Box") {
		t.Fatalf("unknown machine did not list usable values: %v", err)
	}
}

func TestWaitUntilRejectsAmbiguousCondition(t *testing.T) {
	s, _, _ := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	for _, rawText := range []string{
		`{"reason":"x"}`,
		`{"reason":"x","url":"https://github.com/acme/widgets/pull/1","pr_event":"merged","watch":{"machine":"box","command":"git status","trigger":"changed"}}`,
		`{"reason":"x","watch":{"machine":"box","command":"rm -rf /","trigger":"changed"}}`,
	} {
		raw := json.RawMessage(rawText)
		if res := s.agentTool(context.Background(), "box", "s1", "wait_until", raw); !res.IsError {
			t.Fatalf("invalid condition admitted: %+v", res)
		}
	}
}

func TestWaitUntilHitWakesExactWorkerWithoutSupervisorReview(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatalf("wait: %+v", res)
	}
	got := todoNow(s, task.ID)
	r := latestAgentWaitReview(got)
	at := r.At
	if _, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		p := &v.Reviews[len(v.Reviews)-1]
		p.ExternalPR = &externalPRObservation{URL: p.Evidence.URL, State: "merged", CheckedAt: time.Now()}
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	g := superviseSignal{Todo: task.ID, Kind: sigReview, Key: "provider-hit"}
	if !s.interceptAgentWaitReview(g) {
		t.Fatal("provider hit was not claimed by the Agent wait")
	}
	s.sweepAgentWaits(context.Background(), time.Now())
	f.mu.Lock()
	var sent []map[string]any
	for _, a := range f.agentSent {
		if a["session_id"] == "s1" && strings.Contains(a["text"].(string), "wait_until") {
			sent = append(sent, a)
		}
	}
	f.mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("worker wakes = %d, want 1", len(sent))
	}
	msgID, _ := sent[0]["client_msg_id"].(string)
	if msgID == "" {
		t.Fatal("wake has no idempotency id")
	}
	got = todoNow(s, task.ID)
	if got.WaitingKind != "" || got.Supervision.State == reviewPending {
		t.Fatalf("hit left review/wait state: state=%q waiting=%q", got.Supervision.State, got.WaitingKind)
	}
	_ = at
}

func TestWaitUntilTimeoutWakesWorkerAndKeepsParkedDue(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatalf("wait: %+v", res)
	}
	p := todoNow(s, task.ID).Supervision.parking()
	if _, _, err := s.updateAgentWait(context.Background(), task.ID, p.At, func(r *TaskReview) bool {
		r.Until = time.Now().Add(-time.Minute)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.sweepAgentWaits(context.Background(), time.Now()) // records timeout
	s.sweepAgentWaits(context.Background(), time.Now()) // delivers the wake
	got := todoNow(s, task.ID)
	p = got.Supervision.parking()
	if p == nil || p.AgentWait == nil || p.AgentWait.Outcome != agentWaitOutcomeTimeout || p.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("timeout state = %+v", p)
	}
	if _, ok := parkedDueSignal(got, time.Now()); !ok {
		t.Fatal("timeout did not leave parked_due for the supervisor")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.agentSent) == 0 {
		t.Fatal("timeout did not wake the worker")
	}
}

func TestAgentWaitSuppressesFollowUpNudges(t *testing.T) {
	s, f, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatal(resultText(res))
	}
	got := todoNow(s, task.ID)
	agent := proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().Add(-time.Hour)}
	if signals := supervisorFollowUpSignals(got, []proto.Session{agent}, time.Now()); len(signals) != 0 {
		t.Fatalf("follow-up nudges during wait: %+v", signals)
	}
	if signals := parkFollowUpSignals(got, time.Now().Add(100*time.Hour)); len(signals) != 0 {
		t.Fatalf("park follow-ups during wait: %+v", signals)
	}
}

func TestWaitUntilDiscoveryIsOptInAndSessionBound(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	decision := s.toolVisibilityDecision(ctx, "box", "s1", true)
	tools, err := s.sessionMCPToolsVisible(ctx, "box", "s1", false, false, decision, "en")
	if err != nil {
		t.Fatal(err)
	}
	if toolListed(tools, "wait_until") {
		t.Fatal("wait_until listed while the setting is off")
	}
	enableWaitUntilForTest(t, s)
	tools, err = s.sessionMCPToolsVisible(ctx, "box", "s1", false, false, s.toolVisibilityDecision(ctx, "box", "s1", true), "en")
	if err != nil || !toolListed(tools, "wait_until") {
		t.Fatalf("bound worker tools include wait_until: %v (%v)", err, toolListed(tools, "wait_until"))
	}
	other, err := s.sessionMCPToolsVisible(ctx, "box", "other-session", false, false, s.toolVisibilityDecision(ctx, "box", "other-session", true), "en")
	if err != nil || toolListed(other, "wait_until") {
		t.Fatalf("unbound session got wait_until: %v", err)
	}
	assistant, err := s.sessionMCPToolsVisible(ctx, "server", "conv1", true, false, s.toolVisibilityDecision(ctx, "server", "conv1", true), "en")
	if err != nil || toolListed(assistant, "wait_until") {
		t.Fatalf("assistant conversation got wait_until: %v", err)
	}
	_ = task
}

func TestWaitUntilRealMCPDispatchAndSecondWorkerRefused(t *testing.T) {
	s, _, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	ctx := context.Background()
	raw := waitUntilTestArgs("1h")
	if res := s.mcpCall(ctx, "box", "s1", "wait_until", raw, false); res.IsError {
		t.Fatalf("real mcp dispatch: %s", resultText(res))
	}
	if err := s.linkTodoAgent(ctx, task.ID, "box", "s2", "Second worker", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if res := s.mcpCall(ctx, "box", "s2", "wait_until", raw, false); !res.IsError || !strings.Contains(resultText(res), "supervisor-owned wait or review") {
		t.Fatalf("second worker result = %+v", res)
	}
}

func TestAgentWaitCancelledByOtherWork(t *testing.T) {
	s, _, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	ctx := context.Background()
	if res := s.agentTool(ctx, "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatal(resultText(res))
	}
	before := todoNow(s, task.ID)
	s.cancelAgentWaitOnWork(ctx, before)
	got := todoNow(s, task.ID)
	r := latestAgentWaitReview(got)
	if r != nil {
		t.Fatalf("cancelled wait still scannable: %+v", r.AgentWait)
	}
	p := got.Supervision.parking()
	if p == nil || p.AgentWait.Outcome != agentWaitOutcomeCancelled || !p.WatchStopped {
		t.Fatalf("cancelled park = %+v", p)
	}
}

func TestAgentWaitExpiredBelowNewerReviewStillWakes(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatal(resultText(res))
	}
	p := todoNow(s, task.ID).Supervision.parking()
	if _, _, err := s.updateAgentWait(context.Background(), task.ID, p.At, func(r *TaskReview) bool {
		r.Until = time.Now().Add(-time.Minute)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.State = reviewRework
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now(), Verdict: reviewRework})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if r := pendingAgentWaitReview(todoNow(s, task.ID), now); r == nil {
		t.Fatal("expired wait below a newer review was not scan-selected")
	}
	s.sweepAgentWaits(context.Background(), now)
	s.sweepAgentWaits(context.Background(), time.Now())
	f.mu.Lock()
	defer f.mu.Unlock()
	var timeout int
	for _, a := range f.agentSent {
		if text, _ := a["text"].(string); a["session_id"] == "s1" && strings.Contains(text, "ended (timeout)") {
			timeout++
		}
	}
	if timeout != 1 {
		t.Fatalf("timeout wakes = %d, want 1", timeout)
	}
}

func TestAgentWaitCancelledByOtherWorkStillWakesOriginalSession(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatal(resultText(res))
	}
	before := todoNow(s, task.ID)
	s.cancelAgentWaitOnWork(context.Background(), before)
	// A newer turn/review can clear reviewParked before the cancellation notice is delivered.
	if _, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.State = reviewRework
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now(), Verdict: reviewRework})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.sweepAgentWaits(context.Background(), time.Now())
	f.mu.Lock()
	var texts []string
	for _, a := range f.agentSent {
		if a["session_id"] == "s1" {
			if text, _ := a["text"].(string); strings.Contains(text, "ended (cancelled)") {
				texts = append(texts, text)
			}
		}
	}
	f.mu.Unlock()
	if len(texts) != 1 || !strings.Contains(texts[0], "superseded by newer work") {
		t.Fatalf("cancellation notices = %d: %v", len(texts), texts)
	}
	got := todoNow(s, task.ID)
	r := got.Supervision.Reviews[len(got.Supervision.Reviews)-2]
	if r.AgentWait.Outcome != agentWaitOutcomeCancelled || r.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("cancelled wake not committed on older review: %+v", r.AgentWait)
	}
}

func TestAgentWaitSkipsGenericPRRouter(t *testing.T) {
	s, _, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	ctx := context.Background()
	if res := s.agentTool(ctx, "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatal(resultText(res))
	}
	cur := todoNow(s, task.ID)
	held := cur.Supervision.parking()
	routes, err := s.routePREvents(ctx, cur, todoStage{}, held, TodoPRStatus{URL: "https://github.com/acme/widgets/pull/42", State: "closed", Conflicts: true})
	if err != nil {
		t.Fatal(err)
	}
	if routes.terminal || routes.conflict || routes.review || routes.terminalFallback != (todoruntime.Key{}) || routes.conflictFallback != (todoruntime.Key{}) || routes.reviewFallback != (todoruntime.Key{}) {
		t.Fatalf("generic PR route handled Agent wait: %+v", routes)
	}
}
