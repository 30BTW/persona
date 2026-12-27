package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
)

// toolQuestions answers the tools' ports and notes what they were asked, in order.
type toolQuestions struct {
	asked                []string
	limited, scope, page error
	compact, followups   bool
}

func (q *toolQuestions) call(c *Component) platformtest.ToolCaller {
	ask := func(what, machine, self string) { q.asked = append(q.asked, what+" "+machine+" "+self) }
	return platformtest.RegisterTools(NewToolModule(c, ToolPorts{
		Limited: func(_ context.Context, machine, self string) error { ask("limited", machine, self); return q.limited },
		Compact: func(_ context.Context, machine, self string) bool { ask("compact", machine, self); return q.compact },
		FollowupAllowed: func(_ context.Context, machine, self string) bool {
			ask("follow-ups", machine, self)
			return q.followups
		},
		ListScope: func(_ context.Context, self string, args json.RawMessage) (string, spaceprofile.ListScope, error) {
			ask("scope", string(args), self)
			return "", spaceprofileadapt.DefaultScope(""), q.scope
		},
		CallerSpace:  func(_ context.Context, self string) string { ask("space", "", self); return "" },
		WritablePage: func(_ context.Context, machine, _, page string) error { ask("page", machine, page); return q.page },
	}))
}

func (q *toolQuestions) tasks(c *Component) []string {
	sc := c.LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	var ids []string
	for _, t := range sc.Tasks {
		if t.ID == "task_page" || t.ID == "task_plain" {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// unboundPages are dashboards that only hear of a deleted routine.
type unboundPages struct{ PageRoutines }

func (unboundPages) Unbound(context.Context, string) {}

func newToolComponent(t *testing.T) *Component {
	c := newTestServiceST(t, newFakeHubST())
	c.pages = unboundPages{}
	sc := c.LoadSchedule(t.Context())
	sc.Mu.Lock()
	sc.Tasks = append(sc.Tasks, Task{ID: "task_page", Title: "board", PageID: "pg_1"}, Task{ID: "task_plain", Title: "plain"})
	sc.Mu.Unlock()
	return c
}

// A conversation the dispatch policy limits changes nothing and is asked nothing else; the tools that only read or
// report on their own run do not ask the policy.
func TestToolsAskTheDispatchPolicyFirst(t *testing.T) {
	c := newToolComponent(t)
	q := &toolQuestions{limited: errors.New("limited")}
	call := q.call(c)
	for _, name := range []string{"schedule_routine", "schedule_followup", "delete_routine", "cancel_followup"} {
		q.asked = nil
		if _, err := call(t.Context(), "m", "s", name, `{"id":"task_plain"}`); err != q.limited || !slices.Equal(q.asked, []string{"limited m s"}) {
			t.Errorf("%s: %v, asked %q", name, err, q.asked)
		}
	}
	for _, name := range []string{"schedule_state_set", ScheduleRunQuietTool, "list_followups"} {
		q.asked = nil
		if _, err := call(t.Context(), "m", "s", name, `{}`); err == q.limited || slices.Contains(q.asked, "limited m s") {
			t.Errorf("%s asked the policy: %v, %q", name, err, q.asked)
		}
	}
	if got := q.tasks(c); len(got) != 2 {
		t.Fatalf("tasks left: %v", got)
	}
}

func TestDeleteAsksTheDashboardLast(t *testing.T) {
	c := newToolComponent(t)
	q := &toolQuestions{page: errors.New("another conversation keeps this page")}
	call := q.call(c)
	if _, err := call(t.Context(), "m", "s", "delete_routine", `{"id":"task_page"}`); err != q.page || len(q.tasks(c)) != 2 {
		t.Fatalf("%v, tasks %v", err, q.tasks(c))
	}
	if want := []string{"limited m s", "space  s", "page m pg_1"}; !slices.Equal(q.asked, want) {
		t.Fatalf("asked %q, want %q", q.asked, want)
	}
	q.page, q.asked = nil, nil
	if text, err := call(t.Context(), "m", "s", "cancel_followup", `{"id":"task_plain"}`); err != nil || text != "Cancelled." || len(q.asked) != 2 {
		t.Fatalf("a task without a dashboard: %q %v, asked %q", text, err, q.asked)
	}
	if text, err := call(t.Context(), "m", "s", "delete_routine", `{"id":"task_page"}`); err != nil || text != "Deleted." || len(q.tasks(c)) != 0 {
		t.Fatalf("%q %v, tasks %v", text, err, q.tasks(c))
	}
	if _, err := call(t.Context(), "m", "s", "delete_routine", `{"id":"task_page"}`); err == nil || err.Error() != `no task "task_page"` {
		t.Fatal(err)
	}
}

func TestCompactRoutineTakesFollowups(t *testing.T) {
	q := &toolQuestions{}
	call := q.call(newToolComponent(t))
	answer := func(args string) string {
		_, err := call(t.Context(), "m", "", "schedule_routine", args)
		if err == nil {
			t.Fatalf("%s was scheduled", args)
		}
		return err.Error()
	}
	const mixed = `{"at":"30m","time":7}` // the compact surface refuses the mix; a routine alone reads only the time
	const combined = "schedule_routine: time cannot be combined with advanced follow-up options"
	if got := answer(mixed); got == combined {
		t.Error("an ordinary conversation got the compact tool")
	}
	q.compact = true
	if got := answer(mixed); got != combined {
		t.Errorf("a compact conversation got the ordinary tool: %s", got)
	}
	if got := answer(`{"at":"30m"}`); got == "prompt is required" {
		t.Error("a hidden follow-up reached the schedule")
	}
	q.followups = true
	if got := answer(`{"at":"30m"}`); got != "prompt is required" {
		t.Errorf("an allowed follow-up: %s", got)
	}
}

func TestListTakesItsScope(t *testing.T) {
	q := &toolQuestions{scope: errors.New("invalid scope")}
	call := q.call(newToolComponent(t))
	if _, err := call(t.Context(), "m", "s", "list_followups", `{"scope":"x"}`); err != q.scope || !slices.Equal(q.asked, []string{`scope {"scope":"x"} s`}) {
		t.Fatalf("%v, asked %q", err, q.asked)
	}
	q.scope = nil
	if text, err := call(t.Context(), "m", "s", "list_followups", `{}`); err != nil || !strings.HasPrefix(text, "Scheduled tasks (") {
		t.Fatalf("%q %v", text, err)
	}
}
