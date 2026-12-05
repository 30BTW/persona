//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubTimelineChatModel struct {
	mu       sync.Mutex
	requests []ai.Request
	fn       func(call int, req ai.Request) (ai.Reply, error)
}

func (m *stubTimelineChatModel) Chat(_ context.Context, req ai.Request) (ai.Reply, error) {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	call := len(m.requests)
	fn := m.fn
	m.mu.Unlock()
	return fn(call, req)
}

func (m *stubTimelineChatModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func TestTimelineImportancePurposeRegistration(t *testing.T) {
	var found *ModelPurpose
	for i := range modelPurposes {
		if modelPurposes[i].ID == purposeTimelineImportance {
			found = &modelPurposes[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("purpose %q not registered in modelPurposes", purposeTimelineImportance)
	}
	if found.Parent != "inbox.triage" || found.Kind != "api" || found.Group != "group_triage" {
		t.Fatalf("unexpected purpose definition: %+v", *found)
	}
	if ownModelRecord(purposeTimelineImportance) {
		t.Fatalf("purpose %q must stay read-only (not in ownModelRecord)", purposeTimelineImportance)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		loc := found.localized(lang)
		if loc.Name == "" || strings.Contains(loc.Name, "name_timeline_importance") {
			t.Fatalf("missing localized name for %s: %q", lang, loc.Name)
		}
		if loc.Description == "" || strings.Contains(loc.Description, "desc_timeline_importance") {
			t.Fatalf("missing localized description for %s: %q", lang, loc.Description)
		}
	}
}

func TestTimelineImportanceTurnSettledGatingCachingAndEvent(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{SessionID: "asst-1", Assistant: true, Status: proto.StatusIdle, Rev: 10},
		proto.Session{SessionID: "agent-1", Assistant: false, Status: proto.StatusIdle, Rev: 10},
	)
	s := newServiceOn(t, f, rich)

	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Compare hotel A and hotel B"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Hotel A is $120/night near station; Hotel B is $160/night."},
		{ID: "u2#0", Seq: 3, TS: t0.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "<persona-context>hidden</persona-context>\nLet's pick Hotel A and keep total budget under $800."},
		{ID: "t2#0", Seq: 4, TS: t0.Add(2*time.Minute + 5*time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "bash1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo secret"}`)},
		{ID: "r2#0", Seq: 5, TS: t0.Add(2*time.Minute + 6*time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash1", IsError: true, Text: "exit 1"},
		{ID: "a2#0", Seq: 6, TS: t0.Add(3 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Locked in Hotel A with an $800 total budget."},
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "asst-1", History: "h1", Revision: 10,
		FromSeq: 0, ThroughSeq: 6, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "agent-1", History: "ha1", Revision: 10,
		FromSeq: 0, ThroughSeq: 6, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	stub := &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			if !req.DisableThinking || !req.BoundOutput {
				t.Errorf("expected DisableThinking=true and BoundOutput=true, got %+v", req)
			}
			body := req.Messages[0].Content
			if strings.Contains(body, "<persona-context>") || strings.Contains(body, "exit 1") {
				t.Errorf("payload leaked injected context or tool error: %s", body)
			}
			if !strings.Contains(body, "Compare hotel A") {
				t.Errorf("expected previous turn micro-summary in payload: %s", body)
			}
			// Include an illegal mark ("error") to verify strict mark filtering.
			return ai.Reply{Text: `{"marks":["decision","error"],"reason":"User locked in Hotel A and $800 budget."}`}, nil
		},
	}
	s.timelineImportanceChat = stub

	// 1. Toggle OFF: zero model calls.
	s.timelineImportanceTurnSettled(ctx, "server", "asst-1")
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 0 {
		t.Fatalf("expected 0 model calls when toggle is off, got %d", stub.callCount())
	}

	// Enable timeline_highlights Labs toggle.
	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != 200 {
		t.Fatalf("enable toggle: %d %s", w.Code, w.Body.String())
	}

	// 2. Agent session (non-Assistant): Phase A skips model calls.
	s.timelineImportanceTurnSettled(ctx, "server", "agent-1")
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 0 {
		t.Fatalf("expected 0 model calls for coding agent session in Phase A, got %d", stub.callCount())
	}

	// 3. Assistant session settled: calls model once, persists decision (filtering out "error").
	s.timelineImportanceTurnSettled(ctx, "server", "asst-1")
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 1 {
		t.Fatalf("expected 1 model call for assistant turn, got %d", stub.callCount())
	}
	got, err := rich.TimelineTurnJudgments(ctx, "server", "asst-1", "h1")
	if err != nil {
		t.Fatal(err)
	}
	row, ok := got["u2#0"]
	if !ok {
		t.Fatalf("expected cached row for u2#0, got %+v", got)
	}
	if !slices.Equal(row.Marks, []string{proto.MarkDecision}) {
		t.Fatalf("u2#0 marks = %v, want [decision]", row.Marks)
	}

	// 4. Re-triggering on unchanged content hits cache with 0 additional calls.
	s.timelineImportanceTurnSettled(ctx, "server", "asst-1")
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 1 {
		t.Fatalf("expected cache hit (still 1 call), got %d", stub.callCount())
	}
}

func TestTimelineImportanceOnDemandBackfillLast40Turns(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "long-chat", Assistant: true, Status: proto.StatusIdle, Rev: 90})
	s := newServiceOn(t, f, rich)

	// Enable Labs toggle.
	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != 200 {
		t.Fatalf("enable toggle: %d %s", w.Code, w.Body.String())
	}

	// Seed 45 durable turns (turns 1..45). Backfill must judge ONLY turns 6..45 (last 40) in batches of 8 (5 calls).
	var items []proto.Item
	seq := 0
	for i := 1; i <= 45; i++ {
		seq++
		items = append(items, proto.Item{
			ID: fmt.Sprintf("u%d#0", i), Seq: seq, TS: t0.Add(time.Duration(i) * time.Minute),
			Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("Turn %d question", i),
		})
		seq++
		items = append(items, proto.Item{
			ID: fmt.Sprintf("a%d#0", i), Seq: seq, TS: t0.Add(time.Duration(i)*time.Minute + 20*time.Second),
			Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("Turn %d answer", i),
		})
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "long-chat", History: "h-long", Revision: 90,
		FromSeq: 0, ThroughSeq: seq, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	stub := &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			var in timelineBatchInput
			if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
				return ai.Reply{}, err
			}
			if len(in.Turns) > timelineImportanceBatchSize {
				t.Errorf("batch exceeded limit: got %d, max %d", len(in.Turns), timelineImportanceBatchSize)
			}
			var out timelineBatchOutput
			for _, turn := range in.Turns {
				var marks []string
				reason := ""
				if turn.Turn == "u10#0" {
					marks = []string{proto.MarkDecision}
					reason = "Set direction."
				} else if turn.Turn == "u45#0" {
					marks = []string{proto.MarkConclusion}
					reason = "Final conclusion."
				}
				out.Results = append(out.Results, timelineBatchItemOutput{Turn: turn.Turn, Marks: marks, Reason: reason})
			}
			raw, _ := json.Marshal(out)
			return ai.Reply{Text: string(raw)}, nil
		},
	}
	s.timelineImportanceChat = stub

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"long-chat","user_inputs":true,"meta_only":true,"highlights":true}`),
	})

	// First read returns immediately with highlights_pending=true and triggers async backfill.
	firstOut, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	var firstIdx proto.UserInputIndex
	firstRaw, _ := json.Marshal(firstOut)
	if err := json.Unmarshal(firstRaw, &firstIdx); err != nil {
		t.Fatal(err)
	}
	if !firstIdx.HighlightsPending {
		t.Fatalf("expected highlights_pending=true on unjudged older conversation")
	}

	// Wait for background batched backfill to complete.
	s.timelineImportanceWorkers.wg.Wait()

	if stub.callCount() != 5 {
		t.Fatalf("expected 5 batches for 40 turns (8/batch), got %d calls", stub.callCount())
	}
	cached, err := rich.TimelineTurnJudgments(ctx, "server", "long-chat", "h-long")
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 40 {
		t.Fatalf("expected exactly 40 cached turns (last 40), got %d", len(cached))
	}
	if _, earlyPresent := cached["u5#0"]; earlyPresent {
		t.Fatalf("turn u5#0 outside last-40 window must not be backfilled")
	}

	// Second read returns overlaid decision & conclusion marks with highlights_pending=false and 0 new model calls.
	secondOut, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	var secondIdx proto.UserInputIndex
	secondRaw, _ := json.Marshal(secondOut)
	if err := json.Unmarshal(secondRaw, &secondIdx); err != nil {
		t.Fatal(err)
	}
	if secondIdx.HighlightsPending {
		t.Fatalf("expected highlights_pending=false after backfill completed")
	}
	if stub.callCount() != 5 {
		t.Fatalf("expected 0 extra model calls on cached read, got %d total", stub.callCount())
	}
	byID := map[string][]string{}
	for _, pos := range secondIdx.Inputs {
		byID[pos.ID] = pos.Marks
	}
	if !slices.Equal(byID["u10#0"], []string{proto.MarkDecision}) {
		t.Fatalf("u10#0 marks = %v, want [decision]", byID["u10#0"])
	}
	if !slices.Equal(byID["u45#0"], []string{proto.MarkConclusion}) {
		t.Fatalf("u45#0 marks = %v, want [conclusion]", byID["u45#0"])
	}
	if len(byID["u20#0"]) != 0 {
		t.Fatalf("ordinary turn u20#0 marks = %v, want empty", byID["u20#0"])
	}
}

