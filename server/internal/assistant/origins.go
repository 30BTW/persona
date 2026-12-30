package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// webPublishing is the web publishing port and the Agent sessions other callers started, which web publishing leaves out.
type webPublishing struct {
	port   *webpublishadapt.Port
	agents webpublishadapt.ExternalAgentOriginStore
}

// origins is where the assistant's conversations come from (conversation/origins): the apps keep the user's own in
// "Recent" and fold the others away. It is made on first use, so a Service a test builds as a literal has it too.
func (s *Service) origins() *origins.Book {
	if b := s.originsBook.Load(); b != nil {
		return b
	}
	s.originsBook.CompareAndSwap(nil, origins.NewBook(originHost{s}))
	return s.originsBook.Load()
}

// originHost is what the origins ask of the Service.
type originHost struct{ s *Service }

func (h originHost) OriginStore() origins.Store {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}
func (h originHost) Logf(format string, args ...any)   { h.s.logf(format, args...) }
func (h originHost) SameMachine(a, b string) bool      { return h.s.sameMachine(a, b) }
func (h originHost) AssistantRow(c proto.Session) bool { return h.s.isAssistantRow(c) }
func (h originHost) SideStarting(machine string) bool {
	return h.s.startingAssistants.AsideStarting(h.s.canonical(machine))
}
func (h originHost) MainConversation(ctx context.Context) string { return h.s.settings(ctx).Main }
func (h originHost) TitledBy(id string) string {
	by, _ := h.s.titles.Of(id)
	return by
}

// Evidence reads the Inbox's agents and the tasks' conversations (their own, and those in the history).
func (h originHost) Evidence(ctx context.Context) origins.Evidence {
	twins := h.s.inboxOriginAgentCopies()
	inbox := make(map[string]origins.InboxItem, len(twins))
	for id, it := range twins {
		inbox[id] = origins.NewInboxItem(it.ID, it.Title, it.Agent.StartedAt)
	}
	return origins.NewEvidence(inbox, h.s.schedule().OwnConversations(ctx))
}

// Backfilled names the AI twin's older conversations after their item, like the new ones (titleFixed): only those
// nobody named.
func (h originHost) Backfilled(ctx context.Context, inbox []origins.InboxConversation) {
	for _, c := range inbox {
		c.Visit(func(machine, id, topic string, started time.Time) {
			if h.TitledBy(id) == "" {
				h.s.titleFixed(machine, id, started, titleInbox, topic)
			}
		})
	}
	h.s.publish(ctx)
}

// pageRoutine is the Service's page routines: a dashboard page's bound routine following the page, and the data grant
// a routine's run gets for it. It holds no state, so each use makes it on the Service, a Service a test builds as a
// literal too.
func (s *Service) pageRoutine() *pageroutine.Component {
	return assembly.NewPageRoutine(s, s, assembly.PageRoutinePorts{
		CanonicalMachine: s.canonical,
		GuestOf:          s.guestOf,
		BackgroundSupervisor: func(ctx context.Context, session string) bool {
			return s.isBackground(ctx, s.supervisionHoldKey(ctx, session))
		},
		OutwardReader: s.outwardReader,
		Starts: func() *sessionauth.PageRoutineStartBook {
			return s.startingAssistants.PageRoutineStarts()
		},
		StartingCount:    func(machine string) int { return s.startingAssistants.Count(machine) },
		AccessChanged:    s.pageRoutineAccessChanged,
		DiscoveryChanged: s.pageRoutineDiscoveryChanged,
		SameMachine:      s.sameMachine,
		Schedule:         s.schedule,
		Pages:            func() pageroutine.Pages { return s.viewsComp() },
		SessionOrigin: func(ctx context.Context, machine, session string) (origin, originMachine, ref string, found bool, err error) {
			o, err := s.origins().On(ctx, machine, session)
			return o.Kind(), o.Machine(), o.Ref(), o.Noted(), err
		},
	})
}

func (s *Service) isPageRoutineConversation(ctx context.Context, machine, session string) bool {
	return s.pageRoutine().IsConversation(ctx, machine, session)
}

func (s *Service) isPageRoutineSession(ctx context.Context, session string) bool {
	return s.pageRoutine().IsSession(ctx, session)
}

func (s *Service) pageRoutineTask(ctx context.Context, id string) (schedule.Task, bool) {
	return s.schedule().PeekTask(ctx, id)
}

func (s *Service) originTaskRef(ctx context.Context, machine, session string) (ref string, isTask bool) {
	return s.pageRoutine().OriginTaskRef(ctx, machine, session)
}

func (s *Service) originTaskRefChecked(ctx context.Context, machine, session string) (ref string, isTask bool, err error) {
	return s.pageRoutine().OriginTaskRefChecked(ctx, machine, session)
}

func (s *Service) pendingPageRoutineStartBound(machine, session string) (*sessionauth.PageRoutineStart, bool) {
	machine = s.canonical(machine)
	return s.startingAssistants.PageRoutineStarts().Bound(machine, session, time.Now().UTC())
}

// originSet records a new conversation's origin and opener (ext, "" for none), replacing any backfill guess.
// It schedules the snapshot so the start can answer without waiting for the hub.
func (s *Service) originSet(ctx context.Context, machine, id, origin, ref, ext string) {
	s.noteOrigin(ctx, id, origins.New(machine, origin, ref).OpenedBy(ext))
}

