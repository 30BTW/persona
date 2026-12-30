package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRelayTerminalInputRetiresOldHead(t *testing.T) {
	for name, err := range map[string]error{
		"old digest": logicalhistory.InputReceiptError("", db.ErrMessageIdentityReused),
		"dismissed":  logicalhistory.InputReceiptError(db.ConversationInputDismissed, nil),
		"legacy":     errors.New("message identity reused for different input"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{
					{SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
					{SessionID: "target", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				}
				hub.setFail("target", err)
				first := time.Now().UTC().Add(-time.Hour)
				head := map[string]any{
					"from": "sender", "tool": "conversation_send", "text": "status check", "at": first,
					"once_id": "old", "tried_at": first, "doubted_at": first, "looks": 2,
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"target": {head}}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				if len(savedQueueHeads(st, "target")) != 0 || hub.attemptCount("target") != 1 {
					t.Fatal("terminal receipt did not retire the head on its first retry")
				}
				checks := hub.itemCheckCount("target")
				<-time.After(time.Minute)
				refresh()
				if got := hub.deliveredTo("sender"); len(got) != 1 || !strings.Contains(got[0].Text, "status check") {
					t.Fatalf("sender notifications = %v", got)
				}
				if checks == 0 || hub.itemCheckCount("target") != checks || hub.attemptCount("target") != 1 {
					t.Fatal("expected a single reconciliation cycle and no further scans or sends")
				}
			})
		})
	}
}

func TestRelayLocalFailureBackoffAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newSetupTestStore()
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
		fail := errors.New("temporary local failure")
		hub.setFail("chat", fail)
		first := time.Now().UTC().Add(-time.Minute)
		head := map[string]any{"from": "sender", "tool": "conversation_send", "text": "hello", "at": first, "once_id": "one"}
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		for i, gap := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
			<-time.After(gap - time.Second)
			svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
			synctest.Wait()
			if hub.attemptCount("chat") != i+1 {
				t.Fatalf("unexpected attempt count before retry %d", i+1)
			}
			if i == 3 {
				hub.setFail("chat", nil)
			}
			<-time.After(time.Second)
			synctest.Wait()
			if hub.attemptCount("chat") != i+2 {
				t.Fatalf("missing retry after %v", gap)
			}
		}
		if len(hub.deliveredTo("chat")) != 1 || len(savedQueueHeads(st, "chat")) != 0 {
			t.Fatal("recovery did not deliver and retire the message")
		}
	})
}

func TestMainCardAnswerTerminalReceipt(t *testing.T) {
	for name, err := range map[string]error{
		"conflict":  logicalhistory.InputReceiptError("", db.ErrMessageIdentityReused),
		"dismissed": logicalhistory.InputReceiptError(db.ConversationInputDismissed, nil),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
				hub.setFail("chat", err)
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				head := map[string]any{"from": "todo_1", "tool": "ask_answer", "owner": true, "text": "answer", "at": time.Now().UTC()}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
				synctest.Wait()
				if hub.attemptCount("chat") != 1 || len(savedQueueHeads(st, "chat")) != 0 || len(hub.pushSnapshot()) != 1 {
					t.Fatalf("attempts=%d queued=%d notices=%d", hub.attemptCount("chat"), len(savedQueueHeads(st, "chat")), len(hub.pushSnapshot()))
				}
			})
		})
	}
}

// The node accepts only a fresh manager decision. The first refusal can race a
// saved Inbox start that was missing when the manager loaded its origin book.
type originRelayHub struct {
	*setupTestHub
	t       *testing.T
	store   *setupTestStore
	saved   map[string]string
	refusal error
}

func (h *originRelayHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceAssistantSend {
		var in struct {
			Origin string `json:"origin"`
			Known  bool   `json:"origin_known"`
		}
		if err := json.Unmarshal(call.Params, &in); err != nil {
			return nil, err
		}
		if h.attemptCount("chat") == 0 && h.saved != nil {
			h.store.seedSetting("assistant.origins", map[string]any{"chat": h.saved})
		}
		h.setFail("chat", h.refusal)
		if in.Known && !h.sessions[0].Assistant && in.Origin != conversationhistory.OriginInbox {
			h.t.Errorf("unexpected attestation before backfill: %q", in.Origin)
		}
		if in.Known && (in.Origin == conversationhistory.OriginInbox || h.sessions[0].Assistant && in.Origin == "") {
			h.setFail("chat", nil)
		}
	}
	return h.setupTestHub.DeviceCall(ctx, call)
}

