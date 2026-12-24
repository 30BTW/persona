package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeadLetterRefusalTextIsActionable(t *testing.T) {
	original := "criteria[2].artifacts[0] (pr): artifacts: pull-request URL required"
	got := deadLetterRefusalText(original, Request{})
	for _, want := range []string{
		"NOT received",
		"dead-letter",
		"report_to_supervisor",
		"resubmit",
		original,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("guidance missing %q:\n%s", want, got)
		}
	}
}

func TestClassifyDeadLetterRefusal(t *testing.T) {
	cases := map[string]string{
		"delivery_pr needs a bound delivery link":                              deadLetterClassDeliveryPR,
		"runtime delivery association: delivery_pr is recorded as a reference": deadLetterClassDeliveryPR,
		"criteria[1].artifacts[0] (pr): artifacts: pull-request URL required":  deadLetterClassCriterionPR,
		"artifacts: head_oid required when no PR head has been observed":       deadLetterClassCriterionPR,
		"kind must be progress, question, blocked or done":                     deadLetterClassOther,
		// Non-PR artifact kinds must not receive PR-specific guidance (review P2).
		"criteria[1].artifacts[0] (file): absolute file path required":         deadLetterClassOther,
		"criteria[2].artifacts[1] (image): absolute file path required":        deadLetterClassOther,
		"criteria[0].artifacts[0] (url): URL required":                         deadLetterClassOther,
		"criteria[3].artifacts[0] (deploy): checked deployment build required": deadLetterClassOther,
	}
	for reason, want := range cases {
		if got := classifyDeadLetterRefusal(reason); got != want {
			t.Fatalf("classify(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestDeadLetterNotifyStatus(t *testing.T) {
	cases := []struct {
		rep  NotifyReply
		err  error
		want string
	}{
		{NotifyReply{Sent: true}, nil, deadLetterNotifySent},
		{NotifyReply{Sent: false, Reason: "muted"}, nil, deadLetterNotifySkipped},
		{NotifyReply{Queued: true}, nil, deadLetterNotifyQueued},
		{NotifyReply{Error: "hub down"}, errors.New("hub down"), deadLetterNotifyFailed},
		{NotifyReply{}, errors.New("no node"), deadLetterNotifyFailed},
	}
	for _, c := range cases {
		got, _ := deadLetterNotifyStatus(c.rep, c.err)
		if got != c.want {
			t.Fatalf("status(%+v,%v) = %q, want %q", c.rep, c.err, got, c.want)
		}
	}
}

// Seed two refusals so tests of delivery outcomes exercise the alert path.
func seedDeadLetterEscalation(t *testing.T, req Request) {
	t.Helper()
	if err := os.MkdirAll(ReportQueuePath(), 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		appendDeadLetterLedger(deadLetterEvent{
			At: time.Now().UTC(), TodoID: deadLetterReportMetaOf(req).TodoID,
			WorkerKey: deadLetterWorkerKey(req), Class: deadLetterClassOther, Notify: deadLetterNotifySuppressed,
		})
	}
}

func lastDeadLetterEvent(t *testing.T) deadLetterEvent {
	t.Helper()
	raw, err := os.ReadFile(deadLetterLedgerPath())
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.TrimSpace(raw)
	var ev deadLetterEvent
	if err := json.Unmarshal(raw[bytes.LastIndexByte(raw, '\n')+1:], &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestDeadLetterPermanentRefusalIsVisible(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())

	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	reason := "criteria[2].artifacts[0] (pr): artifacts: pull-request URL required"
	refusal, _ := json.Marshal(proto.TextResult(reason, true))
	req := Request{
		Name:          "report_to_supervisor",
		CodexThreadID: "thread",
		Pane:          "pane-1",
		Args:          json.RawMessage(`{"kind":"done","text":"SECRET-REPORT-BODY-XYZ","report_todo_id":"todo_123"}`),
	}
	seedDeadLetterEscalation(t, req)
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) {
		return refusal, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError || len(res.Content) == 0 {
		t.Fatalf("expected permanent error result, got %s", line)
	}
	text := res.Content[0].Text
	for _, want := range []string{"NOT received by your supervisor", "dead-letter queue", "report_to_supervisor", reason} {
		if !strings.Contains(text, want) {
			t.Fatalf("worker result missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "SECRET-REPORT-BODY-XYZ") {
		t.Fatal("worker result must not fabricate the report body")
	}

	entries, err := os.ReadDir(filepath.Join(ReportQueuePath(), "dead-letter"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("dead-letter entries = %v, err = %v", entries, err)
	}
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alerts))
	}
	alert := alerts[0]
	if alert.Class != deadLetterClassCriterionPR || alert.Pane != "pane-1" {
		t.Fatalf("unexpected alert: %+v", alert)
	}
	if alert.PushLevel != assistantwire.LevelP1 || !alert.Error || alert.Silent {
		t.Fatalf("third refusal must be urgent P1: %+v", alert)
	}
	if alert.Template == nil || alert.Template.Class != deadLetterClassCriterionPR || alert.Template.TodoID != "todo_123" || alert.Template.ReportID == "" {
		t.Fatalf("unexpected alert template: %+v", alert.Template)
	}
	for _, leak := range []string{"SECRET-REPORT-BODY-XYZ", reason} {
		if strings.Contains(alert.Body, leak) || strings.Contains(alert.Title, leak) {
			t.Fatalf("alert leaks detail %q: %+v", leak, alert)
		}
	}

	ev := lastDeadLetterEvent(t)
	if ev.Class != deadLetterClassCriterionPR || ev.TodoID != "todo_123" || ev.Notify != "sent" || ev.PushLevel != assistantwire.LevelP1 {
		t.Fatalf("unexpected ledger event: %+v", ev)
	}

	// The ledger is an index: a URL inside the rejection must be redacted so a
	// private code host never lands in the diagnostic log.
	redacted := clipDeadLetterReason("rejected https://code.example.test/team/repo/mr/9 and more")
	if strings.Contains(redacted, "code.example.test") || !strings.Contains(redacted, "<url>") {
		t.Fatalf("ledger reason not URL-redacted: %q", redacted)
	}

	// The record is already out of the pending directory: replay must not move
	// or alert it a second time.
	if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) {
		t.Fatal("replay must not deliver a dead-lettered report")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 {
		t.Fatalf("replay raised %d alerts, want exactly 1", len(alerts))
	}
}

func TestDeadLetterAlertLocalizedByTerminalLanguage(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("PERSONA_LANG", lang)
			m := deadLetterReportMeta{ReportID: "r1", TodoID: "todo_1", Kind: "done"}
			a := buildDeadLetterAlert(Request{Pane: "p"}, m, deadLetterClassDeliveryPR, "r1")
			if a.Title == "" || strings.Contains(a.Title, "node-report-deadletter") {
				t.Fatalf("title not localized (%s): %q", lang, a.Title)
			}
			if strings.ContainsAny(a.Body, "{}") || !strings.Contains(a.Body, "todo_1") || !strings.Contains(a.Body, "r1") {
				t.Fatalf("body has unresolved placeholders or missing IDs: %q", a.Body)
			}
			switch lang {
			case "zh-Hans":
				if !strings.Contains(a.Title, "主管") {
					t.Fatalf("zh title not translated: %q", a.Title)
				}
			case "ja":
				if !strings.Contains(a.Title, "監督者") {
					t.Fatalf("ja title not translated: %q", a.Title)
				}
			}
		})
	}
}

// TestDeadLetterSkippedAlertIsLedgeredNotSent covers review P2: a hub reply
// with Sent=false (muted/held/no device) must be recorded as skipped.
func TestDeadLetterSkippedAlertIsLedgeredNotSent(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) { return deadLetterNotifySkipped, nil }
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("kind must be progress", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread",
		Args: json.RawMessage(`{"kind":"progress","text":"x"}`)}
	seedDeadLetterEscalation(t, req)
	if _, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	ev := lastDeadLetterEvent(t)
	if ev.Notify != deadLetterNotifySkipped {
		t.Fatalf("Notify = %q, want %q", ev.Notify, deadLetterNotifySkipped)
	}
}

