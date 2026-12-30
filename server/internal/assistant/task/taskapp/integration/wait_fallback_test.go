package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type refusedWaitHub struct {
	*waitUntilIntegrationHub
	inFlight chan string
	confirm  chan struct{}
	waking   chan struct{}
	release  chan struct{}
	notices  []string
	landed   []proto.Item
	fail     bool
}

func (h *refusedWaitHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceSessionItems:
		raw, _ := json.Marshal(p.Params)
		var page struct {
			Session string `json:"session_id"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Session != "lead0001" {
			return json.RawMessage(`{"items":[]}`), nil
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return json.Marshal(map[string]any{"items": h.landed})
	case assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		raw, _ := json.Marshal(p.Params)
		var m struct {
			Session string `json:"session_id"`
			Text    string `json:"text"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Session == "wrk00001" {
			close(h.waking)
			<-h.release
			return nil, &rpc.Error{Code: "not_running", Message: "the agent already exited", Data: json.RawMessage(`{"reason":"agent_exited"}`)}
		}
		if h.inFlight != nil && !h.fail {
			select {
			case h.inFlight <- m.Text:
				<-h.confirm
			default:
			}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.notices = append(h.notices, m.Text)
		if h.fail {
			h.fail = false
			return nil, errors.New("temporary delivery failure")
		}
		if h.inFlight != nil && len(h.landed) == 0 {
			h.landed = append(h.landed, proto.Item{ID: "reminder", Role: "user", Kind: proto.KindText, Text: m.Text, TS: time.Now().UTC()})
		}
		return json.RawMessage(`{"ok":true,"queued":true,"queued_durable":true}`), nil
	}
	return h.waitUntilIntegrationHub.DeviceCall(ctx, p)
}

type refusedWaitDevices struct {
	*waitUntilDevices
	h *refusedWaitHub
}

func (d *refusedWaitDevices) CallNode(ctx context.Context, machine, method string, args json.RawMessage) (json.RawMessage, error) {
	return d.h.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: args})
}

