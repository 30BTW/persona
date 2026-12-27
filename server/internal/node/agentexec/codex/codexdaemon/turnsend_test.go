package codexdaemon_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	addMethod   = "thread/queue/add"
	steerMethod = "turn/steer"
	startMethod = "turn/start"
)

// refusedBy is an app-server's own error.
type refusedBy struct {
	code    int
	message string
}

func (e *refusedBy) Error() string { return fmt.Sprintf("codex: %s (%d)", e.message, e.code) }
func (e *refusedBy) RPCCode() int  { return e.code }

var (
	errGone  = errors.New("codex app-server exited")
	errEnded = &refusedBy{-32600, "no active turn to steer"}
	errNo    = &refusedBy{-32600, "no"}
	errNever = &refusedBy{-32601, "no"}
	errBusy  = &refusedBy{-32600, "thread already has an active writer"}
)

// sendConn is a connection whose app-server answers each method with an error or with the reply it is given.
type sendConn struct {
	runs     string // the turn thread/read finds
	fails    map[string]error
	replies  map[string]string
	settings codexdaemon.TurnSettings
	bars     error // BeginTurn's error
	did      []string
}

func (c *sendConn) SeenTurn(string) string { return "never asked" }

func (c *sendConn) ReadTurn(_ context.Context, thread string) string {
	c.did = append(c.did, "read "+thread)
	return c.runs
}

func (c *sendConn) BeginTurn(_ context.Context, session, thread string) (codexdaemon.TurnSettings, error) {
	c.did = append(c.did, "begin "+session+" "+thread)
	return c.settings, c.bars
}

func (c *sendConn) Call(_ context.Context, method string, params, reply any) error {
	b, _ := json.Marshal(params)
	c.did = append(c.did, method+" "+string(b))
	if err := c.fails[method]; err != nil {
		return err
	}
	if reply == nil {
		return nil
	}
	return json.Unmarshal([]byte(cmp.Or(c.replies[method], `{"turn":{"id":"t9"},"queuedSubmission":{"id":"q"}}`)), reply)
}

func thread(status, turn string) codexdaemon.ThreadState {
	return codexdaemon.NewThreadState(status, turn, false)
}

// delivery is what an error says of the message.
func delivery(err error) string {
	coded, ok := errors.AsType[*rpc.Error](err)
	if !ok {
		return ""
	}
	var data struct{ Delivered string }
	_ = json.Unmarshal(coded.Data, &data)
	return data.Delivered + " " + coded.Code
}

// What each choice does with a message to a thread that runs a turn, and with every way the app-server takes it.
func TestTurnDriverSendWhileBusy(t *testing.T) {
	const (
		add   = addMethod + ` {"clientUserMessageId":"m","input":[{"text":"hi","text_elements":[],"type":"text"}],"threadId":"a"}`
		steer = steerMethod + ` {"expectedTurnId":"t1","input":[{"text":"hi","text_elements":[],"type":"text"}],"threadId":"a"}`
		start = startMethod + ` {"input":[{"text":"hi","text_elements":[],"type":"text"}],"threadId":"a"}`
		begin = "begin s a"
	)
	fails := func(method string, err error) map[string]error { return map[string]error{method: err} }
	none := map[string]error(nil)
	for _, c := range []struct {
		name  string
		when  codexdaemon.WhenBusy
		fails map[string]error
		want  agentexec.SendOutcome
		err   string // what the error says of the message, and its code
		did   []string
	}{
		{"waits", codexdaemon.Wait, none, agentexec.SendQueued, "", []string{add}},
		{"waits, no queue", codexdaemon.Wait, fails(addMethod, errNo), agentexec.SendDelivered, "", []string{add, steer}},
		{"waits, connection lost", codexdaemon.Wait, fails(addMethod, errGone), 0, "unknown ", []string{add}},
		{"waits, no queue and no turn left", codexdaemon.Wait, map[string]error{addMethod: errNo, steerMethod: errEnded}, agentexec.SendDelivered, "", []string{add, steer, begin, start}},
		{"only waits", codexdaemon.WaitOnly, none, agentexec.SendQueued, "", []string{add}},
		{"only waits, no queue", codexdaemon.WaitOnly, fails(addMethod, errNo), 0, "none codex_refused", []string{add}},
		{"joins", codexdaemon.Join, none, agentexec.SendDelivered, "", []string{steer}},
		{"joins, the turn just ended", codexdaemon.Join, fails(steerMethod, errEnded), agentexec.SendDelivered, "", []string{steer, begin, start}},
		{"joins, refused", codexdaemon.Join, fails(steerMethod, errNever), 0, "none codex_refused", []string{steer}},
		{"joins, another refusal", codexdaemon.Join, fails(steerMethod, errNo), 0, "unknown ", []string{steer}},
		{"joins, written elsewhere", codexdaemon.Join, fails(steerMethod, errBusy), 0, "none codex_writer_busy", []string{steer}},
		{"joins, connection lost", codexdaemon.Join, fails(steerMethod, errGone), 0, "unknown ", []string{steer}},
		{"only joins", codexdaemon.JoinOnly, none, agentexec.SendDelivered, "", []string{steer}},
		{"only joins, the turn just ended", codexdaemon.JoinOnly, fails(steerMethod, errEnded), 0, "unknown ", []string{steer}},
		{"gives way", codexdaemon.GiveWay, none, 0, "", nil},
		{"a plan", codexdaemon.CarryOutPlan, none, 0, "", nil},
	} {
		for _, status := range []string{proto.StatusWorking, proto.StatusBlocked} {
			conn := &sendConn{fails: c.fails}
			got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), codexdaemon.Message{Session: "s", Thread: "a", Now: thread(status, "t1"), ID: "m", Text: "hi", WhenBusy: c.when})
			if got.Outcome != c.want || (err == nil) != (c.want != 0) || delivery(err) != c.err || !slices.Equal(conn.did, c.did) {
				t.Errorf("%s, %s: outcome %v, error %v (%s) after\n%s", c.name, status, got.Outcome, err, delivery(err), strings.Join(conn.did, "\n"))
			}
			if got.Began != slices.Contains(conn.did, begin) {
				t.Errorf("%s: began is %v", c.name, got.Began)
			}
		}
	}
	for when, want := range map[codexdaemon.WhenBusy]error{codexdaemon.GiveWay: codexdaemon.ErrBusy, codexdaemon.CarryOutPlan: codexdaemon.ErrPlanSuperseded} {
		if _, err := codexdaemon.NewTurnDriver(&sendConn{}).Send(t.Context(), codexdaemon.Message{Now: thread(proto.StatusWorking, "t1"), WhenBusy: when}); err != want {
			t.Errorf("a message that must not meet a turn: %v, want %v", err, want)
		}
	}
}

