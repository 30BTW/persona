package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// A to-do the owner put off to Someday leaves it when its stopped Agent is resumed on it and has the message (#39777),
// and when the owner hands it on to another engine or role and the new Agent is there (#39784). Until then, and when
// nobody took it up, the mark stays as the owner left it.

// healthConv is a conversation of the health space: the owner is asked before it sends an Agent anything.
const healthConv = "health001"

var errNoDirectory = &rpc.Error{Code: "bad_request", Message: "no such directory"}

// Tell also puts a card the app is told of where the tests take theirs from.
func (h *startHub) Tell(event string, v any) error {
	if card, ok := v.(assistantwire.FleetInteraction); ok {
		select {
		case h.ixCh <- card.Interaction:
		default:
		}
	}
	return h.reopenDeadlockHub.Tell(event, v)
}

// failer is what the steps need of a test: *testing.T, or *rapid.T in the property test.
type failer interface {
	Helper()
	Fatal(...any)
	Fatalf(string, ...any)
}

// painted is the fence to-do of one conversation, let go by the Agent that worked on it last, which has stopped.
type painted struct {
	t        *testing.T
	s        *assistant.Service
	database *db.DB
	hub      *startHub
	origin   string
	reopen   func() *assistant.Service // the hub starting again
	agent    string
	sent     int
}

