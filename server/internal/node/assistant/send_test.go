package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// carried records what went to a runtime, before it answers as says has it.
type carried struct {
	sent []agentexec.SendRequest
	to   []agentexec.Binding
	says []error
}

func (c *carried) Send(_ context.Context, b agentexec.Binding, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	c.sent, c.to = append(c.sent, r), append(c.to, b)
	if err := c.says[min(len(c.sent), len(c.says))-1]; err != nil {
		return agentexec.SendAnswer{}, err
	}
	return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
}

// allows lets a message go to a runtime again, unless it says refused.
type allows struct {
	on      *carried
	asked   []string
	refused error
}

func (a *allows) PutOpeningOff(_ context.Context, r agentexec.SendRequest) (agentexec.SendRequest, Route, error) {
	a.asked = append(a.asked, "opening")
	r.Context = "the opening it runs on"
	return r, NewRoute(a.on, time.Minute), a.refused
}

func (a *allows) DropAutoMode(context.Context) (Route, bool, error) {
	a.asked = append(a.asked, "mode")
	return NewRoute(a.on, time.Minute), a.refused == nil, a.refused
}

func answered(code, message, delivered string) error {
	e := &rpc.Error{Code: code, Message: message}
	if delivered != "" {
		e.Data, _ = json.Marshal(map[string]string{"delivered": delivered})
	}
	return e
}

// A message goes to a runtime again only where the runtime said that it did not take it, each time allowed anew: one
// that may have arrived never does, whatever the words of the error.
func TestAMessageThatMayHaveArrivedDoesNotGoAgain(t *testing.T) {
	const noAuto = "auto mode is unavailable"
	busy, lost := answered(assistantwire.CodeConversationBusy, "busy", "none"), answered(assistantwire.CodeConversationBusy, "busy", "unknown")
	refused := errors.New("held read-only by now")
	for _, tc := range []struct {
		name    string
		says    []error
		refused error
		sends   int
		asked   []string
	}{
		{"taken", []error{nil}, nil, 1, nil},
		{"busy, then no automatic mode", []error{busy, answered("invalid", noAuto, "none"), nil}, nil, 3, []string{"opening", "mode"}},
		{"an older runtime says it without evidence", []error{errors.New(noAuto), nil}, nil, 2, []string{"mode"}},
		{"busy, but it may have arrived", []error{lost}, nil, 1, nil},
		{"no automatic mode, but it may have arrived", []error{answered("invalid", noAuto, "unknown")}, nil, 1, nil},
		{"no automatic mode, but it arrived", []error{answered("invalid", noAuto, "yes")}, nil, 1, nil},
		{"the connection was lost", []error{context.DeadlineExceeded}, nil, 1, nil},
		{"not allowed a second time", []error{busy}, refused, 1, []string{"opening"}},
		{"not allowed without asking", []error{errors.New(noAuto)}, refused, 1, []string{"mode"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var o Owner
			target, on := boundTarget(t, &o, "conv"), &carried{says: tc.says}
			may := &allows{on: on, refused: tc.refused}
			target.ThroughRuntime(may, NewRoute(on, time.Minute), true, "agy", true, true)
			_, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{Mode: "auto"})
			if len(on.sent) != tc.sends || !slices.Equal(may.asked, tc.asked) {
				t.Fatalf("sent %d times, asked for %q (%v)", len(on.sent), may.asked, err)
			}
			if last := tc.says[len(tc.says)-1]; tc.refused != nil && !errors.Is(err, tc.refused) || tc.refused == nil && err != last {
				t.Fatalf("answered %v", err)
			}
			if tc.sends == 3 && (on.sent[1].Context == "" || on.sent[1].Mode != "auto" || on.sent[2].Mode != proto.ModeBypass) {
				t.Fatalf("sent %+v", on.sent)
			}
		})
	}
}

func TestAMessageGoesToCursorOnce(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		var o Owner
		target, on := boundTarget(t, &o, ""), &carried{says: []error{answered(assistantwire.CodeConversationBusy, "auto mode is unavailable", "none")}}
		target.Opened("cursor-1")
		target.ThroughCursor(on, explicit)
		_, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{Delivery: agentexec.Delivery{Text: "hi"}, Mode: "auto"})
		if err == nil || len(on.sent) != 1 || on.to[0].SessionID != "cursor-1" || on.sent[0].Text != "hi" || (on.sent[0].PermissionMode == "auto") != explicit {
			t.Fatalf("explicit %v: %d sends to %+v: %+v (%v)", explicit, len(on.sent), on.to, on.sent, err)
		}
	}
}

// written records what goes into a process.
type written struct{ lines []string }

func (w *written) Write(b []byte) (int, error) {
	w.lines = append(w.lines, string(b))
	return len(b), nil
}
func (*written) Close() error { return nil }

type claudeRecords struct{ began, moved, went int }

func (c *claudeRecords) TurnBegins(*Process)                                { c.began++ }
func (c *claudeRecords) Reordered(*Process)                                 { c.moved++ }
func (c *claudeRecords) Written(context.Context, *Process, time.Time, bool) { c.went++ }

