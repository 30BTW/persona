package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type turnReadScript struct {
	pages     map[int][]proto.Item
	errors    map[int]bool
	onRead    func(int)
	onSession func(proto.Session)
}

type laggingTurnHost struct {
	*roundTrackingTestHost
	script      turnReadScript
	turnReads   int
	newestReads chan struct{}
}

func (h *laggingTurnHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	h.mu.Lock()
	session := h.session
	h.mu.Unlock()
	if h.script.onSession != nil {
		h.script.onSession(session)
	}
	return session, true
}

func (h *laggingTurnHost) setSession(session proto.Session) {
	h.mu.Lock()
	h.session = session
	h.mu.Unlock()
}

func (h *laggingTurnHost) setItems(items ...proto.Item) {
	h.mu.Lock()
	h.items = append([]proto.Item(nil), items...)
	h.mu.Unlock()
}

func (h *laggingTurnHost) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turnReads
}

func (h *laggingTurnHost) Call(ctx context.Context, machine, method string, params any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	p, ok := params.(map[string]any)
	if !ok {
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	turns, _ := p["turns"].(int)
	if turns == 0 {
		if limit, _ := p["limit"].(int); limit == 1 && h.newestReads != nil {
			select {
			case h.newestReads <- struct{}{}:
			default:
			}
		}
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	h.mu.Lock()
	h.turnReads++
	read := h.turnReads
	h.mu.Unlock()
	if h.script.onRead != nil {
		h.script.onRead(read)
	}
	if h.script.errors[read] {
		return context.DeadlineExceeded
	}
	h.mu.Lock()
	items, scripted := h.script.pages[read]
	if !scripted {
		items = append([]proto.Item(nil), h.items...)
	}
	h.mu.Unlock()
	raw, err := json.Marshal(struct {
		Items []proto.Item `json:"items"`
	}{Items: items})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func settlementPrompt(task Task, key string, at time.Time) proto.Item {
	task.StateRunKey = key
	text := prompts.MessageSourceText(
		TaskPrompt(task, at, at, time.UTC, false, false, true),
		TaskMessageSource(task),
	)
	return proto.Item{ID: "u-prompt", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: text}
}

func newLaggingHost(t *testing.T, session proto.Session) *laggingTurnHost {
	t.Helper()
	return &laggingTurnHost{
		roundTrackingTestHost: &roundTrackingTestHost{
			runCtx:  t.Context(),
			session: session,
		},
		newestReads: make(chan struct{}, 64),
	}
}

func TestWatchScheduledRunUnknownFirstPageKeepsRoundAndDraft(t *testing.T) {
	now := time.Now().UTC()
	task := Task{
		ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "server", SessionID: "chat-lag", LastSessionID: "chat-lag",
	}
	host := newLaggingHost(t, proto.Session{
		MachineID: "server", SessionID: "chat-lag", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking,
	})
	firstRead := make(chan struct{})
	workingSeen := make(chan struct{}, 1)
	reads := make(chan int, 16)
	var prompt proto.Item
	host.script.onSession = func(session proto.Session) {
		if session.State == proto.StateWorking {
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		}
	}
	host.script.onRead = func(read int) {
		reads <- read
		if read != 1 {
			return
		}
		// The first page is an older run's snapshot. The newest-item read has already moved on, and the next page
		// catches up to this run's pending tool call.
		host.setItems(
			prompt,
			proto.Item{ID: "tu-current", Seq: 4, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c-current"},
		)
		close(firstRead)
	}
	oldPrompt := settlementPrompt(task, "old-run-key", now.Add(-time.Hour))
	host.script.pages = map[int][]proto.Item{
		1: {oldPrompt, {ID: "a-old", Seq: 2, TS: now.Add(-59 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "old answer"}},
	}
	host.script.errors = map[int]bool{2: true} // a deadline on the first retry must not consume the whole grace

	c := New(host)
	c.SetTurnPoll(8 * time.Millisecond)
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	prompt = settlementPrompt(task, key, now)
	host.setItems(prompt, proto.Item{ID: "a-idle", Seq: 2, TS: now.Add(time.Second), Role: "assistant", Kind: proto.KindText, Text: "working"})
	run := ScheduleRun{
		ID: "run-lag", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-lag",
	}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("server", "chat-lag", task.ID, "", now)

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "Example computer", Online: true})
	}()

	select {
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never observed the working session")
	}
	host.setSession(proto.Session{MachineID: "server", SessionID: "chat-lag", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	select {
	case <-firstRead:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never read task state history")
	}
	for {
		select {
		case read := <-reads:
			if read >= 3 {
				goto recovered
			}
		case <-time.After(3 * time.Second):
			t.Fatal("history did not recover after the deadline read")
		}
	}
recovered:
	// The settled page is still unanswered tool work: the watcher must poll for it rather than return.
	for {
		select {
		case <-host.newestReads:
			continue
		default:
		}
		break
	}
	select {
	case <-host.newestReads:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher stopped polling after the recovered tool-work page")
	}
	select {
	case <-watched:
		t.Fatal("WatchScheduledRun settled on the stale first page while tool work was active")
	default:
	}
	if _, live := c.LiveRound("server", "chat-lag", time.Now()); !live {
		t.Fatal("live round was cleared by the stale page")
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-lag", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-current"}`)); err != nil {
		t.Fatalf("schedule_state_set failed after the page recovered: %v", err)
	}
	if _, err := c.ToolScheduleRunQuiet(t.Context(), "server", "chat-lag", json.RawMessage(`{"summary":"checked the current run"}`)); err != nil {
		t.Fatalf("schedule_run_quiet failed after the page recovered: %v", err)
	}

	host.setItems(
		prompt,
		proto.Item{ID: "tu-current", Seq: 4, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c-current"},
		proto.Item{ID: "tr-current", Seq: 5, TS: now.Add(3 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c-current", Text: "ok"},
		proto.Item{ID: "a-final", Seq: 6, TS: now.Add(4 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "All done."},
	)
	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("WatchScheduledRun did not finish after the real final answer")
	}
	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-current" {
		t.Fatalf("saved state = %+v, want cursor-current", saved)
	}
	if _, live := c.LiveRound("server", "chat-lag", time.Now()); live {
		t.Fatal("live round remained after the real final answer")
	}
}

func TestWaitRunBackgroundBoundsPersistentUnknownPrompt(t *testing.T) {
	host := newLaggingHost(t, proto.Session{SessionID: "chat-unknown", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(proto.Item{ID: "old-a", Role: "assistant", Kind: proto.KindText, Text: "older answer"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	start := time.Now()
	items, _, ok, why := c.waitRunBackground(ctx, "server", "chat-unknown", "missing-key")
	if ok || why != "prompt_unknown_limit" {
		t.Fatalf("waitRunBackground = (ok=%v, why=%q), want false/prompt_unknown_limit", ok, why)
	}
	if items == nil {
		t.Fatal("returned no last page for the decision log")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("unknown grace took %s, want a short bounded wait", elapsed)
	}
	if reads := host.readCount(); reads < taskStateUnknownLimit {
		t.Fatalf("history reads = %d, want at least %d", reads, taskStateUnknownLimit)
	}
}

func TestFinishTaskStateRunAcceptsFreshPromptReplacement(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "patrol", Title: "Patrol", Repeat: RepeatInterval, EveryMinutes: 30, StateRunKey: "own-key"}
	other := settlementPrompt(task, "other-key", now)
	host := newLaggingHost(t, proto.Session{SessionID: "chat-next", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(other, proto.Item{ID: "a-other", Role: "assistant", Kind: proto.KindText, Text: "next answer"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	run := ScheduleRun{ID: "run-old", SessionID: "chat-next", MachineID: "server"}
	_, decision := c.finishTaskStateRun(t.Context(), task, run, "server", host.session)
	if decision.exitReason != "prompt_superseded" || decision.promptStatus != promptStatusSuperseded {
		t.Fatalf("decision = %+v, want prompt_superseded", decision)
	}
}

func TestFinishTaskStateRunExitsForHardStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		sess proto.Session
		want string
	}{
		{name: "turn error", sess: proto.Session{TurnError: "model failed"}, want: "hard_stop"},
		{name: "user interrupted", sess: proto.Session{Status: proto.StatusInterrupted}, want: "hard_stop"},
		{name: "starting", sess: proto.Session{Starting: true}, want: "starting"},
		{name: "needs you", sess: proto.Session{State: proto.StateNeedsYou}, want: "needs_you"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newLaggingHost(t, tc.sess)
			c := New(host)
			task := Task{StateRunKey: "key"}
			_, decision := c.finishTaskStateRun(t.Context(), task, ScheduleRun{}, "server", tc.sess)
			if decision.exitReason != tc.want {
				t.Fatalf("exit reason = %q, want %q", decision.exitReason, tc.want)
			}
		})
	}
}

func TestWaitRunBackgroundTurnErrorWithMissingPromptExitsPromptly(t *testing.T) {
	host := newLaggingHost(t, proto.Session{SessionID: "chat-error", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(proto.Item{ID: "err-a", Role: "assistant", Kind: proto.KindText,
		Text: "API Error: 400 invalid_request_error: immediate failure"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, _, ok, why := c.waitRunBackground(ctx, "server", "chat-error", "missing-key")
	if ok || why != "turn_error" {
		t.Fatalf("waitRunBackground = (ok=%v, why=%q), want false/turn_error", ok, why)
	}
}

type decisionLogHost struct {
	*roundTrackingTestHost
	lines []string
}

func (h *decisionLogHost) Logf(format string, args ...any) {
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
}

func TestWatchDecisionLogHasEvidenceButNoPromptOrStateText(t *testing.T) {
	host := &decisionLogHost{roundTrackingTestHost: &roundTrackingTestHost{runCtx: t.Context()}}
	c := New(host)
	key := c.OpenTaskStateDraft()
	c.sched.Mu.Lock()
	c.sched.StateDrafts[key] = TaskStateDraft{Session: "chat-log", Text: "private state contents"}
	c.sched.Mu.Unlock()
	items := []proto.Item{
		{ID: "prompt-private", Role: "user", Kind: proto.KindText, Text: "private prompt contents"},
		{ID: "tu-last", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1"},
	}
	d := watchSettlement{exitReason: "prompt_unknown_limit"}
	d.observe(items, key)
	d.staged = true
	c.logWatchSettlement(ScheduleRun{ID: "run-log", SessionID: "chat-log"}, key, d)
	if len(host.lines) != 1 {
		t.Fatalf("logged %d lines, want 1", len(host.lines))
	}
	line := host.lines[0]
	for _, field := range []string{
		"exit_reason=prompt_unknown_limit", "prompt_status=missing", "prompt_found=false",
		"last_item_id=tu-last", "last_item_kind=tool_use", "staged=true", "items=2",
	} {
		if !strings.Contains(line, field) {
			t.Fatalf("decision log %q does not contain %q", line, field)
		}
	}
	if strings.Contains(line, "private prompt contents") || strings.Contains(line, "private state contents") {
		t.Fatalf("decision log leaked prompt or state text: %q", line)
	}
}