func paintedFence(t *testing.T, origin string) *painted {
	t.Helper()
	database, open, hub := putOffHub(t)
	if err := database.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE todos SET origin = $1 WHERE id = 'todo_fence'`, origin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conversation := func(id, space, cwd string) proto.Session {
		return proto.Session{SessionID: id, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Space: space, Cwd: cwd}
	}
	hub.setSessions("server", conversation("main0001", "", "/home/u/.persona/assistant"), conversation(healthConv, "health", "/home/u/.persona/health"))
	f := &painted{t: t, s: open(), reopen: open, database: database, hub: hub, origin: origin}
	f.stop(t, "painter0", proto.StopUnknown)
	f.call(t, http.MethodPut, "/api/v1/todos/todo_fence/agents/box/painter0", nil)
	f.letGo(t)
	return f
}

func (f *painted) call(t failer, method, path string, body any) []byte {
	t.Helper()
	code, out := resumeHTTPJSON(f.t, f.s, method, path, body)
	if code != http.StatusOK {
		t.Fatalf("%s %s = %d: %s", method, path, code, out)
	}
	return out
}

// stop makes agent the only one on the computer, and stopped.
func (f *painted) stop(t failer, agent string, cause proto.StopCause) {
	t.Helper()
	f.agent = agent
	cwd := "/code/app"
	if f.origin == healthConv {
		cwd = "/home/u/.persona/health/work"
	}
	f.hub.setSessions("box", proto.Session{SessionID: agent, MachineID: "box", Agent: "claude", Launcher: "claude", Title: "Paint",
		Status: proto.StatusOffline, State: proto.StateIdle, Cwd: cwd, UpdatedAt: time.Now().UTC(), Rev: 10,
		Capabilities: &proto.SessionCapabilities{Read: true, StopCause: cause}})
}

type fenceRow struct {
	SomedayUntil *time.Time `json:"someday_until"`
	Agents       []struct {
		SessionID  string     `json:"session_id"`
		LinkedAt   time.Time  `json:"linked_at"`
		ReleasedAt *time.Time `json:"released_at"`
	} `json:"agents"`
}

func (f *painted) read(t failer) fenceRow {
	t.Helper()
	var out struct {
		Todo fenceRow `json:"todo"`
	}
	if err := json.Unmarshal(f.call(t, http.MethodGet, "/api/v1/todos/todo_fence", nil), &out); err != nil {
		t.Fatal(err)
	}
	return out.Todo
}

// working is the Agent that is on the fence, "" for none.
func (f *painted) working(t failer) string {
	t.Helper()
	on := ""
	for _, a := range f.read(t).Agents {
		if a.ReleasedAt == nil {
			on += a.SessionID
		}
	}
	return on
}

// letGo stops the Agent that is on the fence, if one is, and moves it to another to-do and off that: the fence is
// nobody's again, and that Agent the last that worked on it.
func (f *painted) letGo(t failer) {
	t.Helper()
	on := f.working(t)
	if on == "" {
		f.stop(t, f.agent, proto.StopUnknown)
		return
	}
	f.stop(t, on, proto.StopUnknown)
	f.call(t, http.MethodPut, "/api/v1/todos/todo_paint/agents/box/"+on, nil)
	f.call(t, http.MethodDelete, "/api/v1/todos/todo_paint/agents/box/"+on, nil)
	if on := f.working(t); on != "" {
		t.Fatalf("%s is still on the fence", on)
	}
}

// putOff puts the fence off until mark (db.SomedayNoDate: without a date), and takes it back for the zero time.
func (f *painted) putOff(t failer, mark time.Time) {
	t.Helper()
	method, body := http.MethodPut, map[string]any{}
	if mark.IsZero() {
		method = http.MethodDelete
	} else if !mark.Equal(db.SomedayNoDate) {
		body["until"] = mark.Format(time.RFC3339)
	}
	f.call(t, method, "/api/v1/todos/todo_fence/someday", body)
}

// want is that the fence is put off until mark, as stored and as the app reads it, or is not put off for the zero time.
func (f *painted) want(t failer, when string, mark time.Time) {
	t.Helper()
	row, err := f.database.GetTodo(f.t.Context(), "todo_fence")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := f.database.ReadTodoState(f.t.Context(), "todo_fence")
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, served := "someday", f.read(t).SomedayUntil
	if mark.IsZero() {
		lifecycle = "open"
	}
	is := func(got *time.Time) bool { return got == nil && mark.IsZero() || got != nil && got.Equal(mark) }
	if stored.State.Lifecycle != lifecycle || !is(row.SomedayUntil) || !is(served) {
		t.Fatalf("%s the fence is %s, put off until %v, and read as put off until %v; want %s and %v", when, stored.State.Lifecycle,
			row.SomedayUntil, served, lifecycle, mark)
	}
}

// step is what comes of asking for an Agent, and what the owner does before that is known.
type step struct {
	err       error           // the computer's answer to the start
	cause     proto.StopCause // why the Agent stopped: only the owner resumes one they stopped
	declined  bool            // the owner says no to the message
	meanwhile func()          // runs while the start is on its way, or while the owner is asked when they decline
	asked     func()          // runs while the owner is asked
}

func (f *painted) resume(t failer, st step) (string, error) {
	t.Helper()
	f.stop(t, f.agent, st.cause)
	f.hub.start = func() (json.RawMessage, error) {
		if st.meanwhile != nil {
			st.meanwhile()
		}
		if st.err != nil {
			return nil, st.err
		}
		return json.Marshal(map[string]any{"session_id": f.agent})
	}
	done, answered := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(answered)
		seen := map[string]bool{}
		for {
			select {
			case ix := <-f.hub.ixCh:
				if ix.ToolName != "agent_send" && ix.ToolName != "todo_reopen" || seen[ix.ID] {
					continue
				}
				seen[ix.ID] = true
				if st.asked != nil {
					st.asked()
				}
				if st.declined && st.meanwhile != nil {
					st.meanwhile()
				}
				raw, _ := json.Marshal(proto.Resolution{Allow: new(!st.declined)})
				if _, err := f.s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: ix.ID, Answer: raw}); err != nil {
					f.t.Errorf("answer the card: %v", err)
				}
			case <-done:
				return
			}
		}
	}()
	f.sent++
	out, err := runToolOn(f.t, f.s, "server", f.origin, "agent_send", map[string]any{"machine": "box", "session_id": f.agent,
		"text": fmt.Sprintf("Go on with the fence, part %d", f.sent), "resume": true, "resume_why": "it knows the fence", "todo_id": "todo_fence"})
	close(done)
	<-answered
	return out, err
}

// starts is how the start of a new Agent goes.
func (f *painted) starts(st step) {
	f.hub.start = func() (json.RawMessage, error) {
		if st.meanwhile != nil {
			st.meanwhile()
		}
		return nil, st.err
	}
}

// byOwner is the owner handing the fence on to another engine.
func (f *painted) byOwner(t failer, route string) (int, string) {
	t.Helper()
	code, out := resumeHTTPJSON(f.t, f.s, http.MethodPost, route, map[string]any{"launcher": "codex", "prompt": "Go on with the fence"})
	return code, string(out)
}

// byRework is the app doing so by itself, after its Agent's work was sent back too often.
func (f *painted) byRework() error {
	return f.s.ReworkHandoff(f.t.Context(), "todo_fence", "", "codex", "", "", "", "Go on with the fence", "", -1, 0)
}

// The marks these tests put on: with a date, another date, and without one.
var (
	nextYear = time.Now().UTC().AddDate(1, 0, 0).Truncate(time.Second)
	later    = nextYear.AddDate(1, 0, 0)
	noMark   time.Time
)

func eachMark(t *testing.T, test func(t *testing.T, mark time.Time)) {
	t.Run("with a date", func(t *testing.T) { test(t, nextYear) })
	t.Run("without a date", func(t *testing.T) { test(t, db.SomedayNoDate) })
}

const (
	handoffRoute     = "/api/v1/todos/todo_fence/handoff"
	taskHandoffRoute = "/api/v1/tasks/todo_fence/handoffs"
)

func TestResumingThePutOffTodosAgentTakesItOutOfSomeday(t *testing.T) {
	eachMark(t, func(t *testing.T, mark time.Time) {
		for _, origin := range []string{"main0001", healthConv} {
			f := paintedFence(t, origin)
			f.putOff(t, mark)
			asked := false
			out, err := f.resume(t, step{
				asked:     func() { asked = true; f.want(t, "while the owner is asked", mark) },
				meanwhile: func() { f.want(t, "before the Agent has the message", mark) },
			})
			if err != nil || !strings.HasPrefix(out, "Resumed Paint on Box") {
				t.Fatalf("%s resumes the Agent: %q, %v", origin, out, err)
			}
			if asked != (origin == healthConv) {
				t.Fatalf("%s: the owner was asked: %v", origin, asked)
			}
			f.want(t, "after "+origin+" resumed its Agent", noMark)
			if on := f.working(t); on != "painter0" {
				t.Fatalf("the fence is on %q", on)
			}
		}
	})
}

func TestAPutOffTodoStaysInSomedayWhenItsAgentWasNotResumed(t *testing.T) {
	for _, tc := range []struct {
		name, origin, says string
		step               step
		on                 string // the Agent on the fence afterwards
	}{
		{"the owner says no", healthConv, "The user declined on the phone", step{declined: true}, ""},
		{"the owner stopped it", "main0001", "stop cause is user", step{cause: proto.StopUser}, ""},
		{"the computer refuses", "main0001", "no such directory", step{err: errNoDirectory}, ""},
		{"no answer: it may have the message", "main0001", "may have arrived", step{err: context.DeadlineExceeded}, "painter0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachMark(t, func(t *testing.T, mark time.Time) {
				f := paintedFence(t, tc.origin)
				f.putOff(t, mark)
				out, err := f.resume(t, tc.step)
				if err != nil {
					out += err.Error()
				}
				if !strings.Contains(out, tc.says) {
					t.Fatalf("the answer is %q, want %q", out, tc.says)
				}
				f.want(t, "after the Agent was not resumed", mark)
				if on := f.working(t); on != tc.on {
					t.Fatalf("the fence is on %q, want %q", on, tc.on)
				}
			})
		})
	}
}

// Resuming on a to-do whose last start failed reopens it first, which takes it out of Someday; a send that fails puts it back.
func TestAFailedStartStaysInSomedayWhenItsAgentWasNotResumed(t *testing.T) {
	eachMark(t, func(t *testing.T, mark time.Time) {
		f := paintedFence(t, "main0001")
		if _, err := f.database.FailTodo(t.Context(), "todo_fence", "no such launcher", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		f.s = f.reopen()
		for want, meanwhile := range map[time.Time]func(){mark: nil, later: func() { f.putOff(t, later) }} {
			f.putOff(t, mark)
			out, err := f.resume(t, step{err: errNoDirectory, meanwhile: meanwhile})
			if err == nil || !strings.Contains(err.Error(), "no such directory") {
				t.Fatalf("the answer is %q, %v", out, err)
			}
			row, err := f.database.GetTodo(t.Context(), "todo_fence")
			if err != nil || row.StartError != "no such launcher" || row.SomedayUntil == nil || !row.SomedayUntil.Equal(want) {
				t.Fatalf("the fence is %+v, %v; want its failed start, put off until %v", row, err, want)
			}
		}
	})
}

func TestTheOwnersHandOffTakesAPutOffTodoOutOfSomeday(t *testing.T) {
	for name, route := range map[string]string{"of the to-do": handoffRoute, "of the task": taskHandoffRoute} {
		t.Run(name, func(t *testing.T) {
			eachMark(t, func(t *testing.T, mark time.Time) {
				f := paintedFence(t, "main0001")
				f.putOff(t, mark)
				f.starts(step{meanwhile: func() { f.want(t, "before the new Agent is there", mark) }})
				if code, body := f.byOwner(t, route); code != http.StatusOK {
					t.Fatalf("hand on = %d: %s", code, body)
				}
				f.want(t, "after the owner handed it on", noMark)
				if on := f.working(t); on == "" || on == "painter0" {
					t.Fatalf("the fence is on %q", on)
				}
			})
		})
	}
}

func TestAPutOffTodoStaysInSomedayWhenItWasNotHandedOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"the computer refuses the new Agent", errNoDirectory, http.StatusConflict},
		{"no answer: the new Agent may be there", context.DeadlineExceeded, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachMark(t, func(t *testing.T, mark time.Time) {
				f := paintedFence(t, "main0001")
				f.putOff(t, mark)
				f.starts(step{err: tc.err})
				if code, body := f.byOwner(t, handoffRoute); code != tc.code {
					t.Fatalf("hand on = %d, want %d: %s", code, tc.code, body)
				}
				f.want(t, "after the new Agent did not start", mark)
			})
		})
	}
	t.Run("after rework the app changes the model by itself", func(t *testing.T) {
		eachMark(t, func(t *testing.T, mark time.Time) {
			f := paintedFence(t, "main0001")
			f.putOff(t, mark)
			f.starts(step{})
			if err := f.byRework(); err != nil {
				t.Fatal(err)
			}
			f.want(t, "after an automatic start", mark)
			if on := f.working(t); on == "" || on == "painter0" {
				t.Fatalf("the fence is on %q", on)
			}
		})
	})
}

// The owner puts the fence off while an Agent is on its way: that is newer than what they asked for before, also when the
// date is the one it had.
func TestAMarkPutOnWhileTheAgentIsOnItsWayStays(t *testing.T) {
	for name, before := range map[string]time.Time{"put off again": db.SomedayNoDate, "put off for the first time": noMark} {
		t.Run(name, func(t *testing.T) {
			eachMark(t, func(t *testing.T, mark time.Time) {
				f := paintedFence(t, healthConv)
				again := func() { f.putOff(t, mark) }
				for when, st := range map[string]step{"while the owner was asked": {asked: again}, "while it resumed": {meanwhile: again}} {
					f.putOff(t, before)
					if out, err := f.resume(t, st); err != nil || !strings.HasPrefix(out, "Resumed Paint on Box") {
						t.Fatalf("resume = %q, %v", out, err)
					}
					f.want(t, "put off "+when, mark)
					f.letGo(t)
				}
				f.putOff(t, before)
				f.starts(step{meanwhile: again})
				if code, body := f.byOwner(t, handoffRoute); code != http.StatusOK {
					t.Fatalf("hand on = %d: %s", code, body)
				}
				f.want(t, "put off while the new Agent started", mark)
			})
		})
	}
}

// Whatever the owner and the app do in a row, the fence is put off exactly until the mark the owner put on last, unless
// an Agent they asked for took it up since. mark below is that rule on its own.
func TestSomedayFollowsTheOwnerThroughResumesAndHandOffs(t *testing.T) {
	f := paintedFence(t, healthConv)
	marks := rapid.SampledFrom([]time.Time{db.SomedayNoDate, nextYear, later, noMark})
	rapid.Check(t, func(rt *rapid.T) {
		f.letGo(rt)
		f.putOff(rt, noMark)
		mark := noMark
		for i := range rapid.IntRange(1, 6).Draw(rt, "steps") {
			act := rapid.SampledFrom([]string{"put off", "resume", "decline", "hand on", "hand on the task", "automatic start"}).Draw(rt, "act")
			if act == "put off" {
				mark = marks.Draw(rt, "mark")
				f.putOff(rt, mark)
				f.want(rt, fmt.Sprintf("step %d, put off:", i), mark)
				continue
			}
			f.letGo(rt)
			var st step
			answer := rapid.SampledFrom([]string{"yes", "refused", "none"}).Draw(rt, "answer")
			switch answer {
			case "refused":
				st.err = errNoDirectory
			case "none":
				st.err = context.DeadlineExceeded
			}
			newer := rapid.Bool().Draw(rt, "put off meanwhile")
			if newer {
				put := marks.Draw(rt, "newer mark")
				st.meanwhile = func() { f.putOff(rt, put); mark = put }
			}
			taken := answer == "yes" && !newer
			switch act {
			case "resume", "decline":
				st.declined = act == "decline"
				taken = taken && !st.declined
				_, _ = f.resume(rt, st)
			case "hand on", "hand on the task":
				f.starts(st)
				f.byOwner(rt, map[string]string{"hand on": handoffRoute, "hand on the task": taskHandoffRoute}[act])
			default:
				taken = false
				f.starts(st)
				_ = f.byRework()
			}
			if on := f.working(rt); act != "decline" && answer == "yes" && on == "" {
				rt.Fatalf("step %d, %s: no Agent is on the fence", i, act)
			}
			if taken {
				mark = noMark
			}
			f.want(rt, fmt.Sprintf("step %d, %s, answer %s, put off meanwhile %v:", i, act, answer, newer), mark)
		}
	})
}
