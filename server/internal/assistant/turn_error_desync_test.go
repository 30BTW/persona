//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	desyncText  = "agent executor error: expected pending tool step at index 667, got status CORTEX_STEP_STATUS_CANCELED"
	doneText    = "agent executor error: expected pending tool step at index 293, got status CORTEX_STEP_STATUS_DONE"
	plannerText = "agent executor error: expected tool step at index 781, got CORTEX_STEP_TYPE_PLANNER_RESPONSE"
)

// desyncTurn is s1's turn ended by a runtime step desync its runtime vouches for (#18239).
func desyncTurn(id, text string) proto.Session {
	c := apiErrorTurn(id, text)
	c.TurnErrorKind, c.TurnErrorCode = proto.TurnErrorTransient, proto.TurnErrorRuntimeStepDesync
	return c
}

func TestRuntimeStepDesyncIsTransientOnlyWithItsCode(t *testing.T) {
	withTools := desyncText + " (not run: mcp_github_search, run_command)"
	for _, tc := range []struct {
		name string
		c    proto.Session
		want bool
	}{
		{"structured", desyncTurn("s1", desyncText), true},
		{"structured with tools", desyncTurn("s1", withTools), true},
		{"CANCELLED spelling", desyncTurn("s1", strings.Replace(desyncText, "CANCELED", "CANCELLED", 1)), true},
		{"expected step already done", desyncTurn("s1", doneText), true},
		{"planner response in its place", desyncTurn("s1", plannerText), true},
		{"the collision words without the code", apiErrorTurn("s1", doneText), false},
		{"the same words without the code", apiErrorTurn("s1", desyncText), false},
		{"the code without transient", func() proto.Session { c := desyncTurn("s1", desyncText); c.TurnErrorKind = ""; return c }(), false},
		{"the code on other words", desyncTurn("s1", "Request was canceled by the user"), false},
		{"unrecoverable wins", func() proto.Session {
			c := desyncTurn("s1", desyncText)
			c.TurnErrorKind = proto.TurnErrorUnrecoverable
			return c
		}(), false},
	} {
		if got := turnErrorTransient(tc.c); got != tc.want {
			t.Errorf("%s: turnErrorTransient = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Words that only look like a desync are never read as one, even with the code (generic transient rules still apply).
	for _, text := range []string{
		"agent executor error: expected pending model step at index 4, got status CORTEX_STEP_STATUS_DONE",
		"agent executor error: expected tool step at index N, got CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"agent executor error: expected pending tool step at index 4, got status cortex_step_status_done",
		"expected pending tool step at index 4, got status CORTEX_STEP_STATUS_DONE",
	} {
		if runtimeStepDesync(desyncTurn("s1", text)) || desyncCollision(text) {
			t.Errorf("%q: read as a runtime step desync", text)
		}
	}
	if got := sessionTurnErrorCode(desyncTurn("s1", withTools)); got != proto.TurnErrorRuntimeStepDesync {
		t.Fatalf("sessionTurnErrorCode = %q, want the structured code kept", got)
	}
	if got := sessionTurnErrorCode(apiErrorTurn("s1", desyncText)); got != "" {
		t.Fatalf("sessionTurnErrorCode without the runtime's code = %q", got)
	}
	if got := desyncTools(withTools); strings.Join(got, "|") != "mcp_github_search|run_command" {
		t.Fatalf("desyncTools = %v", got)
	}
	if desyncCollision(desyncText) || desyncCollision(withTools) || !desyncCollision(doneText) || !desyncCollision(plannerText) ||
		desyncCollision("Request was canceled") {
		t.Fatal("desyncCollision does not tell the cancelled variant from a collision")
	}
	for _, text := range []string{desyncText, desyncText + " (not run: a b)", desyncText + " (not run: {\"q\":1})",
		doneText + " (not run: run_command)", plannerText + " (not run: run_command)"} {
		if got := desyncTools(text); got != nil {
			t.Fatalf("desyncTools(%q) = %v, want none", text, got)
		}
	}
}

func TestRuntimeStepDesyncContinuesOncePerInput(t *testing.T) {
	s, f := transientService(t)
	text := desyncText + " (not run: mcp_github_search)"
	f.setSessions("box", desyncTurn("s1", text))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
		t.Fatalf("desync was not scheduled to continue: %+v", e)
	}
	if want := workT(s.lang(context.Background()), "runtime_step_desync_retrying"); e.Work.Line != want {
		t.Fatalf("line = %q, want %q", e.Work.Line, want)
	}
	s.workTick(context.Background(), *e.WakeAt)
	got := f.sentToAgents()
	if len(got) != 1 || !strings.Contains(got[0], "mcp_github_search") || strings.Contains(got[0], "index 667") ||
		got[0] == "s1: "+autoContinueTextForTest(continueText) {
		t.Fatalf("desync continuation = %v, want the runtime-cancel message naming the tool", got)
	}
	f.mu.Lock()
	requireAutoContinueSource(t, f.agentSent[0])
	f.mu.Unlock()

	// The continued turn desyncs again, with no input in between: stopped, the error shown.
	s.workStarted(context.Background(), "box", "s1", time.Now())
	again := desyncTurn("s1", text)
	again.UpdatedAt = turnEnd.Add(time.Minute)
	f.setSessions("box", again)
	triage(t, s, "s1")
	stopped := desyncStoppedLine(s.lang(context.Background()), "")
	stopped = strings.TrimRight(stopped[:strings.LastIndexAny(stopped, ":：")], " ")
	if e := entryOf(t, s, "s1"); e.WakeAt != nil || !e.Work.WakeAt.IsZero() || !strings.HasPrefix(e.Work.Line, stopped) ||
		!strings.Contains(e.Work.Wait, "mcp_github_search") {
		t.Fatalf("a second desync in a row was scheduled again: %+v", e)
	}
	s.workTick(context.Background(), time.Now().Add(time.Hour))
	if got := f.sentToAgents(); len(got) != 1 {
		t.Fatalf("second desync was continued: %v", got)
	}

	// The owner's next input desyncs too: that input gets its own one continue.
	s.workStarted(context.Background(), "box", "s1", time.Now())
	next := desyncTurn("s1", text)
	next.UpdatedAt = turnEnd.Add(2 * time.Minute)
	f.setSessions("box", next)
	triage(t, s, "s1")
	e = entryOf(t, s, "s1")
	if e.WakeAt == nil {
		t.Fatalf("a desync after a new input was not continued: %+v", e)
	}
	s.workTick(context.Background(), *e.WakeAt)
	if got := f.sentToAgents(); len(got) != 2 {
		t.Fatalf("after a new input: sent %v", got)
	}
}

func TestRuntimeStepDesyncAfterAnotherTransientErrorStillContinuesOnce(t *testing.T) {
	s, f := transientService(t)
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 Service Unavailable"))
	triage(t, s, "s1")
	s.workTick(context.Background(), *entryOf(t, s, "s1").WakeAt)
	if got := f.sentToAgents(); len(got) != 1 {
		t.Fatalf("503 was not continued: %v", got)
	}
	s.workStarted(context.Background(), "box", "s1", time.Now())
	c := desyncTurn("s1", desyncText)
	c.UpdatedAt = turnEnd.Add(time.Minute)
	f.setSessions("box", c)
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil {
		t.Fatalf("an earlier 503 used up the desync's continue: %+v", e)
	}
	s.workTick(context.Background(), *e.WakeAt)
	if got := f.sentToAgents(); len(got) != 2 || strings.HasSuffix(got[1], continueText) {
		t.Fatalf("desync after 503: sent %v", got)
	}
}

func TestAssistantRuntimeStepDesyncContinues(t *testing.T) {
	s, f := transientService(t)
	c := desyncTurn("s1", desyncText)
	c.Assistant = true
	f.setSessions("box", c)
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
		t.Fatalf("assistant desync was not scheduled: %+v", e)
	}
	// Without the runtime's code the same words stay where they were: permanent, never continued.
	s2, f2 := transientService(t)
	plain := apiErrorTurn("s1", desyncText)
	plain.Assistant = true
	f2.setSessions("box", plain)
	triage(t, s2, "s1")
	if e, ok := s2.workEntry([2]string{"box", "s1"}); ok && e.WakeAt != nil {
		t.Fatalf("an uncoded cancel was continued: %+v", e)
	}
}

// A collision desync (the expected step already ran, or a planner response took its place) continues once too, with
// the check-first message and no tool named as not run, even when the text lists some.
func TestRuntimeStepDesyncCollisionContinuesWithTheCheckFirstMessage(t *testing.T) {
	for _, text := range []string{doneText, plannerText + " (not run: run_command)"} {
		s, f := transientService(t)
		f.setSessions("box", desyncTurn("s1", text))
		triage(t, s, "s1")
		e := entryOf(t, s, "s1")
		if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
			t.Fatalf("%q: collision was not scheduled to continue: %+v", text, e)
		}
		s.workTick(context.Background(), *e.WakeAt)
		got := f.sentToAgents()
		want := prompts.RenderRuntimeStepDesyncContinue(answerLanguage(s.hello(context.Background()).Locale), nil, true)
		if len(got) != 1 || !strings.HasSuffix(got[0], want) || strings.Contains(got[0], "run_command") {
			t.Fatalf("%q: collision continuation = %v, want the check-first message", text, got)
		}
	}
}