func TestDeadLetterAlertFailureDoesNotChangeResult(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) {
		return deadLetterNotifyFailed, errors.New("node gone")
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("delivery_pr needs a bound delivery link", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread",
		Args: json.RawMessage(`{"kind":"progress","text":"x","delivery_pr":"https://example.invalid/mr/1"}`)}
	seedDeadLetterEscalation(t, req)
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil })
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "NOT received") {
		t.Fatalf("result lost actionable refusal after alert failure: %s", line)
	}
	if _, err := os.Stat(filepath.Join(ReportQueuePath(), "dead-letter")); err != nil {
		t.Fatalf("dead-letter move must still happen: %v", err)
	}
}

func TestDeadLetterInteractiveEscalation(t *testing.T) {
	for class, reason := range map[string]string{
		deadLetterClassOther:       "invalid report argument",
		deadLetterClassCriterionPR: "criteria[0].artifacts[0] (pr): invalid link",
		deadLetterClassDeliveryPR:  "delivery_pr needs a bound delivery link",
	} {
		t.Run(class, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			var alerts []deadLetterAlert
			oldAlert := deadLetterAlertFunc
			deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
				alerts = append(alerts, a)
				return deadLetterNotifySent, nil
			}
			t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

			refusal, _ := json.Marshal(proto.TextResult(reason, true))
			reject := func(context.Context, any) ([]byte, error) { return refusal, nil }
			call := func(worker, todo string, escalate bool) {
				t.Helper()
				raw, _ := json.Marshal(map[string]string{"kind": "done", "text": "body", "report_todo_id": todo})
				req := Request{Name: "report_to_supervisor", CodexThreadID: worker, Args: raw}
				before := len(alerts)
				line, err := DurableReportCall(t.Context(), req, reject)
				var res proto.ToolResult
				if err != nil || json.Unmarshal(line, &res) != nil || !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "NOT received") {
					t.Fatalf("expected actionable refusal, got %s, %v", line, err)
				}
				ev := lastDeadLetterEvent(t)
				if ev.Class != class || ev.TodoID != todo || ev.WorkerKey != deadLetterWorkerKey(req) {
					t.Fatalf("unexpected event: %+v", ev)
				}
				if !escalate {
					if len(alerts) != before || ev.Notify != "suppressed" || ev.PushLevel != "" {
						t.Fatalf("expected suppression, got %+v and %+v", ev, alerts[before:])
					}
					return
				}
				if len(alerts) != before+1 || ev.Notify != deadLetterNotifySent || ev.PushLevel != assistantwire.LevelP1 {
					t.Fatalf("expected escalation, got %+v and %+v", ev, alerts[before:])
				}
				a := alerts[before]
				if !a.Error || a.Silent || a.PushLevel != assistantwire.LevelP1 || a.Template == nil || a.Template.Class != class {
					t.Fatalf("unexpected alert: %+v", a)
				}
			}

			call("one", "todo_a", false)
			call("one", "todo_b", false)
			call("one", "todo_a", false)
			call("two", "todo_a", true)
			call("two", "todo_a", true)
			call("cli", "", false)
			call("another", "", false)
			call("cli", "", false)
			call("cli", "", true)
			entries, err := os.ReadDir(filepath.Join(ReportQueuePath(), "dead-letter"))
			if err != nil || len(entries) != 9 {
				t.Fatalf("expected all nine refusals on disk, got %d, %v", len(entries), err)
			}
		})
	}
}

