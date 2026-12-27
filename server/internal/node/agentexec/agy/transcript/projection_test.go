package transcript_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCancelledPlannerProjection(t *testing.T) {
	for _, calls := range []string{"[]", "[null]", `[{"name":"view_file"}]`} {
		raw := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","content":"go"}
{"step_index":1,"type":"PLANNER_RESPONSE","status":"CANCELED","content":" ","tool_calls":%s,"output_tokens":7}`, calls)
		steps, _ := transcript.ParseSteps([]byte(raw), "conv")
		wantSeq, wantTokens := 0, 7
		if calls == "[]" {
			wantSeq, wantTokens = 2, 0
		}
		h := transcript.MapHistory(steps, time.Unix(1, 0), nil)
		seq := transcript.SummarizeTurn(steps).CancelledSeq()
		tokens := transcript.ExtractUsage(steps).OutputTokens()
		if seq != wantSeq || tokens != wantTokens || h.Usage().OutputTokens() != wantTokens {
			t.Errorf("calls %s: cancelled seq %d, usage %d, history usage %d", calls, seq, tokens, h.Usage().OutputTokens())
		}
	}

	// Empty cancelled PLANNER_RESPONSE after tool work clears stale Activity and Working verification.
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-01T00:00:00Z","content":"run checks"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 30"}}]}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-01-01T00:00:02Z"}`,
	}, "\n") + "\n"
	steps, _ := transcript.ParseSteps([]byte(raw), "conv-cancel-activity")
	turn := transcript.SummarizeTurn(steps)
	if turn.CancelledSeq() != 3 || turn.Activity() != "" || turn.TurnError() != "" {
		t.Fatalf("empty cancelled planner = (cancelledSeq=%d, activity=%q, turnErr=%q), want (3, \"\", \"\")",
			turn.CancelledSeq(), turn.Activity(), turn.TurnError())
	}
	sess := proto.Session{Status: proto.StatusWorking}
	report := transcript.TurnReport{
		Conversation:    "conv-cancel-activity",
		Event:           "PreInvocation",
		PromptDigest:    turn.InputDigest(),
		InvocationSteps: 1,
		At:              time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC),
	}
	transcript.ApplyTurnEvidence(&sess, "conv-cancel-activity", turn, false, report)
	if sess.NativeTurnVerified || sess.Activity != "" {
		t.Fatalf("cancelled turn retained verification or activity: %+v", sess)
	}

	// Cancelled PLANNER_RESPONSE with an explicit error still classifies as cancelled even when tool_calls is non-empty.
	errWithCalls := `{"step_index":0,"type":"USER_INPUT","content":"go"}
{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","error":"Cancelled","tool_calls":[{"name":"view_file"}],"output_tokens":9}`
	errSteps, _ := transcript.ParseSteps([]byte(errWithCalls), "conv-cancel-err")
	if got := transcript.SummarizeTurn(errSteps); got.CancelledSeq() != 2 || got.TurnError() != "" {
		t.Fatalf("cancelled planner with error+calls = (cancelledSeq=%d, turnErr=%q), want (2, \"\")", got.CancelledSeq(), got.TurnError())
	}
	if tokens := transcript.ExtractUsage(errSteps).OutputTokens(); tokens != 0 {
		t.Fatalf("cancelled planner with error+calls counted %d output tokens, want 0", tokens)
	}
}

func checkCancelledError(t rapid.TB, status string, count int) {
	raw := `{"type":"PLANNER_RESPONSE","status":"DONE","content":"answer"}
{"type":"SYSTEM_MESSAGE","content":"background done"}
`
	raw += strings.Repeat(fmt.Sprintf(`{"type":"ERROR_MESSAGE","status":%q,"error":"stopped"}
`, status), count)
	steps, _ := transcript.ParseSteps([]byte(raw), "conv")
	if items := transcript.MapHistory(steps, time.Unix(1, 0), nil).Items(); len(items) != 1 || items[0].Text != "answer" {
		t.Fatalf("cancelled errors should leave only the original answer, got %d items", len(items))
	}
}

func TestCancelledErrorDoesNotWake(t *testing.T) {
	checkCancelledError(t, "CANCELLED", 1)
}

func TestRapidCancelledErrorDoesNotWake(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		status := rapid.SampledFrom([]string{"CANCELED", "cancelled", "CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELED"}).Draw(t, "status")
		checkCancelledError(t, status, rapid.IntRange(1, 5).Draw(t, "count"))
	})
}

