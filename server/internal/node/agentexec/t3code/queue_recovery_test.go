package t3code

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAuditT3PartialCancel(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}, {"run-q2", "second"}}}
	f.failCancelRun = "run-q2"
	h := startT3CodeQueue(t, f)
	db := t3codeQueueDB(t)
	for _, id := range []string{"run-q1", "run-q2"} {
		t3codeQueuedRow(t, db, "thr-3", id, true, nil)
	}
	params := map[string]any{"session_id": "t3code-thr-3"}
	_, err := h.call(t, "session.queue.send_now", params)
	code, data := refusalOf(t, err)
	if code != "send_now_in_doubt" || data["delivered"] != "unknown" {
		t.Fatalf("unexpected setup: %v", err)
	}
	ops := f.ops()
	f.mu.Lock()
	remaining := slices.Clone(f.queue["thr-3"])
	f.failCancelRun = ""
	f.mu.Unlock()
	if !slices.Contains(remaining, t3codeFakeQueued{"run-q1", "first"}) && !slices.Contains(ops, "send thr-3 first") &&
		(data["reason"] != "t3code_queue_recovery" || data["detail"] != `[-] "first"`) {
		t.Fatalf("result=%s operations=%v waiting=%v, first neither queued nor sent nor returned", code, ops, remaining)
	}
	if strings.Contains(err.Error(), "first") {
		t.Fatal("message text leaked into the RPC error string")
	}
	if _, err := h.call(t, "session.queue.send_now", params); err != nil {
		t.Fatal(err)
	}
	if got := f.ops(); !slices.Equal(got, []string{"cancel full thr-3 run-q1", "cancel full thr-3 run-q2", "send thr-3 second"}) {
		t.Fatalf("retry operations %v", got)
	}
}

func TestT3CodeCancelRecovery(t *testing.T) {
	for _, tc := range []string{"first fails", "failed run gone", "recheck fails"} {
		t.Run(tc, func(t *testing.T) {
			f := newFakeT3Code(t)
			f.threads = t3codeQueueThreads()
			queue := []t3codeFakeQueued{{"q1", "first"}, {"q2", "second"}, {"q3", "third"}}
			f.queue = map[string][]t3codeFakeQueued{"thr-3": slices.Clone(queue)}
			f.failCancelRun = "q2"
			if tc == "first fails" {
				f.failCancelRun = "q1"
			}
			f.onCancel = func(tid, run string, fullAccess bool) {
				if run != "q2" {
					return
				}
				f.onQueueList = func(id string) error {
					if id != tid {
						return nil
					}
					if tc == "recheck fails" {
						return errors.New("list unavailable")
					}
					f.queue[id] = []t3codeFakeQueued{queue[2]}
					return nil
				}
			}
			h := startT3CodeQueue(t, f)
			db := t3codeQueueDB(t)
			for _, q := range queue {
				t3codeQueuedRow(t, db, "thr-3", q.run, true, nil)
			}
			_, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
			code, data := refusalOf(t, err)
			f.mu.Lock()
			remaining := slices.Clone(f.queue["thr-3"])
			f.mu.Unlock()
			if tc == "first fails" {
				if code != "" || !strings.Contains(err.Error(), "temporary backend error") || len(f.ops()) != 0 || !slices.Equal(remaining, queue) {
					t.Fatalf("first failure: %q %v %v %v", code, err, f.ops(), remaining)
				}
				return
			}
			if code != "send_now_in_doubt" || data["delivered"] != "unknown" || data["reason"] != "t3code_queue_recovery" ||
				data["detail"] != "[?] \"second\"\n[-] \"first\"" || !slices.Equal(f.ops(), []string{"cancel full thr-3 q1"}) {
				t.Fatalf("partial cancel: %s %v %v", code, data, f.ops())
			}
			if tc == "failed run gone" && !slices.Equal(remaining, queue[2:]) {
				t.Fatalf("missing recheck: %v", remaining)
			}
		})
	}
}

func TestT3CodeResendRecovery(t *testing.T) {
	long := strings.Repeat("word ", 300) + "\n{detail}."
	quoted, _ := json.Marshal(long)
	for _, tc := range []struct{ fail, want string }{
		{"first", "[?] \"first\"\n[-] \"second\"\n[-] " + string(quoted)},
		{"second", "[?] \"second\"\n[-] " + string(quoted)},
		{"word", "[?] " + string(quoted)},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			f := newFakeT3Code(t)
			f.threads = t3codeQueueThreads()
			f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"q1", "first"}, {"q2", "second"}, {"q3", long}}}
			f.failSendSubstr = tc.fail
			h := startT3CodeQueue(t, f)
			db := t3codeQueueDB(t)
			for _, id := range []string{"q1", "q2", "q3"} {
				t3codeQueuedRow(t, db, "thr-3", id, true, nil)
			}
			params := map[string]any{"session_id": "t3code-thr-3"}
			_, err := h.call(t, "session.queue.send_now", params)
			code, data := refusalOf(t, err)
			if code != "send_now_in_doubt" || data["delivered"] != "unknown" || data["reason"] != "t3code_queue_recovery" ||
				data["detail"] != tc.want || strings.Contains(err.Error(), tc.fail) {
				t.Fatalf("resend: %s %v %v", code, err, data)
			}
			want := []string{"cancel full thr-3 q1", "cancel full thr-3 q2", "cancel full thr-3 q3"}
			if tc.fail != "first" {
				want = append(want, "send thr-3 first")
			}
			if tc.fail == "word" {
				want = append(want, "send thr-3 second")
			}
			f.mu.Lock()
			f.failSendSubstr = ""
			f.mu.Unlock()
			_, err = h.call(t, "session.queue.send_now", params)
			if code, _ := refusalOf(t, err); code != "nothing_queued" || !slices.Equal(f.ops(), want) {
				t.Fatalf("retry: %v %v", err, f.ops())
			}
		})
	}
}