type originRelayDevices struct{ autoReviewDevices }

func (originRelayDevices) Canonical(id string) string {
	if id == "old-server" {
		return "server"
	}
	return id
}

func TestRelayAnswerOriginBackoffAndRecovery(t *testing.T) {
	const answer = "Synthetic private answer"
	for _, tc := range []struct {
		name                       string
		saved                      map[string]string
		recoverStart, legacy, late bool
	}{
		{name: "saved Inbox start", saved: map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "unrestricted Inbox start", saved: map[string]string{"machine_id": "", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "aliased Inbox start", saved: map[string]string{"machine_id": "old-server", "origin": "inbox", "by": "start"}, recoverStart: true},
		{name: "missing record"},
		{name: "malformed start", saved: map[string]string{"origin": "inbox", "by": "start", "at": "invalid"}},
		{name: "ordinary start", saved: map[string]string{"origin": "user", "by": "start"}},
		{name: "legacy and wrong machine", saved: map[string]string{"machine_id": "other", "origin": "inbox", "by": "start"}, legacy: true},
		{name: "late receipt and guessed origin", saved: map[string]string{"machine_id": "server", "origin": "inbox", "by": "backfill"}, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := &originRelayHub{t: t, setupTestHub: newSetupTestHub(newFakeClock(time.Now())), store: st, saved: tc.saved,
					refusal: &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: "Synthetic node detail",
						Data: json.RawMessage(`{"reason":"origin_attestation_unavailable","delivered":"none"}`)}}
				if tc.legacy {
					hub.refusal = &rpc.Error{Message: "manager origin attestation unavailable; resume refused"}
				}
				// An undecorated row cannot trigger the ordinary session-list backfill.
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Status: proto.StatusIdle}}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				first := time.Now().UTC().Add(-time.Minute)
				head := map[string]any{"from": "todo_1", "tool": "ask_answer", "owner": true, "text": answer, "at": first, "once_id": "answer-once"}
				if tc.late {
					head["tried_at"], head["doubted_at"], head["looks"] = first, first, 2
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": {head}}})
				var logs strings.Builder
				opts := assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: log.New(&logs, "", 0).Printf}
				if tc.saved["machine_id"] == "old-server" {
					devices := &autoReviewHub{sessions: map[string][]proto.Session{"server": hub.sessions}}
					opts.Devices = originRelayDevices{autoReviewDevices{hub: devices}}
				}
				svc := assistant.New(opts)
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				gaps := []time.Duration{30, 60, 120, 240, 480, 960, 1800, 1800}
				if tc.recoverStart {
					gaps = gaps[:1]
				}
				for i, seconds := range gaps {
					checks := hub.itemCheckCount("chat")
					<-time.After(seconds*time.Second - time.Second)
					if i == len(gaps)-1 && len(gaps) > 1 && !tc.late {
						// The configured main conversation now appears in the normal origin backfill.
						hub.sessions[0].Assistant = true
					}
					refresh()
					heads := savedQueueHeads(st, "chat")
					if hub.attemptCount("chat") != i+1 || len(heads) != 1 || heads[0]["once_id"] != "answer-once" || heads[0]["text"] != answer || (heads[0]["doubted_at"] != nil) != tc.late {
						t.Fatalf("before retry %d: attempts=%d heads=%v logs=%s", i+1, hub.attemptCount("chat"), heads, logs.String())
					}
					if hub.itemCheckCount("chat") != checks || !tc.late && checks != 0 {
						t.Fatalf("unexpected transcript check during hold %d", i+1)
					}
					if i == len(gaps)-1 && tc.late {
						hub.mu.Lock()
						hub.transcript["chat"] = []proto.Item{{Kind: proto.KindText, Role: "user", TS: first, ClientMsgID: proto.SegmentOnceIDPrefix + "answer-once"}}
						hub.mu.Unlock()
					}
					<-time.After(time.Second)
					synctest.Wait()
				}
				out := logs.String()
				const reason = "reason=origin_attestation_unavailable retry_in="
				wantCapped := 0
				if len(gaps) > 1 {
					wantCapped = 2
				}
				if strings.Count(out, reason+"30s") != 1 || strings.Count(out, reason+"30m0s") != wantCapped ||
					strings.Count(out, reason) != 1+wantCapped || strings.Contains(out, "no match after") ||
					strings.Contains(out, answer) || strings.Contains(out, "Synthetic node detail") || strings.Contains(out, "resume refused") {
					t.Fatalf("unexpected diagnostics: %s", out)
				}
				want := 1
				if tc.late {
					want = 0
				}
				if hub.attemptCount("chat") != len(gaps)+want || len(hub.deliveredTo("chat")) != want ||
					len(savedQueueHeads(st, "chat")) != 0 || len(hub.pushSnapshot()) != 0 {
					t.Fatalf("delivery or retirement failed: attempts=%d logs=%s", hub.attemptCount("chat"), logs.String())
				}
			})
		})
	}
}