func TestTimelineImportanceRetriesDegradationAndRewindIsolation(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "asst-r", Assistant: true, Status: proto.StatusIdle, Rev: 10})
	s := newServiceOn(t, f, rich)
	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Investigate timeout"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Root cause: cache key missed locale prefix."},
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "asst-r", History: "h1", Revision: 10,
		FromSeq: 0, ThroughSeq: 2, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Paused error stops immediately without retrying.
	pausedStub := &stubTimelineChatModel{
		fn: func(_ int, _ ai.Request) (ai.Reply, error) {
			return ai.Reply{}, &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota}}
		},
	}
	s.timelineImportanceChat = pausedStub
	s.timelineImportanceTurnSettled(ctx, "server", "asst-r")
	s.timelineImportanceWorkers.wg.Wait()
	if pausedStub.callCount() != 1 {
		t.Fatalf("paused error must stop immediately without retry, got %d calls", pausedStub.callCount())
	}

	// 2. Invalid JSON retries up to 2 times and succeeds on attempt 2.
	retryStub := &stubTimelineChatModel{
		fn: func(call int, _ ai.Request) (ai.Reply, error) {
			if call == 1 {
				return ai.Reply{Text: "not valid json"}, nil
			}
			return ai.Reply{Text: `{"marks":["conclusion"],"reason":"Identified root cause of timeout."}`}, nil
		},
	}
	s.timelineImportanceChat = retryStub
	s.timelineImportanceTurnSettled(ctx, "server", "asst-r")
	s.timelineImportanceWorkers.wg.Wait()
	if retryStub.callCount() != 2 {
		t.Fatalf("expected 2 calls (1 invalid JSON + 1 retry), got %d", retryStub.callCount())
	}
	gotH1, err := rich.TimelineTurnJudgments(ctx, "server", "asst-r", "h1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotH1["u1#0"].Marks, []string{proto.MarkConclusion}) {
		t.Fatalf("h1 u1#0 marks = %v, want [conclusion]", gotH1["u1#0"].Marks)
	}

	// 3. Rewind produces a new history token h2: h1 cache must NOT bleed into h2.
	gotH2, err := rich.TimelineTurnJudgments(ctx, "server", "asst-r", "h2")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotH2) != 0 {
		t.Fatalf("rewound history h2 unexpectedly inherited h1 cache: %+v", gotH2)
	}

	// 4. Non-transient error does not retry and triggers session cooldown.
	failStub := &stubTimelineChatModel{
		fn: func(_ int, _ ai.Request) (ai.Reply, error) {
			return ai.Reply{}, errors.New("bad request")
		},
	}
	s.timelineImportanceChat = failStub
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "asst-r", History: "h2", Revision: 11,
		FromSeq: 0, ThroughSeq: 2, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	s.timelineImportanceTurnSettled(ctx, "server", "asst-r")
	s.timelineImportanceWorkers.wg.Wait()
	if failStub.callCount() != 1 {
		t.Fatalf("non-transient error must not retry, got %d calls", failStub.callCount())
	}
	if !s.timelineImportanceWorkers.inCooldown(wireids.MachineID("server"), wireids.SessionID("asst-r"), time.Now()) {
		t.Fatalf("expected cooldown to be recorded after failure")
	}

	// 5. Ensure TimelineHighlightsChanged event type is recognized by assistantwire.
	if assistantwire.TimelineHighlightsChanged != "timeline_highlights" {
		t.Fatalf("unexpected event type: %q", assistantwire.TimelineHighlightsChanged)
	}
}

