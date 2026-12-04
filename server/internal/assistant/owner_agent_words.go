package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the owner said lives in ownerwords/source (#22076, #22324): here the owner's app sends to Agents are recorded,
// and the component wired up, its tool registered through the kernel and its host the Service.

// ownerWords is the queue of the owner's words (ownerwords) with this service as its host; it holds no state.
func (s *Service) ownerWords() ownerwords.Words { return ownerwords.New(s) }

// noteOwnerAgentInput records a message the owner sent an Agent, when source.OwnerInput says it is one to keep, with
// the send's clientMsgID ("" without one), and queues it in a counted background write with the Agent's tab, directory
// and title when the manager knows it (never a health-space session's).
func (s *Service) noteOwnerAgentInput(ref SessionRef, text, inputSource, clientMsgID string, at time.Time) {
	detail, ok := source.OwnerInput(text, inputSource)
	if !ok || ref.MachineID == "" || ref.SessionID == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()
	s.workEventAt(ref.MachineID, ref.SessionID, source.OwnerInputEvent, at, ownerwords.WithClientMsgID(detail, clientMsgID))
	if c, ok := s.nodeSession(ref.MachineID, ref.SessionID); !ok || runSpace(c) != SpaceHealth {
		send := utteranceadapt.Record{At: at, Machine: ref.MachineID, Session: ref.SessionID, Text: strings.TrimSpace(text), TabTitle: c.RenamableTabName(), Directory: c.Cwd, ConversationTitle: ownTitle(c)}
		s.startEventWrite(func() { s.ownerWords().AgentSend(context.Background(), send, clientMsgID) })
	}
}

type ownerWordsModule struct{ s *Service }

func (ownerWordsModule) Name() seam.ModuleName    { return seam.NewModuleName("owner-words") }
func (m ownerWordsModule) Register(k seam.Kernel) { k.Tool(source.New(ownerWordsHost{m.s}).Tool()) }

// ownerWordsHost is source.Host: the Service's platform.Base and what only the assistant answers.
type ownerWordsHost struct{ *Service }

func (h ownerWordsHost) Canonical(id string) string { return h.canonical(id) }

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

func (h ownerWordsHost) OwnerAppInputs(ctx context.Context, since time.Time, each func(at time.Time, machine, session, text string)) error {
	return source.OwnerAppInputs(ctx, h.workDB(), since, each)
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
