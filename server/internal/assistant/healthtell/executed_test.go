package healthtell

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
)

func waitLog(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case line := <-ch:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the asynchronous log")
		return ""
	}
}

type executedCall struct {
	path string
	body map[string]any
}

type executedTransport struct {
	mu     sync.Mutex
	calls  []executedCall
	status int
	body   string
	err    error
	wg     sync.WaitGroup
}

var _ healthhost.CompatTransport = (*executedTransport)(nil)

// expect waits for n receipt calls; tests block on wait instead of sleeping.
func (t *executedTransport) expect(n int) { t.wg.Add(n) }
func (t *executedTransport) wait()        { t.wg.Wait() }

func (t *executedTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, _ http.Header) error {
	if r.Method == http.MethodGet && path == "/__health_compat/v1/preferences/conversation" {
		return json.NewEncoder(w).Encode(assistantwire.HealthConversationPreferences{})
	}
	defer t.wg.Done()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	t.mu.Lock()
	t.calls = append(t.calls, executedCall{path: path, body: body})
	status := t.status
	resp := t.body
	err := t.err
	t.mu.Unlock()
	if err != nil {
		return err
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if resp != "" {
		_, _ = w.Write([]byte(resp))
	} else {
		_, _ = w.Write([]byte(`{"ok":true,"state":"executed"}`))
	}
	return nil
}

func (t *executedTransport) snapshot() []executedCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]executedCall(nil), t.calls...)
}

// executedClaimHost is the claimed Health surface with an optional claim gate.
type executedClaimHost struct {
	*reportClaimHost
	claimed bool
}

func (h *executedClaimHost) Claimed(context.Context) bool { return h.claimed }

func executedFixture(t *testing.T, claimed bool) (*Component, *fakeHost, *executedTransport) {
	t.Helper()
	c, h, _ := newFake(t)
	tr := &executedTransport{}
	ch := &executedClaimHost{
		reportClaimHost: &reportClaimHost{fakeHost: h, transport: tr},
		claimed:         claimed,
	}
	c.SetClaimHost(ch)
	return c, h, tr
}

func startTurn(c *Component, session, tellID, process string, turn uint64) {
	c.ObserveNodeTurn("mac", session, "health-tell:"+tellID, process, turn, false)
}

func endTurn(c *Component, session, process string, turn uint64) {
	c.ObserveNodeTurn("mac", session, "", process, turn, true)
}

func TestTellExecutionReceiptWaitsForTurnEndAndIsIdempotent(t *testing.T) {
	c, h, tr := executedFixture(t, true)
	out, err := deliver(t, c, "tell-1")
	if err != nil || !out.accepted {
		t.Fatalf("deliver = %+v err=%v", out, err)
	}
	// The new conversation's first message carries the same id the turn reports.
	if got := h.starts[0].ClientMsgID; got != "health-tell:tell-1" {
		t.Fatalf("start client_msg_id = %q, want health-tell:tell-1", got)
	}
	if calls := tr.snapshot(); len(calls) != 0 {
		t.Fatalf("delivery wrote execution receipts: %+v", calls)
	}

	startTurn(c, out.sessionID, "tell-1", "proc-1", 1)
	if calls := tr.snapshot(); len(calls) != 0 {
		t.Fatalf("turn start wrote execution receipts: %+v", calls)
	}
	tr.expect(1)
	endTurn(c, out.sessionID, "proc-1", 1)
	tr.wait()

	calls := tr.snapshot()
	if len(calls) != 1 {
		t.Fatalf("execution calls = %d, want 1: %+v", len(calls), calls)
	}
	wantPath := "/__health_compat/v1/tells/executed"
	if calls[0].path != wantPath {
		t.Fatalf("path = %q, want %q", calls[0].path, wantPath)
	}
	if calls[0].body["tell_id"] != "tell-1" ||
		calls[0].body["execution_id"] != "proc-1-1" ||
		calls[0].body["conversation_id"] != out.sessionID {
		t.Fatalf("body = %#v", calls[0].body)
	}

	// A repeated end report finds no tracked turn and sends nothing, even though
	// the receipt call runs asynchronously.
	endTurn(c, out.sessionID, "proc-1", 1)
	if calls := tr.snapshot(); len(calls) != 1 {
		t.Fatalf("repeated end produced %d calls, want 1", len(calls))
	}
}