func auditRefusedWake(t *testing.T, outcome, order string) {
	t.Helper()
	t.Cleanup(assistant.SetSuperviseTimings(time.Second, time.Second, time.Second))
	s, hub, st, id := setupWaitUntilEnv(t)
	args := json.RawMessage(`{"reason":"Wait for build","until":"1h","target":"Build","watch":{"machine":"box","command":"custom-cli build status 202","trigger":"changed","interval_s":60,"timeout_s":10}}`)
	if res := callAgentTool(t, s, "box", "wrk00001", "wait_until", args); res.IsError {
		t.Fatal(res)
	}
	s.Close()
	time.Sleep(time.Second) // sleep-ok: separate the two review timestamps in virtual time
	row, _ := readStoredSupervision(t, st, id)
	var reviews []assistant.TaskReview
	if err := json.Unmarshal(row.Reviews, &reviews); err != nil {
		t.Fatal(err)
	}
	old := &reviews[len(reviews)-1]
	old.Until = time.Now().Add(-time.Minute)
	old.AgentWait.Outcome = outcome
	resend := strings.HasPrefix(order, "flight-resend")
	if resend {
		old.Until = time.Now().Add(-2 * time.Hour)
		old.DueAt = old.Until
	}
	late := strings.HasPrefix(order, "late-")
	if late {
		old.Until, old.AgentWait.Outcome = time.Now().Add(10*time.Second), ""
	}
	row.Reviews, _ = json.Marshal(reviews)
	if err := st.PutTodoSupervision(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	h := &refusedWaitHub{waitUntilIntegrationHub: hub, waking: make(chan struct{}), release: make(chan struct{}), fail: order == "retry" || order == "queued"}
	flight := strings.TrimPrefix(order, "flight-")
	var queued bool
	if flight != order {
		h.inFlight, h.confirm = make(chan string, 1), make(chan struct{})
		queued = flight != "direct" && flight != "direct-restart" && flight != "retry" && flight != "parked"
		h.fail = queued
	}
	start := func() func() {
		s = newService(assistant.Options{Hub: h, Devices: &refusedWaitDevices{newWaitUntilDevices(hub), h}, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		return func() { cancel(); <-done; s.Close() }
	}
	stop := start()
	defer func() { stop() }()
	synctest.Wait()
	if late {
		advanceWaitClock(61 * time.Second)
	}
	select {
	case <-h.waking:
	default:
		t.Fatal("no worker wake")
	}
	repark := func() {
		_, err := runToolJSON(t, s, "lead0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "parked", "waiting_on": "external_event", "until": "2h", "reason": "Wait for next build",
			"evidence": map[string]any{"kind": "watch", "target": "Next build", "next_actor": "external", "wake": "Build completes",
				"watch": map[string]any{"machine": "box", "command": "custom-cli build status 203", "trigger": "changed", "interval_s": 60, "timeout_s": 10}},
		})
		if err != nil {
			t.Error(err)
		}
	}
	if order == "during" {
		repark()
	}
	if order == "queued" {
		advanceWaitClock(3 * time.Second)
		p := firstWaitReview(t, st, id)
		t.Logf("queued attempts=%d told=%t delivered=%t", len(h.notices), !p.DueAt.IsZero(), !p.DueDeliveredAt.IsZero())
		if len(h.notices) != 1 || p.DueAt.IsZero() || !p.DueDeliveredAt.IsZero() {
			t.Error("expected queued ordinary reminder")
		}
	}
	withReason := flight == "legacy" || flight == "resend-reason"
	if h.inFlight != nil {
		advanceWaitClock(3 * time.Second)
		if queued && len(h.notices) != 1 {
			t.Error("missing failed first attempt")
		}
		if withReason {
			close(h.release)
			synctest.Wait()
		}
		if queued {
			advanceWaitClock(35 * time.Second)
		}
		p := firstWaitReview(t, st, id)
		t.Logf("during send told=%t delivered=%t", !p.DueAt.IsZero(), !p.DueDeliveredAt.IsZero())
		var text string
		select {
		case text = <-h.inFlight:
		default:
		}
		if withReason {
			if !strings.Contains(text, "parked_due") || !strings.Contains(text, "already exited") || !p.DueDeliveredAt.IsZero() || p.DueAt.IsZero() {
				t.Error("expected a retry carrying the refusal in flight")
			}
		} else if !strings.Contains(text, "parked_due") || strings.Contains(text, "already exited") || !p.DueDeliveredAt.IsZero() || queued != !p.DueAt.IsZero() {
			t.Error("expected generic reminder in flight")
		}
	}
	var dueAt time.Time
	if late {
		p := firstWaitReview(t, st, id)
		dueAt = p.DueAt
		t.Logf("before refusal outcome=%s notices=%d told=%t delivered=%t", p.AgentWait.Outcome, len(h.notices), !dueAt.IsZero(), !p.DueDeliveredAt.IsZero())
		if p.AgentWait.Outcome != "timeout" || len(h.notices) != 1 || dueAt.IsZero() || p.DueDeliveredAt.IsZero() {
			t.Error("expected an ordinary delivery before refusal")
		}
	}
	if order == "late-retry" {
		h.fail = true
	}
	if !withReason {
		close(h.release)
	}
	synctest.Wait()
	row, _ = readStoredSupervision(t, st, id)
	if err := json.Unmarshal(row.Reviews, &reviews); err != nil {
		t.Fatal(err)
	}
	if reviews[0].AgentWait == nil || !reviews[0].AgentWait.Fallback || !strings.Contains(reviews[0].AgentWait.LastError, "already exited") {
		t.Fatal("no fallback")
	}
	if h.inFlight != nil {
		want := 1
		var snapshot *waitUntilIntegrationStore
		switch flight {
		case "parked":
			repark()
			want = 0
		case "retry":
			h.fail = true
		case "direct-restart", "restart", "accepted", "cancelled", "rework",
			"legacy", "fingerprint", "resend-reason", "resend-generic", "resend-complete":
			// Save the durable state while the relay is in flight. The replacement
			// manager cannot see any subsequent writes from the original process.
			snapshot = newWaitUntilIntegrationStore()
			for key, raw := range st.RawPrefix("") {
				snapshot.SetRaw(key, raw)
			}
			snapshot.todos, snapshot.agents = maps.Clone(st.todos), slices.Clone(st.agents)
			switch {
			case resend:
				if reviews[0].DueResends != 1 {
					t.Error("expected the first hourly resend")
				}
				reviews[0].DueDeliveredAt = reviews[0].Until
				reviews[0].AgentWait.RefusalPending = flight != "resend-complete"
				row.Reviews, _ = json.Marshal(reviews)
				if flight == "resend-complete" {
					want = 0
				}
			case flight == "legacy" || flight == "fingerprint":
				checkWaitSignal(t, snapshot, reviews[0].Reason, flight == "legacy")
			case !strings.HasSuffix(flight, "restart"):
				row.State = flight
				reviews = append(reviews, assistant.TaskReview{Verdict: flight, At: time.Now()})
				row.Reviews, _ = json.Marshal(reviews)
				want = 0
			}
			snapshot.sups[id] = row
		}
		close(h.confirm)
		synctest.Wait()
		if snapshot != nil {
			stop()
			st = snapshot
			stop = start()
			synctest.Wait()
		}
		advanceWaitClock(45 * time.Second)
		checkWaitNotices(t, h, want)
		if want == 1 {
			stop()
			stop = start()
			synctest.Wait()
			advanceWaitClock(35 * time.Second)
			checkWaitNotices(t, h, 1)
		}
		return
	}
	if outcome == "hit" && order != "during" && row.State != "pending_review" {
		t.Fatalf("current hit did not request review: %s", row.State)
	}
	if order == "queued" {
		advanceWaitClock(45 * time.Second)
		checkWaitNotices(t, h, 1)
		if len(h.notices) != 2 || firstWaitReview(t, st, id).DueResends != 0 {
			t.Fatal("queued reminder triggered an extra send")
		}
		return
	}
	if late {
		switch order {
		case "late-repark":
			advanceWaitClock(3 * time.Second)
			checkWaitNotices(t, h, 1)
			advanceWaitClock(35 * time.Second)
			repark()
			advanceWaitClock(61 * time.Minute)
			checkWaitNotices(t, h, 1)
		case "late-retry":
			advanceWaitClock(3 * time.Second)
			checkWaitNotices(t, h, 1)
			if h.fail {
				t.Fatal("expected a failed supplement attempt")
			}
			advanceWaitClock(47 * time.Second)
			checkWaitNotices(t, h, 2)
			stop()
			stop = start()
			synctest.Wait()
			advanceWaitClock(35 * time.Second)
			checkWaitNotices(t, h, 2)
		case "late-restart":
			for _, d := range []time.Duration{5 * time.Second, 35 * time.Second} {
				stop()
				stop = start()
				synctest.Wait()
				advanceWaitClock(d)
				checkWaitNotices(t, h, 1)
			}
		case "late-schedule":
			advanceWaitClock(38 * time.Second)
			checkWaitNotices(t, h, 1)
			for i := 0; i <= 3; i++ {
				advanceWaitClock(time.Until(dueAt.Add(time.Hour - time.Second)))
				p := firstWaitReview(t, st, id)
				if p.DueResends != i || !p.DueAt.Equal(dueAt) {
					t.Fatalf("changed schedule: count=%d at=%v", p.DueResends, p.DueAt)
				}
				advanceWaitClock(time.Minute)
				p = firstWaitReview(t, st, id)
				t.Logf("window=%d resends=%d", i+1, p.DueResends)
				if p.DueResends != min(i+1, 3) {
					t.Fatal("wrong hourly resend count")
				}
				dueAt = p.DueAt
				checkWaitNotices(t, h, 1+p.DueResends)
			}
		default:
			state := strings.TrimPrefix(order, "late-")
			if state == "parked" {
				repark()
			} else {
				stop()
				row.State = state
				reviews = append(reviews, assistant.TaskReview{Verdict: state, At: time.Now()})
				row.Reviews, _ = json.Marshal(reviews)
				if err := st.PutTodoSupervision(t.Context(), row); err != nil {
					t.Fatal(err)
				}
				stop = start()
				synctest.Wait()
			}
			advanceWaitClock(38 * time.Second)
			checkWaitNotices(t, h, 0)
		}
		return
	}
	switch order {
	case "after":
		repark()
	case "restart", "accepted", "cancelled":
		stop()
		if order != "restart" {
			row.State = order
			reviews = append(reviews, assistant.TaskReview{Verdict: order, At: time.Now()})
			row.Reviews, _ = json.Marshal(reviews)
			if err := st.PutTodoSupervision(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		stop = start()
		synctest.Wait()
	}
	time.Sleep(3 * time.Second) // sleep-ok: virtual digest timer
	synctest.Wait()
	switch order {
	case "during", "after":
		row, _ = readStoredSupervision(t, st, id)
		if err := json.Unmarshal(row.Reviews, &reviews); err != nil {
			t.Fatal(err)
		}
		if row.State != "parked" || len(reviews) != 2 {
			t.Fatalf("older refusal ended newer park: state=%s", row.State)
		}
		p := reviews[1]
		if p.Until.Sub(p.At) != 2*time.Hour || p.WatchStopped || p.Evidence == nil || p.Evidence.Watch == nil || p.Evidence.Watch.Command != "custom-cli build status 203" || !p.DueAt.IsZero() {
			t.Fatalf("replacement changed: %+v", p)
		}
		fallthrough
	case "accepted", "cancelled":
		for _, msg := range h.notices {
			if strings.Contains(msg, "already exited") || strings.Contains(msg, "parked_due") {
				t.Fatalf("stale reminder: %s", msg)
			}
		}
		return
	case "retry":
		time.Sleep(45 * time.Second) // sleep-ok: virtual relay retry
		synctest.Wait()
		if len(h.notices) != 2 || !strings.Contains(h.notices[0], "already exited") || !strings.Contains(h.notices[1], "already exited") {
			t.Fatalf("expected failed send and one retry: %q", h.notices)
		}
		return
	}
	if len(h.notices) != 1 || !strings.Contains(h.notices[0], "already exited") {
		t.Fatalf("missing specific fallback in digest: %q", h.notices)
	}
	if order == "restart" {
		stop()
		stop = start()
		synctest.Wait()
		time.Sleep(35 * time.Second) // sleep-ok: virtual supervision sweep
		synctest.Wait()
		if len(h.notices) != 1 {
			t.Fatalf("sent again after restart: %q", h.notices)
		}
	}
}

func TestAuditStaleWaitFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "during") })
}