type originReadStore struct {
	*setupTestStore
	reads atomic.Int32
}

func (s *originReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == "assistant.origins" {
		s.reads.Add(1)
	}
	return s.setupTestStore.Setting(ctx, key, out)
}

func TestRelayOriginRefusalAfterLocalFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved map[string]string
	}{
		{"saved start", map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}},
		{"missing start", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := &originReadStore{setupTestStore: newSetupTestStore()}
				hub := &originRelayHub{t: t, setupTestHub: newSetupTestHub(newFakeClock(time.Now())), store: st.setupTestStore,
					saved: tc.saved, refusal: errors.New("temporary local failure")}
				hub.sessions = []proto.Session{{SessionID: "chat", MachineID: "server", Status: proto.StatusIdle}}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "chat"})
				queue := []map[string]any{{"from": "sender", "tool": "ask_answer", "owner": true, "text": "first", "at": time.Now(), "once_id": "first"}}
				if tc.saved == nil {
					queue = append(queue, map[string]any{"from": "sender", "tool": "ask_answer", "owner": true, "text": "second",
						"at": time.Now(), "once_id": "second", "due": time.Now().Add(4 * time.Minute)})
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"chat": queue}})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				initial := st.reads.Load()
				hub.refusal = &rpc.Error{Message: assistantwire.OriginUnavailableMessage}
				for i, gap := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
					<-time.After(gap - time.Second)
					refresh()
					if hub.attemptCount("chat") != i+1 || len(hub.deliveredTo("chat")) != 0 {
						t.Fatalf("early retry or delivery before gap %v", gap)
					}
					<-time.After(time.Second)
					synctest.Wait()
					if hub.attemptCount("chat") != i+2 || st.reads.Load() != initial+1 {
						t.Fatalf("after gap %v: attempts=%d origin rechecks=%d", gap, hub.attemptCount("chat"), st.reads.Load()-initial)
					}
					if tc.saved != nil && i == 1 {
						if len(hub.deliveredTo("chat")) != 1 || len(savedQueueHeads(st.setupTestStore, "chat")) != 0 {
							t.Fatal("recovered message was not delivered and retired")
						}
						return
					}
				}
				if len(hub.deliveredTo("chat")) != 0 || len(savedQueueHeads(st.setupTestStore, "chat")) != 2 {
					t.Fatal("missing origin must keep both messages queued")
				}
				// A different head gets its own check during the first message's four-minute hold.
				<-time.After(30 * time.Second)
				refresh()
				attempts := hub.attemptsFor("chat")
				if len(attempts) != 5 || attempts[4].OnceID != "second" || st.reads.Load() != initial+2 {
					t.Fatalf("new head: attempts=%v origin rechecks=%d", attempts, st.reads.Load()-initial)
				}
			})
		})
	}
}

func TestWithdrawnRelaySurvivesManagerRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newSetupTestStore()
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{
			{SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: "target", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		}
		var deliveries sessionexec.Deliveries
		cancellation := deliveries.Once("old", func() error { return &rpc.Error{Code: "cancelled", Message: "request cancelled"} })
		if !sessionexec.MaybeDelivered(cancellation) {
			t.Fatal("legacy cancellation lost its uncertain outcome")
		}
		refusal := deliveries.Once("relay-review", func() error {
			return &rpc.Error{Code: "input_dismissed", Data: json.RawMessage(`{"delivered":"none"}`)}
		})
		if !sessionexec.ConfirmedNotDelivered(refusal) {
			t.Fatal("withdrawal lost its delivery evidence")
		}
		hub.setFail("target", refusal)
		first := time.Now().UTC().Add(-time.Hour)
		head := map[string]any{"from": "sender", "tool": "conversation_send", "text": "Review the draft", "at": first, "once_id": "relay-review", "tried_at": first, "doubted_at": first, "looks": 2}
		next := map[string]any{"from": "sender", "tool": "conversation_send", "text": "Later work", "at": first.Add(time.Second), "once_id": "later", "look_after": time.Now().Add(time.Minute)}
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"target": {head, next}}})
		for round := range 2 {
			svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
			for range 3 {
				go svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
			}
			synctest.Wait()
			svc.Close()
			if round == 0 {
				hub.setFail("target", nil)
				<-time.After(2 * time.Minute)
			}
		}
		if got := hub.deliveredTo("sender"); len(got) != 1 || !strings.Contains(got[0].Text, "Review the draft") {
			t.Fatalf("sender notifications: %+v", got)
		}
		if got := hub.deliveredTo("target"); len(got) != 1 || !strings.Contains(got[0].Text, "Later work") {
			t.Fatalf("later delivery: %+v, attempts: %+v", got, hub.attemptsFor("target"))
		}
	})
}

// A custom working directory can belong to a manager-started Inbox conversation.
// The same refusal must never turn a protected answer into an ordinary send.
func TestRelayAnswerProtectedTargets(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		assistant, inbox, guest bool
	}{
		{name: "assistant", assistant: true},
		{name: "Inbox start in a project", inbox: true},
		{name: "guest", guest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hub.sessions = []proto.Session{{SessionID: "side", MachineID: "server", Cwd: "/code/app", Agent: "codex", Assistant: tc.assistant, Status: proto.StatusIdle}}
				if tc.guest {
					st.seedSetting("assistant.guests", map[string]any{"side": map[string]any{"machine_id": "server", "at": time.Now().UTC()}})
				}
				if tc.inbox {
					st.seedSetting("assistant.origins", map[string]any{"side": map[string]string{"machine_id": "server", "origin": "inbox", "by": "start"}})
				}
				head := map[string]any{"from": "question", "tool": "ask_answer", "owner": true, "text": "answer", "at": time.Now().UTC(), "once_id": "protected"}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"side": {head}}})
				hub.setFail("side", &rpc.Error{Message: assistantwire.OriginUnavailableMessage})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
				synctest.Wait()
				<-time.After(30 * time.Second)
				synctest.Wait()
				attempts := hub.attemptsFor("side")
				if len(attempts) != 2 || attempts[0].OnceID != "protected" || attempts[1].OnceID != "protected" || len(savedQueueHeads(st, "side")) != 1 {
					t.Fatalf("protected answer lost its assistant retry: %v", attempts)
				}
			})
		})
	}
}

func TestRelayAnswerAgentOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, code                        string
		approval, protected, late, noMain bool
	}{
		{name: "stopped", code: proto.CodeAgentStopped},
		{name: "stopped approval", code: proto.CodeAgentStopped, approval: true},
		{name: "protected approval", code: proto.CodeAgentStopped, approval: true, protected: true},
		{name: "unconfirmed", code: assistantwire.CodeChannelSendInDoubt},
		{name: "unconfirmed approval", code: assistantwire.CodeChannelSendInDoubt, approval: true},
		{name: "unconfirmed approval without main", code: assistantwire.CodeChannelSendInDoubt, approval: true, noMain: true},
		{name: "late after read error", code: assistantwire.CodeChannelSendInDoubt, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := newSetupTestHub(newFakeClock(time.Now()))
				hello, _ := hub.Hello(t.Context())
				machine := hello.Assistant.MachineID
				worker := proto.Session{SessionID: "worker", Title: "Review draft", MachineID: machine, Agent: "codex", Assistant: tc.protected, Status: proto.StatusIdle}
				main := proto.Session{SessionID: "main", MachineID: machine, Assistant: true, Status: proto.StatusIdle}
				hub.sessions = []proto.Session{worker}
				mainID := ""
				if !tc.noMain {
					mainID = main.SessionID
					hub.sessions = append(hub.sessions, main)
				}
				st.seedSetting("assistant", map[string]any{"machine_id": machine, "main": mainID})
				head := map[string]any{"from": "question", "tool": "ask_answer", "owner": true, "text": "use the blue option", "at": time.Now().UTC(), "once_id": "receipt"}
				if tc.approval {
					head["from"], head["owner"], head["approval_result_marker"] = "approval-result-watch", false, "park_watch"
				}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{worker.SessionID: {head}}})
				hub.setFail(worker.SessionID, &rpc.Error{Code: tc.code})
				if tc.approval && tc.code == assistantwire.CodeChannelSendInDoubt {
					hub.receipts = answerReceipts{}
					hub.setFail(worker.SessionID, context.DeadlineExceeded)
				}
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				defer svc.Close()
				refresh := func() {
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: machine, Sessions: hub.sessions})
					synctest.Wait()
				}
				refresh()
				if tc.protected {
					if len(savedQueueHeads(st, worker.SessionID)) != 1 || hub.attemptsFor(worker.SessionID)[0].OnceID != "receipt" || len(hub.pushSnapshot()) != 0 {
						t.Fatal("a protected approval lost its assistant retry")
					}
					return
				}
				uncertain := tc.code == assistantwire.CodeChannelSendInDoubt
				if uncertain {
					<-time.After(10 * time.Second)
					refresh()
					if hub.itemCheckCount(worker.SessionID) != 2 || hub.attemptCount(worker.SessionID) != 1 || len(savedQueueHeads(st, worker.SessionID)) != 1 || hub.attemptCount(main.SessionID) != 0 || len(hub.pushSnapshot()) != 0 {
						t.Fatal("answer moved before the third transcript check")
					}
					if tc.late {
						hub.mu.Lock()
						hub.readErr = errors.New("transcript unavailable")
						hub.mu.Unlock()
					}
					<-time.After(10 * time.Second)
					refresh()
					if tc.late {
						hub.mu.Lock()
						hub.readErr = nil
						hub.transcript[worker.SessionID] = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: hub.attempts[0].Text, TS: time.Now()}}
						hub.mu.Unlock()
						<-time.After(10 * time.Second)
						refresh()
					}
				}
				<-time.After(time.Minute)
				refresh()
				attempts := hub.attemptsFor(worker.SessionID)
				if len(savedQueueHeads(st, worker.SessionID)) != 0 || len(attempts) == 0 || len(attempts) > 2 {
					t.Fatalf("worker attempts=%d remaining=%d", len(attempts), len(savedQueueHeads(st, worker.SessionID)))
				}
				for _, a := range attempts {
					if a.ClientMsgID != "receipt" {
						t.Fatalf("unexpected message identity %q", a.ClientMsgID)
					}
				}
				got := hub.deliveredTo(main.SessionID)
				if tc.approval && uncertain {
					hub.mu.Lock()
					writes := hub.nodeWrites
					hub.mu.Unlock()
					if len(attempts) != 2 || hub.itemCheckCount(worker.SessionID) != 3 || writes != 1 {
						t.Fatalf("attempts=%v scans=%d node writes=%d", attempts, hub.itemCheckCount(worker.SessionID), writes)
					}
					var refusal *rpc.Error
					if !errors.As(attempts[1].Err, &refusal) || refusal.Code != assistantwire.CodeChannelSendInDoubt {
						t.Fatalf("second receipt: %v", attempts[1].Err)
					}
					checkApprovalNotice(t, hub, st, worker.SessionID, worker.Title, head["text"].(string), "park_watch")
					return
				}
				if tc.late || tc.approval {
					if len(got) != 0 || len(attempts) != 1 || tc.approval && len(hub.pushSnapshot()) != 1 {
						t.Fatalf("main=%v attempts=%d notices=%d", got, len(attempts), len(hub.pushSnapshot()))
					}
					return
				}
				if len(got) != 1 || !strings.Contains(got[0].Text, head["text"].(string)) {
					t.Fatalf("unexpected fallback: %v", got)
				}
				if uncertain && (hub.itemCheckCount(worker.SessionID) != 3 || !strings.Contains(strings.ToLower(got[0].Text), "unconfirmed delivery")) {
					t.Fatalf("checks=%d main=%v", hub.itemCheckCount(worker.SessionID), got)
				}
			})
		})
	}
}