func TestJoinedTellsShareOneExecutionReceiptEach(t *testing.T) {
	c, h, tr := executedFixture(t, true)
	first, err := deliver(t, c, "tell-1")
	if err != nil || !first.accepted {
		t.Fatalf("first deliver: %+v %v", first, err)
	}
	openTrainingChat(t, c, h, first.sessionID)
	for _, id := range []string{"tell-2", "tell-3"} {
		if _, err := deliver(t, c, id); err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
	}
	startTurn(c, first.sessionID, "tell-2", "proc-2", 2)
	startTurn(c, first.sessionID, "tell-3", "proc-2", 2)
	// The same message reported as joining the turn must not duplicate it.
	startTurn(c, first.sessionID, "tell-2", "proc-2", 2)
	tr.expect(2)
	endTurn(c, first.sessionID, "proc-2", 2)
	tr.wait()

	calls := tr.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2: %+v", len(calls), calls)
	}
	seen := map[string]bool{}
	for _, call := range calls {
		if call.body["execution_id"] != "proc-2-2" || call.body["conversation_id"] != first.sessionID {
			t.Fatalf("unexpected body %#v", call.body)
		}
		seen[call.body["tell_id"].(string)] = true
	}
	if !seen["tell-2"] || !seen["tell-3"] {
		t.Fatalf("tells written back = %v", seen)
	}
}

func TestTurnWithoutTellStartWritesNothing(t *testing.T) {
	c, _, tr := executedFixture(t, true)
	// End reports name no message; an untracked turn has no tell to write back.
	endTurn(c, "conv-1", "proc-9", 3)
	// A runtime that does not number turns cannot identify the end.
	startTurn(c, "conv-1", "tell-1", "", 0)
	endTurn(c, "conv-1", "", 0)
	// An owner/other message is not a Health tell.
	c.ObserveNodeTurn("mac", "conv-1", "owner-message", "proc-9", 4, false)
	endTurn(c, "conv-1", "proc-9", 4)
	if calls := tr.snapshot(); len(calls) != 0 {
		t.Fatalf("unexpected execution calls: %+v", calls)
	}
}

func TestUnclaimedHealthDoesNotWriteExecution(t *testing.T) {
	c, _, tr := executedFixture(t, false)
	startTurn(c, "conv-1", "tell-1", "proc-1", 1)
	endTurn(c, "conv-1", "proc-1", 1)
	if calls := tr.snapshot(); len(calls) != 0 {
		t.Fatalf("unclaimed call: %+v", calls)
	}
}

func TestExecutionReceiptFailureIsLoggedOncePerTurn(t *testing.T) {
	c, h, tr := executedFixture(t, true)
	h.logCh = make(chan string, 8)
	tr.status = http.StatusConflict
	startTurn(c, "conv-1", "tell-1", "proc-1", 1)
	tr.expect(1)
	endTurn(c, "conv-1", "proc-1", 1)
	tr.wait()
	if line := waitLog(t, h.logCh); line == "" || !strings.Contains(line, "execution receipt failed") {
		t.Fatalf("log line = %q", line)
	}
	calls := tr.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	// The turn state is consumed; a duplicate end does not retry.
	endTurn(c, "conv-1", "proc-1", 1)
	if calls := tr.snapshot(); len(calls) != 1 {
		t.Fatalf("retry after failure produced %d calls", len(calls))
	}

	// A transport error fails closed as well.
	tr.status = 0
	tr.err = context.DeadlineExceeded
	startTurn(c, "conv-2", "tell-2", "proc-2", 1)
	tr.expect(1)
	endTurn(c, "conv-2", "proc-2", 1)
	tr.wait()
	waitLog(t, h.logCh)
	if calls := tr.snapshot(); len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
}

func TestNewerTurnPrunesResidualOlderTurn(t *testing.T) {
	c, _, tr := executedFixture(t, true)
	// Turn 1's end report is lost; opening turn 2 drops its residual entry so it
	// cannot be written back when a late end report arrives or leak in the map.
	startTurn(c, "conv-1", "tell-1", "proc-1", 1)
	startTurn(c, "conv-1", "tell-2", "proc-1", 2)
	tr.expect(1)
	endTurn(c, "conv-1", "proc-1", 2)
	tr.wait()
	endTurn(c, "conv-1", "proc-1", 1) // late report for the pruned turn
	calls := tr.snapshot()
	if len(calls) != 1 || calls[0].body["tell_id"] != "tell-2" {
		t.Fatalf("calls = %+v, want only tell-2", calls)
	}
}
