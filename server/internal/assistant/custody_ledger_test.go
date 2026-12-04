//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// custodyWorld is a manager whose main conversation is "main", with a space "trip" whose lead is "lead" and whose
// member conversations are "research" and "writing", and a conversation "loner" in no space. Agents started before
// the custody table existed resolve through the older records: the subagent index and a to-do's supervision.
func custodyWorld(t *testing.T) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main", []string{"writing"} }) // a direction lead is no space's
	spaceSupervised(s, "trip", "lead")
	var rows []proto.Session
	for _, id := range []string{"main", "research", "writing", "lead", "loner"} {
		rows = append(rows, proto.Session{MachineID: "server", SessionID: id, Assistant: true})
	}
	f.setSessions("server", rows...)
	s.convSpaces.mu.Lock()
	for _, id := range []string{"research", "writing", "lead"} {
		s.convSpaces.learnLocked(id, "trip")
	}
	s.convSpaces.mu.Unlock()
	ctx := context.Background()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.recordSubagentLink("box", "by-main", "server", "main", proto.SubagentOriginA2A)
	s.recordSubagentLink("box", "by-research", "server", "research", proto.SubagentOriginDispatch)
	s.recordSubagentLink("box", "helper", "box", "by-research", proto.SubagentOriginSpawned)
	s.recordSubagentLink("box", "by-lead", "server", "lead", proto.SubagentOriginA2A)
	s.recordSubagentLink("box", "by-loner", "server", "loner", proto.SubagentOriginDispatch)
	s.todos.mu.Lock()
	s.todos.todos["todo_w"] = &Todo{ID: "todo_w", Title: "Draft the itinerary", Origin: "writing",
		Supervision: &Supervision{Supervisor: "writing"}}
	s.todos.activeBySession[[2]string{"box", "by-writing"}] = "todo_w"
	s.todos.mu.Unlock()
	return s
}

// spaceSupervised makes lead the conversation space's configuration names as its supervisor (spaceprofile).
func spaceSupervised(s *Service, space, lead string) {
	s.trackReg.mu.Lock()
	defer s.trackReg.mu.Unlock()
	s.trackReg.list, s.trackReg.at = append(s.builtinTracks(), trackEntry{Slug: space, Config: assistantwire.TrackKindConfig{
		Supervision: "leaders"}, Override: []byte(`{"supervisor":"` + lead + `"}`)}), time.Now()
}

func custodyNames(levels []custodyadapt.Record) []string {
	out := make([]string, 0, len(levels))
	for _, l := range levels {
		name := l.Kind + ":" + l.Session
		if l.Machine != "" {
			name = l.Kind + ":" + l.Machine + "/" + l.Session
		}
		out = append(out, name)
	}
	return out
}

func TestCustodyChainClimbsToMainThroughTheSpaceLead(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	for _, tc := range []struct {
		agent string
		want  []string
	}{
		{"by-main", []string{"main:main"}},
		{"by-research", []string{"session:research", "lead:lead", "main:main"}},
		{"helper", []string{"agent:box/by-research", "session:research", "lead:lead", "main:main"}},
		{"by-lead", []string{"lead:lead", "main:main"}},
		{"by-loner", []string{"session:loner", "main:main"}},
		{"by-writing", []string{"session:writing", "lead:lead", "main:main"}}, // a to-do's agent: its supervisor
		{"started-by-hand", nil},
	} {
		if got := custodyNames(s.custodyLevels(ctx, "box", tc.agent)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: chain %v, want %v", tc.agent, got, tc.want)
		}
	}
}

// The user's rule (2026-12-02): a conversation covers only the agents it started itself; the space's lead covers every
// conversation's and every agent in its space; main covers everything.
func TestCustodyCoversTheDispatcherTheSpaceLeadAndMain(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name                  string
		callerMachine, caller string
		agent                 string
		want                  bool
	}{
		{"the dispatching conversation", "", "research", "by-research", true},
		{"the dispatching conversation over its agent's helper", "", "research", "helper", true},
		{"the helper's parent agent", "box", "by-research", "helper", true},
		{"the space lead over a member's agent", "", "lead", "by-research", true},
		{"the space lead over a to-do's agent", "", "lead", "by-writing", true},
		{"another member of the space", "", "writing", "by-research", false},
		{"a member over the lead's own agent", "", "research", "by-lead", false},
		{"the space lead over a conversation in no space", "", "lead", "by-loner", false},
		{"main over any agent", "", "main", "by-research", true},
		{"main over an agent no record names", "", "main", "started-by-hand", true},
		{"a conversation over an agent no record names", "", "research", "started-by-hand", false},
	} {
		if got := s.custodyCovers(ctx, tc.callerMachine, tc.caller, "box", tc.agent); got != tc.want {
			t.Errorf("%s: covers %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A to-do's agents follow its supervisor: a move to the space's lead moves the chain without a custody write.
func TestCustodyFollowsATodosSupervisorMove(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	s.todos.mu.Lock()
	s.todos.todos["todo_w"].Supervision.Supervisor = "lead"
	s.todos.mu.Unlock()
	if got, want := custodyNames(s.custodyLevels(ctx, "box", "by-writing")), []string{"lead:lead", "main:main"}; !slices.Equal(got, want) {
		t.Errorf("chain %v, want %v", got, want)
	}
	if s.custodyCovers(ctx, "", "writing", "box", "by-writing") {
		t.Error("the conversation that gave the task away still covers its agent")
	}
}

// Every launch path's record and a to-do link also write the custody table; a stored record is read before the older
// ones, and a to-do's agent still answers to the to-do's supervisor.
func TestCustodyIsRecordedBesideEveryLaunchRecord(t *testing.T) {
	database := todoTestDB(t)
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, database)
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "research", Assistant: true})
	ctx := context.Background()
	s.recordSubagentLink("box", "by-research", "server", "research", proto.SubagentOriginDispatch)
	s.recordSubagentLink("box", "helper", "box", "by-research", proto.SubagentOriginSpawned)
	s.recordA2ASubagent(&a2aTask{A2ARow: db.A2ARow{ID: "task_1", TargetMachine: "box", TargetSession: "by-main",
		SourceMachine: "server", SourceSession: "main"}, a2aBody: a2aBody{Launch: &a2aLaunch{}}})
	for _, tc := range []struct {
		agent, kind, parentMachine, parent, origin, task string
	}{
		{"by-research", db.CustodyParentConversation, "server", "research", proto.SubagentOriginDispatch, ""},
		{"helper", db.CustodyParentAgent, "box", "by-research", proto.SubagentOriginSpawned, ""},
		{"by-main", db.CustodyParentConversation, "server", "main", proto.SubagentOriginA2A, "task_1"},
	} {
		got, err := database.Custody(ctx, "box", tc.agent)
		if err != nil || got == nil || got.ParentKind != tc.kind || got.ParentMachine != tc.parentMachine ||
			got.ParentSession != tc.parent || got.Origin != tc.origin || got.A2ATaskID != tc.task {
			t.Errorf("%s: stored %+v, %v", tc.agent, got, err)
		}
	}
	// A stored record wins over the subagent index: a transfer names the new parent.
	if err := database.PutCustody(ctx, db.CustodyRow{ChildMachine: "box", ChildSession: "by-research",
		ParentKind: db.CustodyParentConversation, ParentSession: "main"}); err != nil {
		t.Fatal(err)
	}
	if got, want := custodyNames(s.custodyLevels(ctx, "box", "helper")), []string{"agent:box/by-research", "main:main"}; !slices.Equal(got, want) {
		t.Errorf("chain after the transfer %v, want %v", got, want)
	}
}