func TestTimelineImportanceOmittedMarksTreatedAsEmpty(t *testing.T) {
	ctx := t.Context()

	// Direct parsers: omitted "marks" must parse cleanly as empty marks, not invalid JSON.
	marks, reason, err := parseTimelineSingleResponse(`{}`)
	if err != nil {
		t.Fatalf("parseTimelineSingleResponse({}): %v", err)
	}
	if len(marks) != 0 || reason != "" {
		t.Fatalf("parseTimelineSingleResponse({}) = (%v, %q), want empty", marks, reason)
	}

	known := map[proto.UserInputItemID]bool{"t1": true, "t2": true}
	parsed, err := parseTimelineBatchResponse(`{"results":[{"id":"t1"},{"id":"t2","marks":["decision"],"reason":"Locked scope"}]}`, known)
	if err != nil {
		t.Fatalf("parseTimelineBatchResponse omitted marks: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("parsed batch entries = %d, want 2", len(parsed))
	}
	if len(filterModelImportanceMarks(parsed["t1"].Marks)) != 0 {
		t.Fatalf("t1 marks = %v, want empty", parsed["t1"].Marks)
	}
	if !slices.Equal(filterModelImportanceMarks(parsed["t2"].Marks), []string{proto.MarkDecision}) {
		t.Fatalf("t2 marks = %v, want [decision]", parsed["t2"].Marks)
	}

	// Production single & batch judges: omitted "marks" returns empty marks and caches both batch rows.
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, &highlightRichStore{memHistoryStore: newMemHistoryStore()})
	s.timelineImportanceChat = &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			if strings.Contains(req.Messages[0].Content, `"turns":[`) {
				return ai.Reply{Text: `{"results":[{"id":"t1"},{"id":"t2","marks":["decision"],"reason":"Locked scope"}]}`}, nil
			}
			return ai.Reply{Text: `{}`}, nil
		},
	}

	turns := []timelineTurnMaterial{
		{item: "t1", seq: 1, ask: "ok", answer: "continuing", hash: "h1"},
		{item: "t2", seq: 3, ask: "Lock Postgres only.", answer: "Locked.", hash: "h2"},
	}
	sMarks, sReason, err := s.judgeTimelineTurnSingle(ctx, turns[0], nil)
	if err != nil {
		t.Fatalf("judgeTimelineTurnSingle omitted marks: %v", err)
	}
	if len(sMarks) != 0 || sReason != "" {
		t.Fatalf("judgeTimelineTurnSingle omitted marks = (%v, %q), want empty", sMarks, sReason)
	}

	rows, err := s.judgeTimelineTurnsBatch(ctx, wireids.MachineID("m"), wireids.SessionID("s"), "hist", "fp", turns, []int{0, 1}, nil)
	if err != nil {
		t.Fatalf("judgeTimelineTurnsBatch omitted marks: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("judgeTimelineTurnsBatch rows = %d, want 2", len(rows))
	}
	if rows[0].ItemID != "t1" || len(rows[0].Marks) != 0 || rows[0].Reason != "" {
		t.Fatalf("rows[0] = %+v, want t1 with empty marks/reason", rows[0])
	}
	if rows[1].ItemID != "t2" || !slices.Equal(rows[1].Marks, []string{proto.MarkDecision}) {
		t.Fatalf("rows[1] = %+v, want t2 with [decision]", rows[1])
	}
}

