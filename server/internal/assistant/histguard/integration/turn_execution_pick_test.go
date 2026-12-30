package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func pickPoll(timeout time.Duration, ok func() bool) bool {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if ok() {
			return true
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return false
		}
	}
}

type pickNodeCall struct {
	method, machine, session, clientMsgID, launcher, model, effort, permissionMode, fingerprint string
}

type pickRecorder struct {
	mu       sync.Mutex
	calls    []pickNodeCall
	checks   int
	checkErr bool
	items    []proto.Item
}

func (r *pickRecorder) setItems(items []proto.Item) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = items
}

func (r *pickRecorder) onCall(machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	call := pickNodeCall{
		method: method, machine: machine, session: asPickString(p["session_id"]),
		clientMsgID: asPickString(p["client_msg_id"]), launcher: asPickString(p["launcher"]),
		model: asPickString(p["model"]), effort: asPickString(p["effort"]),
		permissionMode: asPickString(p["permission_mode"]),
		fingerprint:    asPickString(p["model_fingerprint"]),
	}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	if method == "assistant.segment.check" {
		r.checks++
		err := error(nil)
		if r.checkErr {
			err = pickCheckError{}
		}
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{"engine":"claude","registered":true,"supervision_policy":true,"prepare":true}`), nil
	}
	var items []proto.Item
	if method == assistantwire.DeviceSessionItems {
		items = append([]proto.Item(nil), r.items...)
	}
	r.mu.Unlock()
	if method == assistantwire.DeviceSessionItems {
		return json.Marshal(map[string]any{"items": items, "history": "h-pick", "from_seq": 0, "to_seq": 0})
	}
	if method == "assistant.execution" {
		return json.Marshal(proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"})
	}
	if method == "assistant.segment.prepare" {
		return json.RawMessage(`{"session_id":"pick-fresh","prepared":true}`), nil
	}
	return json.RawMessage(`{"ok":true,"session_id":"pick-session"}`), nil
}

func (r *pickRecorder) snapshot() []pickNodeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]pickNodeCall(nil), r.calls...)
}

func (r *pickRecorder) setCheckError(v bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checkErr = v
}

func (r *pickRecorder) checkCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checks
}

type pickCheckError struct{}

func (pickCheckError) Error() string { return "segment check unavailable" }

func asPickString(v any) string {
	s, _ := v.(string)
	return s
}

type pickHarness struct {
	t        *testing.T
	ctx      context.Context
	mgr      *db.DB
	hubDB    *db.DB
	observer *pgx.Conn
	h        *historyTestHarness
	rec      *pickRecorder
	runStop  context.CancelFunc
	runDone  chan struct{}
}

func newPickHarness(t *testing.T) *pickHarness {
	t.Helper()
	ctx := t.Context()
	url := pooltest.Migrated(t, db.ManagerSet|db.HubSet, true)
	mgr, observer, _ := pooltest.OpenObserved(t, url)
	hubDB, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hubDB.Close() })
	seedPickSettings(t, ctx, mgr)
	rec := &pickRecorder{}
	once := func(callCtx context.Context, peer *rpc.Peer, call assistant.DeviceCall) (json.RawMessage, error) {
		return pickSendOnce(callCtx, peer, call, hubDB, rec)
	}
	h := newHistoryTestHarnessWithSendOnce(t, mgr, rec.onCall, once)
	h.physical = func(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
		return rec.onCall(call.Device, call.Method, call.Params)
	}
	setPickSessions(h)
	return &pickHarness{t: t, ctx: ctx, mgr: mgr, hubDB: hubDB, observer: observer, h: h, rec: rec}
}

func setPickSessions(h *historyTestHarness) {
	const cwd = "/home/u/.persona/assistant"
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "main-chat", MachineID: "server", Agent: "claude", Launcher: "claude", Assistant: true, Cwd: cwd, Status: proto.StatusIdle},
		{SessionID: "pick-first", MachineID: "server", Agent: "claude", Launcher: "claude", Assistant: true, Cwd: cwd, Status: proto.StatusIdle},
		{SessionID: "pick-chat", MachineID: "server", Agent: "claude", Launcher: "claude", Assistant: true, Cwd: cwd, Status: proto.StatusIdle},
		{SessionID: "pick-active", MachineID: "server", Agent: "claude", Launcher: "claude", Assistant: true, Cwd: cwd, Status: proto.StatusIdle},
	})
}

func seedPickSettings(t *testing.T, ctx context.Context, st *db.DB) {
	t.Helper()
	put := func(key string, value any) {
		if err := st.PutSetting(ctx, key, value); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	put(settings.ProfileKey, map[string]any{
		"machine_id": "server", "main": "main-chat", "main_machine_id": "server",
		"leaders": []string{"pick-first", "pick-chat"},
	})
	put("assistant.segments", map[string]bool{"enabled": true})
	put(models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: 2,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus", Effort: "high"},
	})
}

func (p *pickHarness) startRun() {
	p.t.Helper()
	runCtx, stop := context.WithCancel(p.ctx)
	p.runStop = stop
	p.runDone = make(chan struct{})
	go func() { defer close(p.runDone); p.h.svc.Run(runCtx) }()
}

func (p *pickHarness) stopAll() {
	if p.runStop != nil {
		p.runStop()
		<-p.runDone
	}
	p.h.stop()
}

func (p *pickHarness) restart() *pickHarness {
	p.stopAll()
	rec := &pickRecorder{items: p.rec.items}
	once := func(callCtx context.Context, peer *rpc.Peer, call assistant.DeviceCall) (json.RawMessage, error) {
		return pickSendOnce(callCtx, peer, call, p.hubDB, rec)
	}
	h := newHistoryTestHarnessWithSendOnce(p.t, p.mgr, rec.onCall, once)
	h.physical = func(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
		return rec.onCall(call.Device, call.Method, call.Params)
	}
	setPickSessions(h)
	next := &pickHarness{t: p.t, ctx: p.ctx, mgr: p.mgr, hubDB: p.hubDB, observer: p.observer, h: h, rec: rec}
	next.startRun()
	return next
}

func pickSendOnce(callCtx context.Context, peer *rpc.Peer, call assistant.DeviceCall, hubDB *db.DB, rec *pickRecorder) (json.RawMessage, error) {
	method, args, err := clientop.ParseChannelSend(call)
	if err != nil {
		return nil, err
	}
	id, _ := args["client_msg_id"].(string)
	session, _ := args["session_id"].(string)
	settle, receipt, err := clientop.BeginChannelSend(callCtx, hubDB, id, call.Device, session)
	if err != nil {
		return nil, err
	}
	if receipt != nil {
		return receipt, nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	callErr := peer.Call(callCtx, devicewire.MethodCall, devicewire.NodeCall{
		MachineID: call.Device, Method: method, Params: raw,
	}, &out)
	if settle != nil {
		_ = settle(callErr)
	}
	return out, callErr
}

type pickSegBaseline struct {
	launcher, model, effort, permission, engine, segmentID string
	epoch                                                  int64
	version                                                db.PickVersion
}

func tryPickBaseline(t *testing.T, st *db.DB, session string) (pickSegBaseline, bool) {
	t.Helper()
	conv, err := st.LogicalConversation(t.Context(), "server", session)
	if err != nil || conv == nil {
		return pickSegBaseline{}, false
	}
	return pickBaseline(t, st, session), true
}

func pickBaseline(t *testing.T, st *db.DB, session string) pickSegBaseline {
	t.Helper()
	conv, err := st.LogicalConversation(t.Context(), "server", session)
	if err != nil || conv == nil {
		t.Fatalf("load %s: %v %v", session, conv, err)
	}
	seg, ok := conv.Active()
	if !ok {
		t.Fatalf("%s has no active segment", session)
	}
	version, err := st.ConversationPickVersion(t.Context(), "server", session)
	if err != nil {
		t.Fatalf("pick version %s: %v", session, err)
	}
	return pickSegBaseline{
		launcher: seg.Launcher, model: seg.Model, effort: seg.Effort,
		permission: seg.PermissionMode, engine: seg.Engine, segmentID: seg.ID,
		epoch: conv.Epoch, version: version,
	}
}

func assertPickUnchanged(t *testing.T, st *db.DB, session string, before pickSegBaseline) {
	t.Helper()
	after := pickBaseline(t, st, session)
	if after != before {
		t.Fatalf("conversation settings changed:\nbefore=%+v\nafter =%+v", before, after)
	}
}

func pickSend(t *testing.T, h *historyTestHarness, session, id, text string) (map[string]any, json.RawMessage) {
	t.Helper()
	params, err := h.svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: session, Human: true,
		Params: map[string]any{"client_msg_id": id, "text": text},
	})
	if err != nil {
		t.Fatalf("SendParams %s: %v", id, err)
	}
	// SendParams returns the prepared map without the struct's session id; the
	// hub adds the target session when it forwards the send to the node.
	params["session_id"] = session
	rawParams, _ := json.Marshal(params)
	var out json.RawMessage
	if err := h.peer.Call(t.Context(), devicewire.MethodCall, devicewire.NodeCall{
		MachineID: "server", Method: assistant.DeviceSessionSend, Params: rawParams,
	}, &out); err != nil {
		t.Fatalf("inbound session.send: %v", err)
	}
	t.Logf("session.send reply: %s", string(out))
	return params, out
}

func waitPickCall(t *testing.T, rec *pickRecorder, match func(pickNodeCall) bool) pickNodeCall {
	t.Helper()
	var found pickNodeCall
	ready := pickPoll(20*time.Second, func() bool {
		for _, c := range rec.snapshot() {
			if match(c) {
				found = c
				return true
			}
		}
		return false
	})
	if !ready {
		t.Fatalf("matching node call not recorded: %+v", rec.snapshot())
	}
	return found
}

func pickExactID(id string) func(pickNodeCall) bool {
	return func(c pickNodeCall) bool {
		return c.clientMsgID == id && c.method == assistant.DeviceSessionSend
	}
}

func pickResumeID(c pickNodeCall) bool {
	return c.method == assistant.DeviceSessionSend &&
		strings.HasPrefix(c.clientMsgID, transcript.AutoResumeClientIDPrefix)
}

func pickWaitLedger(t *testing.T, st *db.DB, session, id string, h *historyTestHarness) *db.TurnExecution {
	t.Helper()
	var row *db.TurnExecution
	ready := pickPoll(20*time.Second, func() bool {
		got, err := st.TurnExecutionForReply(t.Context(), "server", session, id)
		if err == nil && got != nil {
			row = got
			return true
		}
		return false
	})
	if !ready {
		h.logMu.Lock()
		logs := strings.Join(h.logs, "\n")
		h.logMu.Unlock()
		t.Fatalf("ledger row %s/%s never appeared\nservice logs:\n%s", session, id, logs)
	}
	return row
}

func pickTranscript(id string) []proto.Item {
	now := time.Now()
	return []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: id, TS: now.Add(-2 * time.Minute)},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read", TS: now.Add(-90 * time.Second)},
		{ID: "r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok", TS: now.Add(-60 * time.Second)},
	}
}

func pickBuildSecondSegment(t *testing.T, st *db.DB, session, op string) {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.AdoptConversationAliases(ctx, "server", session, session+"-first", "claude", "claude", session+"-h1", nil))
	must(st.BeginConversationSwitch(ctx, "server", session, db.ConversationSwitch{
		OperationID: op, ExpectedEpoch: 1, SourceSegment: session + "-first",
		Request: json.RawMessage(`{}`),
	}))
	seg := logwire.Segment{ID: session + "-second", MachineID: "server", SessionID: "pick-active",
		Ordinal: 2, Engine: "claude", Launcher: "claude", SourceHistory: session + "-h2", State: "active"}
	must(st.PrepareConversationSegment(ctx, "server", session, op, seg, db.SegmentRoute{}, 0))
	must(st.ActivateConversationSegment(ctx, "server", session, op, 1))
	must(st.ResolveConversationSwitch(ctx, "server", session, op, "accepted", ""))
}

// TestResumeSnapshotDeliveredThroughBus is the real-service, real-delivery
// regression for default-follow conversations across a restart.
func TestResumeSnapshotDeliveredThroughBus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session string
		first   bool
		second  bool
		queued  bool
	}{
		{name: "first_segment", session: "pick-first", first: true},
		{name: "second_segment", session: "pick-chat", second: true},
		{name: "queued_owner", session: "pick-chat", second: true, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPickHarness(t)
			if tc.second {
				pickBuildSecondSegment(t, p.mgr, tc.session, "op-"+tc.name)
			}

			var before pickSegBaseline
			if tc.queued {
				// A switch left preparing before the owner input makes the
				// manager persist that input in conversation_inputs. The service
				// loops are not running yet, so the operation cannot advance.
				base := pickBaseline(t, p.mgr, tc.session)
				const op = "op-queued-owner"
				must := func(err error) {
					if err != nil {
						t.Fatal(err)
					}
				}
				must(p.mgr.BeginConversationSwitch(t.Context(), "server", tc.session, db.ConversationSwitch{
					OperationID: op, ExpectedEpoch: base.epoch, SourceSegment: base.segmentID,
					Request: json.RawMessage(`{}`),
				}))
				params, reply := pickSend(t, p.h, tc.session, "pick-msg-1", "hello")
				if got, _ := params["model"].(string); got != "claude-opus" {
					t.Fatalf("resolved model = %q", got)
				}
				var queued struct {
					OK            bool   `json:"ok"`
					Queued        bool   `json:"queued"`
					QueuedDurable bool   `json:"queued_durable"`
					ClientMsgID   string `json:"client_msg_id"`
				}
				if err := json.Unmarshal(reply, &queued); err != nil {
					t.Fatalf("decode queued reply %s: %v", reply, err)
				}
				if !queued.OK || !queued.Queued || !queued.QueuedDurable || queued.ClientMsgID != "pick-msg-1" {
					t.Fatalf("send was not durably queued: %+v", queued)
				}
				if state := pickInputState(t, p.observer, tc.session, "pick-msg-1"); state != "queued" {
					t.Fatalf("conversation_inputs state = %q, want queued", state)
				}
				ledger := pickWaitLedger(t, p.mgr, tc.session, "pick-msg-1", p.h)
				if ledger.ExecutionConfig == nil || ledger.ExecutionConfig.Model == nil ||
					*ledger.ExecutionConfig.Model != "claude-opus" {
					t.Fatalf("ledger snapshot = %+v", ledger.ExecutionConfig)
				}

				cancelled, err := p.mgr.CancelConversationSwitch(t.Context(), "server", tc.session, op, base.epoch, "test cancelled before activation")
				if err != nil || !cancelled {
					t.Fatalf("cancel pending switch: cancelled=%v err=%v", cancelled, err)
				}
				p.rec.setItems(pickTranscript("pick-msg-1"))
				p.startRun()
				node := waitPickCall(t, p.rec, pickExactID("pick-msg-1"))
				if node.model != "claude-opus" || node.effort != "high" {
					t.Fatalf("dequeued physical send = %q/%q, want A/high", node.model, node.effort)
				}
				ready := pickPoll(20*time.Second, func() bool {
					return pickInputState(t, p.observer, tc.session, "pick-msg-1") == "accepted"
				})
				if !ready {
					t.Fatalf("queued input was not settled: state=%q", pickInputState(t, p.observer, tc.session, "pick-msg-1"))
				}
				before = pickBaseline(t, p.mgr, tc.session)
			} else {
				p.rec.setItems(pickTranscript("pick-msg-1"))
				p.startRun()
				pre, preExists := tryPickBaseline(t, p.mgr, tc.session)

				params, _ := pickSend(t, p.h, tc.session, "pick-msg-1", "hello")
				if got, _ := params["model"].(string); got != "claude-opus" {
					t.Fatalf("resolved model = %q", got)
				}
				node := waitPickCall(t, p.rec, pickExactID("pick-msg-1"))
				if node.model != "claude-opus" || node.effort != "high" {
					t.Fatalf("physical send = %q/%q", node.model, node.effort)
				}
				ledger := pickWaitLedger(t, p.mgr, tc.session, "pick-msg-1", p.h)
				if ledger.ExecutionConfig == nil || ledger.ExecutionConfig.Model == nil ||
					*ledger.ExecutionConfig.Model != "claude-opus" {
					t.Fatalf("ledger snapshot = %+v", ledger.ExecutionConfig)
				}
				if preExists {
					assertPickUnchanged(t, p.mgr, tc.session, pre)
				}
				before = pickBaseline(t, p.mgr, tc.session)
				if before.model != "" || before.effort != "" {
					t.Fatalf("segment pinned after first send: %q/%q", before.model, before.effort)
				}
			}

			// Age the interrupted row, stop the first generation, and only then
			// move the default to B. The second generation reads B at startup.
			p.stopAll()
			_, err := p.observer.Exec(t.Context(),
				"UPDATE conversation_turn_executions SET created_at=$1, updated_at=$1 WHERE client_msg_id='pick-msg-1'",
				time.Now().Add(-2*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if err := p.mgr.PutSetting(t.Context(), models.ModelRecordKey("assistant"), models.ModelRecord{
				Revision: 3,
				Binding:  assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet", Effort: "medium"},
			}); err != nil {
				t.Fatal(err)
			}

			p2 := p.restart()
			var resume pickNodeCall
			resumeOK := pickPoll(20*time.Second, func() bool {
				for _, c := range p2.rec.snapshot() {
					if pickResumeID(c) {
						resume = c
						return true
					}
				}
				return false
			})
			if !resumeOK {
				p2.h.logMu.Lock()
				logs := strings.Join(p2.h.logs, "\n")
				p2.h.logMu.Unlock()
				t.Fatalf("resume was not dispatched; calls=%+v\nservice logs:\n%s", p2.rec.snapshot(), logs)
			}
			if resume.model != "claude-opus" || resume.effort != "high" {
				t.Fatalf("resume delivery = %q/%q, want A/high", resume.model, resume.effort)
			}
			resumes := 0
			for _, c := range p2.rec.snapshot() {
				if pickResumeID(c) {
					resumes++
				}
			}
			if resumes != 1 {
				t.Fatalf("resume dispatched %d times, want 1", resumes)
			}
			assertPickUnchanged(t, p2.mgr, tc.session, before)

			// The next ordinary message follows the new default B. For the
			// first segment, the known source launcher must not trigger a
			// segment.check even when the target check is broken.
			if tc.first {
				p2.rec.setCheckError(true)
			}
			checksBefore := p2.rec.checkCount()
			next, _ := pickSend(t, p2.h, tc.session, "pick-msg-3", "next")
			nextNode := waitPickCall(t, p2.rec, pickExactID("pick-msg-3"))
			if nextNode.model != "claude-sonnet" || nextNode.effort != "medium" {
				t.Fatalf("next normal send = %q/%q, want B/medium (%v)", nextNode.model, nextNode.effort, next)
			}
			if tc.first && p2.rec.checkCount() != checksBefore {
				t.Fatalf("segment.check called %d additional times on known launcher", p2.rec.checkCount()-checksBefore)
			}
			assertPickUnchanged(t, p2.mgr, tc.session, before)
		})
	}
}

func pickInputState(t *testing.T, conn *pgx.Conn, session, id string) string {
	t.Helper()
	var state string
	err := conn.QueryRow(t.Context(),
		"SELECT state FROM conversation_inputs WHERE logical_machine='server' AND logical_session=$1 AND client_msg_id=$2",
		session, id).Scan(&state)
	if err != nil {
		t.Fatalf("query conversation_inputs %s/%s: %v", session, id, err)
	}
	return state
}