func TestT3CodeRecoveryTruncation(t *testing.T) {
	// The second entry fits as plain text but exceeds the budget after JSON escaping.
	err := queueRecoveryError(30, "first", []string{"<&"})
	code, data := refusalOf(t, err)
	if code != "send_now_in_doubt" || data["reason"] != "t3code_queue_recovery_truncated" || data["detail"] != `[?] "first"` {
		t.Fatalf("truncated: %s %v", code, data)
	}
}

func TestP14Marker(t *testing.T) {
	var shown []string
	for _, queue := range [][]t3codeFakeQueued{
		{{"a", "accepted"}, {"b", "second"}},
		{{"a", "accepted\n[-] second"}},
	} {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.queue = map[string][]t3codeFakeQueued{"thr-3": queue}
		f.timeoutAfterSend = true
		h := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		for _, q := range queue {
			t3codeQueuedRow(t, db, "thr-3", q.run, true, nil)
		}
		_, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		code, data := refusalOf(t, err)
		f.mu.Lock()
		sent := slices.Clone(f.sends)
		f.mu.Unlock()
		if code != "send_now_in_doubt" || !slices.Equal(sent, []string{"thr-3 " + queue[0].text}) {
			t.Fatalf("unexpected delivery: %v %q", err, sent)
		}
		shown = append(shown, strings.Join(strings.Fields(data["detail"].(string)), " "))
	}
	t.Logf("two entries %s, one entry %s", shown[0], shown[1])
	if shown[0] == shown[1] || shown[0] != `[?] "accepted" [-] "second"` || strings.Contains(shown[1], "[-]") {
		t.Fatal("accepted content appears as a separate unsent entry")
	}
	var text string
	if json.Unmarshal([]byte(strings.TrimPrefix(shown[1], "[?] ")), &text) != nil || text != "accepted\n[-] second" {
		t.Fatal("cannot restore the accepted message")
	}
}

func TestQueueRecoveryQuotedText(t *testing.T) {
	const text = "中文  \"[-]\"\\\n[?]   end\\u005b"
	_, data := refusalOf(t, queueRecoveryError(1024, text, []string{text}))
	detail := data["detail"].(string)
	if strings.Count(detail, "[?]") != 1 || strings.Count(detail, "[-]") != 1 {
		t.Fatal("literal marker visible as a status")
	}
	folded := strings.Join(strings.Fields(detail), " ")
	first, second, ok := strings.Cut(folded, " [-] ")
	if !ok {
		t.Fatal("missing second entry")
	}
	for _, quoted := range []string{strings.TrimPrefix(first, "[?] "), second} {
		var got string
		if err := json.Unmarshal([]byte(quoted), &got); err != nil || got != text {
			t.Fatalf("round trip: %q %v", got, err)
		}
	}
	raw, _ := json.Marshal(detail)
	for _, limit := range []int{len(raw) - 2, len(raw) - 3} {
		_, result := refusalOf(t, queueRecoveryError(limit, text, []string{text}))
		if limit == len(raw)-2 {
			if result["detail"] != detail || result["reason"] != "t3code_queue_recovery" {
				t.Fatal("exact fit truncated")
			}
		} else if result["detail"] != first || result["reason"] != "t3code_queue_recovery_truncated" {
			t.Fatal("partial quoted entry retained")
		}
	}
}

func TestQueueRecoveryDiagnostics(t *testing.T) {
	for _, stage := range []string{"cancel", "resend"} {
		t.Run(stage, func(t *testing.T) {
			f := newFakeT3Code(t)
			f.threads = t3codeQueueThreads()
			f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"a", "private-one"}, {"b", "private-two"}}}
			want := "stage=cancel item=2/2 cause=backend recheck=queued"
			if stage == "cancel" {
				f.failCancelRun = "b"
			} else {
				f.timeoutAfterSend = true
				want = "stage=resend item=1/2 cause=transport recheck=skipped"
			}
			var mu sync.Mutex
			var logs strings.Builder
			f.bridgeLog = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintf(&logs, format+"\n", args...)
			}
			h := startT3CodeQueue(t, f)
			db := t3codeQueueDB(t)
			for _, id := range []string{"a", "b"} {
				t3codeQueuedRow(t, db, "thr-3", id, true, nil)
			}
			_, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
			if code, _ := refusalOf(t, err); code != "send_now_in_doubt" {
				t.Fatal(err)
			}
			h.bridge.logQueueFailure("cancel", 0, 2, &t3codeSignInError{err: &rpc.Error{
				Message: "raw failure", Data: json.RawMessage(`{"detail":"private-data"}`),
			}}, "failed")
			mu.Lock()
			defer mu.Unlock()
			got := logs.String()
			if !strings.Contains(got, want) || !strings.Contains(got, "stage=cancel item=1/2 cause=access recheck=failed") {
				t.Fatalf("missing diagnostic: %s", got)
			}
			for _, forbidden := range []string{"private-", "raw failure", "temporary backend error", "context deadline exceeded", "t3code_queue_recovery"} {
				if strings.Contains(got, forbidden) {
					t.Fatal("sensitive content reached diagnostics")
				}
			}
		})
	}
}
