package turnresume

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func deliveredContinuation(h *resumeHarness) {
	send := h.fh.sentParams[h.sends()-1]
	id := send["client_msg_id"].(string)
	seq := h.fh.items[len(h.fh.items)-1].Seq + 1
	h.fh.items = append(h.fh.items, proto.Item{ID: id, Seq: seq, Role: "user", Kind: proto.KindText, ClientMsgID: id, Text: send["text"].(string)})
	h.fs.rows[rapidOwnerID].UpdatedAt = time.Now().Add(-time.Minute)
}

func TestRestartDuringContinuation(t *testing.T) {
	for _, notice := range []bool{false, true} {
		h := newResumeHarness()
		h.comp.RecoverOne(t.Context(), h.row())
		h.fh.execution.StopCause = proto.StopRestart
		seen := map[string]bool{}
		for attempt := 1; attempt <= 3; attempt++ {
			deliveredContinuation(h)
			old := h.row()
			if seen[old.ClaimToken] || old.ClaimToken == "" {
				t.Fatalf("claim token reused on attempt %d", attempt)
			}
			seen[old.ClaimToken] = true
			seq := h.fh.items[len(h.fh.items)-1].Seq + 1
			h.fh.items = append(h.fh.items, proto.Item{ID: "work" + old.ClaimToken, Seq: seq, Kind: proto.KindThinking, Role: "assistant"})
			if notice {
				h.fh.items = append(h.fh.items, proto.Item{ID: "cut" + old.ClaimToken, Seq: seq + 1, Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			}
			started := time.Now()
			for range 2 {
				New(h.host, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), started)
			}
			if h.sends() != min(attempt+1, 3) {
				t.Fatalf("notice=%t after interruption %d: sends=%d state=%s", notice, attempt, h.sends(), h.row().State)
			}
		}
		if h.row().State != db.TurnNeedsManual || len(h.fh.restartNotices) != 1 {
			t.Fatalf("limit: state=%s notices=%d", h.row().State, len(h.fh.restartNotices))
		}
	}
}

func TestRestartContinuationBoundaries(t *testing.T) {
	end := proto.Item{Kind: "turn_duration", Role: "system"}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, RuntimePlaceholder: true, Text: "No response requested."}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Finished."}
	for _, tc := range []struct {
		name  string
		cause proto.StopCause
		tail  []proto.Item
		state string
		sends int
	}{
		{"normal end", proto.StopUnknown, []proto.Item{end}, db.TurnNeedsManual, 1},
		{"end before placeholder", proto.StopRestart, []proto.Item{end, placeholder}, db.TurnNeedsManual, 1},
		{"answer before placeholder", proto.StopRestart, []proto.Item{answer, placeholder}, db.TurnDone, 1},
		{"placeholder only", proto.StopUnknown, []proto.Item{placeholder}, db.TurnNeedsManual, 1},
		{"restart with placeholder", proto.StopRestart, []proto.Item{placeholder}, db.TurnResuming, 2},
		{"unknown cause", proto.StopUnknown, nil, db.TurnNeedsManual, 1},
		{"user stopped", proto.StopUser, nil, db.TurnCancelled, 1},
		{"new input", proto.StopRestart, []proto.Item{{Kind: proto.KindText, Role: "user", Text: "Change plans", ClientMsgID: "next"}}, db.TurnCancelled, 1},
		{"unsafe write", proto.StopRestart, []proto.Item{{Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "write", ToolName: "Write"}}, db.TurnNeedsManual, 1},
		{"decision", proto.StopRestart, []proto.Item{{Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "ask", ToolName: "mcp__persona__ask_user"}, {Kind: proto.KindToolResult, Role: "user", ToolUseID: "ask", Text: "Sent"}}, db.TurnDone, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			h.fh.execution.StopCause = tc.cause
			for i, it := range tc.tail {
				it.Seq = 14 + i
				it.ID = it.Kind + strconv.Itoa(i)
				h.fh.items = append(h.fh.items, it)
			}
			h.comp.Sweep(t.Context(), time.Now())
			if h.row().State != tc.state || h.sends() != tc.sends {
				t.Fatalf("state=%s sends=%d, want %s and %d", h.row().State, h.sends(), tc.state, tc.sends)
			}
		})
	}
}

