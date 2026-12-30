package book

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A done report counts only for the Agent and turn that produced it, and only for shells started before the report.
func TestTaskReportedDoneIsTheRoundsOwn(t *testing.T) {
	at := time.Now().UTC()
	agentA := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateWorking, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "b1", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}}
	agentB := proto.Session{MachineID: "box", SessionID: "s2", Status: proto.StatusDone, State: proto.StateWorking, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "b2", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}}
	report := func(kind, machine, session string, reportAt, updated time.Time) Todo {
		return Todo{Supervision: &Supervision{UpdatedAt: updated,
			Progress: &TaskProgress{Kind: kind, Text: "done", At: reportAt, Machine: machine, Session: session}}}
	}
	if _, ok := TaskReportedDone(report("done", "box", "s1", at, at.Add(-time.Minute)), agentA); !ok {
		t.Fatal("a done report from the same Agent after the supervision last changed is this round's")
	}
	if _, ok := TaskReportedDone(report("done", "box", "s1", at, at.Add(time.Minute)), agentA); ok {
		t.Fatal("a review or rework after the report starts another round")
	}
	if _, ok := TaskReportedDone(report("progress", "box", "s1", at, at.Add(-time.Minute)), agentA); ok {
		t.Fatal("a progress report is no done report")
	}
	if _, ok := TaskReportedDone(report("done", "box", "s1", at, at.Add(-time.Minute)), agentB); ok {
		t.Fatal("another Agent must not inherit Agent A's done report")
	}
	if _, ok := TaskReportedDone(report("done", "", "", at, at.Add(-time.Minute)), agentA); ok {
		t.Fatal("an unattributed done report must not settle any Agent")
	}
	reopened := report("done", "box", "s1", at, at.Add(-time.Minute))
	later := at.Add(time.Second)
	reopened.ReopenedAt = &later
	if _, ok := TaskReportedDone(reopened, agentA); ok {
		t.Fatal("the task opened again after the report")
	}
	if _, ok := TaskReportedDone(Todo{}, agentA); ok {
		t.Fatal("a task without supervision has no done report")
	}
	done := report("done", "box", "s1", at, at.Add(-time.Minute))
	if !TaskAgentSettledIn(done, []proto.Session{agentA}, agentA) {
		t.Fatal("Agent A's done report settles its own pre-report moved shell")
	}
	if TaskAgentSettledIn(done, []proto.Session{agentA, agentB}, agentB) {
		t.Fatal("Agent A's done report must not settle Agent B's moved shell")
	}
	afterReport := agentA
	afterReport.Background = []proto.BackgroundTask{{ID: "b3", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(time.Second)}}
	if TaskAgentSettledIn(done, []proto.Session{afterReport}, afterReport) {
		t.Fatal("a shell started after the done report must not be settled by the earlier report")
	}
}

func TestSupersededAgents(t *testing.T) {
	now := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	todo := handedOver(now)
	offline := proto.Session{MachineID: "box", SessionID: "old", Status: proto.StatusOffline, State: proto.StateOffline}
	idle := proto.Session{MachineID: "box", SessionID: "new", Status: proto.StatusIdle, State: proto.StateIdle}
	oldUnknown := proto.Session{MachineID: "box", SessionID: "old", SourceKind: proto.SourceRuntime,
		Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now.Add(-15 * time.Hour)}
	withUnknown := func(edit func(*proto.Session)) []proto.Session {
		c := oldUnknown
		edit(&c)
		return []proto.Session{c, idle}
	}
	latest := todo.Agents[1].LinkedAt
	newOffline := idle
	newOffline.Status, newOffline.State = proto.StatusOffline, proto.StateOffline
	oldIdle := offline
	oldIdle.Status, oldIdle.State = proto.StatusIdle, proto.StateIdle
	laterUnknown := oldUnknown
	laterUnknown.SessionID = "later"
	withLaterUnknown := handedOver(now)
	withLaterUnknown.Agents = append(withLaterUnknown.Agents, TodoAgent{MachineID: "box", SessionID: "later", LinkedAt: now})
	released := handedOver(now)
	at := now
	released.Agents[1].ReleasedAt = &at
	lone := Todo{ID: "t", Agents: todo.Agents[:1]}
	for _, c := range []struct {
		name   string
		todo   Todo
		agents []proto.Session
		want   string
	}{
		{"old offline, new listed", todo, []proto.Session{offline, idle}, "old"},
		{"old no longer listed, new listed", todo, []proto.Session{idle}, "old"},
		{"both offline: no takeover to follow", todo, []proto.Session{offline, newOffline}, ""},
		{"old still live: two agents", todo, []proto.Session{oldIdle, idle}, ""},
		{"the later one released", released, []proto.Session{offline, idle}, ""},
		{"a lone offline agent", lone, []proto.Session{offline}, ""},
		{"a lone unknown runtime agent", lone, []proto.Session{oldUnknown}, ""},
		{"unknown runtime last updated before takeover", todo, []proto.Session{oldUnknown, idle}, "old"},
		{"unknown runtime last updated at takeover", todo, withUnknown(func(c *proto.Session) { c.UpdatedAt = latest }), "old"},
		{"unknown runtime updated after takeover", todo, withUnknown(func(c *proto.Session) { c.UpdatedAt = latest.Add(time.Second) }), ""},
		{"unknown runtime without a state", todo, withUnknown(func(c *proto.Session) { c.State = "" }), "old"},
		{"unknown runtime with a working state", todo, withUnknown(func(c *proto.Session) { c.State = proto.StateWorking }), ""},
		{"unknown runtime with a host", todo, withUnknown(func(c *proto.Session) { c.Host = "herdr" }), ""},
		{"unknown runtime with a pane", todo, withUnknown(func(c *proto.Session) { c.PaneID = "pane-1" }), ""},
		{"unknown runtime starting", todo, withUnknown(func(c *proto.Session) { c.Starting = true }), ""},
		{"unknown runtime with a pending interaction", todo, withUnknown(func(c *proto.Session) { c.PendingInteractions = 1 }), ""},
		{"unknown runtime with background work", todo, withUnknown(func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{Kind: "shell"}}
		}), ""},
		{"hostless unknown joined after a live agent", withLaterUnknown, []proto.Session{oldIdle, newOffline, laterUnknown}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for k := range SupersededAgents(c.todo, c.agents) {
				got = append(got, k[1])
			}
			if strings.Join(got, ",") != c.want {
				t.Errorf("superseded %v, want %q", got, c.want)
			}
		})
	}
}

func handedOver(now time.Time) Todo {
	return Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 40}, Agents: []TodoAgent{
		{MachineID: "box", SessionID: "old", LinkedAt: now.Add(-20 * time.Hour)},
		{MachineID: "box", SessionID: "new", LinkedAt: now.Add(-2 * time.Hour)},
	}}
}
