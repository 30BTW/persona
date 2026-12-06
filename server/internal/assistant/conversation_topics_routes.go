package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	errConversationTopicsUnavailable       = errors.New("conversation topics require a current manager database")
	errConversationTopicsNotFound          = errors.New("conversation topic conversation not found")
	errConversationTopicsUnverifiedHandoff = errors.New("conversation topic handoff is not verified")
)

type conversationTopicStore interface {
	logicalConversationStore
	AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicsAutomatic(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicBoardRow, []db.AssistantConversationTopicRow, ...string) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicUserAdd(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicUserPatch(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error)
	MarkAssistantConversationTopicsStale(context.Context, db.AssistantConversationTopicKey, int64, time.Time) (*db.AssistantConversationTopicSnapshot, error)
}

type conversationTopicResolved struct {
	key     db.AssistantConversationTopicKey
	logical *db.LogicalConversation
	store   conversationTopicStore
}

func (s *Service) resolveConversationTopics(ctx context.Context, machine, id string) (conversationTopicResolved, error) {
	return s.resolveConversationTopicsMode(ctx, machine, id, false)
}

func (s *Service) resolveConversationTopicsEnsuringLogical(ctx context.Context, machine, id string) (conversationTopicResolved, error) {
	return s.resolveConversationTopicsMode(ctx, machine, id, true)
}

func (s *Service) ensureConversationTopicsLogical(ctx context.Context, st conversationTopicStore, machine, id string) (*db.LogicalConversation, error) {
	if !s.historyEligible(ctx, machine, id) {
		return nil, errConversationTopicsNotFound
	}
	row, known := s.historySession(ctx, machine, id)
	var sourceEngine string
	if known && models.AssistantKind(sessionEngineAgent(row)) != "" {
		sourceEngine = proto.AssistantExecutionIdentity(sessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	}
	if sourceEngine == "" {
		cfg := s.settings(ctx)
		agent := s.models().LauncherAgent(ctx, machine, cfg.Launcher)
		if models.AssistantKind(agent) == "" {
			agent = "claude"
		}
		sourceEngine = proto.AssistantExecutionIdentity(agent, "", "", cfg.Launcher)
	}
	var historyGen string
	if hs, ok := s.store().(conversationHistoryStore); ok {
		if h, err := hs.ConversationHistory(ctx, machine, id); err == nil && h != nil && h.History != "" {
			historyGen = h.History
		}
	}
	if historyGen == "" {
		var page historyPage
		if err := s.physicalHistoryCall(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err != nil {
			return nil, errors.Join(errConversationTopicsUnavailable, err)
		}
		historyGen = page.History
	}
	if historyGen == "" {
		return nil, errors.Join(errConversationTopicsUnavailable, errHistoryGenerationUnavailable)
	}
	if known && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
	} else {
		cfg := s.settings(ctx)
		if id == cfg.Main && machine == cfg.mainRouteMachine() {
			s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: ""}})
		}
	}
	if err := st.AdoptConversationAliases(ctx, machine, id, randomHex(16), sourceEngine, historyGen, s.physicalAliases(machine)); err != nil {
		if errors.Is(err, db.ErrConversationDeleted) {
			return nil, errConversationTopicsNotFound
		}
		if !errors.Is(err, db.ErrConversationEpoch) {
			return nil, errors.Join(errConversationTopicsUnavailable, err)
		}
	}
	s.logicalChanged()
	c, err := s.physicalLogicalConversation(ctx, st, machine, id)
	if errors.Is(err, db.ErrConversationDeleted) {
		return nil, errConversationTopicsNotFound
	}
	if err != nil {
		return nil, errors.Join(errConversationTopicsUnavailable, err)
	}
	if c == nil || c.Deleted {
		return nil, errConversationTopicsNotFound
	}
	return c, nil
}