// Another process has the conversation by now: the message goes to neither, says that it did not arrive, and leaves the
// turn and the records of both alone. The process that ended by itself, or went to the next connection, still gets it.
func TestAMessageDoesNotGoToAnotherProcess(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		var o Owner
		mine, theirs, records := &written{}, &written{}, &claudeRecords{}
		p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude", Stdin: mine})
		q := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude", Stdin: theirs})
		o.Register("conv", "", p)
		target := boundTarget(t, &o, "conv")
		target.ThroughClaude(records, "", modelswitch.Execution{}, nil, false, agentexec.ProcessInput{Text: "hi", Content: agentexec.MessageContent("[]")}, false, "", StartTries{})
		target.Tries(false, nil)
		if o.Take("conv"); replaced {
			o.Register("conv", "", q)
		}
		_, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{})
		if len(theirs.lines) != 0 || q.Turning() {
			t.Fatalf("replaced %v: the other process got %q", replaced, theirs.lines)
		}
		if replaced && (!sessionexec.ConfirmedNotDelivered(err) || len(mine.lines) != 0 || p.Turning() || *records != (claudeRecords{})) {
			t.Fatalf("written to the process that lost the conversation: %q, %+v (%v)", mine.lines, *records, err)
		}
		if !replaced && (err != nil || len(mine.lines) != 1 || *records != (claudeRecords{began: 1, went: 1})) {
			t.Fatalf("not written: %q, %+v (%v)", mine.lines, *records, err)
		}
	}
}

// An urgent message that could not go ahead leaves the process to its work: the sender is told to end nothing. One that
// went in counts as sent, also when a message it passed is in doubt now; the reports of the queue say that.
func TestAnUrgentMessageThatDoesNotGoInLeavesTheProcess(t *testing.T) {
	for name, tc := range map[string]struct {
		breaks func(*failedQueue)
		want   claudeRecords
	}{
		"the one ahead does not leave the queue": {func(q *failedQueue) { q.cancel = cancelTimesOutAt("A") }, claudeRecords{began: 1, moved: 1}},
		"the one it passed does not go back in":  {func(q *failedQueue) { q.failAt = "A" }, claudeRecords{began: 1, moved: 1, went: 1}},
	} {
		q, records := failureQueue("A"), &claudeRecords{}
		tc.breaks(q)
		q.p.HoldTurn()
		target := boundTarget(t, &Owner{}, "conv")
		target.WentOnWith("conv", q.p)
		target.ThroughClaude(records, "", modelswitch.Execution{}, nil, false, agentexec.ProcessInput{Text: "U", Content: tagged("U")}, true, "", StartTries{})
		target.Tries(false, nil)
		_, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{})
		if refused := tc.want.went == 0; UrgentUnplaced(err) != refused || (err != nil) != refused || errors.Is(err, context.DeadlineExceeded) != refused || *records != tc.want || q.p.Stopped() || !q.p.Turning() {
			t.Errorf("%s: %v, %+v, stopped %v, working %v", name, err, *records, q.p.Stopped(), q.p.Turning())
		}
	}
}

// A start that did not confirm its settings gets nothing of the message, and is tried again as often as it may be. A held
// message keeps its id for the first write only.
func TestAnUnconfirmedStartGetsNothing(t *testing.T) {
	var o Owner
	pipe, records := &written{}, &claudeRecords{}
	p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude", Stdin: pipe})
	o.Register("conv", "", p)
	target := boundTarget(t, &o, "conv")
	in := agentexec.ProcessInput{Text: "hi", Content: agentexec.MessageContent("[]"), Turn: agentexec.TurnInput{HeldID: "held-1"}}
	target.ThroughClaude(records, "", modelswitch.Execution{}, nil, false, in, false, "", NewStartTries(1, time.Second))
	for try := 1; try <= 2; try++ {
		target.Tries(true, &ControlTimeoutError{stage: "start", wait: time.Second})
		if _, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{}); err == nil || len(pipe.lines) != 0 || records.went != 0 {
			t.Fatalf("try %d wrote %q (%v)", try, pipe.lines, err)
		}
		how := target.RestartAfter(t.Context(), false, nil)
		if tries, unconfirmed := target.Unconfirmed(); !unconfirmed || tries != try || how.Over() != (try == 2) || how.Resumed() || how.Unanchored() || (how.Wait() == time.Second) != (try == 1) {
			t.Fatalf("after try %d: restart %+v, %d tries, unconfirmed %v", try, how, tries, unconfirmed)
		}
	}
	for range 2 {
		target.Tries(false, nil)
		if _, err := target.Send(t.Context(), target.Binding(), agentexec.SendRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(pipe.lines) != 2 || !strings.Contains(pipe.lines[0], `"uuid":"held-1"`) || strings.Contains(pipe.lines[1], "held-1") {
		t.Fatalf("wrote %q", pipe.lines)
	}
}
