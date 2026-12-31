package meeting

// Real-code JSONL trace emitter for spec/formal/feishu-meeting/FeishuMeetingU1.tla.
//
// Each scenario drives the real production Manager entry points (JoinByNumber,
// OnMeetingActivity / OnMeetingActivityLease, OnMeetingEndedForBot,
// OnMeetingEndedLease, Leave / LeaveLease, RecoverActiveMeetings, watchLoop poll
// and empty-room grace) against fake Feishu/Hub HTTP servers and projects the
// observed state into the bounded TLA+ vocabulary. When
// PERSONA_FEISHU_MEETING_TRACE_DIR is set each scenario writes <scenario>.jsonl;
// when unset nothing is written and the same assertions still run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const feishuMeetingTraceEnv = "PERSONA_FEISHU_MEETING_TRACE_DIR"

type feishuMeetingTraceRow struct {
	Scenario string         `json:"scenario"`
	Seq      int            `json:"seq"`
	Actions  []string       `json:"actions"`
	State    map[string]any `json:"state"`
}

type feishuMeetingTraceRecorder struct {
	scenario string
	rows     []feishuMeetingTraceRow
}

func newFeishuMeetingTraceRecorder(scenario string, initial map[string]any) *feishuMeetingTraceRecorder {
	r := &feishuMeetingTraceRecorder{scenario: scenario}
	r.record(nil, initial)
	return r
}

func (r *feishuMeetingTraceRecorder) record(actions []string, state map[string]any) {
	if actions == nil {
		actions = []string{}
	}
	cp := make(map[string]any, len(state))
	for k, v := range state {
		cp[k] = v
	}
	r.rows = append(r.rows, feishuMeetingTraceRow{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  actions,
		State:    cp,
	})
}

func (r *feishuMeetingTraceRecorder) write(t *testing.T) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv(feishuMeetingTraceEnv))
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create trace dir: %v", err)
	}
	var b strings.Builder
	for _, row := range r.rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal trace row: %v", err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, r.scenario+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write trace: %v", err)
	}
}

func endTraceState(phase string, signals int, strict bool, cause string, leave, summary, ended int, last string) map[string]any {
	return map[string]any{
		"component":        "end",
		"phase":            phase,
		"authoritySignals": signals,
		"strictPoll":       strict,
		"endCause":         cause,
		"leaveCount":       leave,
		"summaryCount":     summary,
		"endedCount":       ended,
		"lastEvent":        last,
	}
}

func leaseTraceState(gen, botA, botB int, last string, cmdGen int) map[string]any {
	return map[string]any{
		"component":      "lease",
		"leaseGen":       gen,
		"botALease":      botA,
		"botBLease":      botB,
		"lastLeaseEvent": last,
		"lastCmdGen":     cmdGen,
	}
}

func livenessTraceState(phase string, endDue bool, signals, waitTicks, emptyTicks int, roster string, detachTicks int, leave, summary, ended int, cause, last string) map[string]any {
	return map[string]any{
		"component":        "liveness",
		"livePhase":        phase,
		"endDue":           endDue,
		"liveSignals":      signals,
		"waitTicks":        waitTicks,
		"emptyTicks":       emptyTicks,
		"rosterState":      roster,
		"detachTicks":      detachTicks,
		"liveLeaveCount":   leave,
		"liveSummaryCount": summary,
		"liveEndedCount":   ended,
		"liveEndCause":     cause,
		"lastLiveEvent":    last,
	}
}

func echoTraceState(outbound, trigger int, loop bool, last string) map[string]any {
	return map[string]any{
		"component":     "echo",
		"outboundCount": outbound,
		"triggerCount":  trigger,
		"echoLoop":      loop,
		"lastEchoEvent": last,
	}
}

type traceFeishu struct {
	server       *httptest.Server
	leaveCalls   atomic.Int32
	pollCalls    atomic.Int32
	rosterCalls  atomic.Int32
	messageCalls atomic.Int32
}