func (s *Service) resolveConversationTopicsMode(ctx context.Context, machine, id string, ensureLogical bool) (conversationTopicResolved, error) {
	st, ok := s.store().(conversationTopicStore)
	if !ok || !validSessionID(id) {
		return conversationTopicResolved{}, errConversationTopicsUnavailable
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, id)
	if errors.Is(err, db.ErrConversationDeleted) {
		return conversationTopicResolved{}, errConversationTopicsNotFound
	}
	if err != nil {
		return conversationTopicResolved{}, errors.Join(errConversationTopicsUnavailable, err)
	}
	if c == nil && ensureLogical {
		c, err = s.ensureConversationTopicsLogical(ctx, st, machine, id)
		if err != nil {
			return conversationTopicResolved{}, err
		}
	}
	if c == nil || c.Deleted {
		return conversationTopicResolved{}, errConversationTopicsNotFound
	}
	space, known := s.logicalConversationSpace(ctx, c)
	if !known {
		if row, ok := s.historySession(ctx, c.MachineID, c.SessionID); ok && !row.LogicalPlaceholder && s.isAssistantRow(row) {
			s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: c.MachineID, SessionID: c.SessionID, Space: runSpace(row)}})
			space, known = s.logicalConversationSpace(ctx, c)
		} else {
			cfg := s.settings(ctx)
			if c.SessionID == cfg.Main && c.MachineID == cfg.mainRouteMachine() {
				s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: c.MachineID, SessionID: c.SessionID, Space: ""}})
				space, known = s.logicalConversationSpace(ctx, c)
			}
		}
	}
	if !known {
		return conversationTopicResolved{}, errConversationTopicsUnavailable
	}
	key, err := conversationtopicsadapt.Key(c.MachineID, space, c.SessionID)
	if err != nil {
		return conversationTopicResolved{}, err
	}
	return conversationTopicResolved{key: db.AssistantConversationTopicKey{MachineID: key.MachineID, Space: key.Space,
		LogicalConversationID: key.LogicalConversationID}, logical: c, store: st}, nil
}

func (s *Service) conversationTopicRequestMachine(ctx context.Context, id string) string {
	return s.directionMachine(ctx, s.settings(ctx), id)
}

func (s *Service) conversationTopicPersistent(ctx context.Context, cfg Settings, machine, id string) bool {
	if id == "" || machine == "" {
		return false
	}
	if id == cfg.Main {
		return s.sameMachine(machine, cfg.mainRouteMachine())
	}
	if slices.Contains(cfg.Leaders, id) {
		return s.sameMachine(machine, s.directionMachine(ctx, cfg, id))
	}
	return false
}

func (s *Service) conversationTopicsFromRequest(ctx context.Context, id string) (conversationTopicResolved, error) {
	return s.resolveConversationTopics(ctx, s.conversationTopicRequestMachine(ctx, id), id)
}

func (s *Service) conversationTopicsFromRequestEnsuringLogical(ctx context.Context, id string) (conversationTopicResolved, error) {
	return s.resolveConversationTopicsEnsuringLogical(ctx, s.conversationTopicRequestMachine(ctx, id), id)
}

func (s *Service) conversationTopicsEmptyRead(ctx context.Context, machine, id string) assistantwire.ConversationTopicsRead {
	lang := s.lang(ctx)
	cfg := s.settings(ctx)
	return assistantwire.ConversationTopicsRead{
		Capability: assistantwire.ConversationTopicsAvailable,
		Labels:     conversationTopicLabels(lang),
		Board: &assistantwire.ConversationTopicBoard{
			LogicalConversationID: wireids.ConversationID(id),
			Persistent:            s.conversationTopicPersistent(ctx, cfg, machine, id),
			Freshness:             "unknown",
			Topics:                []assistantwire.ConversationTopic{},
		},
	}
}

func conversationTopicLabels(lang i18n.Lang) assistantwire.ConversationTopicLabels {
	text := func(key string) assistantwire.ConversationTopicLabel {
		return assistantwire.ConversationTopicLabel(i18n.T(lang, "assistant-conversation_topics."+key))
	}
	return assistantwire.ConversationTopicLabels{
		NeedsAction: text("needs_action"), HandedOff: text("handed_off"), Resolved: text("resolved"),
		Fresh: text("fresh"), Stale: text("stale"), Incomplete: text("incomplete"), Error: text("error"),
		Unknown: text("unknown"), Unavailable: text("unavailable"), PendingDelivery: text("pending_delivery"),
	}
}

func conversationTopicUnavailableRead(lang i18n.Lang) assistantwire.ConversationTopicsRead {
	return assistantwire.ConversationTopicsRead{Capability: assistantwire.ConversationTopicsUnavailable, Labels: conversationTopicLabels(lang)}
}

