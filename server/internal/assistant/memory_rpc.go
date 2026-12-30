package assistant

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/memoryread"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// memoryRead is what an extension granted assistant.memory.read reads of the assistant's memory (#7891,
// internal/assistant/memoryread). It holds no state, so the root makes one on each use. The spaces an extension may
// be shown, the memory call on the assistant's computer and the codes of its failures stay here, behind its Host.
func (s *Service) memoryRead() *memoryread.Component { return memoryread.New(&memoryReadHost{s}) }

// extensionMemory answers assistant.memory (conversations_rpc.go).
func (s *Service) extensionMemory(ctx context.Context, p assistantwire.AssistantMemoryParams) (assistantwire.AssistantMemoryResult, error) {
	return s.memoryRead().ExtensionMemory(ctx, p)
}

// memoryReadHost is the memory read's Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type memoryReadHost struct{ s *Service }

func (h *memoryReadHost) MemorySpaces(ctx context.Context) []string { return h.s.memorySpaces(ctx) }
func (h *memoryReadHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}
func (h *memoryReadHost) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.s.memory(ctx, op, out)
}
func (h *memoryReadHost) CallError(err error) error       { return memoryCallError(err) }
func (h *memoryReadHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// memorySpaces are the tracks whose memory an extension may be shown, the main track first.
func (s *Service) memorySpaces(ctx context.Context) []string {
	out := []string{""}
	for _, e := range s.tracks(ctx) {
		if e.Slug != "" {
			out = append(out, e.Slug)
		}
	}
	return out
}

// memoryCallError codes what reaching the assistant's memory failed on as the conversations' calls code it: no
// assistant computer, or one not connected, is machine_offline.
func memoryCallError(err error) error {
	switch {
	case errors.Is(err, errNoAssistantMachine):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	case errors.Is(err, errMemoryMachineOffline):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	}
	return conversationsCallError(err)
}

// errMemoryMachineOffline: the assistant's computer has not reported its home yet, so its memory cannot be found.
var errMemoryMachineOffline = errors.New("assistant machine is offline")

// memoryDreams gets memory dreaming on first use, including for a Service a test builds as a literal, so its loop,
// routes and recovery share in-flight operation tracking.
func (s *Service) memoryDreams() *memorydream.Component {
	if c := s.backgroundComponents.memoryDream.Load(); c != nil {
		return c
	}
	c := assembly.NewMemoryDream(s, s, assembly.MemoryDreamPorts{
		Binding: func(ctx context.Context) memorydream.Binding {
			cfg := s.settings(ctx)
			return memorydream.NewBinding(cfg.MachineID, cfg.Main, s.memoryDreamingOn(ctx, cfg), func(ctx context.Context) string {
				return s.confirmedMainMachine(ctx, cfg)
			}).WithLeaderSources(s.supervisors(ctx), s.directionMachineNow).
				WithManagerID(s.id).
				WithMachineIdentity(s.canonical, func(ctx context.Context) (string, string, func(string) string) {
					cfg := s.settings(ctx)
					return cfg.MachineID, cfg.mainRouteMachine(), func(session string) string {
						return s.directionMachine(ctx, cfg, session)
					}
				}).
				WithExecution(s.sameMachine, s.schedule().SessionBusy, s.spaceCwd)
		},
		ConversationAvailable: func(ctx context.Context, machine, id string) (error, bool) {
			return s.memoryDreamConversationAvailable(ctx, machine, id)
		},
		ConversationRowSpace: func(ctx context.Context, row proto.Session) (string, bool) {
			return s.logicalHistory().ConversationRowSpace(ctx, row)
		},
		HasBotInboxItem: s.ownerStyleHasBotInboxItem,
		HistorySession:  s.memoryDreamHistorySession,
		HoldDeletes:     s.conversationGuard.HoldRead,
		InboxConfig: func(ctx context.Context, cache bool) (assistantwire.InboxConfig, error) {
			if cache {
				return s.inboxConfigFresh(ctx)
			}
			return s.queryInboxConfig(ctx)
		},
		JustMeNow:    s.meetingHooks().JustMeNow,
		KBWriteFacts: s.memoryDreamKBWriteFacts,
		Knowledge:    func() *knowledge.Component { return s.knowledge },
		LogicalIndex: func() (map[[2]string]*db.LogicalConversation, error) {
			_, rows, err := s.logicalHistory().ReadLogicalIndex(false)
			return rows, err
		},
		Models:               s.models,
		OriginMachineRow:     s.memoryDreamOriginMachineRow,
		OriginRecord:         s.memoryDreamOriginRecord,
		OriginSpace:          s.memoryDreamOriginSpace,
		OriginPolicy:         s.memoryDreamOriginPolicy,
		OwnerStyle:           s.ownerstyle,
		PhysicalLogicalIndex: s.physicalLogicalIndex,
		ReadNotedSpaces:      s.readNotedSpaces,
	})
	if s.backgroundComponents.memoryDream.CompareAndSwap(nil, c) {
		return c
	}
	return s.backgroundComponents.memoryDream.Load()
}

// memoryDreamingOn says whether memory dreaming is on in settings v: a saved choice wins over manager.json's
// assistant.memory_dreaming, which defaults to true unless explicitly set to false.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return !s.hello(ctx).Assistant.MemoryDreamingOff
}