func newTraceFeishu(t *testing.T, poll func(w http.ResponseWriter, r *http.Request), roster func(w http.ResponseWriter)) *traceFeishu {
	t.Helper()
	tf := &traceFeishu{}
	tf.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_trace", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			no := body.JoinIdentify.MeetingNo
			if no == "" {
				no = "trace"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_trace_" + no}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			tf.pollCalls.Add(1)
			if poll != nil {
				poll(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			tf.leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case r.URL.Path == "/open-apis/vc/v1/bots/message":
			tf.messageCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
			tf.rosterCalls.Add(1)
			if roster != nil {
				roster(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": []any{}}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(tf.server.Close)
	return tf
}

func traceClient(bot store.BotConfig, tf *traceFeishu) *feishu.Client {
	return feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(tf.server.URL)
}

func busTraceState(over map[string]any) map[string]any {
	state := map[string]any{
		"component":           "bus",
		"busLeaseGen":         1,
		"busTerminal":         false,
		"busInboundCount":     0,
		"roleADelivered":      0,
		"roleBDelivered":      0,
		"roleABlocked":        false,
		"roleAHandled":        0,
		"roleBHandled":        0,
		"egressPendingA":      0,
		"egressPendingB":      0,
		"egressInFlight":      0,
		"egressSent":          0,
		"egressStaleRejected": 0,
		"egressSummarySent":   0,
		"egressCanceled":      0,
		"egressEchoLoop":      false,
		"egressTerminalSent":  0,
		"lastBusEvent":        "init",
		"lastEgressEvent":     "init",
	}
	for k, v := range over {
		state[k] = v
	}
	return state
}

func TestFeishuMeetingTraceExport(t *testing.T) {
	t.Run("end_subactivity_immunity", func(t *testing.T) {
		tf := newTraceFeishu(t, nil, nil)
		fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Trace summary." })
		st := newHardeningStore(t)
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.pollInterval = time.Hour
		mgr.pollEndConfirmDelay = 5 * time.Millisecond
		mgr.summaryPollEvery = 5 * time.Millisecond
		bot := newHardeningBot("trace-end-sub")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000001", "", "Trace Subactivity")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("end_subactivity_immunity", endTraceState("active", 0, false, "none", 0, 0, 0, "init"))
		mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
			EventID: "trace_human_1", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "human line", Source: "push",
		})
		r.record([]string{"LiveActivity"}, endTraceState("active", 0, false, "none", 0, 0, 0, "live_activity"))
		for i, kind := range []string{"share_started", "presenter_changed", "share_ended", "magic_share_ended", "recording_ended", "transcript_ended"} {
			mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
				EventID: fmt.Sprintf("trace_sub_%d", i), MeetingID: rec.MeetingID, ActivityType: kind,
				IsSubActivity: true, Source: "push", Text: "subactivity title",
			})
		}
		cur, _ := st.FindMeeting(bot.ID, rec.ID)
		if cur.Status != "active" || tf.leaveCalls.Load() != 0 || hubStarts.Load() != 0 {
			t.Fatalf("subactivity ended meeting: status=%q leave=%d summary=%d", cur.Status, tf.leaveCalls.Load(), hubStarts.Load())
		}
		r.record([]string{"SubActivity"}, endTraceState("active", 0, false, "none", 0, 0, 0, "subactivity"))
		if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
			t.Fatal(err)
		}
		waitBotSessionIdle(t, mgr, bot.ID)
		final, _ := st.FindMeeting(bot.ID, rec.ID)
		if final.Status != "ended" || final.EndReason != "manual_leave" || tf.leaveCalls.Load() != 1 || hubStarts.Load() != 1 {
			t.Fatalf("unexpected final state: %+v leave=%d summary=%d", final, tf.leaveCalls.Load(), hubStarts.Load())
		}
		r.record([]string{"ManualLeave"}, endTraceState("ended", 0, false, "manual_leave", 1, 1, 1, "manual_leave"))
		r.write(t)
	})

	t.Run("end_push_authority_confirmation", func(t *testing.T) {
		pollQueue := make(chan map[string]any, 16)
		tf := newTraceFeishu(t, func(w http.ResponseWriter, r *http.Request) {
			var resp map[string]any
			select {
			case resp = <-pollQueue:
			case <-time.After(3 * time.Second):
				resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		}, nil)
		fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Trace authority summary." })
		st := newHardeningStore(t)
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.pollInterval = time.Hour
		mgr.pollEndConfirmCount = 2
		mgr.pollEndConfirmDelay = 5 * time.Millisecond
		mgr.summaryPollEvery = 5 * time.Millisecond
		bot := newHardeningBot("trace-end-auth")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000002", "", "Trace Push Authority")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("end_push_authority_confirmation", endTraceState("active", 0, false, "none", 0, 0, 0, "init"))
		mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
			EventID: "trace_human_auth", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "human line", Source: "push",
		})
		r.record([]string{"LiveActivity"}, endTraceState("active", 0, false, "none", 0, 0, 0, "live_activity"))

		if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
			t.Fatal("push end rejected")
		}
		waitEndingState(t, mgr, rec.MeetingID, true, 0)
		if tf.leaveCalls.Load() != 0 || hubStarts.Load() != 0 {
			t.Fatal("push end finalized before authority confirmation")
		}
		r.record([]string{"PushEnd"}, endTraceState("ending_confirming", 0, false, "none", 0, 0, 0, "push_end"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
		waitUntil(t, 2*time.Second, func() bool {
			sess := sessionForTest(mgr, rec.MeetingID)
			if sess == nil {
				return false
			}
			confirming, _, _, _ := sess.endingState()
			return !confirming
		})
		r.record([]string{"PollLive"}, endTraceState("active", 0, false, "none", 0, 0, 0, "poll_live"))

		if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
			t.Fatal("second push end rejected")
		}
		waitEndingState(t, mgr, rec.MeetingID, true, 0)
		r.record([]string{"PushEnd"}, endTraceState("ending_confirming", 0, false, "none", 0, 0, 0, "push_end"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		waitEndingState(t, mgr, rec.MeetingID, true, 1)
		if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status == "ended" {
			t.Fatal("finalized after one authoritative signal")
		}
		r.record([]string{"PollEnded"}, endTraceState("ending_confirming", 1, false, "none", 0, 0, 0, "poll_ended"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		waitBotSessionIdle(t, mgr, bot.ID)
		if final.EndReason != "event:vc.bot.meeting_ended_v1" || tf.leaveCalls.Load() != 1 || hubStarts.Load() != 1 {
			t.Fatalf("unexpected authoritative final: %+v leave=%d summary=%d", final, tf.leaveCalls.Load(), hubStarts.Load())
		}
		r.record([]string{"PollEnded"}, endTraceState("ended", 2, false, "authority", 1, 1, 1, "poll_ended"))
		r.write(t)
	})

	t.Run("end_manual_leave_once", func(t *testing.T) {
		tf := newTraceFeishu(t, nil, nil)
		fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Trace manual summary." })
		st := newHardeningStore(t)
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.pollInterval = time.Hour
		mgr.summaryPollEvery = 5 * time.Millisecond
		bot := newHardeningBot("trace-end-manual")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000003", "", "Trace Manual Leave")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("end_manual_leave_once", endTraceState("active", 0, false, "none", 0, 0, 0, "init"))
		mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
			EventID: "trace_human_manual", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "human line", Source: "push",
		})
		r.record([]string{"LiveActivity"}, endTraceState("active", 0, false, "none", 0, 0, 0, "live_activity"))
		if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
			t.Fatal(err)
		}
		waitBotSessionIdle(t, mgr, bot.ID)
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		if final.EndReason != "manual_leave" || tf.leaveCalls.Load() != 1 || hubStarts.Load() != 1 {
			t.Fatalf("unexpected manual final: %+v leave=%d summary=%d", final, tf.leaveCalls.Load(), hubStarts.Load())
		}
		r.record([]string{"ManualLeave"}, endTraceState("ended", 0, false, "manual_leave", 1, 1, 1, "manual_leave"))
		// Duplicate signals after finalization are idempotent no-ops.
		if mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
			t.Fatal("duplicate end accepted after manual finalization")
		}
		if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
		if tf.leaveCalls.Load() != 1 || hubStarts.Load() != 1 {
			t.Fatalf("duplicate finalization fired: leave=%d summary=%d", tf.leaveCalls.Load(), hubStarts.Load())
		}
		r.record(nil, endTraceState("ended", 0, false, "manual_leave", 1, 1, 1, "manual_leave"))
		r.write(t)
	})

	t.Run("lease_generation_handover", func(t *testing.T) {
		tf := newTraceFeishu(t, nil, nil)
		st := newHardeningStore(t)
		ctx1, cancel1 := context.WithCancel(context.Background())
		mgr1 := NewManager(st, nil, nil)
		mgr1.SetShutdownContext(ctx1)
		mgr1.pollInterval = time.Hour
		botA := newHardeningBot("trace-lease-a")
		botB := newHardeningBot("trace-lease-b")
		clientA := traceClient(botA, tf)
		clientB := traceClient(botB, tf)
		t.Cleanup(func() { mgr1.StopBot(botA.ID); mgr1.StopBot(botB.ID) })
		rec, err := mgr1.JoinByNumber(context.Background(), botA, clientA, "310000004", "", "Trace Lease")
		if err != nil {
			t.Fatal(err)
		}
		tokenA, ok := mgr1.LeaseToken(botA.ID, rec.MeetingID)
		if !ok || tokenA.Generation == 0 {
			t.Fatalf("missing lease token: %+v ok=%v", tokenA, ok)
		}
		baseGen := tokenA.Generation
		ord := func(gen uint64) int {
			if gen < baseGen {
				return 0
			}
			return int(gen - baseGen + 1)
		}
		r := newFeishuMeetingTraceRecorder("lease_generation_handover", leaseTraceState(0, 0, 0, "init", 0))
		r.record([]string{"Join"}, leaseTraceState(1, 1, 0, "grant", 0))
		if _, err := mgr1.JoinByNumber(context.Background(), botB, clientB, "310000004", "", "Trace Lease"); err == nil {
			t.Fatal("second bot joined held meeting")
		}
		r.record([]string{"Conflict121007"}, leaseTraceState(1, 1, 0, "conflict", 0))
		if !mgr1.OnMeetingActivityLease(tokenA, feishu.MeetingActivityEvent{
			EventID: "trace_lease_cmd1", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "valid gen1", Source: "push",
		}) {
			t.Fatal("valid generation 1 command rejected")
		}
		r.record([]string{"LeaseCommand"}, leaseTraceState(1, 1, 0, "command", 1))

		cancel1()
		waitUntil(t, 2*time.Second, func() bool {
			mgr1.mu.Lock()
			defer mgr1.mu.Unlock()
			return len(mgr1.activeByBot) == 0
		})
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		mgr2 := NewManager(st, nil, nil)
		mgr2.SetShutdownContext(ctx2)
		mgr2.pollInterval = time.Hour
		t.Cleanup(func() { mgr2.StopBot(botA.ID) })
		if resumed := mgr2.RecoverActiveMeetings(ctx2, []store.BotConfig{botA}, func(store.BotConfig) *feishu.Client { return clientA }); resumed != 1 {
			t.Fatalf("recovery resumed=%d, want 1", resumed)
		}
		tokenNew, ok := mgr2.LeaseToken(botA.ID, rec.MeetingID)
		if !ok || tokenNew.Generation != tokenA.Generation+1 {
			t.Fatalf("handover generation unexpected: old=%d new=%+v ok=%v", tokenA.Generation, tokenNew, ok)
		}
		if ord(tokenNew.Generation) != 2 {
			t.Fatalf("projected generation = %d, want 2", ord(tokenNew.Generation))
		}
		r.record([]string{"Handover"}, leaseTraceState(2, 2, 0, "handover", 1))
		if mgr2.OnMeetingEndedLease(tokenA) {
			t.Fatal("stale generation push accepted")
		}
		if err := mgr2.LeaveLease(context.Background(), tokenA); !errors.Is(err, errStaleMeetingLease) {
			t.Fatalf("stale LeaveLease error = %v", err)
		}
		if mgr2.OnMeetingActivityLease(tokenA, feishu.MeetingActivityEvent{
			EventID: "trace_lease_stale", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "stale", Source: "push",
		}) {
			t.Fatal("stale generation activity accepted")
		}
		r.record([]string{"StaleLeaseCommand"}, leaseTraceState(2, 2, 0, "stale_rejected", 1))
		if !mgr2.OnMeetingActivityLease(tokenNew, feishu.MeetingActivityEvent{
			EventID: "trace_lease_cmd2", MeetingID: rec.MeetingID, SpeakerName: "Bob", SpeakerOpenID: "ou_bob", Text: "valid gen2", Source: "push",
		}) {
			t.Fatal("valid generation 2 command rejected")
		}
		r.record([]string{"LeaseCommand"}, leaseTraceState(2, 2, 0, "command", 2))
		if err := mgr2.LeaveLease(context.Background(), tokenNew); err != nil {
			t.Fatal(err)
		}
		waitBotSessionIdle(t, mgr2, botA.ID)
		r.record([]string{"Release"}, leaseTraceState(2, 0, 0, "release", 2))
		r.write(t)
	})

	t.Run("liveness_empty_room_grace", func(t *testing.T) {
		var firstRosterAt atomic.Int64
		tf := newTraceFeishu(t, nil, func(w http.ResponseWriter) {
			firstRosterAt.CompareAndSwap(0, time.Now().UnixNano())
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": []any{
				map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
			}}}})
		})
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 10 * time.Millisecond
		mgr.emptyRoomGrace = 40 * time.Millisecond
		mgr.emptyRoomProbeEvery = 5 * time.Millisecond
		bot := newHardeningBot("trace-live-empty")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000005", "", "Trace Empty Room")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("liveness_empty_room_grace",
			livenessTraceState("active", false, 0, 0, 0, "unknown", 0, 0, 0, 0, "none", "init"))
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		endedAt := time.Now()
		if final.EndReason != "empty_room_grace" || tf.leaveCalls.Load() != 1 {
			t.Fatalf("unexpected empty-room final: %+v leave=%d", final, tf.leaveCalls.Load())
		}
		if tf.rosterCalls.Load() == 0 {
			t.Fatal("roster was never probed")
		}
		first := time.Unix(0, firstRosterAt.Load())
		if first.IsZero() || endedAt.Sub(first) < mgr.emptyRoomGrace/2 {
			t.Fatalf("empty-room grace converged too fast: first=%v ended=%v", first, endedAt)
		}
		r.record([]string{"RosterOnlyBot"}, livenessTraceState("active", false, 0, 0, 0, "only_bot", 0, 0, 0, 0, "none", "roster_only_bot"))
		r.record([]string{"EmptyTick"}, livenessTraceState("active", false, 0, 0, 1, "only_bot", 0, 0, 0, 0, "none", "empty_tick"))
		r.record([]string{"EmptyTick"}, livenessTraceState("ended", false, 0, 0, 2, "only_bot", 0, 1, 1, 1, "empty_grace", "empty_tick"))
		r.write(t)
	})

	t.Run("liveness_detach_recover", func(t *testing.T) {
		pollQueue := make(chan map[string]any, 8)
		tf := newTraceFeishu(t, func(w http.ResponseWriter, r *http.Request) {
			var resp map[string]any
			select {
			case resp = <-pollQueue:
			case <-time.After(3 * time.Second):
				resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		}, nil)
		st := newHardeningStore(t)
		ctx1, cancel1 := context.WithCancel(context.Background())
		mgr1 := NewManager(st, nil, nil)
		mgr1.SetShutdownContext(ctx1)
		mgr1.pollInterval = time.Hour
		bot := newHardeningBot("trace-live-detach")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr1.StopBot(bot.ID) })
		rec, err := mgr1.JoinByNumber(context.Background(), bot, client, "310000006", "", "Trace Detach Recover")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("liveness_detach_recover",
			livenessTraceState("active", false, 0, 0, 0, "unknown", 0, 0, 0, 0, "none", "init"))
		cancel1()
		waitUntil(t, 2*time.Second, func() bool {
			mgr1.mu.Lock()
			defer mgr1.mu.Unlock()
			return len(mgr1.activeByBot) == 0
		})
		if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" || tf.leaveCalls.Load() != 0 {
			t.Fatalf("detach finalized meeting: %+v leave=%d", cur, tf.leaveCalls.Load())
		}
		r.record([]string{"Detach"}, livenessTraceState("detached", false, 0, 0, 0, "unknown", 0, 0, 0, 0, "none", "detach"))
		r.record([]string{"DetachTick"}, livenessTraceState("detached", false, 0, 0, 0, "unknown", 1, 0, 0, 0, "none", "recover_tick"))
		r.record([]string{"DetachTick"}, livenessTraceState("active", false, 0, 0, 0, "unknown", 2, 0, 0, 0, "none", "recover"))

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		mgr2 := NewManager(st, nil, nil)
		mgr2.SetShutdownContext(ctx2)
		mgr2.pollInterval = 5 * time.Millisecond
		mgr2.pollEndConfirmCount = 2
		mgr2.pollEndConfirmDelay = 4 * time.Millisecond
		t.Cleanup(func() { mgr2.StopBot(bot.ID) })
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
		if resumed := mgr2.RecoverActiveMeetings(ctx2, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("resumed=%d, want 1", resumed)
		}
		waitUntil(t, 2*time.Second, func() bool { return tf.pollCalls.Load() >= 1 })
		// The first recovered poll is strict and live, which clears strictness.
		r.record([]string{"LivenessPollLive"}, livenessTraceState("active", false, 0, 0, 0, "human", 2, 0, 0, 0, "none", "poll_live"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		waitUntil(t, 2*time.Second, func() bool {
			sess := sessionForTest(mgr2, rec.MeetingID)
			if sess == nil {
				return false
			}
			confirming, signals, _, _ := sess.endingState()
			return confirming && signals == 1
		})
		r.record([]string{"LivenessPollEnded"}, livenessTraceState("ending_confirming", true, 1, 1, 0, "human", 2, 0, 0, 0, "none", "poll_ended"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		waitBotSessionIdle(t, mgr2, bot.ID)
		if final.EndReason != "poll:meeting_status_ended" || tf.leaveCalls.Load() != 1 {
			t.Fatalf("unexpected recovery final: %+v leave=%d", final, tf.leaveCalls.Load())
		}
		if tf.pollCalls.Load() > 4 {
			t.Fatalf("recovery convergence took %d polls, want <= 4", tf.pollCalls.Load())
		}
		r.record([]string{"LivenessPollEnded"}, livenessTraceState("ended", true, 2, 2, 0, "human", 2, 1, 1, 1, "authority", "poll_ended"))
		r.write(t)
	})

	t.Run("liveness_replay_stale", func(t *testing.T) {
		var liveMode atomic.Bool
		liveMode.Store(true)
		pollQueue := make(chan map[string]any, 8)
		tf := newTraceFeishu(t, func(w http.ResponseWriter, r *http.Request) {
			if liveMode.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
				return
			}
			var resp map[string]any
			select {
			case resp = <-pollQueue:
			case <-time.After(3 * time.Second):
				resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		}, nil)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 5 * time.Millisecond
		mgr.pollEndConfirmCount = 2
		mgr.pollEndConfirmDelay = 4 * time.Millisecond
		bot := newHardeningBot("trace-live-replay")
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000007", "", "Trace Replay Stale")
		if err != nil {
			t.Fatal(err)
		}
		r := newFeishuMeetingTraceRecorder("liveness_replay_stale",
			livenessTraceState("active", false, 0, 0, 0, "unknown", 0, 0, 0, 0, "none", "init"))
		for i := 0; i < 3; i++ {
			mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
		}
		waitUntil(t, 2*time.Second, func() bool { return tf.pollCalls.Load() >= 3 })
		time.Sleep(20 * time.Millisecond)
		if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" || tf.leaveCalls.Load() != 0 {
			t.Fatalf("replayed push ended meeting: %+v leave=%d", cur, tf.leaveCalls.Load())
		}
		r.record([]string{"LivenessPushEnd"}, livenessTraceState("ending_confirming", true, 0, 0, 0, "unknown", 0, 0, 0, 0, "none", "push_end"))
		r.record([]string{"LivenessPollLive"}, livenessTraceState("active", false, 0, 0, 0, "human", 0, 0, 0, 0, "none", "poll_live"))
		liveMode.Store(false)
		mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		waitUntil(t, 2*time.Second, func() bool {
			sess := sessionForTest(mgr, rec.MeetingID)
			if sess == nil {
				return false
			}
			confirming, signals, _, _ := sess.endingState()
			return confirming && signals == 1
		})
		r.record([]string{"LivenessPollEnded"}, livenessTraceState("ending_confirming", true, 1, 1, 0, "human", 0, 0, 0, 0, "none", "poll_ended"))
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		waitBotSessionIdle(t, mgr, bot.ID)
		if tf.leaveCalls.Load() != 1 || (final.EndReason != "event:vc.bot.meeting_ended_v1" && !strings.HasPrefix(final.EndReason, "poll:")) {
			t.Fatalf("unexpected replay final: %+v leave=%d", final, tf.leaveCalls.Load())
		}
		r.record([]string{"LivenessPollEnded"}, livenessTraceState("ended", true, 2, 2, 0, "human", 0, 1, 1, 1, "authority", "poll_ended"))
		r.write(t)
	})

	t.Run("echo_suppressed", func(t *testing.T) {
		var (
			mu          sync.Mutex
			meetingMsgs []string
			nowMu       sync.Mutex
			curTime     = time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
		)
		fakeHub, hubStarts, hubSends := newCountingHub(t, func(n int) string {
			return fmt.Sprintf("Trace answer %d with sufficient detail.", n)
		})
		tf := &traceFeishu{}
		tf.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_echo_trace", "expire": 7200})
			case "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_trace_echo"}})
			case "/open-apis/vc/v1/bots/message":
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				meetingMsgs = append(meetingMsgs, body["content"])
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
			case "/open-apis/vc/v1/bots/leave":
				tf.leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(tf.server.Close)
		st := newHardeningStore(t)
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.now = func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return curTime
		}
		mgr.pollInterval = time.Hour
		mgr.qaPollInterval = 5 * time.Millisecond
		bot := store.BotConfig{
			ID: "trace-echo-bot", Name: "TraceEcho", Enabled: true, AppID: "cli_trace_echo", AppSecret: "sec_trace_echo",
			Meeting: store.MeetingConfig{Greeting: "小助已入会。", QAEnabled: true, WakeKeywords: []string{"小助"}, QACooldownSec: 1},
		}
		client := traceClient(bot, tf)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000008", "", "Trace Echo")
		if err != nil {
			t.Fatal(err)
		}
		mgr.SetBotIdentity(bot.ID, "ou_bot_self", "TraceEcho")
		r := newFeishuMeetingTraceRecorder("echo_suppressed", echoTraceState(0, 0, false, "init"))
		// Greeting echo must not trigger a reply.
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "TraceEcho", feishu.MeetingActivityEvent{
			EventID: "trace_echo_greet", MeetingID: rec.MeetingID, SpeakerName: "TraceEcho", IsBot: true, IsChat: true,
			Text: "小助已入会。", Source: "push",
		})
		if hubStarts.Load() != 0 || hubSends.Load() != 0 {
			t.Fatal("greeting echo triggered QA")
		}
		r.record([]string{"EchoMessage"}, echoTraceState(0, 0, false, "echo_message"))

		nowMu.Lock()
		curTime = curTime.Add(20 * time.Second)
		nowMu.Unlock()
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "TraceEcho", feishu.MeetingActivityEvent{
			EventID: "trace_human_q1", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			IsChat: true, Text: "小助，请回答第一题", Source: "push",
		})
		mgr.waitActiveQA(rec.MeetingID)
		mu.Lock()
		msgCount := len(meetingMsgs)
		mu.Unlock()
		if hubStarts.Load() != 1 || msgCount != 2 {
			t.Fatalf("first human ask: starts=%d msgs=%d", hubStarts.Load(), msgCount)
		}
		r.record([]string{"HumanAsk"}, echoTraceState(1, 1, false, "human_ask"))
		// Bot reply/card receipt echoes must not change outbound or trigger counts.
		for i, ev := range []feishu.MeetingActivityEvent{
			{EventID: "trace_echo_card1", MeetingID: rec.MeetingID, SpeakerName: "TraceEcho", SenderType: "app", IsBot: true, IsChat: true, Text: "{\"header\":{\"title\":{\"content\":\"card\"}}}"},
			{EventID: "trace_echo_msg1", MeetingID: rec.MeetingID, SpeakerName: "TraceEcho", IsBot: true, IsChat: true, Text: "小助 echo"},
		} {
			ev.Source = "push"
			mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "TraceEcho", ev)
			_ = i
		}
		mu.Lock()
		if len(meetingMsgs) != msgCount {
			mu.Unlock()
			t.Fatalf("echo produced outbound message")
		}
		mu.Unlock()
		if hubStarts.Load() != 1 || hubSends.Load() != 0 {
			t.Fatalf("echo changed hub counts: starts=%d sends=%d", hubStarts.Load(), hubSends.Load())
		}
		r.record([]string{"EchoCard"}, echoTraceState(1, 1, false, "echo_card"))

		nowMu.Lock()
		curTime = curTime.Add(20 * time.Second)
		nowMu.Unlock()
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "TraceEcho", feishu.MeetingActivityEvent{
			EventID: "trace_human_q2", MeetingID: rec.MeetingID, SpeakerName: "Bob", SpeakerOpenID: "ou_bob",
			IsChat: true, Text: "小助，请回答第二题", Source: "push",
		})
		mgr.waitActiveQA(rec.MeetingID)
		mu.Lock()
		msgCount = len(meetingMsgs)
		mu.Unlock()
		if hubStarts.Load() != 1 || hubSends.Load() != 1 || msgCount != 3 {
			t.Fatalf("second human ask: starts=%d sends=%d msgs=%d", hubStarts.Load(), hubSends.Load(), msgCount)
		}
		r.record([]string{"HumanAsk"}, echoTraceState(2, 2, false, "human_ask"))
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "TraceEcho", feishu.MeetingActivityEvent{
			EventID: "trace_echo_after2", MeetingID: rec.MeetingID, SpeakerName: "TraceEcho", IsBot: true, IsChat: true,
			Text: "Trace answer 2 with sufficient detail.", Source: "push",
		})
		mu.Lock()
		if len(meetingMsgs) != msgCount {
			mu.Unlock()
			t.Fatal("second echo produced outbound message")
		}
		mu.Unlock()
		r.record([]string{"EchoMessage"}, echoTraceState(2, 2, false, "echo_message"))
		r.write(t)
	})

	t.Run("bus_multi_role_fanout", func(t *testing.T) {
		tf := newBusTestFeishu(t, false, 0)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = time.Hour
		mgr.egressGlobalInterval = 0
		bot := newHardeningBot("trace-bus-fanout")
		client := tf.client(bot)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "310000009", "", "Trace Bus Fanout")
		if err != nil {
			t.Fatal(err)
		}
		token, ok := mgr.LeaseToken(bot.ID, rec.MeetingID)
		if !ok {
			t.Fatal("missing bus lease token")
		}
		r := newFeishuMeetingTraceRecorder("bus_multi_role_fanout", busTraceState(nil))

		slowStart := make(chan struct{}, 1)
		slowRelease := make(chan struct{})
		slowDone := make(chan struct{})
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "slow-role"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			select {
			case slowStart <- struct{}{}:
			default:
			}
			<-slowRelease
			close(slowDone)
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		var fastHandled atomic.Int32
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "fast-role", DisplayName: "Fast"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			fastHandled.Add(1)
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "trace_bus_inbound", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "human caption line", Source: "push",
		})
		select {
		case <-slowStart:
		case <-time.After(2 * time.Second):
			t.Fatal("slow role did not block on inbound event")
		}
		waitUntil(t, 2*time.Second, func() bool { return fastHandled.Load() == 1 })
		r.record([]string{"BusInbound"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"lastBusEvent": "inbound",
		}))
		r.record([]string{"BusRoleBlock"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "lastBusEvent": "role_a_blocked",
		}))
		r.record([]string{"BusRoleBHandle"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "roleBHandled": 1, "lastBusEvent": "role_b_handled",
		}))

		job, err := mgr.SubmitEgress(EgressRequest{
			Token: token, RoleID: "fast-role", Kind: EgressKindMessage, Text: "verdict",
			IdempotencyKey: "trace-bus-fanout-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		r.record([]string{"BusSubmitEgress"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "roleBHandled": 1, "lastBusEvent": "role_b_handled",
			"egressPendingB": 1, "lastEgressEvent": "queued",
		}))
		waitEgressState(t, mgr, job.JobID, "sent")
		r.record([]string{"BusArbiterSend"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "roleBHandled": 1, "lastBusEvent": "role_b_handled",
			"egressPendingA": 0, "egressPendingB": 0, "egressInFlight": 1,
			"egressSent": 1, "lastEgressEvent": "sent",
		}))
		r.record([]string{"BusSendComplete"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "roleBHandled": 1, "lastBusEvent": "role_b_handled",
			"egressSent": 1, "lastEgressEvent": "complete",
		}))
		// Physical bot echo receipt of the role-signed outbound must not trigger
		// any logical role (cross-role NoEchoLoop).
		mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "trace_bus_echo", MeetingID: rec.MeetingID, SpeakerName: "Unknown",
			IsChat: true, Text: "[Fast] verdict", Source: "push",
		})
		time.Sleep(30 * time.Millisecond)
		if fastHandled.Load() != 1 {
			t.Fatalf("role egress echo re-triggered fast role: handled=%d", fastHandled.Load())
		}
		stats, err := mgr.MeetingBusStats(token)
		if err != nil {
			t.Fatal(err)
		}
		for _, rs := range stats.Roles {
			if rs.Delivered != 1 {
				t.Fatalf("echo increased role delivery: %+v", rs)
			}
		}
		r.record([]string{"BusEchoReceipt"}, busTraceState(map[string]any{
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleABlocked": true, "roleBHandled": 1, "lastBusEvent": "role_b_handled",
			"egressSent": 1, "lastEgressEvent": "echo_receipt",
		}))
		close(slowRelease)
		select {
		case <-slowDone:
		case <-time.After(2 * time.Second):
			t.Fatal("slow role did not resume")
		}
		if got := tf.contents(); len(got) != 1 || got[0] != "[Fast] verdict" {
			t.Fatalf("unexpected bus egress messages: %v", got)
		}
		r.write(t)
	})

	t.Run("bus_egress_fence_terminal", func(t *testing.T) {
		tf := newBusTestFeishu(t, true, 0)
		tf.blockSecond = true
		fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Trace bus single summary." })
		st := newHardeningStore(t)
		ctx1, cancel1 := context.WithCancel(context.Background())
		mgr1 := NewManager(st, nil, nil)
		mgr1.SetShutdownContext(ctx1)
		mgr1.pollInterval = time.Hour
		bot := newHardeningBot("trace-bus-fence")
		client := tf.client(bot)
		t.Cleanup(func() { mgr1.StopBot(bot.ID) })
		rec, err := mgr1.JoinByNumber(context.Background(), bot, client, "310000010", "", "Trace Bus Fence")
		if err != nil {
			t.Fatal(err)
		}
		token1, ok := mgr1.LeaseToken(bot.ID, rec.MeetingID)
		if !ok {
			t.Fatal("missing initial bus lease token")
		}
		r := newFeishuMeetingTraceRecorder("bus_egress_fence_terminal", busTraceState(nil))
		cancel1()
		waitUntil(t, 2*time.Second, func() bool {
			mgr1.mu.Lock()
			defer mgr1.mu.Unlock()
			return len(mgr1.activeByBot) == 0
		})
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		mgr2 := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr2.SetShutdownContext(ctx2)
		mgr2.pollInterval = time.Hour
		mgr2.summaryPollEvery = 5 * time.Millisecond
		mgr2.egressGlobalInterval = 0
		t.Cleanup(func() { mgr2.StopBot(bot.ID) })
		if resumed := mgr2.RecoverActiveMeetings(ctx2, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("recovery resumed=%d, want 1", resumed)
		}
		token2, ok := mgr2.LeaseToken(bot.ID, rec.MeetingID)
		if !ok || token2.Generation <= token1.Generation {
			t.Fatalf("handover token unexpected: old=%+v new=%+v ok=%v", token1, token2, ok)
		}
		r.record([]string{"BusHandover"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "handover",
		}))
		if err := mgr2.RegisterRoleAgent(token2, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		mgr2.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "trace_bus_human", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "important decision", Source: "push",
		})
		if _, err := mgr2.SubmitEgress(EgressRequest{
			Token: token1, RoleID: "minutes", Text: "stale generation", IdempotencyKey: "trace-stale",
		}); !errors.Is(err, ErrStaleEgressLease) {
			t.Fatalf("stale generation egress err=%v, want ErrStaleEgressLease", err)
		}
		r.record([]string{"BusStaleEgress"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "handover",
			"egressStaleRejected": 1, "lastEgressEvent": "stale_rejected",
		}))
		mgr2.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "trace_bus_inbound", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
			Text: "human caption line", Source: "push",
		})
		waitUntil(t, 2*time.Second, func() bool {
			stats, err := mgr2.MeetingBusStats(token2)
			if err != nil {
				return false
			}
			for _, rs := range stats.Roles {
				if rs.RoleID == "minutes" && rs.Handled >= 1 {
					return true
				}
			}
			return false
		})
		r.record([]string{"BusInbound"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "inbound",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"egressStaleRejected": 1, "lastEgressEvent": "stale_rejected",
		}))
		r.record([]string{"BusRoleBHandle"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1,
			"roleBHandled":        1,
			"egressStaleRejected": 1, "lastEgressEvent": "stale_rejected",
		}))
		first, err := mgr2.SubmitEgress(EgressRequest{
			Token: token2, RoleID: "minutes", Text: "first", IdempotencyKey: "trace-first",
		})
		if err != nil {
			t.Fatal(err)
		}
		tf.waitEntered(t)
		r.record([]string{"BusSubmitEgress"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressPendingA": 1,
			"lastEgressEvent": "queued",
		}))
		second, err := mgr2.SubmitEgress(EgressRequest{
			Token: token2, RoleID: "minutes", Text: "pending", IdempotencyKey: "trace-pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		r.record([]string{"BusSubmitEgress"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressPendingA": 1, "egressPendingB": 1,
			"lastEgressEvent": "queued",
		}))
		r.record([]string{"BusArbiterSend"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressPendingB": 1, "egressInFlight": 1,
			"egressSent": 1, "lastEgressEvent": "sent",
		}))
		tf.releaseFirst()
		waitEgressState(t, mgr2, first.JobID, "sent")
		r.record([]string{"BusSendComplete"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressPendingB": 1, "egressSent": 1,
			"lastEgressEvent": "complete",
		}))
		// Wait until the second (pending) role message is in flight so terminal
		// finalization cancels it before it can be recorded as sent.
		tf.waitEntered(t)
		if err := mgr2.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
			t.Fatal(err)
		}
		waitBotSessionIdle(t, mgr2, bot.ID)
		waitEgressState(t, mgr2, second.JobID, "canceled")
		r.record([]string{"BusTerminalFinalize"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "busTerminal": true, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressCanceled": 1,
			"egressSummarySent": 1, "egressSent": 1, "egressTerminalSent": 1,
			"lastEgressEvent": "terminal_finalize",
		}))
		r.record([]string{"BusFinalizeAgain"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "busTerminal": true, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressCanceled": 1,
			"egressSummarySent": 1, "egressSent": 1, "egressTerminalSent": 1,
			"lastEgressEvent": "finalize_again",
		}))
		if _, err := mgr2.SubmitEgress(EgressRequest{
			Token: token2, RoleID: "minutes", Text: "after terminal", IdempotencyKey: "trace-late",
		}); !errors.Is(err, ErrTerminalEgress) {
			t.Fatalf("post-terminal egress err=%v, want ErrTerminalEgress", err)
		}
		r.record([]string{"BusPostTerminalSubmit"}, busTraceState(map[string]any{
			"busLeaseGen": 2, "busTerminal": true, "lastBusEvent": "role_b_handled",
			"busInboundCount": 1, "roleADelivered": 1, "roleBDelivered": 1, "roleBHandled": 1,
			"egressStaleRejected": 1, "egressCanceled": 1,
			"egressSummarySent": 1, "egressSent": 1, "egressTerminalSent": 1,
			"lastEgressEvent": "terminal_rejected",
		}))
		if hubStarts.Load() != 1 {
			t.Fatalf("single authoritative summary count=%d, want 1", hubStarts.Load())
		}
		if got := tf.contents(); len(got) != 1 || got[0] != "[Minutes] first" {
			t.Fatalf("unexpected egress messages: %v", got)
		}
		final, _ := st.FindMeeting(bot.ID, rec.ID)
		if final.Status != "ended" || final.Summary != "Trace bus single summary." {
			t.Fatalf("unexpected final: %+v", final)
		}
		r.write(t)
	})
}