func checkApprovalNotice(t *testing.T, hub *setupTestHub, st *setupTestStore, id, name, text, marker string) {
	t.Helper()
	pushes := hub.pushSnapshot()
	if hub.attemptCount("main") != 0 || len(savedQueueHeads(st, "main")) != 0 || len(pushes) != 1 {
		t.Fatalf("main attempts=%d queued=%d owner pushes=%d", hub.attemptCount("main"), len(savedQueueHeads(st, "main")), len(pushes))
	}
	n := pushes[0].Notification
	if n.SessionID != id || !strings.Contains(n.Body, name) || !strings.HasPrefix(n.ID, "approval_unconfirmed_") {
		t.Fatalf("missing target in approval notice: %+v", n)
	}
	payload, err := json.Marshal(n)
	if err != nil || strings.Contains(string(payload), text) || strings.Contains(string(payload), marker) {
		t.Fatalf("unsafe approval notice: %s, err=%v", payload, err)
	}
}

func TestRelayAnswerTerminalWait(t *testing.T) {
	for _, code := range []string{"input_draft", "dialog_open"} {
		for _, tc := range []struct {
			name, status      string
			approval, expires bool
		}{
			{"idle", proto.StatusIdle, false, false},
			{"blocked", proto.StatusBlocked, false, false},
			{"idle approval", proto.StatusIdle, true, false},
			{"blocked approval", proto.StatusBlocked, true, false},
			{"persistent", proto.StatusIdle, false, true},
			{"persistent approval", proto.StatusIdle, true, true},
		} {
			t.Run(code+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					st := newSetupTestStore()
					hub := newSetupTestHub(newFakeClock(time.Now()))
					hub.sessions = []proto.Session{
						{SessionID: "worker", MachineID: "server", Status: tc.status},
						{SessionID: "main", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
					}
					st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main"})
					head := map[string]any{"from": "question", "tool": "ask_answer", "owner": true, "text": "choose blue", "at": time.Now().UTC(), "once_id": "receipt"}
					if tc.approval {
						head["from"], head["owner"], head["approval_result_marker"] = "approval-result-watch", false, "park_watch"
					}
					st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"worker": {head}}})
					hub.setFail("worker", &rpc.Error{Code: code, Data: json.RawMessage(`{"delivered":"none"}`)})
					svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
					defer svc.Close()
					refresh := func() {
						svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
						synctest.Wait()
					}
					refresh()
					queued := savedQueueHeads(st, "worker")
					if len(queued) != 1 || queued[0]["once_id"] != "receipt" || hub.attemptCount("worker") != 1 || hub.attemptCount("main") != 0 || len(savedQueueHeads(st, "main")) != 0 {
						t.Fatalf("first refusal: queued=%v worker attempts=%d main attempts=%d", queued, hub.attemptCount("worker"), hub.attemptCount("main"))
					}
					if tc.expires {
						<-time.After(24*time.Hour - time.Second)
						refresh()
						if len(savedQueueHeads(st, "worker")) != 1 || hub.attemptCount("main") != 0 {
							t.Fatal("answer left before the refusal limit")
						}
						<-time.After(11 * time.Minute)
						refresh()
						wantMain := 1
						if tc.approval {
							wantMain = 0
						}
						if len(savedQueueHeads(st, "worker")) != 0 || len(hub.deliveredTo("worker")) != 0 || hub.attemptCount("main") != wantMain {
							t.Fatalf("after expiry: queued=%d main attempts=%d", len(savedQueueHeads(st, "worker")), hub.attemptCount("main"))
						}
						return
					}
					hub.setFail("worker", nil)
					<-time.After(time.Minute)
					refresh()
					<-time.After(15 * time.Minute)
					refresh()
					attempts, got := hub.attemptsFor("worker"), hub.deliveredTo("worker")
					if len(attempts) != 2 || attempts[0].ClientMsgID != "receipt" || attempts[1].ClientMsgID != "receipt" || len(got) != 1 || !strings.Contains(got[0].Text, "choose blue") {
						t.Fatalf("attempts=%v delivered=%v", attempts, got)
					}
					if len(savedQueueHeads(st, "worker")) != 0 || hub.attemptCount("main") != 0 || len(savedQueueHeads(st, "main")) != 0 {
						t.Fatal("recovered answer remained queued or moved to main")
					}
				})
			})
		}
	}
}