func TestRuntimeRestartRequiresMatchingContinuation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		match bool
		cause proto.StopCause
		want  string
	}{
		{"current receipt", proto.ExecutionStopped, true, proto.StopUnknown, db.TurnResuming},
		{"previous receipt", proto.ExecutionStopped, false, proto.StopRestart, db.TurnNeedsManual},
		{"no receipt", proto.ExecutionStopped, false, proto.StopUnknown, db.TurnNeedsManual},
		{"handover", proto.ExecutionRunning, true, proto.StopRestart, db.TurnResuming},
		{"user stopped", proto.ExecutionStopped, true, proto.StopUser, db.TurnCancelled},
		{"other cause", proto.ExecutionStopped, true, proto.StopIdle, db.TurnNeedsManual},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			h.fh.execution = proto.AssistantExecution{State: tc.state, Source: "runtime", RuntimeConnected: true}
			caps := &proto.SessionCapabilities{StopCause: tc.cause}
			if tc.match {
				caps.RestartInputHash = fmt.Sprintf("%x", sha256.Sum256([]byte(h.fh.sentParams[0]["client_msg_id"].(string))))
			} else if tc.cause == proto.StopRestart {
				caps.RestartInputHash = fmt.Sprintf("%x", sha256.Sum256([]byte("turn-resume:old")))
			}
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, Capabilities: caps}
			h.comp.Sweep(t.Context(), time.Now())
			want := 1
			if tc.match && tc.state == proto.ExecutionStopped && tc.cause == proto.StopUnknown {
				want++
			}
			if h.row().State != tc.want || h.sends() != want {
				t.Fatalf("state=%s sends=%d, want %s and %d", h.row().State, h.sends(), tc.want, want)
			}
			if want == 2 {
				deliveredContinuation(h)
				h.comp.Sweep(t.Context(), time.Now())
				if h.sends() != 2 || h.row().State != db.TurnNeedsManual {
					t.Fatal("reused a receipt for a different claim")
				}
			}
		})
	}
}

func TestReviewProjectedPlaceholder(t *testing.T) {
	for _, mode := range []string{"answer", "end"} {
		t.Run(mode, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			prompt := h.fh.items[3]
			content := `{"type":"text","text":"All done."}`
			if mode == "end" {
				content = `{"type":"thinking","thinking":"looking"}`
			}
			lines := fmt.Sprintf(`{"type":"user","uuid":"u","timestamp":"2026-01-01T12:00:01Z","message":{"role":"user","content":%q}}
{"type":"assistant","uuid":"a","parentUuid":"u","timestamp":"2026-01-01T12:00:02Z","message":{"role":"assistant","id":"m_a","content":[%s]}}
{"type":"system","subtype":"turn_duration","uuid":"e","parentUuid":"a","timestamp":"2026-01-01T12:00:03Z","durationMs":1000}
{"type":"assistant","uuid":"s","parentUuid":"e","timestamp":"2026-01-01T12:00:04Z","message":{"role":"assistant","id":"m_s","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}}
`, prompt.Text, content)
			p := filepath.Join(t.TempDir(), "test.jsonl")
			if err := os.WriteFile(p, []byte(lines), 0600); err != nil {
				t.Fatal(err)
			}
			f := transcript.NewFile(p)
			items, err := f.Refresh()
			if err != nil || len(items) != 4 || !items[3].RuntimePlaceholder {
				t.Fatalf("fixture %v %+v", err, items)
			}
			items[0].ClientMsgID = prompt.ClientMsgID
			projected := f.FoldBackgroundPlaceholders(items)
			if projected[3].Kind != proto.KindThinking || !projected[3].RuntimePlaceholder {
				t.Fatal("expected a folded synthetic placeholder")
			}
			for i := range projected {
				projected[i].Seq = 13 + i
				projected[i].TS = time.Now().Add(-time.Minute)
			}
			h.fh.items = append(h.fh.items[:3], projected...)
			h.fh.execution.StopCause = proto.StopRestart
			h.comp.Sweep(t.Context(), time.Now())
			want := db.TurnDone
			if mode == "end" {
				want = db.TurnNeedsManual
			}
			if h.sends() != 1 || h.row().State != want {
				t.Fatalf("placeholder=%s synthetic=%t state=%s sends=%d want=%s/1", projected[3].Kind, projected[3].RuntimePlaceholder, h.row().State, h.sends(), want)
			}
		})
	}
}

