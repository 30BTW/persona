package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var agentKnowledgeToolNames = []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}

// NotesEnabled reports whether dispatched Agents get the owner's working rules; unset is off.
func (v Settings) NotesEnabled() bool { return settings.BoolOn(v.AgentNotesDispatch) }

func isPrivateKnowledgeTool(name string) bool {
	return knowledge.IsFolderTool(name) || slices.Contains(agentKnowledgeToolNames, name)
}

// Discovery and direct calls both require an open task link.
func (s *Service) agentKnowledgeAllowed(ctx context.Context, machine, session string) bool {
	_, linked := s.taskOf(ctx, s.canonical(machine), session)
	return linked && machine != "" && session != "" && s.knowledge.On(ctx)
}

func (s *Service) agentKnowledgeDestination(ctx context.Context, machine string) bool {
	// Current hubs have one fleet. Older peers can still name legacy work destinations.
	return machine != "" && s.knowledge.On(ctx) && !s.machinePending(ctx, machine) &&
		!slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) withAgentNotes(ctx context.Context, m Device, cwd, todoID string, named []string, prompt string) string {
	if todo, _ := s.todoNow(todoID); s.agentKnowledgeDestination(ctx, m.ID) && s.visitorTodo(ctx, todoID) == "" { // its project's note counts as named; a visitor's Agent gets none
		return s.knowledge.AppendAgentNotes(ctx, m, cwd, todo.Project, named, settings.AgentNotesDispatchBudget(s.settings(ctx).AgentNotesDispatchBytes), repoLookup, prompt)
	}
	return prompt
}

func (s *Service) workerMemoryEnabled(ctx context.Context) bool {
	reader, ok := any(s.ext).(interface{ PrimaryMemoryConfigured() bool })
	return ok && settings.BoolOn(s.settings(ctx).AgentMemorySearch) && reader.PrimaryMemoryConfigured()
}

func (s *Service) agentMemorySearch(machine, session string) knowledge.MemorySearch {
	return kbtools.NewWithSync(kbToolsHost{s}, s.ext, kbtools.WithSessionPlaces(s.memorySessionPlaces), kbtools.WithWorkerCrossProjectSearch(func(ctx context.Context) bool { return settings.BoolOn(s.settings(ctx).AgentMemoryCrossProject) })).WorkerSearch(func(ctx context.Context) (string, string) {
		cfg := s.settings(ctx)
		if !settings.BoolOn(cfg.AgentMemorySearch) || !s.agentKnowledgeDestination(ctx, machine) || !s.canReadPersonalMemory(ctx, machine, session) {
			return "", ""
		}
		t, linked := s.taskOf(ctx, s.canonical(machine), session)
		worker, known := s.origins().Of(ctx, session)
		if !linked || !known || worker.Visitor() ||
			t.DoneAt != nil || t.CancelledAt != nil || t.AgentAborted(s.canonical(machine), session) || t.InboxItem != "" {
			return "", ""
		}
		origin, known := s.origins().Of(ctx, t.Origin)
		owner := !origin.Noted() && t.Origin == cfg.Main || origin.Noted() && !origin.Visitor() && slices.Contains([]string{conversationhistory.OriginUser, conversationhistory.OriginChannel}, origin.Kind())
		if !known || !owner || s.visitorTodo(ctx, t.ID) != "" || s.outwardReader(ctx, machine, t.Origin) {
			return "", ""
		}
		space, known := s.callerSpaceKnown(ctx, machine, session, true)
		source := s.conversationSpaces(ctx, []string{t.Origin})[t.Origin]
		if !known || space != "" || !source.known || source.space != "" {
			return "", ""
		}
		return t.ID, t.Project
	}, s.logf)
}
