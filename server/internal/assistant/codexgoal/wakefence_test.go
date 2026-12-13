package codexgoal

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWakeGenerationBaseNormalizesNamespacesAndRetrySuffix(t *testing.T) {
	cases := map[string]string{
		"wait:abc12345":                            "wait:abc12345",
		"wake:wait:abc12345":                       "wait:abc12345",
		"wake:park:2026-12-12T03:52:35.123456789Z": "park:2026-12-12T03:52:35.123456789Z",
		"wake:wait:abc12345:retry2":                "wait:abc12345",
		"wait:abc12345:retry3":                     "wait:abc12345",
		"wake:wait:abc12345:retry":                 "wait:abc12345:retry", // no digits: not a retry suffix
	}
	for in, want := range cases {
		if got := wakeGenerationBase(in); got != want {
			t.Errorf("wakeGenerationBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWakeFenceBookTTLGenerationIsolationAndClear(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &WakeFenceBook{}
	now := time.Now()
	b.Arm(ref, "wake:wait:old", now)
	if !b.Fenced(ref, "wait:old", now) {
		t.Fatal("fence should match inside TTL")
	}
	if b.Fenced(ref, "wait:old", now.Add(wakeFenceTTL+time.Second)) {
		t.Fatal("expired fence must not block the pause")
	}
	b.Arm(ref, "wake:wait:old", now)
	if b.Fenced(ref, "wait:new", now) {
		t.Fatal("a different generation must not be fenced by the old episode")
	}
	if !b.Clear(ref) {
		t.Fatal("clear should report the armed fence")
	}
	if b.Clear(ref) {
		t.Fatal("second clear must report no fence")
	}
}

func TestWakeFenceBookIsKeyedPerSession(t *testing.T) {
	b := &WakeFenceBook{}
	now := time.Now()
	b.Arm(assistantwire.SessionRef{MachineID: "box", SessionID: "a"}, "wake:wait:1", now)
	if b.Fenced(assistantwire.SessionRef{MachineID: "box", SessionID: "b"}, "wait:1", now) {
		t.Fatal("fence must not apply to another session")
	}
	if b.Fenced(assistantwire.SessionRef{MachineID: "other", SessionID: "a"}, "wait:1", now) {
		t.Fatal("fence must not match another machine")
	}
}

func TestAppendPausedGoalWakeGuidance(t *testing.T) {
	got := AppendPausedGoalWakeGuidance("wake body")
	if !strings.Contains(got, "paused goal does not pause the task") {
		t.Fatalf("guidance missing: %q", got)
	}
	if AppendPausedGoalWakeGuidance(got) != got {
		t.Fatal("append must be idempotent")
	}
	if !strings.HasPrefix(got, "wake body\n") {
		t.Fatalf("body should precede the note: %q", got)
	}
}