func TestReviewUnknownWithEarlierAnonymousPrompt(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 10*time.Minute, 5*time.Minute)
	h.fh.execution.StopCause = proto.StopRestart
	h.fh.sendErr = context.DeadlineExceeded
	h.comp.RecoverOne(t.Context(), h.row())
	if h.sends() != 1 {
		t.Fatal("initial claim")
	}
	h.fs.rows[rapidOwnerID].UpdatedAt = now.Add(-time.Minute)
	h.fh.items = append(h.fh.items, proto.Item{ID: "prior", Seq: 13, TS: now.Add(-3 * time.Minute), Kind: proto.KindText, Role: "user", Text: h.fh.sentParams[0]["text"].(string)})
	h.comp.Sweep(t.Context(), now)
	if h.sends() != 1 || h.row().State != db.TurnNeedsManual {
		t.Fatalf("delivery unknown, only anonymous prompt predates claim by 2m: sends=%d", h.sends())
	}
}

func TestReviewEarlierDecisionThenRead(t *testing.T) {
	for _, tc := range []struct {
		name, receipt string
		sends         int
	}{
		{"pending", "Decision card sent.", 0},
		{"answered", "The user answered:\n- Scope → Phase 1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.fh.items[1].ToolName = "mcp__persona__ask_user"
			h.fh.items[2].Text = tc.receipt
			h.fh.items = append(h.fh.items,
				proto.Item{ID: "read", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "more"},
				proto.Item{ID: "result", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "more", Text: "ok"})
			h.fh.execution.StopCause = proto.StopRestart
			h.comp.Sweep(t.Context(), time.Now())
			if h.sends() != tc.sends {
				t.Fatalf("state=%s sends=%d want=%d", h.row().State, h.sends(), tc.sends)
			}
		})
	}
}

func TestReviewUnidentifiedInputBeforeRetry(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(t.Context(), h.row())
	deliveredContinuation(h)
	h.fh.execution.StopCause = proto.StopRestart
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 {
		t.Fatal("second send")
	}
	h.fh.items = append(h.fh.items, proto.Item{ID: "human", Seq: 14, Role: "user", Kind: proto.KindText, Text: "Please change scope"})
	deliveredContinuation(h)
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 {
		t.Fatalf("unidentified human input between attempts: sends=%d", h.sends())
	}
}

func TestReviewMixedHandover(t *testing.T) {
	for _, mode := range []string{"live", "offline", "oldRuntime", "oldNative", "previousHash", "currentHash", "stopped", "newInput", "claimedDecision"} {
		t.Run(mode, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			e := proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", RuntimeConnected: true}
			id := h.fh.sentParams[0]["client_msg_id"].(string)
			caps := &proto.SessionCapabilities{RestartInputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(id)))}
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, Capabilities: caps}
			switch mode {
			case "live":
				e.State = proto.ExecutionRunning
			case "offline":
				e.State = proto.ExecutionOffline
				e.RuntimeConnected = false
			case "oldRuntime":
				caps.RestartInputHash = ""
				caps.StopCause = proto.StopRestart
			case "oldNative":
				e.Source = ""
				e.StopCause = proto.StopRestart
			case "previousHash":
				caps.RestartInputHash = fmt.Sprintf("%x", sha256.Sum256([]byte("turn-resume:other")))
			case "stopped":
				h.fs.stopGen++
			case "newInput":
				h.fs.ownerGen++
			case "claimedDecision":
				h.fh.items = append(h.fh.items, proto.Item{ID: "ask", Seq: 14, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__ask_user", ToolUseID: "q"}, proto.Item{ID: "delivered", Seq: 15, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q", Text: "Sent"})
			}
			h.fh.execution = e
			h.comp.Sweep(t.Context(), time.Now())
			want := 1
			if mode == "currentHash" {
				want = 2
			}
			if h.sends() != want {
				t.Fatalf("sends=%d want=%d", h.sends(), want)
			}
			t.Logf("state=%s sends=%d", h.row().State, h.sends())
		})
	}
}