// The turn to join is read from the app-server when the caller does not know it. Unknown there too, nothing is sent.
func TestTurnDriverSendReadsTheTurn(t *testing.T) {
	m := codexdaemon.Message{Thread: "a", Now: thread(proto.StatusWorking, ""), Text: "hi", WhenBusy: codexdaemon.Join}
	conn := &sendConn{runs: "t0"}
	if got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), m); err != nil || got.Outcome != agentexec.SendDelivered ||
		len(conn.did) != 2 || conn.did[0] != "read a" || !strings.HasPrefix(conn.did[1], steerMethod+` {"expectedTurnId":"t0"`) {
		t.Errorf("%+v, %v after %v", got, err, conn.did)
	}
	conn = &sendConn{}
	if _, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), m); delivery(err) != "none codex_busy" || !slices.Equal(conn.did, []string{"read a"}) {
		t.Errorf("no turn known: %v after %v", err, conn.did)
	}
}

// Every field of a request that starts a turn, and nothing for one that is not set.
func TestTurnDriverSendStartsTurn(t *testing.T) {
	plan, policy := codex.ContinuePlan("m-9", "low", []string{"low"}, proto.ModeBypass, true)
	full := codexdaemon.TurnSettings{Model: "m-9", Effort: "low", Policy: policy, Collaboration: &plan, LeavesReadOnly: true}
	message := codexdaemon.Message{Session: "s", Thread: "a", Now: thread(proto.StatusDone, ""), ID: "m",
		Skills: []codexdaemon.Skill{{Name: "review", Path: "/r"}}, Text: "hi", Pictures: []string{"/p.png"}}
	conn := &sendConn{settings: full}
	got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), message)
	if want := (codexdaemon.Answer{Outcome: agentexec.SendDelivered, Began: true, Settings: full, Turn: "t9"}); err != nil || got != want {
		t.Errorf("%+v, %v; want %+v", got, err, want)
	}
	if want := []string{"begin s a", startMethod + ` {"approvalPolicy":"never","collaborationMode":{"mode":"default","settings":{"model":"m-9","reasoning_effort":"low"}},` +
		`"effort":"low","input":[{"name":"review","path":"/r","type":"skill"},{"text":"hi","text_elements":[],"type":"text"},{"path":"/p.png","type":"localImage"}],` +
		`"model":"m-9","sandboxPolicy":{"type":"dangerFullAccess"},"threadId":"a"}`}; !slices.Equal(conn.did, want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(conn.did, "\n"), strings.Join(want, "\n"))
	}

	conn = &sendConn{fails: map[string]error{startMethod: errNo}}
	if got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), codexdaemon.Message{}); !got.Began || !got.Refused || delivery(err) != "unknown " ||
		conn.did[1] != startMethod+` {"input":[],"threadId":""}` {
		t.Errorf("a refused turn: %+v, %v after %v", got, err, conn.did)
	}
	conn = &sendConn{fails: map[string]error{startMethod: errGone}}
	if got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), message); !got.Began || got.Refused || delivery(err) != "unknown " {
		t.Errorf("a lost turn: %+v, %v", got, err)
	}
	conn = &sendConn{bars: codexdaemon.ErrPlanSuperseded}
	if got, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), message); got != (codexdaemon.Answer{}) || err != conn.bars || len(conn.did) != 1 {
		t.Errorf("a barred turn: %+v, %v after %v", got, err, conn.did)
	}
	for when, want := range map[codexdaemon.WhenBusy]string{codexdaemon.Wait: "", codexdaemon.CarryOutPlan: "unknown "} {
		message.WhenBusy = when
		conn = &sendConn{replies: map[string]string{startMethod: `{}`}}
		if _, err := codexdaemon.NewTurnDriver(conn).Send(t.Context(), message); delivery(err) != want {
			t.Errorf("a turn without an id, %v: %v", when, err)
		}
	}
}