func (s *Service) conversationTopicSource(ctx context.Context, resolved conversationTopicResolved, itemID string) (string, assistantwire.ConversationTopicSourceState) {
	if itemID == "" {
		return "", assistantwire.ConversationTopicSourceUnknown
	}
	raw, err := s.logicalFullItem(ctx, resolved.logical, "session.item", historyParams{SessionID: resolved.logical.SessionID, ItemID: itemID, LazyImages: true})
	if err != nil {
		var callErr *rpc.Error
		if errors.As(err, &callErr) && callErr.Message == i18n.T(i18n.From(ctx), "assistant-conversation_segments.private_segment") {
			return "", assistantwire.ConversationTopicSourceMissing
		}
		return "", assistantwire.ConversationTopicSourceUnknown
	}
	var item proto.Item
	if json.Unmarshal(raw, &item) != nil || item.ID != itemID {
		return "", assistantwire.ConversationTopicSourceMissing
	}
	return deeplink.At(deeplink.ConversationOf(resolved.logical.SessionID, resolved.logical.MachineID, s.id), itemID), assistantwire.ConversationTopicSourceAvailable
}

func (s *Service) conversationTopicTodoViews(ctx context.Context, topics []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	out := map[string]assistantwire.ConversationTopicTodoProjection{}
	ids := map[string]bool{}
	for _, topic := range topics {
		if topic.DeletedAt == nil && topic.TodoID != "" {
			ids[topic.TodoID] = true
			out[topic.TodoID] = assistantwire.ConversationTopicTodoProjection{State: "missing"}
		}
	}
	if len(ids) == 0 {
		return out
	}
	rows, err := s.listedTodosOf(ctx, false, ids)
	if err != nil {
		for id := range ids {
			out[id] = assistantwire.ConversationTopicTodoProjection{State: "unavailable"}
		}
		return out
	}
	cfg, _ := s.settingsLastGood(ctx)
	projection := s.projectTodoRows(ctx, rows, s.todoViewNow(), s.todoSupersededFor(rows, s.todoViewNow()), cfg, true)
	applyTodoProjection(rows, projection)
	if projection.err != nil {
		for id := range ids {
			out[id] = assistantwire.ConversationTopicTodoProjection{State: "unavailable"}
		}
		return out
	}
	for i := range rows {
		summary := projection.views[i]
		out[rows[i].ID] = assistantwire.ConversationTopicTodoProjection{State: "available", Summary: &summary}
	}
	return out
}

func (s *Service) conversationTopicsRead(ctx context.Context, resolved conversationTopicResolved, snapshot *db.AssistantConversationTopicSnapshot) assistantwire.ConversationTopicsRead {
	lang := s.lang(ctx)
	out := assistantwire.ConversationTopicsRead{Capability: assistantwire.ConversationTopicsAvailable, Labels: conversationTopicLabels(lang)}
	cfg := s.settings(ctx)
	board := &assistantwire.ConversationTopicBoard{
		LogicalConversationID: wireids.ConversationID(resolved.key.LogicalConversationID),
		Persistent:            s.conversationTopicPersistent(ctx, cfg, resolved.logical.MachineID, resolved.logical.SessionID),
		Freshness:             "unknown", Topics: []assistantwire.ConversationTopic{},
	}
	out.Board = board
	if snapshot == nil {
		return out
	}
	board.Goal = snapshot.Board.Goal
	board.Version = snapshot.Board.Version
	board.CoveredThroughItemID = assistantwire.ConversationItemID(snapshot.Board.CoveredThroughItemID)
	board.Freshness = snapshot.Board.Freshness
	board.LastError = assistantwire.ConversationTopicFailure(snapshot.Board.LastError)
	board.UpdatedAt = snapshot.Board.UpdatedAt
	todos := s.conversationTopicTodoViews(ctx, snapshot.Topics)
	for _, row := range snapshot.Topics {
		if row.DeletedAt != nil {
			continue
		}
		path, sourceState := s.conversationTopicSource(ctx, resolved, string(row.SourceItemID))
		topic := assistantwire.ConversationTopic{
			ID: assistantwire.ConversationTopicID(row.ID), Title: row.Title, Status: assistantwire.ConversationTopicStatus(row.Status), Resolution: row.Resolution,
			TodoID: wireids.TodoID(row.TodoID), TargetConversationID: wireids.ConversationID(row.TargetConversationID),
			SourceItemID: assistantwire.ConversationItemID(row.SourceItemID), SourcePath: path,
			SourceState: sourceState, UserOverride: row.UserOverride, UpdatedAt: row.UpdatedAt,
		}
		if row.TodoID != "" {
			view := todos[row.TodoID]
			topic.Todo = &view
		}
		switch row.Status {
		case "needs_action":
			board.Counts.NeedsAction++
		case "handed_off":
			board.Counts.HandedOff++
		case "resolved":
			board.Counts.Resolved++
		}
		board.Counts.Total++
		board.Topics = append(board.Topics, topic)
	}
	return out
}