type unsavedHandoffStore struct {
	*setupTestStore
	rejected atomic.Bool
}

func (s *unsavedHandoffStore) CompareSettingRevision(ctx context.Context, key string, rev int64, value any) (int64, bool, error) {
	if key == relaySettingKey {
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, false, err
		}
		if strings.Contains(string(raw), `"main":[`) && !s.rejected.Swap(true) {
			return 0, false, errors.New("handoff unavailable")
		}
	}
	return s.setupTestStore.CompareSettingRevision(ctx, key, rev, value)
}

func TestRelayAnswerHandoffRequiresSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &unsavedHandoffStore{setupTestStore: newSetupTestStore()}
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{
			{SessionID: "worker", MachineID: "server", Status: proto.StatusIdle},
			{SessionID: "main", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		}
		st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main"})
		at := time.Now().UTC().Add(-time.Minute)
		head := map[string]any{
			"from": "question", "tool": "ask_answer", "owner": true, "text": "choose blue", "once_id": "receipt",
			"at": at, "tried_at": at, "doubted_at": at, "looks": 2,
		}
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"worker": {head}}})
		hub.setFail("worker", &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		refresh := func() {
			svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
			synctest.Wait()
		}
		refresh()
		kept := savedQueueHeads(st.setupTestStore, "worker")
		if !st.rejected.Load() || len(kept) != 1 || kept[0]["once_id"] != "receipt" || kept[0]["text"] != "choose blue" || hub.attemptCount("main") != 0 || len(savedQueueHeads(st.setupTestStore, "main")) != 0 {
			t.Fatalf("failed handoff: rejected=%t worker=%v main attempts=%d", st.rejected.Load(), kept, hub.attemptCount("main"))
		}
		<-time.After(time.Minute)
		refresh()
		got := hub.deliveredTo("main")
		if len(got) != 1 || got[0].OnceID != "receipt" || !strings.Contains(got[0].Text, "choose blue") || strings.Count(strings.ToLower(got[0].Text), "unconfirmed delivery") != 1 {
			t.Fatalf("saved handoff: %v", got)
		}
		if len(savedQueueHeads(st.setupTestStore, "worker")) != 0 || len(hub.deliveredTo("worker")) != 0 {
			t.Fatal("original answer was not retired after the saved handoff")
		}
		for _, a := range hub.attemptsFor("worker") {
			if a.ClientMsgID != "receipt" {
				t.Fatalf("retry changed identity to %q", a.ClientMsgID)
			}
		}
	})
}

type answerLookupHub struct {
	*setupTestHub
	fault string
	page  func(json.RawMessage) (json.RawMessage, error)
}

func (h *answerLookupHub) DeviceCall(ctx context.Context, c assistant.DeviceCall) (json.RawMessage, error) {
	switch c.Method {
	case assistant.DeviceSessionsList:
		switch h.fault {
		case "list error":
			return nil, errors.New("session list unavailable")
		case "unlisted":
			return json.RawMessage(`{"sessions":[]}`), nil
		case "incomplete":
			return json.Marshal(map[string]any{"sessions": h.sessions, "incomplete": true})
		}
	case assistant.DeviceSessionGet:
		if h.fault == "metadata error" {
			return nil, errors.New("session unavailable")
		}
	case assistant.DeviceSessionItems:
		if h.page != nil {
			return h.page(c.Params)
		}
	}
	return h.setupTestHub.DeviceCall(ctx, c)
}

