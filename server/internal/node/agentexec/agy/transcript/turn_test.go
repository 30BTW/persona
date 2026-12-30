package transcript_test

import (
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated from server/internal/node/agyturn_test.go (#41307, W13-4E).
func TestClassifyAgyTurnErrorKindQuotaAndTransient(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"individual quota with RESOURCE_EXHAUSTED 429", "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m.", proto.TurnErrorUsageLimit},
		{"account budget exhausted with RESOURCE_EXHAUSTED 429", "⚠ RESOURCE_EXHAUSTED (code 429): Account budget exhausted. Resets in 30m.", proto.TurnErrorUsageLimit},
		{"third-party quota without warning icon", "RESOURCE_EXHAUSTED (code 429): Third-party quota reached. Resets in 48h.", proto.TurnErrorUsageLimit},
		{"signed-out UNAUTHENTICATED status", "⚠ UNAUTHENTICATED (code 401): Please sign in again.", proto.TurnErrorUser},
		{"verification required", "⚠ Verification Required", proto.TurnErrorUser},
		{"503 UNAVAILABLE remains transient", "⚠ UNAVAILABLE (code 503): Slow down.", proto.TurnErrorTransient},
		{"generic 429 rate limit remains transient", "API Error: 429 Too Many Requests", proto.TurnErrorTransient},
		{"context overflow is a user error", "prompt length 1202961 exceeds max length 1040384", proto.TurnErrorUser},
		{"classic prompt too long is a user error", "Prompt is too long", proto.TurnErrorUser},
		{"503 service unavailable remains transient", "API Error: 503 Service Unavailable", proto.TurnErrorTransient},
		{"command too long is not a turn error", "command too long", ""},
		{"inline media budget is user", "resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824", proto.TurnErrorUser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agytranscript.ClassifyTurnErrorKind(tc.text); got != tc.want {
				t.Fatalf("ClassifyTurnErrorKind(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestApplyActivityAndTurnEvidence(t *testing.T) {
	const raw = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Run checks"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}` + "\n"
	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-1")
	turn := agytranscript.SummarizeTurn(steps)

	var s proto.Session
	s.Status = proto.StatusWorking
	agytranscript.ApplyActivity(&s, turn, false)
	if s.Activity == "" || s.ActivityAt == nil {
		t.Fatalf("ApplyActivity enabled did not set activity: %+v", s)
	}
	agytranscript.ApplyActivity(&s, turn, true)
	if s.Activity != "" || s.ActivityAt != nil {
		t.Fatalf("ApplyActivity disabled retained activity: %+v", s)
	}

	report := agytranscript.TurnReport{
		Conversation:    "conv-1",
		Event:           "PreInvocation",
		PromptDigest:    turn.InputDigest(),
		InvocationSteps: 1,
		At:              time.Date(2025, 1, 1, 0, 0, 2, 0, time.UTC),
	}
	agytranscript.ApplyTurnEvidence(&s, "conv-1", turn, false, report)
	if !s.NativeTurnVerified {
		t.Fatal("Working turn matching PreInvocation report was not verified")
	}

	const errRaw = raw + `{"step_index":2,"type":"ERROR_MESSAGE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:02Z","error":"API Error: 503 Service Unavailable"}` + "\n"
	errSteps, _ := agytranscript.ParseSteps([]byte(errRaw), "conv-1")
	errTurn := agytranscript.SummarizeTurn(errSteps)

	working := proto.Session{Status: proto.StatusWorking}
	agytranscript.ApplyTurnEvidence(&working, "conv-1", errTurn, false, agytranscript.TurnReport{})
	if working.TurnError != "" || working.TurnErrorKind != "" {
		t.Fatalf("Working session leaked TurnError: (%q, %q)", working.TurnError, working.TurnErrorKind)
	}

	done := proto.Session{Status: proto.StatusDone}
	agytranscript.ApplyTurnEvidence(&done, "conv-1", errTurn, false, agytranscript.TurnReport{})
	if done.TurnError != "API Error: 503 Service Unavailable" || done.TurnErrorKind != proto.TurnErrorTransient || !done.TurnErrorAfterWork {
		t.Fatalf("Done session missed TurnError fields: (%q, %q, afterWork=%v)", done.TurnError, done.TurnErrorKind, done.TurnErrorAfterWork)
	}
}

func TestSummarizeTurnAndEvidenceErrorsAndCancellation(t *testing.T) {
	t.Run("cancelled_error_clears_activity_and_drops_working_verification", func(t *testing.T) {
		raw := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Run checks"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60"}}]}` + "\n" +
			`{"step_index":2,"type":"ERROR_MESSAGE","source":"MODEL","status":"CANCELLED","created_at":"2025-01-01T00:00:02Z","error":"Cancelled"}` + "\n"
		steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-1")
		turn := agytranscript.SummarizeTurn(steps)
		var s proto.Session
		s.Status = proto.StatusWorking
		report := agytranscript.TurnReport{
			Conversation:    "conv-1",
			Event:           "PreInvocation",
			PromptDigest:    turn.InputDigest(),
			InvocationSteps: 1,
			At:              time.Date(2025, 1, 1, 0, 0, 3, 0, time.UTC),
		}
		agytranscript.ApplyTurnEvidence(&s, "conv-1", turn, false, report)
		if s.NativeTurnVerified || s.Activity != "" || s.TurnError != "" {
			t.Fatalf("cancelled turn retained verification/activity/error: %+v", s)
		}
	})

	t.Run("stop_verification_requires_settled_and_newer_final_reply", func(t *testing.T) {
		raw := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Hi"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:01Z","content":"Done."}` + "\n"
		steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-1")
		turn := agytranscript.SummarizeTurn(steps)
		base := agytranscript.TurnReport{
			Conversation:    "conv-1",
			Event:           "Stop",
			PromptDigest:    turn.InputDigest(),
			InvocationSteps: 1,
			At:              time.Date(2025, 1, 1, 0, 0, 2, 0, time.UTC),
		}
		unsettled := proto.Session{Status: proto.StatusDone}
		agytranscript.ApplyTurnEvidence(&unsettled, "conv-1", turn, false, base)
		if unsettled.NativeTurnVerified {
			t.Fatal("unsettled Stop was verified")
		}
		base.Settled = true
		settled := proto.Session{Status: proto.StatusDone}
		agytranscript.ApplyTurnEvidence(&settled, "conv-1", turn, false, base)
		if !settled.NativeTurnVerified || settled.LastText != "Done." {
			t.Fatalf("settled Stop not verified: %+v", settled)
		}
	})

	t.Run("quota_and_media_budget_turn_error_classification", func(t *testing.T) {
		quotaRaw := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Run tests"}` + "\n" +
			`{"step_index":1,"type":"ERROR_MESSAGE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:01Z","error":"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m."}` + "\n"
		qSteps, _ := agytranscript.ParseSteps([]byte(quotaRaw), "conv-1")
		qTurn := agytranscript.SummarizeTurn(qSteps)
		if qTurn.TurnErrorKind() != proto.TurnErrorUsageLimit || qTurn.TurnErrorAfterWork() {
			t.Fatalf("quota turn = (%q, afterWork=%v)", qTurn.TurnErrorKind(), qTurn.TurnErrorAfterWork())
		}

		mediaRaw := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Inspect clips"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"ffprobe clip.mov"}}]}` + "\n" +
			`{"step_index":2,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2025-01-01T00:00:02Z","error":"resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824"}` + "\n"
		mSteps, _ := agytranscript.ParseSteps([]byte(mediaRaw), "conv-1")
		mTurn := agytranscript.SummarizeTurn(mSteps)
		if mTurn.TurnErrorKind() != proto.TurnErrorUser || mTurn.TurnErrorCode() != proto.TurnErrorMediaBudgetExceeded || !mTurn.TurnErrorAfterWork() {
			t.Fatalf("media turn = (%q, %q, afterWork=%v)", mTurn.TurnErrorKind(), mTurn.TurnErrorCode(), mTurn.TurnErrorAfterWork())
		}
	})
}