func conversationTopicUser(record conversationtopicsadapt.Record, proof string) (conversationtopicsadapt.Record, error) {
	verified := proof == "todo" && record.TodoID != "" || proof == "delivered" && record.TargetConversationID != ""
	if record.Status == "handed_off" && !verified {
		return conversationtopicsadapt.Record{}, errConversationTopicsUnverifiedHandoff
	}
	return conversationtopicsadapt.User(record, proof)
}

func writeConversationTopicError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrAssistantConversationTopicVersion):
		apierr.WriteCode(w, http.StatusConflict, "conversation_topics_conflict", i18n.Err("assistant-conversation_topics.version_conflict"))
	case errors.Is(err, db.ErrAssistantConversationTopicLimit):
		apierr.WriteCode(w, http.StatusConflict, "conversation_topics_limit", i18n.Err("assistant-conversation_topics.too_many"))
	case errors.Is(err, db.ErrAssistantConversationTopicNotFound), errors.Is(err, errConversationTopicsNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "conversation_topics_not_found", i18n.Err("assistant-conversation_topics.not_found"))
	case errors.Is(err, errConversationTopicsUnavailable):
		apierr.WriteCode(w, http.StatusServiceUnavailable, "conversation_topics_unavailable", i18n.Err("assistant-conversation_topics.unavailable"))
	case errors.Is(err, errConversationTopicsUnverifiedHandoff):
		apierr.WriteCode(w, http.StatusBadRequest, "conversation_topics_unverified_handoff", i18n.Err("assistant-conversation_topics.unverified_handoff"))
	default:
		apierr.WriteCode(w, http.StatusBadRequest, "conversation_topics_invalid", i18n.Err("assistant-conversation_topics.invalid"))
	}
}