// What the memory dreaming's origin gate and knowledge-base write gate read from the rest of the assistant. The
// composition of those facts is the component's own (memorydream/origin.go); these methods only read the other
// owners' state and keep their fail-closed errors.

func (s *Service) memoryDreamConversationAvailable(ctx context.Context, machine, id string) (error, bool) {
	if machine == "" {
		return s.conversationIDAvailable(ctx, id), false
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return err, false
	}
	return nil, s.isShadowedAssistant(s.settings(ctx), machine, id)
}

func (s *Service) memoryDreamHistorySession(ctx context.Context, machine, sid string) (proto.Session, bool, bool) {
	row, ok := s.historySession(ctx, machine, sid)
	if !ok {
		return proto.Session{}, false, false
	}
	return row, s.isAssistantRow(row), true
}

// memoryDreamOriginMachineRow is one machine step of the origin gate. A row in a space ends the check before the
// deletion record is read, as it did when the gate lived in the root.
func (s *Service) memoryDreamOriginMachineRow(ctx context.Context, machine, session string) (proto.Session, bool, bool, string, bool, error) {
	row, ok := s.session(ctx, machine, session)
	if ok && (spaceOf(row) != "" || runSpace(row) != "") {
		return row, true, false, "", false, nil
	}
	offline := ok && s.logicalHistory().IsLogicalOfflineRow(row)
	del, found, err := s.deletedConversation(ctx, machine, session)
	return row, ok, offline, del.Space, found, err
}

func (s *Service) memoryDreamOriginRecord(ctx context.Context, session string, vis *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool) {
	if session == "" {
		return true, "", "", true, true, false
	}
	isGuest, err := s.meetingSession().GuestExists(ctx, session)
	if err != nil || isGuest {
		return true, "", "", true, true, false
	}
	o, known := s.origins().Of(ctx, session)
	if !known {
		return false, "", "", true, false, false
	}
	kind := o.Kind()
	ref := strings.TrimSpace(o.Ref())
	if o.Is(conversationhistory.OriginLarkAgent) || o.Is(conversationhistory.OriginExtension) || o.Extension() != "" {
		return false, kind, ref, true, false, false
	}
	inboxExcluded := false
	if kind == conversationhistory.OriginInbox && ref != "" {
		inboxExcluded = s.ownerStyleInboxItemIDExcluded(ctx, ref, vis)
	}
	if inboxExcluded {
		return false, kind, ref, false, false, true
	}
	return false, kind, ref, false, s.infoTagWaiting.Has(session), false
}

func (s *Service) memoryDreamOriginSpace(ctx context.Context, session string, direction func(string) string) (string, string, string) {
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return sp, "", ""
	}
	dirMach := direction(session)
	return "", s.callerCwd(ctx, dirMach, session), dirMach
}

// memoryDreamOriginPolicy reads the other owners' visibility facts for the origin gate. The category store is
// read first; then the related to-dos are copied under the book's read lock and judged in their old order: a
// non-empty space named on the to-do, then the shared owner-style session/agent policy. An unreadable category or
// to-do state is returned as err and fails the origin closed.
func (s *Service) memoryDreamOriginPolicy(ctx context.Context, session string) (bool, string, bool, error) {
	if st, durable := s.store().(infotag.CategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return false, "", false, catErr
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := normalCategories(cats)
			if pol := usageTables.PolicyOf(infoUse{Categories: norm, Known: true}); pol.DeniesKBWrite() || pol.Redacts() || pol.ConfirmsOutbound() {
				return true, "", false, nil
			}
		}
	}

	// Check every Todo (open or completed) tied to this session so a completed health/isolated
	// task cannot bypass isolation during the daily dream pass.
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, "", false, err
	}
	for _, t := range s.todos.relatedToSession(session) {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return false, sp.Space, false, nil
			}
		}
		if s.ownerStyleTodoBlocked(ctx, t) {
			return false, "", true, nil
		}
	}
	return false, "", false, nil
}

// memoryDreamKBWriteFacts reads the information policy for the style gate. A pending tag or a non-empty session
// space ends before the text is tagged, exactly as the old ordered check did.
func (s *Service) memoryDreamKBWriteFacts(ctx context.Context, text, session string) (bool, bool, bool, bool, string) {
	if session != "" && s.infoTagWaiting.Has(session) {
		return false, false, false, true, ""
	}
	if session != "" {
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false, false, false, false, space
		}
	}
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	pol := usageTables.PolicyOf(info)
	return pol.DeniesKBWrite(), pol.Redacts(), tagState == privacy.TagTimedOut(), false, ""
}
