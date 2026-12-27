//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchedAgentKnowledge(t *testing.T) {
	ctx := t.Context()
	archive := t.TempDir()
	hub := newFakeHub()
	devs := newFleetDevs()
	devs.add("mac", "Computer")
	hub.hello.Assistant.MachineID = "mac"
	hub.hello.Assistant.Machines = []string{"mac", "work"}
	hub.devices = []Device{{ID: "mac", Home: "/home/u"}, {ID: "work"}}
	hub.hello.KB = &assistantwire.KBSettings{}
	hub.hello.Assistant.WorkMachines = []string{"work"}
	store := &memStore{}
	s := withSettings(t, hub, New(Options{
		Hub: hub, Devices: devs, Store: func() Store { return store },
		Logf: testLogf(t), KB: &knowledge.Options{Dir: archive},
	}))
	t.Cleanup(s.knowledge.End)

	task, err := s.createTodo(ctx, "Cross-project lookup", "", "assistant-session", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, machine := range []string{"mac", "work"} {
		if err := s.linkTodoAgent(ctx, task.ID, machine, "worker", task.Title, "/code/app", "codex"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.guestSet(ctx, "mac", "worker-guest", []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, task.ID, "mac", "worker-guest", task.Title, "/code/app", "codex"); err != nil {
		t.Fatal(err)
	}

	call := func(t *testing.T, machine, session, name string, args map[string]string) proto.ToolResult {
		raw, _ := json.Marshal(args)
		return platformtest.MCPCall(t, ctx, s.NodeRequest, machine, session, name, string(raw), false)
	}
	write := platformtest.ArchiveWriter(archive)

	const query = "synthesis"
	const project = "projects/other-project/agent-notes.md"
	const topic = "topics/release-practices/agent-notes.md"
	find := func(t *testing.T, args map[string]string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentSearch, args)
	}
	read := func(t *testing.T, path string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentRead, map[string]string{"path": path})
	}

	kbtoolstest.AssertWorkerTools(t, platformtest.ToolNames(t, ctx, s.NodeRequest, "mac", "worker", false), agentKnowledgeToolNames)

	t.Run("disabled memory preserves tool discovery and arguments", func(t *testing.T) {
		base := localizedMCPTools(toolsNamed([]string{assistantwire.KBAgentSearch}), s.toolLanguage(ctx))[0]
		kbtoolstest.AssertMemoryOffTools(t, s.Tools(ctx), s.sessionMCPTools(ctx, "mac", "worker", false, false), base)
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "extra": "ignored"}), `{"paths":[],"truncated":false}`)
	})

	t.Run("worker switch without a primary keeps legacy search", func(t *testing.T) {
		old := s.settings(ctx).AgentMemorySearch
		setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = new(true) })
		defer setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = old })
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "extra": "ignored"}), `{"paths":[],"truncated":false}`)
	})
	t.Run("publish, search, read and revoke", func(t *testing.T) {
		write(t, project, "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		write(t, topic, "# Topic synthesis\n- Use a dry run before a rollout.")
		platformtest.AssertToolText(t, find(t, map[string]string{"query": "SYNTHESIS"}), `{"paths":["`+project+`","`+topic+`"],"truncated":false}`)
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)
		platformtest.AssertToolText(t, read(t, project), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		platformtest.AssertToolText(t, read(t, topic), "# Topic synthesis\n- Use a dry run before a rollout.")

		for _, caller := range [][2]string{{"mac", ""}, {"mac", "unlinked"}, {"mac", "worker-guest"}} {
			machine, session := caller[0], caller[1]
			for _, tool := range platformtest.ToolNames(t, ctx, s.NodeRequest, machine, session, false) {
				if slices.Contains(agentKnowledgeToolNames, tool) {
					t.Errorf("%v discovered %s", caller, tool)
				}
			}
			if !call(t, machine, session, assistantwire.KBAgentRead, map[string]string{"path": project}).IsError ||
				!call(t, machine, session, assistantwire.KBAgentSearch, map[string]string{"query": query}).IsError {
				t.Errorf("%v used a private knowledge tool", caller)
			}
		}
		setSettings(t, s, func(v *Settings) { v.AgentBackgroundSearch = new(true) })
		defer setSettings(t, s, func(v *Settings) { v.AgentBackgroundSearch = nil })
		if !call(t, "mac", "unlinked", assistantwire.KBAgentSearch, map[string]string{"query": query}).IsError {
			t.Fatal("background search accepted an unlinked agent")
		}
		// A computer carrying legacy work metadata gets the same agent knowledge tools as a personal computer.
		for _, name := range agentKnowledgeToolNames {
			if !slices.Contains(platformtest.ToolNames(t, ctx, s.NodeRequest, "work", "worker", false), name) {
				t.Errorf("legacy work computer did not discover %s", name)
			}
		}
		platformtest.AssertToolText(t, call(t, "work", "worker", assistantwire.KBAgentRead, map[string]string{"path": project}), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		platformtest.AssertToolText(t, call(t, "work", "worker", assistantwire.KBAgentSearch, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)

	})
	t.Run("worker ownership", func(t *testing.T) {
		old := s.ext
		defer func() { s.ext = old }()
		reader := &kbtoolstest.WorkerReader{}
		s.ext = reader
		reader.Load(t, ctx, s.knowledge, s.toolKB)
		if got := resultText(find(t, map[string]string{"query": query, "scope": "memory"})); strings.Contains(got, "synthesis") {
			t.Fatal(got)
		}
		setSettings(t, s, func(v *Settings) { v.MachineID = "mac"; v.AgentMemorySearch = new(true) })
		write(t, "projects/example/meta.json", `{"slug":"example"}`)
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "mac", SessionID: task.Origin}})
		for _, tc := range []struct {
			origin, space, project        string
			visitor, guest, closed, allow bool
		}{
			{}, {origin: OriginInbox}, {origin: OriginMeeting}, {origin: OriginLarkAgent}, {origin: OriginExtension},
			{origin: OriginUser, visitor: true}, {origin: OriginUser, guest: true}, {origin: OriginUser, space: "other"}, {origin: OriginUser, project: "example", allow: true}, {origin: OriginUser, allow: true}, {origin: OriginUser, closed: true},
		} {
			s.origins.mu.Lock()
			s.origins.m["worker"] = &convOrigin{Visitor: tc.guest, MachineID: "mac", Origin: OriginUser}
			s.origins.m[task.Origin] = &convOrigin{Origin: tc.origin, MachineID: "mac", Visitor: tc.visitor}
			s.origins.mu.Unlock()
			devs.setSessions("mac", []proto.Session{{SessionID: "worker", Space: tc.space, Cwd: "/code"}, {SessionID: task.Origin, Assistant: true, Cwd: "/assistant"}})
			s.todos.mu.Lock()
			s.todos.todos[task.ID].Project = tc.project
			if tc.closed {
				s.todos.todos[task.ID].DoneAt = new(time.Now())
			}
			s.todos.mu.Unlock()
			if tc.allow {
				opening := s.renderMemoryEntries(ctx, s.handOffMemory(ctx, PlanTask{OwnerStarted: true, Title: query, Origin: task.Origin, TodoID: task.ID, Project: tc.project}, "mac"))
				if !strings.Contains(opening, "Shared synthesis") || strings.Contains(opening, "Private synthesis") {
					t.Fatal("unexpected opening", opening)
				}
			}
			got := resultText(call(t, "mac", "worker", assistantwire.KBAgentSearch, map[string]string{"scope": "memory", "query": query}))
			if strings.Contains(got, "memory_status") != tc.allow || strings.Contains(got, "Shared synthesis") != tc.allow || strings.Contains(got, "Private synthesis") {
				t.Fatalf("source %+v: %s", tc, got)
			}
		}
	})
}