func (s *Service) conversationTopicRoutes() {
	s.handle("GET /api/v1/assistant/conversations/{id}/topics", func(w http.ResponseWriter, r *http.Request) {
		ctx := withRequestDeviceMemo(r.Context())
		id := r.PathValue("id")
		resolved, err := s.conversationTopicsFromRequest(ctx, id)
		if errors.Is(err, errConversationTopicsNotFound) {
			machine := s.conversationTopicRequestMachine(ctx, id)
			if validSessionID(id) && s.historyEligible(ctx, machine, id) {
				apierr.WriteJSON(w, s.conversationTopicsEmptyRead(ctx, machine, id))
				return
			}
		}
		if errors.Is(err, errConversationTopicsUnavailable) {
			apierr.WriteJSON(w, conversationTopicUnavailableRead(s.lang(ctx)))
			return
		}
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		snapshot, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
		if err != nil {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "conversation_topics_unavailable", i18n.Err("assistant-conversation_topics.unavailable"))
			return
		}
		apierr.WriteJSON(w, s.conversationTopicsRead(ctx, resolved, snapshot))
	})
	s.handle("POST /api/v1/assistant/conversations/{id}/topics/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := withRequestDeviceMemo(r.Context())
		resolved, err := s.conversationTopicsFromRequestEnsuringLogical(ctx, r.PathValue("id"))
		if err != nil {
			s.logf("conversation topics: refresh resolve failed for %s: %v", short(r.PathValue("id")), err)
			writeConversationTopicError(w, err)
			return
		}
		s.refreshConversationTopics(resolved)
		w.WriteHeader(http.StatusAccepted)
	})
	s.handle("POST /api/v1/assistant/conversations/{id}/topics/items", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := withRequestDeviceMemo(r.Context())
		resolved, err := s.conversationTopicsFromRequestEnsuringLogical(ctx, r.PathValue("id"))
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		var in assistantwire.ConversationTopicAddInput
		if err := decodeBody(w, r, &in, 1<<16); err != nil || in.ExpectedVersion < 0 || in.ExpectedVersion > 0 && conversationtopicsadapt.CheckVersion(in.ExpectedVersion) != nil {
			writeConversationTopicError(w, errors.New("invalid topic add input"))
			return
		}
		if in.Status == "" {
			in.Status = "needs_action"
		}
		if in.ID == "" {
			in.ID = assistantwire.ConversationTopicID("topic_" + randomHex(8))
		}
		now := time.Now().UTC()
		topic := db.AssistantConversationTopicRow{LogicalConversationID: resolved.key.LogicalConversationID,
			ID: string(in.ID), Title: in.Title, Status: string(in.Status), Resolution: in.Resolution, TodoID: string(in.TodoID),
			TargetConversationID: string(in.TargetConversationID), SourceItemID: string(in.SourceItemID), UserOverride: true, UpdatedAt: now}
		if topic.TargetConversationID != "" {
			topic.TargetConversationID = s.normalizeConversationTopicTarget(ctx, resolved, topic.TargetConversationID, topic.SourceItemID, nil)
		}
		proof, err := s.conversationTopicProof(ctx, resolved, nil, topic)
		var normalized conversationtopicsadapt.Record
		if err == nil {
			normalized, err = conversationTopicUser(conversationTopicRecord(topic), proof)
		}
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		topic = conversationTopicStoredRow(normalized)
		snapshot, err := resolved.store.ApplyAssistantConversationTopicUserAdd(ctx, resolved.key, in.ExpectedVersion, topic)
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		s.conversationTopicsChanged(resolved.key, snapshot.Board.Version)
		apierr.WriteJSON(w, s.conversationTopicsRead(ctx, resolved, snapshot))
	})
	s.handle("PATCH /api/v1/assistant/conversations/{id}/topics/items/{item_id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := withRequestDeviceMemo(r.Context())
		resolved, err := s.conversationTopicsFromRequest(ctx, r.PathValue("id"))
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		var in assistantwire.ConversationTopicPatchInput
		if err := decodeBody(w, r, &in, 1<<16); err != nil || conversationtopicsadapt.CheckVersion(in.ExpectedVersion) != nil {
			writeConversationTopicError(w, errors.New("invalid topic patch input"))
			return
		}
		current, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
		if err != nil {
			writeConversationTopicError(w, errors.Join(errConversationTopicsUnavailable, err))
			return
		}
		if current == nil {
			writeConversationTopicError(w, db.ErrAssistantConversationTopicNotFound)
			return
		}
		var topic db.AssistantConversationTopicRow
		found := false
		for _, row := range current.Topics {
			if row.ID == r.PathValue("item_id") {
				topic, found = row, true
				break
			}
		}
		if !found {
			writeConversationTopicError(w, db.ErrAssistantConversationTopicNotFound)
			return
		}
		if in.Title != nil {
			topic.Title = *in.Title
		}
		if in.Status != nil {
			topic.Status = *in.Status
		}
		if in.Resolution != nil {
			topic.Resolution = *in.Resolution
		}
		if in.TodoID != nil {
			topic.TodoID = string(*in.TodoID)
		}
		if in.TargetConversationID != nil {
			topic.TargetConversationID = string(*in.TargetConversationID)
		}
		if in.SourceItemID != nil {
			topic.SourceItemID = string(*in.SourceItemID)
		}
		now := time.Now().UTC()
		switch in.Deleted {
		case assistantwire.ConversationTopicDeletionUnchanged:
		case assistantwire.ConversationTopicDeletionDelete:
			topic.DeletedAt = &now
		case assistantwire.ConversationTopicDeletionRestore:
			topic.DeletedAt = nil
		default:
			writeConversationTopicError(w, errors.New("invalid topic deletion"))
			return
		}
		topic.UpdatedAt = now
		if topic.TargetConversationID != "" {
			topic.TargetConversationID = s.normalizeConversationTopicTarget(ctx, resolved, topic.TargetConversationID, topic.SourceItemID, nil)
		}
		proof, err := s.conversationTopicProof(ctx, resolved, current, topic)
		var normalized conversationtopicsadapt.Record
		if err == nil {
			normalized, err = conversationTopicUser(conversationTopicRecord(topic), proof)
		}
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		topic = conversationTopicStoredRow(normalized)
		snapshot, err := resolved.store.ApplyAssistantConversationTopicUserPatch(ctx, resolved.key, in.ExpectedVersion, topic)
		if err != nil {
			writeConversationTopicError(w, err)
			return
		}
		s.conversationTopicsClearBackoff(resolved.key)
		s.conversationTopicsChanged(resolved.key, snapshot.Board.Version)
		s.conversationTopicsDirty(resolved.key)
		apierr.WriteJSON(w, s.conversationTopicsRead(ctx, resolved, snapshot))
	})
}