func TestTimelineImportanceBackfillDoesNotLoopOnUnreachableOrEmptyTurns(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 7, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "loop-chat", Assistant: true, Status: proto.StatusIdle, Rev: 300})
	s := newServiceOn(t, f, rich)

	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != 200 {
		t.Fatalf("enable toggle: %d %s", w.Code, w.Body.String())
	}

	// Build a dense conversation where:
	// - Turn 1 is followed by 2,100 tool items (pushing Turn 1 outside the 10-page/2,000-item backfill read window).
	// - Turn 2 is an image-only user message with empty assistant text (skipped by extractTimelineImportanceTurns).
	// - Turn 3 is a normal text turn that the batch model omits from its response.
	// - Turn 4 is a normal text turn that the batch model marks as conclusion.
	var items []proto.Item
	seq := 0
	seq++
	items = append(items, proto.Item{ID: "u1_old#0", Seq: seq, TS: t0, Role: "user", Kind: proto.KindText, Text: "Old unreachable turn"})
	for k := 0; k < 2100; k++ {
		seq++
		items = append(items, proto.Item{
			ID: fmt.Sprintf("tool_%d#0", k), Seq: seq, TS: t0.Add(time.Duration(k+1) * time.Millisecond),
			Role: "assistant", Kind: proto.KindToolUse, ToolUseID: fmt.Sprintf("tu_%d", k), ToolName: "Read",
		})
	}
	seq++
	items = append(items, proto.Item{ID: "u2_img#0", Seq: seq, TS: t0.Add(time.Minute), Role: "user", Kind: proto.KindImage})
	seq++
	items = append(items, proto.Item{ID: "u3_omit#0", Seq: seq, TS: t0.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Turn omitted by model"})
	seq++
	items = append(items, proto.Item{ID: "a3_omit#0", Seq: seq, TS: t0.Add(2*time.Minute + time.Second), Role: "assistant", Kind: proto.KindText, Text: "Ordinary reply 3."})
	seq++
	items = append(items, proto.Item{ID: "u4_ok#0", Seq: seq, TS: t0.Add(3 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Summarize root cause"})
	seq++
	items = append(items, proto.Item{ID: "a4_ok#0", Seq: seq, TS: t0.Add(3*time.Minute + time.Second), Role: "assistant", Kind: proto.KindText, Text: "Root cause confirmed and fixed."})

	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "loop-chat", History: "h-loop", Revision: 300,
		FromSeq: 0, ThroughSeq: seq, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	stub := &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			var in timelineBatchInput
			if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
				return ai.Reply{}, err
			}
			// Deliberately omit u3_omit#0 from the batch response and only return u4_ok#0.
			var out timelineBatchOutput
			for _, turn := range in.Turns {
				if turn.Turn == "u4_ok#0" {
					out.Results = append(out.Results, timelineBatchItemOutput{Turn: turn.Turn, Marks: []string{proto.MarkConclusion}, Reason: "Confirmed root cause."})
				}
			}
			raw, _ := json.Marshal(out)
			return ai.Reply{Text: string(raw)}, nil
		},
	}
	s.timelineImportanceChat = stub

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"loop-chat","user_inputs":true,"meta_only":true,"highlights":true}`),
	})

	// First read triggers backfill once.
	out1, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	var idx1 proto.UserInputIndex
	raw1, _ := json.Marshal(out1)
	if err := json.Unmarshal(raw1, &idx1); err != nil {
		t.Fatal(err)
	}
	if !idx1.HighlightsPending {
		t.Fatalf("expected highlights_pending=true on first read")
	}
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 1 {
		t.Fatalf("expected 1 batch call, got %d", stub.callCount())
	}

	// Second read MUST settle with highlights_pending=false and enqueue ZERO further jobs (no infinite loop!).
	out2, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	var idx2 proto.UserInputIndex
	raw2, _ := json.Marshal(out2)
	if err := json.Unmarshal(raw2, &idx2); err != nil {
		t.Fatal(err)
	}
	if idx2.HighlightsPending {
		t.Fatalf("expected highlights_pending=false after unreachable/empty/omitted turns are skipped, got true")
	}
	s.timelineImportanceWorkers.wg.Wait()
	if stub.callCount() != 1 {
		t.Fatalf("second read must not trigger extra model calls, got %d", stub.callCount())
	}
	if !slices.Equal(idx2.Inputs[len(idx2.Inputs)-1].Marks, []string{proto.MarkConclusion}) {
		t.Fatalf("expected u4_ok#0 conclusion mark, got %+v", idx2.Inputs[len(idx2.Inputs)-1])
	}
}

func TestTimelineImportanceBackfillSettlesWhenAllTurnsImageOnly(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 7, 30, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "img-chat", Assistant: true, Status: proto.StatusIdle, Rev: 10})
	s := newServiceOn(t, f, rich)

	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != 200 {
		t.Fatalf("enable toggle: %d %s", w.Code, w.Body.String())
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "img-chat", History: "h-img", Revision: 10,
		FromSeq: 0, ThroughSeq: 1, Tail: true,
		Items: []proto.Item{{ID: "img1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindImage}},
	}); err != nil {
		t.Fatal(err)
	}
	stub := &stubTimelineChatModel{
		fn: func(_ int, _ ai.Request) (ai.Reply, error) {
			return ai.Reply{Text: `{"results":[]}`}, nil
		},
	}
	s.timelineImportanceChat = stub

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"img-chat","user_inputs":true,"meta_only":true,"highlights":true}`),
	})
	out1, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	var idx1 proto.UserInputIndex
	raw1, _ := json.Marshal(out1)
	_ = json.Unmarshal(raw1, &idx1)
	if !idx1.HighlightsPending {
		t.Fatal("expected highlights_pending=true on first read")
	}
	s.timelineImportanceWorkers.wg.Wait()

	out2, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	var idx2 proto.UserInputIndex
	raw2, _ := json.Marshal(out2)
	_ = json.Unmarshal(raw2, &idx2)
	if idx2.HighlightsPending {
		t.Fatal("expected highlights_pending=false on second read after image-only turn skipped")
	}
	if stub.callCount() != 0 {
		t.Fatalf("expected 0 model calls for image-only chat, got %d", stub.callCount())
	}
}