func TestAuditTimeoutFallbackDigest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "current") })
}

func TestWaitFallbackOrdering(t *testing.T) {
	for _, tc := range []struct{ outcome, order string }{{"hit", "current"}, {"hit", "during"}, {"hit", "after"}, {"timeout", "after"}} {
		t.Run(tc.outcome+"/"+tc.order, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, tc.outcome, tc.order) })
		})
	}
}

func TestWaitFallbackRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "retry") })
}

func TestWaitFallbackRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "restart") })
}

func TestWaitFallbackSuperseded(t *testing.T) {
	for _, state := range []string{"accepted", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", state) })
		})
	}
}

func advanceWaitClock(d time.Duration) {
	time.Sleep(d) // sleep-ok: virtual supervision and relay timers
	synctest.Wait()
}

func firstWaitReview(t *testing.T, st *waitUntilIntegrationStore, id string) assistant.TaskReview {
	t.Helper()
	row, _ := readStoredSupervision(t, st, id)
	var reviews []assistant.TaskReview
	if err := json.Unmarshal(row.Reviews, &reviews); err != nil {
		t.Fatal(err)
	}
	return reviews[0]
}

func checkWaitNotices(t *testing.T, h *refusedWaitHub, want int) {
	t.Helper()
	due, specific := 0, 0
	for _, msg := range h.notices {
		if strings.Contains(msg, "parked_due") {
			due++
		}
		if strings.Contains(msg, "already exited") {
			specific++
		}
	}
	t.Logf("due=%d specific=%d", due, specific)
	if specific != want {
		t.Fatalf("got %d notices with refusal, want %d", specific, want)
	}
}