type answerLookupStore struct {
	*setupTestStore
	fault string
}

func (s *answerLookupStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == s.fault {
		return false, errors.New("setting unavailable")
	}
	return s.setupTestStore.Setting(ctx, key, out)
}

func TestRelayAnswerRequiresPositiveLookup(t *testing.T) {
	for _, fault := range []string{"unlisted", "list error", "incomplete", "metadata error", "background", "placeholder", "origin", "assistant.origins", "assistant.guests"} {
		t.Run(fault, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := &answerLookupStore{newSetupTestStore(), fault}
				h := &answerLookupHub{setupTestHub: newSetupTestHub(newFakeClock(time.Now())), fault: fault}
				row := proto.Session{SessionID: "side", MachineID: "server", Status: proto.StatusIdle, LogicalPlaceholder: fault == "placeholder"}
				if fault == "origin" {
					row.Origin = conversationhistory.OriginInbox
				}
				if fault == "background" {
					st.seedSetting("assistant", map[string]any{"machine_id": "server", "background_supervisor": "side"})
				}
				h.sessions = []proto.Session{row}
				m := map[string]any{"tool": "ask_answer", "owner": true, "from": "question", "text": "answer", "once_id": "stable", "at": time.Now().UTC()}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"side": {m}}})
				opts := assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: t.Logf}
				if fault == "placeholder" {
					// LogicalPlaceholder is local metadata omitted from the wire.
					opts.Devices = autoReviewDevices{hub: &autoReviewHub{sessions: map[string][]proto.Session{"server": h.sessions}}}
				}
				svc := assistant.New(opts)
				defer svc.Close()
				svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: h.sessions})
				synctest.Wait()
				got := h.attemptsFor("side")
				if len(got) != 1 || got[0].OnceID != "stable" || got[0].ClientMsgID != "" {
					t.Fatalf("want only an assistant send, got %v", got)
				}
			})
		})
	}
}

func TestRelayAnswerApprovalResumesScan(t *testing.T) {
	for _, protected := range []bool{false, true} {
		name := "ordinary"
		if protected {
			name = "assistant"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				at := time.Now().UTC()
				head := map[string]any{"from": "approval-result-check", "tool": "ask_answer", "text": "private decision", "at": at, "tried_at": at, "looks": 2, "once_id": "stable", "approval_result_marker": "private marker"}
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main"})
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"worker": {head}}})
				h := &answerLookupHub{setupTestHub: newSetupTestHub(newFakeClock(time.Now())), page: recheckPages(13, false)}
				h.sessions = []proto.Session{{SessionID: "worker", MachineID: "server", Assistant: protected, Status: proto.StatusIdle}, {SessionID: "main", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
				h.setFail("worker", &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Data: json.RawMessage(`{"delivered":"unknown"}`)})
				drain := func() {
					svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: t.Logf})
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: h.sessions})
					synctest.Wait()
					svc.Close()
				}
				drain()
				q := savedQueueHeads(st, "worker")
				if len(q) != 1 || q[0]["scan_from"] != float64(4) || q[0]["looks"] != float64(2) || h.attemptCount("worker") != 0 {
					t.Fatalf("incomplete scan spent a miss: %v", q)
				}
				<-time.After(time.Minute)
				drain()
				attempts := h.attemptsFor("worker")
				if len(attempts) != 1 || !strings.Contains(attempts[0].Text, "second copy") {
					t.Fatalf("missing repeat notice: %v", attempts)
				}
				if protected {
					if attempts[0].OnceID != "stable" || attempts[0].ClientMsgID != "" || h.attemptCount("main") != 0 || len(savedQueueHeads(st, "worker")) != 1 {
						t.Fatalf("assistant repeat changed: %v", attempts)
					}
					return
				}
				if attempts[0].ClientMsgID != "stable" || attempts[0].OnceID != "" || len(savedQueueHeads(st, "worker")) != 0 {
					t.Fatalf("ordinary approval repeat: %v", attempts)
				}
				checkApprovalNotice(t, h.setupTestHub, st, "worker", "worker", "private decision", "private marker")
			})
		})
	}
}
