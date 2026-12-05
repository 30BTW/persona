package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the owner said is the ownerwords component's (#22076, #22324, #22393); here it is wired up, with the Service as its host.

// ownerWords is the queue of the owner's words (ownerwords) with this service as its host; it holds no state.
func (s *Service) ownerWords() ownerwords.Words { return ownerwords.New(s) }

// noteOwnerAgentInput records a message the owner sent an Agent, when ownerwords.AgentInput says it is one to keep, with
// the send's clientMsgID ("" without one), and queues it in a counted background write with the Agent's tab, directory
// and title when the manager knows it (never a health-space session's).
func (s *Service) noteOwnerAgentInput(ref SessionRef, text, inputSource, clientMsgID string, at time.Time) {
	detail, at, ok := ownerwords.AgentInput(text, inputSource, clientMsgID, at)
	if !ok || ref.MachineID == "" || ref.SessionID == "" {
		return
	}
	s.workEventAt(ref.MachineID, ref.SessionID, source.OwnerInputEvent, at, detail)
	if c, ok := s.nodeSession(ref.MachineID, ref.SessionID); !ok || runSpace(c) != SpaceHealth {
		send := utteranceadapt.Record{At: at, Machine: ref.MachineID, Session: ref.SessionID, Text: strings.TrimSpace(text), TabTitle: c.RenamableTabName(), Directory: c.Cwd, ConversationTitle: ownTitle(c)}
		s.startEventWrite(func() { s.ownerWords().AgentSend(context.Background(), send, clientMsgID) })
	}
}

// ownerWordsHost is source.Host and triage.Host: the Service's platform.Base and what only the assistant answers.
type ownerWordsHost struct{ *Service }

func (h ownerWordsHost) Canonical(id string) string             { return h.canonical(id) }
func (h ownerWordsHost) PurposeModel(id string) *ai.Client      { return h.purposeModel(id) }
func (h ownerWordsHost) TasksKernelOn(ctx context.Context) bool { return h.tasksKernelEnabled(ctx) }

// CreateTask is task_create's create path, with the triage's id for the task.
func (h ownerWordsHost) CreateTask(ctx context.Context, id, title, notes, project string) error {
	row := h.newTaskTodoRow(ctx, id, title, notes, "", "", project, "", "", "")
	row.ItemType = db.ItemTypeTask
	_, err := h.insertTodo(ctx, row)
	return err
}

func (h ownerWordsHost) PersonaConversations(ctx context.Context, since time.Time) []proto.Session {
	list, main := h.conversations(ctx, true, "")
	out := list[:0]
	for _, c := range list {
		if (c.UpdatedAt.IsZero() || !c.UpdatedAt.Before(since)) && runSpace(c) != SpaceHealth {
			c.Title = conversationName(c, main)
			out = append(out, c)
		}
	}
	return out
}

func (h ownerWordsHost) AgentSessions(machine string, since time.Time) []proto.Session {
	fm, known := h.fleetMachine(machine) // not under the devices' lock, where the filter runs
	rows, _ := h.nodeSessionsWhere(machine, func(c *proto.Session) bool {
		return !assistantRow(*c, fm, known) && !c.IsSubagent && !c.LogicalPlaceholder && !c.IsDeleted() &&
			(c.UpdatedAt.IsZero() || !c.UpdatedAt.Before(since)) && runSpace(*c) != SpaceHealth
	})
	return rows
}

// OwnersOwn: a call from one of the owner's own conversations: not a guest, none that writes to other people, never
// the hub's own run (which names no conversation).
func (h ownerWordsHost) OwnersOwn(ctx context.Context) bool {
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	_, guest, err := h.guestOf(ctx, c.machine, c.conversation)
	return c.conversation != "" && !isOutwardReader(ctx) && err == nil && !guest
}

// assistantRow: c is an assistant conversation, by its flag or fm's directory (the devices' rows do not mark them).
func assistantRow(c proto.Session, fm fleetMachine, known bool) bool {
	return c.Assistant || known && fm.isAssistant(c)
}