// Run the normal timeout sweep and block the worker RPC until the ordinary reminder has arrived.
// Keep the manager's minute-based price refresh offline in these longer virtual-clock tests.
func TestP13Repark(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "late-repark") })
}

func TestWaitFallbackQueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "queued") })
}

func TestWaitSupplementRetry(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "late-retry") })
}

func TestWaitSupplementRestart(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "late-restart") })
}

func TestWaitSupplementSuperseded(t *testing.T) {
	roundTimings(t)
	for _, state := range []string{"parked", "accepted", "cancelled", "rework"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "late-"+state) })
		})
	}
}

func TestWaitSupplementSchedule(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "late-schedule") })
}

func TestWaitRefusalInFlight(t *testing.T) {
	roundTimings(t)
	for _, stage := range []string{"direct", "queued", "retry", "direct-restart", "restart", "parked", "accepted", "cancelled", "rework"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "flight-"+stage) })
		})
	}
}

func checkWaitSignal(t *testing.T, st *waitUntilIntegrationStore, reason string, legacy bool) {
	t.Helper()
	raw, _ := st.Raw("assistant.relay")
	var relay struct {
		Queue map[string][]struct{ Signals string }
	}
	if json.Unmarshal(raw, &relay) != nil || len(relay.Queue["lead0001"]) != 1 {
		t.Error("missing queued reminder")
		return
	}
	encoded := relay.Queue["lead0001"][0].Signals
	var signals []map[string]any
	if json.Unmarshal([]byte(encoded), &signals) != nil || len(signals) != 1 || signals[0]["Kind"] != "parked_due" {
		t.Error("missing parked signal")
		return
	}
	g := signals[0]
	if legacy {
		// Older managers stored the park reason even when the body already showed the refusal.
		delete(g, "rendered_detail")
		g["Detail"] = reason
		before, _ := json.Marshal(encoded)
		after, _ := json.Marshal(supervisequeue.EncodeSignals(signals))
		if !bytes.Contains(raw, before) || bytes.Contains(after, []byte("rendered_detail")) {
			t.Error("failed to reconstruct the legacy signal")
		}
		st.SetRaw("assistant.relay", bytes.Replace(raw, before, after, 1))
		return
	}
	if g["rendered_detail"] != "" {
		t.Error("generic reminder must record an explicit empty detail")
	}
	fingerprint := func(detail string) string {
		_, hash := supervisequeue.AgentFingerprint(prompts.SuperviseEntry{}, g["Todo"].(string), "", "", "parked_due", "", "", "", detail, g["Key"].(string), "", true, false)
		return hash
	}
	if detail, _ := g["Detail"].(string); fingerprint(detail) != fingerprint(reason) || fingerprint(detail) == fingerprint(reason+" changed") {
		t.Errorf("saved detail %q changed the no-answer fingerprint for %q", detail, reason)
	}
}

func TestWaitReceiptFingerprint(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "flight-fingerprint") })
}

func TestWaitLegacyReceipt(t *testing.T) {
	roundTimings(t)
	synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "flight-legacy") })
}

func TestWaitResendReceipt(t *testing.T) {
	roundTimings(t)
	for _, stage := range []string{"reason", "generic", "complete"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { auditRefusedWake(t, "timeout", "flight-resend-"+stage) })
		})
	}
}