// Whatever the app-server answers: a request follows another only when that one surely left nothing in the thread, no
// message takes a way its sender ruled out, and the outcome is that of the last request.
func TestTurnDriverSendRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		when := rapid.SampledFrom([]codexdaemon.WhenBusy{codexdaemon.Wait, codexdaemon.WaitOnly, codexdaemon.Join, codexdaemon.JoinOnly, codexdaemon.GiveWay, codexdaemon.CarryOutPlan}).Draw(t, "when")
		status := rapid.SampledFrom([]string{proto.StatusWorking, proto.StatusBlocked, proto.StatusDone, proto.StatusIdle}).Draw(t, "status")
		conn := &sendConn{runs: rapid.SampledFrom([]string{"", "t0"}).Draw(t, "runs"), fails: map[string]error{}}
		for _, method := range []string{addMethod, steerMethod, startMethod} {
			if err := rapid.SampledFrom([]error{nil, errGone, errEnded, errNo, errNever, errBusy}).Draw(t, method); err != nil {
				conn.fails[method] = err
			}
		}
		busy := status == proto.StatusWorking || status == proto.StatusBlocked
		got, err := codexdaemon.NewTurnDriver(conn).Send(context.Background(), codexdaemon.Message{Thread: "a", Now: thread(status, rapid.SampledFrom([]string{"", "t1"}).Draw(t, "turn")), Text: "hi", WhenBusy: when})
		var sent []string
		for _, did := range conn.did {
			if method, _, _ := strings.Cut(did, " "); strings.Contains(method, "/") {
				sent = append(sent, method)
			}
		}
		for i, method := range sent[:max(len(sent)-1, 0)] {
			if failed := conn.fails[method]; failed == nil || failed == errGone || method == steerMethod && failed != errEnded {
				t.Fatalf("%s followed %s, which ended with %v", sent[i+1], method, failed)
			}
		}
		allowed := map[codexdaemon.WhenBusy][]string{
			codexdaemon.Wait: {addMethod, steerMethod, startMethod}, codexdaemon.WaitOnly: {addMethod},
			codexdaemon.Join: {steerMethod, startMethod}, codexdaemon.JoinOnly: {steerMethod},
		}[when]
		if !busy {
			allowed = []string{startMethod}
		}
		if i := slices.IndexFunc(sent, func(method string) bool { return !slices.Contains(allowed, method) }); i >= 0 || !slices.IsSortedFunc(sent, func(a, b string) int {
			return slices.Index(allowed, a) - slices.Index(allowed, b)
		}) || len(slices.Compact(slices.Clone(sent))) != len(sent) {
			t.Fatalf("sent %v, may send %v", sent, allowed)
		}
		var want agentexec.SendOutcome
		if len(sent) > 0 && conn.fails[sent[len(sent)-1]] == nil {
			want = agentexec.SendDelivered
			if sent[len(sent)-1] == addMethod {
				want = agentexec.SendQueued
			}
		}
		if got.Outcome != want || (err == nil) != (want != 0) {
			t.Fatalf("outcome %v, error %v after %v", got.Outcome, err, sent)
		}
		if len(sent) > 0 && conn.fails[sent[len(sent)-1]] == errGone && delivery(err) != "unknown " {
			t.Fatalf("a lost answer reads %q", delivery(err))
		}
		if got.Began != slices.Contains(sent, startMethod) {
			t.Fatalf("began is %v after %v", got.Began, sent)
		}
	})
}
