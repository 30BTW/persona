package transcript_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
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
	// An earlier live (RUNNING) step completing in place keeps rev.native empty so
	// watchers deliver the updated item via StepHashes without forcing a history reset.
	if fold.Native() != "" || rev.Native() != "" || len(steps) != 2 || steps[0].Content() != content || steps[1].Seq() != gap+1 {
		t.Fatalf("incremental %q, full %q, want empty native rev with both steps retained", fold.Native(), rev.Native())
	}
}

func TestLateRunningCompletion(t *testing.T) {
	// Ordinary earlier RUNNING step completions update in place without bumping native rev.
	checkLateRunningUpdate(t, 1, "DONE", "start")
	checkLateRunningUpdate(t, 2, "DONE", "output")
	checkLateRunningUpdate(t, 2, "CORTEX_STEP_STATUS_ERROR", "start")

	// Earlier RUNNING background tasks advance Native() whenever their rendered output
	// changes (both on initial completion and later rewrites), while identical or
	// status-only re-emissions keep Native() unchanged.
	started := strings.Join([]string{
		`{"step_index":0,"type":"GENERIC","status":"RUNNING","created_at":"2026-01-01T00:00:00Z","content":"Tool is running as a background task with task id: conv/task-1"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":"Waiting."}`,
	}, "\n") + "\n"
	statusOnlyDone := `{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Tool is running as a background task with task id: conv/task-1"}` + "\n"
	firstDone := `{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"first output"}` + "\n"
	secondDone := `{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"updated output"}` + "\n"

	statusFold := transcript.NewAgyFold().SetConversation("conv")
	statusFold.Add([]byte(started))
	statusFold.Add([]byte(statusOnlyDone))
	if statusFold.Native() != "" {
		t.Fatalf("status-only background completion bumped native rev: %q", statusFold.Native())
	}

	fold := transcript.NewAgyFold().SetConversation("conv")
	fold.Add([]byte(started))
	fold.Add([]byte(firstDone))
	firstSum := sha256.Sum256([]byte(strings.TrimSpace(firstDone)))
	wantFirst := fmt.Sprintf("%x", firstSum[:10])
	if fold.Native() != wantFirst {
		t.Fatalf("first background output native = %q, want %q", fold.Native(), wantFirst)
	}
	fold.Add([]byte(firstDone))
	if fold.Native() != wantFirst {
		t.Fatalf("identical background re-emission changed native rev: %q", fold.Native())
	}
	fold.Add([]byte(secondDone))
	_, fullRev := transcript.ParseSteps([]byte(started+firstDone+firstDone+secondDone), "conv")
	secondSum := sha256.Sum256([]byte(strings.TrimSpace(secondDone)))
	wantSecond := fmt.Sprintf("%x", secondSum[:10])
	if fold.Native() != wantSecond || fullRev.Native() != wantSecond {
		t.Fatalf("second background rewrite native = %q (full %q), want %q", fold.Native(), fullRev.Native(), wantSecond)
	}

	// Earlier RUNNING PLANNER_RESPONSE transitioning to empty CANCELLED drops projected items
	// and must advance Native() so watchers remove stale assistant text; partial cancelled
	// output without an error keeps its projected item and leaves Native() empty.
	runningPlanner := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"go"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-01-01T00:00:01Z","content":"Working..."}`,
		`{"step_index":2,"type":"GENERIC","status":"RUNNING","created_at":"2026-01-01T00:00:02Z","content":"tool"}`,
	}, "\n") + "\n"
	partialCancel := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-01-01T00:00:01Z","content":"Working..."}` + "\n"
	partialFold := transcript.NewAgyFold().SetConversation("conv")
	partialFold.Add([]byte(runningPlanner))
	partialFold.Add([]byte(partialCancel))
	if partialFold.Native() != "" {
		t.Fatalf("partial cancelled planner with visible content bumped native rev: %q", partialFold.Native())
	}

	emptyCancel := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-01-01T00:00:01Z","content":""}` + "\n"
	cancelFold := transcript.NewAgyFold().SetConversation("conv")
	cancelFold.Add([]byte(runningPlanner))
	cancelFold.Add([]byte(emptyCancel))
	_, cancelFullRev := transcript.ParseSteps([]byte(runningPlanner+emptyCancel), "conv")
	cancelSum := sha256.Sum256([]byte(strings.TrimSpace(emptyCancel)))
	wantCancel := fmt.Sprintf("%x", cancelSum[:10])
	if cancelFold.Native() != wantCancel || cancelFullRev.Native() != wantCancel {
		t.Fatalf("empty cancelled planner native = %q (full %q), want %q", cancelFold.Native(), cancelFullRev.Native(), wantCancel)
	}

	// Earlier RUNNING PLANNER_RESPONSE transitioning to ERROR replaces #text with #0 (API Error)
	// and must also advance Native() so watchers do not keep the stale #text item alongside #0.
	errUpdate := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_ERROR","created_at":"2026-01-01T00:00:01Z","content":"Upstream error"}` + "\n"
	errFold := transcript.NewAgyFold().SetConversation("conv")
	errFold.Add([]byte(runningPlanner))
	errFold.Add([]byte(errUpdate))
	_, errFullRev := transcript.ParseSteps([]byte(runningPlanner+errUpdate), "conv")
	errSum := sha256.Sum256([]byte(strings.TrimSpace(errUpdate)))
	wantErr := fmt.Sprintf("%x", errSum[:10])
	if errFold.Native() != wantErr || errFullRev.Native() != wantErr {
		t.Fatalf("errored earlier planner native = %q (full %q), want %q", errFold.Native(), errFullRev.Native(), wantErr)
	}
}