type conversationTopicNotifications struct {
	mu      sync.Mutex
	pending map[string]assistantwire.ConversationTopicsEvent
}

// conversationTopicsChanged persists first and coalesces only the invalidation, like the other conversation views.
func (s *Service) conversationTopicsChanged(key db.AssistantConversationTopicKey, version int64) {
	b := &s.conversationTopicEvents
	b.mu.Lock()
	if b.pending == nil {
		b.pending = map[string]assistantwire.ConversationTopicsEvent{}
	}
	id := key.LogicalConversationID
	old, exists := b.pending[id]
	if !exists || old.Version < version {
		b.pending[id] = assistantwire.ConversationTopicsEvent{Conversation: wireids.ConversationID(id), Type: assistantwire.ConversationTopicsChanged, Version: version}
	}
	if exists {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	time.AfterFunc(time.Second, func() {
		b.mu.Lock()
		latest := b.pending[id]
		delete(b.pending, id)
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.conversationEvent(ctx, id, assistantwire.ConversationTopicsEvent{
			Conversation: latest.Conversation, Type: assistantwire.ConversationTopicsChanged, Version: latest.Version,
		})
	})
}

func (s *Service) conversationTopicsItems(machine string, raw json.RawMessage) {
	var in struct {
		SessionID string `json:"session_id"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.SessionID) == "" || !s.historyEligible(ctx, machine, in.SessionID) {
		return
	}
	resolved, err := s.resolveConversationTopics(ctx, machine, in.SessionID)
	if err != nil {
		if !errors.Is(err, errConversationTopicsNotFound) {
			s.logf("conversation topics: items invalidation resolve failed for %s on %s: %v", short(in.SessionID), short(machine), err)
		}
		return
	}
	snapshot, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		return
	}
	if snapshot != nil && snapshot.Board.Freshness == "error" &&
		snapshot.Board.LastError == string(assistantwire.ConversationTopicReconcileFailed) &&
		conversationTopicsAllUserOverridesAtLimit(snapshot.Topics) {
		return
	}
	s.applyConversationTopicsItemsSnapshot(ctx, resolved, snapshot)
}

// applyConversationTopicsItemsSnapshot reacts to a new runtime item for a resolved conversation. It clears the
// topic backoff and wakes a running organization; a board with real content is marked stale so the next pass covers
// the new item. A never-successful empty error board is a failed cold start: its error state is kept and only the
// worker is woken, so the empty failure is not relabeled as a stale board.
func (s *Service) applyConversationTopicsItemsSnapshot(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) {
	if conversationTopicsEmptyFailedBoard(snapshot) {
		// A never-successful empty error board is a failed cold start. Keep freshness="error" and its last_error so
		// the failure stays visible; atomically clear backoff and force-wake any running pass under one lock so an
		// exiting attempt cannot slip a new backoff in between. Do not relabel it stale, which would hide the failure.
		s.conversationTopicsClearBackoffAndDirtyForce(resolved.key)
		return
	}
	s.conversationTopicsClearBackoff(resolved.key)
	if snapshot == nil || (snapshot.Board.Freshness == "stale" && snapshot.Board.LastError == "") {
		return
	}
	updated, err := resolved.store.MarkAssistantConversationTopicsStale(ctx, resolved.key, snapshot.Board.Version, time.Now().UTC())
	if err == nil && updated != nil && updated.Board.Version != snapshot.Board.Version {
		s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	}
}

// conversationTopicsEmptyFailedBoard reports a board that never produced substantive content: an error board with no
// goal, no covered sequence and no live (non-tombstoned) topics. Such a row is the empty failure the #22454 fix keeps
// in the error state instead of promoting it to a stale empty board.
func conversationTopicsEmptyFailedBoard(snapshot *db.AssistantConversationTopicSnapshot) bool {
	if snapshot == nil || snapshot.Board.Freshness != "error" || snapshot.Board.CoveredThroughSeq != 0 {
		return false
	}
	if strings.TrimSpace(snapshot.Board.Goal) != "" {
		return false
	}
	for _, topic := range snapshot.Topics {
		if topic.DeletedAt == nil {
			return false
		}
	}
	return true
}