func TestExtractTurnPayloadSkipsTaskPlanAndNonOwnerDecisionCards(t *testing.T) {
	turn := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Start work"},
		{ID: "tp#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__task_plan"},
		{ID: "tpr#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Queued 1 task(s) for dispatch without asking."},
		{ID: "au#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2", ToolName: "mcp__persona__ask_user"},
		{ID: "aur#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "The designated supervisor answered as the assistant:\n- Branch → main\n"},
		{ID: "a1#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Dispatched."},
	}
	_, _, card := extractTurnPayload(turn)
	if card != "" {
		t.Fatalf("expected empty card summary for task_plan and supervisor-answered ask_user, got %q", card)
	}

	ownerTurn := []proto.Item{
		{ID: "u2#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "Confirm target"},
		{ID: "au2#0", Seq: 8, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c3", ToolName: "mcp__persona__ask_user"},
		{ID: "aur2#0", Seq: 9, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c3", Text: "The user answered:\n- Target → Production\n"},
		{ID: "a2#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "Proceeding with Production."},
	}
	_, _, ownerCard := extractTurnPayload(ownerTurn)
	if !strings.Contains(ownerCard, "ask_user: The user answered:") {
		t.Fatalf("expected owner-answered ask_user card summary, got %q", ownerCard)
	}
}