// noteOrigin notes n as conversation id's origin and tells who follows it; an error: not noted (origins.Book.Note).
func (s *Service) noteOrigin(ctx context.Context, id string, n origins.Origin) error {
	changed, err := s.origins().Note(ctx, id, n)
	if !changed {
		return err
	}
	s.publishSoon()
	if n.Is(conversationhistory.OriginTask) {
		if t, ok := s.pageRoutineTask(ctx, n.Ref()); ok && t.PageID != "" {
			if _, pending := s.pendingPageRoutineStartBound(n.Machine(), id); pending {
				s.pageRoutineDiscoveryChanged()
			} else {
				s.pageRoutineAccessChanged(ctx)
			}
		}
	}
	return err
}

// startingToolCatalog is listing evidence only. A recorded origin wins over in-flight facts.
func (s *Service) startingToolCatalog(ctx context.Context, machine, id string) (sessionauth.StartCatalog, bool, bool) {
	if start, identified, pending := s.startingAssistants.Catalog(s.canonical(machine), id); pending {
		if o, known := s.origins().Of(ctx, id); known && !o.Noted() {
			return start, identified, true
		}
	}
	return sessionauth.StartCatalog{}, false, false
}

// isLarkAgentChannelRef reports whether plugin channel ref uses the Lark /agent model purpose, either by declaring
// default_purpose="lark.agent" on its channel view or via the legacy "larkx" id.
func (s *Service) isLarkAgentChannelRef(ctx context.Context, ref string) bool {
	if ref == "" {
		return false
	}
	if ref == "larkx" {
		return true
	}
	v, ok := s.pluginChannel(ctx, ref)
	return ok && v.EffectiveDefaultPurpose() == models.PurposeLarkAgent
}

// larkAgentChannelOrigin distinguishes a unified Lark /agent channel's ordinary origin from the older explicit
// lark_agent origin, whose existing follow-the-purpose behavior must stay active even with an empty override.
func (s *Service) larkAgentChannelOrigin(ctx context.Context, machine, sid string) bool {
	o, _ := s.origins().On(ctx, machine, sid)
	return o.Is(conversationhistory.OriginChannel) && s.isLarkAgentChannelRef(ctx, o.Ref())
}

// larkAgentConversation reports whether sid is an existing Lark /agent conversation: the older explicit origin, or a
// unified channel whose ref names the Lark /agent purpose.
func (s *Service) larkAgentConversation(ctx context.Context, machine, sid string) bool {
	o, _ := s.origins().Of(ctx, sid)
	return o.Names(machine) && (o.Is(conversationhistory.OriginLarkAgent) || o.Is(conversationhistory.OriginChannel) && s.isLarkAgentChannelRef(ctx, o.Ref()))
}

func (s *Service) recordExternalAgentOrigin(ctx context.Context, p assistantwire.AgentExternalOriginParams) (assistantwire.AgentExternalOriginResult, error) {
	res, err := s.webPublish.agents.RecordWithResult(ctx, s.store(), s.logf, s.canonical(strings.TrimSpace(string(p.MachineID))), p)
	if err == nil {
		s.publishSoon()
	}
	return res, err
}

func (s *Service) externalAgentOriginOf(ctx context.Context, canonMachine, session string) (role, ext string, external bool, err error) {
	return s.webPublish.agents.Lookup(ctx, s.store(), s.logf, canonMachine, session, s.sameMachine)
}

// FirstMessage returns the first user text or a leading subagent notice, and whether the transcript could be read.
func (h originHost) FirstMessage(ctx context.Context, machine, id string) (text string, subagent, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := h.s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "after_seq": 0, "lazy_images": true}, &res); err != nil {
		h.s.logf("conversation origins: first message of %s: %v", short(id), err)
		return "", false, false
	}
	text, subagent = conversationhistory.InspectOriginTranscript(res.Items)
	return text, subagent, true
}

// isAssistantRow: c runs in one of this manager's assistant directories (the hub's Assistant flag on a
// decorated list; the node's own lists only have the directory), or a meeting room (#6048).
func (s *Service) isAssistantRow(c proto.Session) bool {
	return !c.IsAgentIntroduced() && (c.Assistant || c.PaneID == "" && c.Cwd != "" && (identity.IsAssistantDirOf(c.Cwd, s.id) || sessionauth.IsMeetingRoomCwd(c.Cwd) || c.Origin == OriginMeeting))
}

// BackfillResult is what one backfill did.
type BackfillResult struct {
	Checked int            `json:"checked"`
	Filled  map[string]int `json:"filled"`
}

// originRoutes: POST /api/v1/assistant/origins/backfill runs the backfill over the assistant's machines' lists now.
func (s *Service) originRoutes() {
	s.handle("POST /api/v1/assistant/origins/backfill", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a full device can run the backfill"))
			return
		}
		var in struct {
			Redo bool `json:"redo"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		machine := s.settings(ctx).MachineID
		list, err := s.sessions(ctx, machine)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if in.Redo && s.fleetOn() {
			if fm, ok := s.fleetMachineByID(machine, false); ok {
				list = conversationhistory.MergeMissingSessions(list, s.assistantSessions(ctx, fm))
			}
		}
		checked, filled, err := s.origins().Backfill(ctx, machine, list, in.Redo)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, BackfillResult{Checked: checked, Filled: filled})
	})
}