func checkLateRunningUpdate(t rapid.TB, gap int, status, content string) {
	early := fmt.Sprintf(`{"step_index":0,"type":"GENERIC","status":"RUNNING","content":"start"}
{"step_index":%d,"type":"GENERIC","status":"DONE","content":"later"}
`, gap)
	late := fmt.Sprintf(`{"step_index":0,"type":"GENERIC","status":%q,"content":%q}`, status, content)
	fold := transcript.NewAgyFold().SetConversation("conv")
	fold.Add([]byte(early))
	fold.Add([]byte(late))
	steps, rev := transcript.ParseSteps([]byte(early+late), "conv")
	want := ""
	if status == "DONE" || content != "start" {
		sum := sha256.Sum256([]byte(late))
		want = fmt.Sprintf("%x", sum[:10])
	}
	if fold.Native() != want || rev.Native() != want || len(steps) != 2 || steps[0].Content() != content || steps[1].Seq() != gap+1 {
		t.Fatalf("incremental %q, full %q, want %q with both steps retained", fold.Native(), rev.Native(), want)
	}
}

func TestLateRunningCompletion(t *testing.T) {
	checkLateRunningUpdate(t, 1, "DONE", "start")
	checkLateRunningUpdate(t, 2, "DONE", "output")

	// A background GENERIC step that already transitioned RUNNING -> DONE still advances
	// Native() if a subsequent out-of-order update changes its rendered output.
	early := strings.Join([]string{
		`{"step_index":0,"type":"GENERIC","status":"RUNNING","created_at":"2026-01-01T00:00:00Z","content":"Tool is running as a background task with task id: conv/task-1"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":"Waiting."}`,
		`{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"first output"}`,
	}, "\n") + "\n"
	second := `{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"updated output"}` + "\n"
	fold := transcript.NewAgyFold().SetConversation("conv")
	fold.Add([]byte(early))
	firstNative := fold.Native()
	fold.Add([]byte(second))
	_, fullRev := transcript.ParseSteps([]byte(early+second), "conv")
	if firstNative == "" || fold.Native() == firstNative || fold.Native() != fullRev.Native() {
		t.Fatalf("second background update native = %q (first %q, full %q)", fold.Native(), firstNative, fullRev.Native())
	}
}

func TestRapidLateRunningUpdate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		checkLateRunningUpdate(t, rapid.IntRange(1, 20).Draw(t, "gap"),
			rapid.SampledFrom([]string{"RUNNING", "DONE"}).Draw(t, "status"),
			rapid.SampledFrom([]string{"start", "output", ""}).Draw(t, "content"))
	})
}

func checkSteeredPromptNotices(t rapid.TB, count int) {
	steps := make([]transcript.AgyStep, count)
	for i := range steps {
		var notice promptnotice.Notice
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"text":"notice %d"}`, i)), &notice); err != nil {
			t.Fatal(err)
		}
		steps[i].SetType("USER_INPUT").SetContent("go").SetSeq(i + 1).SetKey(fmt.Sprint(i)).SetSteered(i > 0).SetPromptNotice(&notice)
	}
	var seen int
	for _, item := range transcript.MapHistory(steps, time.Unix(1, 0), nil).Items() {
		if item.Role == "system" {
			if item.Text != fmt.Sprintf("notice %d", seen) || item.ID != fmt.Sprintf("%d#1", seen) || item.Seq != seen+1 {
				t.Fatalf("unexpected notice %d: %q at %s, seq %d", seen, item.Text, item.ID, item.Seq)
			}
			seen++
		}
	}
	if seen != count {
		t.Fatalf("got %d notices, want %d", seen, count)
	}
}

func TestSteeredPromptNotices(t *testing.T) {
	checkSteeredPromptNotices(t, 2)

	// A steered input carrying its own notice flushes the earlier prompt's pendingNotice
	// under the pre-steer silent-finish state: trailing noise from the already-silent prompt
	// is suppressed while the steered input's own notice remains visible.
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:09Z","content":"Also check the queue."}`,
	}, "\n") + "\n"
	steps, _ := transcript.ParseSteps([]byte(raw), "conv-steer-silent")
	var noiseNotice, steerNotice promptnotice.Notice
	if err := json.Unmarshal([]byte(`{"text":"response encountered a generation error"}`), &noiseNotice); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"text":"response encountered a generation error"}`), &steerNotice); err != nil {
		t.Fatal(err)
	}
	steps[0].SetPromptNotice(&noiseNotice)
	steps[3].SetSteered(true).SetPromptNotice(&steerNotice)

	var notices []string
	for _, it := range transcript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil).Items() {
		if it.Role == "system" && it.Kind == proto.KindNotice {
			notices = append(notices, it.ID+":"+it.Text)
		}
	}
	wantID := steps[3].Key() + "#1:response encountered a generation error"
	if len(notices) != 1 || notices[0] != wantID {
		t.Fatalf("notices = %v, want [%s]", notices, wantID)
	}
}

func TestRapidSteeredPromptNotices(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		checkSteeredPromptNotices(t, rapid.IntRange(2, 12).Draw(t, "count"))
	})
}