type memCheckpointStore struct {
	payloads map[string][]byte
	metas    map[string]diskindex.Meta
	deleted  []string
}

func (s *memCheckpointStore) Load(key string) ([]byte, diskindex.Meta, bool) {
	p, ok := s.payloads[key]
	if !ok {
		return nil, diskindex.Meta{}, false
	}
	return p, s.metas[key], true
}

func (s *memCheckpointStore) Save(key string, meta diskindex.Meta, payload []byte) error {
	if s.payloads == nil {
		s.payloads = map[string][]byte{}
		s.metas = map[string]diskindex.Meta{}
	}
	s.payloads[key] = append([]byte(nil), payload...)
	s.metas[key] = meta
	return nil
}

func (s *memCheckpointStore) Delete(key string) {
	delete(s.payloads, key)
	delete(s.metas, key)
	s.deleted = append(s.deleted, key)
}

func TestLoadCheckpointRejectsObsoleteVersionAndMatchesFreshParse(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Check"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-01-01T00:00:01Z","content":"Checking"}`,
		`{"step_index":2,"type":"GENERIC","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-01-01T00:00:02Z","content":"ok"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-01-01T00:00:01Z","content":"Checking"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Stat(transcript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	parsed, _, _, err := transcript.ReadExport(root, transcript.TranscriptPath, info, "conv-ckpt", nil, *transcript.NewAgyRevision(), now, false)
	if err != nil {
		t.Fatalf("ReadExport: %v", err)
	}
	rev := parsed.Fold().Revision(parsed.Length(), parsed.DigestSum())
	_, freshRev := transcript.ParseSteps([]byte(raw), "conv-ckpt")
	if rev.Native() != "" || freshRev.Native() != "" {
		t.Fatalf("expected empty native rev on status-only completion, got parsed=%q fresh=%q", rev.Native(), freshRev.Native())
	}

	store := &memCheckpointStore{}
	transcript.SaveCheckpoint(store, root, "k", transcript.TranscriptPath, "conv-ckpt", info, parsed, nil, nil, rev)
	restored, _, restoredRev := transcript.LoadCheckpoint(store, root, "k", transcript.TranscriptPath, "conv-ckpt", info, nil, now)
	if restored == nil || restoredRev == nil || restored.Fold().Native() != freshRev.Native() || restoredRev.Native() != freshRev.Native() {
		t.Fatalf("v2 checkpoint did not restore fresh native rev: restored=%v rev=%v", restored, restoredRev)
	}

	// Simulate an obsolete v1 checkpoint carrying a stale native digest from pre-v5 code.
	rawPayload := store.payloads["k"]
	if !bytes.Contains(rawPayload, []byte(`"version":2`)) {
		t.Fatalf("expected saved checkpoint to encode version 2, got %s", rawPayload)
	}
	legacy := bytes.Replace(rawPayload, []byte(`"version":2`), []byte(`"version":1`), 1)
	legacy = bytes.Replace(legacy, []byte(`"has_data":true`), []byte(`"native":"stale00001","has_data":true`), 1)
	store.payloads["k"] = legacy

	if p, f, r := transcript.LoadCheckpoint(store, root, "k", transcript.TranscriptPath, "conv-ckpt", info, nil, now); p != nil || f != nil || r != nil {
		t.Fatalf("obsolete v1 checkpoint was not rejected: p=%v f=%v r=%v", p, f, r)
	}
	if _, stillPresent := store.payloads["k"]; stillPresent || len(store.deleted) != 1 || store.deleted[0] != "k" {
		t.Fatalf("obsolete v1 checkpoint was not deleted: present=%v deleted=%v", stillPresent, store.deleted)
	}
}

func TestRapidLateRunningUpdate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		checkLateRunningUpdate(t, rapid.IntRange(1, 20).Draw(t, "gap"),
			rapid.SampledFrom([]string{"RUNNING", "DONE", "ERROR", "CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_CANCELLED"}).Draw(t, "status"),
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