func TestDeadLetterEscalationWindowAndReplayUrgency(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	// An expired refusal must not count toward the next two live attempts.
	if err := os.MkdirAll(ReportQueuePath(), 0700); err != nil {
		t.Fatal(err)
	}
	appendDeadLetterLedger(deadLetterEvent{
		At:     time.Now().UTC().Add(-deadLetterEscalationWindow - time.Minute),
		TodoID: "todo_old",
		Class:  deadLetterClassOther,
		Notify: deadLetterNotifySent,
	})
	refusal, _ := json.Marshal(proto.TextResult("invalid report argument", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread-old",
		Args: json.RawMessage(`{"kind":"done","text":"x","report_todo_id":"todo_old"}`)}
	for range 2 {
		if _, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if len(alerts) != 0 {
		t.Fatalf("expired prior refusal must not escalate: %+v", alerts)
	}

	// Background replay of a queued argument-validation refusal cannot self-recover: always P1.
	queuedReq := Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: "thread-replay",
		Args: json.RawMessage(`{"kind":"done","text":"x","report_todo_id":"todo_replay"}`)}
	if _, err := DurableReportCall(t.Context(), queuedReq, func(context.Context, any) ([]byte, error) { return nil, ErrNoNode }); err != nil {
		t.Fatal(err)
	}
	if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].PushLevel != assistantwire.LevelP1 || !alerts[0].Error || alerts[0].Silent {
		t.Fatalf("replay refusal must alert at P1: %+v", alerts)
	}
}

func TestDeadLetterNotifyTemplateValid(t *testing.T) {
	var nilDL *nodeproto.DeadLetterNotify
	if nilDL.Valid() {
		t.Fatal("nil DeadLetterNotify must be invalid")
	}
	valid := []nodeproto.DeadLetterNotify{
		{Class: nodeproto.DeadLetterClassDeliveryPR},
		{Class: nodeproto.DeadLetterClassCriterionPR, TodoID: "todo_123", ReportID: "rep_456"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: nodeproto.DeadLetterTodoID(strings.Repeat("a", 128))},
	}
	for _, tc := range valid {
		if !tc.Valid() {
			t.Fatalf("expected valid: %+v", tc)
		}
	}
	invalid := []nodeproto.DeadLetterNotify{
		{Class: ""},
		{Class: "unknown"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: " todo_1"},
		{Class: nodeproto.DeadLetterClassOther, ReportID: "rep\n1"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: "a\x00b"},
		{Class: nodeproto.DeadLetterClassOther, ReportID: nodeproto.DeadLetterReportID(strings.Repeat("x", 129))},
	}
	for _, tc := range invalid {
		if tc.Valid() {
			t.Fatalf("expected invalid: %+v", tc)
		}
	}
}