func TestReviewAGYEndReplay(t *testing.T) {
	var page struct {
		Row   proto.Session
		Items []proto.Item
	}
	// Replay the idle row and thinking-only tail exposed after a completed ACP prompt.
	page.Row = proto.Session{Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{}}
	page.Items = []proto.Item{
		{Seq: 5, ID: "input", Kind: proto.KindText, Role: "user", ClientMsgID: "turn-resume:current", Text: "<persona-answer-again />\nContinue"},
		{Seq: 6, ID: "thought", Kind: proto.KindThinking, Role: "assistant", Text: "checked"},
	}
	if file := os.Getenv("PERSONA_TEST_AGY_REPLAY"); file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &page); err != nil {
			t.Fatal(err)
		}
	}
	h := newResumeHarness()
	h.comp.RecoverOne(t.Context(), h.row())
	h.fs.rows[rapidOwnerID].ClaimToken = "current"
	h.fs.rows[rapidOwnerID].UpdatedAt = time.Now().Add(-time.Minute)
	for _, it := range page.Items {
		if it.Seq >= 5 {
			it.Seq += 8
			h.fh.items = append(h.fh.items, it)
		}
	}
	if len(h.fh.items) < 5 || page.Row.Status != proto.StatusIdle {
		t.Fatal("expected an idle session with a continuation")
	}
	h.fh.historyOK = true
	page.Row.SessionID = "s1"
	h.fh.historyRow = page.Row
	h.fh.execution = proto.AssistantExecution{Source: "runtime", RuntimeConnected: true, State: proto.ExecutionStateForSessionStatus(page.Row.Status)}
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 1 || h.row().State != db.TurnNeedsManual {
		t.Fatalf("after end_turn, row=%s tail=%s state=%s sends=%d", page.Row.Status, h.fh.items[len(h.fh.items)-1].Kind, h.row().State, h.sends())
	}
}

func TestReviewLateFirstReply(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(t.Context(), h.row())
	deliveredContinuation(h)
	h.fh.execution.StopCause = proto.StopRestart
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 {
		t.Fatal("missing retry")
	}
	h.fh.items = append(h.fh.items, proto.Item{ID: "answer", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "Everything is complete."}, proto.Item{ID: "end", Seq: 15, Role: "system", Kind: "turn_duration"})
	deliveredContinuation(h)
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 || h.row().State != db.TurnDone {
		t.Fatalf("late final answer before second prompt: state=%s sends=%d", h.row().State, h.sends())
	}
}

func TestReviewUnboundAnswer(t *testing.T) {
	since := time.Now()
	items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "All done.", TS: since.Add(time.Second)}}
	if !transcript.AnsweredSince(items, since) {
		t.Fatal("fixture")
	}
	items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, RuntimePlaceholder: true, Text: "No response requested."})
	for _, kind := range []string{proto.KindText, proto.KindThinking} {
		items[1].Kind = kind
		if !transcript.AnsweredSince(items, since) {
			t.Fatalf("synthetic %s cleared AnsweredSince", kind)
		}
	}
	items[1].RuntimePlaceholder = false
	if transcript.AnsweredSince(items, since) {
		t.Fatal("real thinking must clear an earlier answer")
	}
}

func TestDecisionAnsweredDuringContinuation(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(t.Context(), h.row())
	deliveredContinuation(h)
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "ask", Seq: 14, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__ask_user", ToolUseID: "q"},
		proto.Item{ID: "answered", Seq: 15, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q", Text: "The user answered:\n- Scope → Phase 1"},
		proto.Item{ID: "read", Seq: 16, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "more"},
		proto.Item{ID: "result", Seq: 17, Role: "user", Kind: proto.KindToolResult, ToolUseID: "more", Text: "ok"})
	h.fh.execution.StopCause = proto.StopRestart
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 {
		t.Fatalf("answered decision blocked further work: state=%s sends=%d", h.row().State, h.sends())
	}
}