func TestHandoffRevokedBeforeNodeStart(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		ctx := t.Context()
		s, f := defaultsHub(t)
		f.mu.Lock()
		f.hello.KB = &assistantwire.KBSettings{}
		f.hello.Assistant.MachineID = "box"
		f.hello.Assistant.Machines = []string{"box"}
		f.mu.Unlock()
		s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
		t.Cleanup(s.knowledge.End)
		reader := &kbtoolstest.WorkerReader{}
		s.ext = reader
		setSettings(t, s, func(v *Settings) { v.MachineID = "box"; v.Main = "owner"; v.AgentMemorySearch = new(true) })
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "box", SessionID: "owner"}})
		reader.Load(t, ctx, s.knowledge, s.toolKB)
		f.answerNodeLoopback(DeviceSessionsList, func(_ string, _ json.RawMessage) (any, error) {
			if revoke && reader.Read.Load() {
				setSettings(t, s, func(v *Settings) { v.AgentMemorySearch = new(false) })
			}
			return map[string]any{"sessions": []proto.Session{{SessionID: "owner", Assistant: true}}}, nil
		})
		task := PlanTask{Title: "synthesis", Prompt: "prepare delivery", Cwd: "/Users/me/code", Machine: "box", Launcher: "claude", Origin: "owner", OwnerStarted: true}
		if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
			t.Fatal(err)
		}
		got := startsOf(f)[0]["prompt"].(string)
		if !reader.Read.Load() || s.workerMemoryEnabled(ctx) == revoke || strings.Contains(got, "Shared synthesis") == revoke || !strings.Contains(got, task.Prompt) {
			t.Fatalf("revoke=%t read=%t enabled=%t shared=%t", revoke, reader.Read.Load(), s.workerMemoryEnabled(ctx), strings.Contains(got, "Shared synthesis"))
		}
	}
}