// A turn that stops on a cut-off call still has work to do, whatever it told the owner before that call.
func TestCutOffCallAfterHandoff(t *testing.T) {
	const (
		switched = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"McpToolCall","id":"review","server":"persona","tool":"task_review","arguments":{"verdict":"rework"},"status":"completed","result":{"content":[{"type":"text","text":"Rework round 2 of 10 is started on the next model candidate. When the agent stops again you get a message to review it again."}],"isError":false}}}}`
		decision = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"McpToolCall","id":"decision","server":"persona","tool":"task_review","arguments":{"verdict":"needs_user"},"status":"completed","result":{"content":[{"type":"text","text":"Decision card sent."}],"isError":false}}}}`
		notified = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"McpToolCall","id":"notify","server":"persona","tool":"notify_user","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"Sent"}],"isError":false}}}}`
		read     = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"McpToolCall","id":"read","server":"persona","tool":"task_get","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"ok"}],"isError":false}}}}`
		progress = `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking the rest."}]}}`
		summary  = `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"## Current goal\nHandoff summary."}]}}`
		compact  = `{"type":"compacted","payload":{"message":"Handoff summary.","replacement_history":[]}}`
		aborted  = `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"turn","reason":"interrupted"}}`
		cut      = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"CommandExecution","id":"command","command":["sh","-c","make check"],"status":"failed","aggregated_output":"","exit_code":-1,"duration":{"secs":1,"nanos":0}}}}`
	)
	for _, tc := range []struct {
		name  string
		lines []string
		sends int
	}{
		{"model switch then cut", []string{switched, progress, summary, compact, read, aborted, cut}, 1},
		{"model switch last", []string{switched}, 1},
		{"model switch then read", []string{switched, read, aborted}, 1},
		{"decision then cut", []string{decision, progress, read, aborted, cut}, 1},
		{"notice then cut", []string{notified, aborted, cut}, 1},
		{"decision last", []string{decision}, 0},
		{"decision at interrupt", []string{decision, aborted}, 0},
		{"notice last", []string{notified}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			meta := &transcript.Meta{Codex: true}
			at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
			for i, line := range tc.lines {
				line = `{"timestamp":"` + at + `",` + line[1:]
				h.fh.items = append(h.fh.items, transcript.ParseLine(20+i*64, []byte(line), meta)...)
			}
			h.fh.execution.StopCause = proto.StopRestart
			for range 2 {
				h.comp.Sweep(t.Context(), time.Now())
			}
			want := db.TurnDone
			if tc.sends > 0 {
				want = db.TurnResuming
			}
			if h.sends() != tc.sends || h.fs.claimCalls != tc.sends || h.row().State != want {
				t.Fatalf("state=%s sends=%d claims=%d, want %s and %d", h.row().State, h.sends(), h.fs.claimCalls, want, tc.sends)
			}
		})
	}
}

// The end event a restarted node reports late can call the session idle instead of interrupted.
func TestLateIdleEndAfterCutOffCall(t *testing.T) {
	for _, cut := range []bool{true, false} {
		h := newResumeHarness()
		h.fh.items[1].ToolName = "mcp__persona__notify_user"
		h.fh.items = append(h.fh.items, proto.Item{ID: "more", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "more"})
		want, sends := db.TurnResuming, 1
		if !cut {
			h.fh.items = append(h.fh.items, proto.Item{ID: "result", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "more", Text: "ok"})
			want, sends = db.TurnDone, 0
		}
		h.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		h.comp.Sweep(t.Context(), time.Now())
		if h.row().State != want || h.sends() != sends {
			t.Fatalf("cut=%v state=%s sends=%d, want %s and %d", cut, h.row().State, h.sends(), want, sends)
		}
	}
}

// An idle row lists no stop cause. The end event it brings after a restart must ask the node before it settles an
// interrupted turn as stopped.
func TestIdleEndOfInterruptedTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		exec  proto.AssistantExecution
		after string // the state the end event leaves
		sends int
	}{
		{"restart", proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", StopCause: proto.StopRestart}, "", 1},
		{"user stop", proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", StopCause: proto.StopUser}, db.TurnCancelled, 0},
		{"unknown cause", proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"}, db.TurnCancelled, 0},
		{"interrupted while running", proto.AssistantExecution{State: proto.ExecutionRunning, Source: "native"}, db.TurnCancelled, 0},
		{"node still loading", proto.AssistantExecution{State: proto.ExecutionUnknown}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.fh.items = append(h.fh.items, proto.Item{ID: "stop", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			h.fh.execution = tc.exec
			before := h.row().State
			row := proto.Session{SessionID: "s1", Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{}}
			h.fh.historyOK, h.fh.historyRow = true, row
			h.comp.SettleLedger(t.Context(), "m1", row)
			want := tc.after
			if want == "" {
				want = before
			}
			if h.row().State != want {
				t.Fatalf("after the end event state=%s, want %s", h.row().State, want)
			}
			for range 2 {
				h.comp.Sweep(t.Context(), time.Now())
			}
			if h.sends() != tc.sends || h.fs.claimCalls != tc.sends {
				t.Fatalf("state=%s sends=%d claims=%d, want %d", h.row().State, h.sends(), h.fs.claimCalls, tc.sends)
			}
		})
	}
}

func TestContinuationCutOffAfterHandoff(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(t.Context(), h.row())
	deliveredContinuation(h)
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "ask", Seq: 14, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__notify_user", ToolUseID: "q"},
		proto.Item{ID: "sent", Seq: 15, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q", Text: "Sent"},
		proto.Item{ID: "read", Seq: 16, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "more"})
	h.fh.execution.StopCause = proto.StopRestart
	h.comp.Sweep(t.Context(), time.Now())
	if h.sends() != 2 {
		t.Fatalf("state=%s sends=%d, want a second continuation", h.row().State, h.sends())
	}
}
