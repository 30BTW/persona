package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The assistant manager owns deletion. The hub enforces the scrubbed tombstone
// it receives through fleet.sessions at its transport boundaries.
func (m *Machine) conversationDeleted(id string) bool {
	row, ok := m.session(id)
	return ok && row.IsDeleted()
}

func (m *Machine) deletedCall(method string, params any) error {
	if method == "session.unwatch" {
		return nil
	}
	marked := false
	for _, row := range m.keptSessions() {
		if row.IsDeleted() {
			marked = true
			break
		}
	}
	if !marked {
		return nil
	}
	raw, _ := json.Marshal(params)
	var p struct {
		SessionID string `json:"session_id"`
		Resume    string `json:"resume_session_id"`
		New       string `json:"new_session_id"`
	}
	_ = json.Unmarshal(raw, &p)
	for _, id := range [...]string{p.SessionID, p.Resume, p.New} {
		if id != "" && m.conversationDeleted(id) {
			return &rpc.Error{Code: "conversation_deleted", Message: i18n.T("en", "assistant-conversation_delete.deleted")}
		}
	}
	return nil
}

func (h *Hub) conversationDeleted(machine, id string) bool {
	m := h.localMachine(machine)
	return m != nil && m.conversationDeleted(id)
}

func deletedConversationEvent(machine, id string) proto.ConversationDeletedEvent {
	return proto.NewConversationDeletedEvent(wireids.MachineID(machine), wireids.SessionID(id))
}

// forgetChats drops what is kept of the chats ids: their pages and the text that was coming in.
func (m *Machine) forgetChats(ids []string) {
	for _, id := range ids {
		if m.hub == nil {
			return
		}
		m.hub.sessionCache.Invalidate(m.cfg.ID, id)
		m.hub.mu.Lock()
		delete(m.hub.deltas, [2]string{m.cfg.ID, id})
		delete(m.hub.deltaItems, [2]string{m.cfg.ID, id})
		m.hub.mu.Unlock()
		m.mu.Lock()
		delete(m.liveTools, id)
		m.mu.Unlock()
	}
}

func (h *Hub) conversationDeletedPush(m *Machine, id string) {
	m.forgetChats([]string{id})
	key, owner := [2]string{m.cfg.ID, id}, h.machineOwner(m.cfg.ID)
	h.mu.Lock()
	h.replay.DeleteConversation(owner, m.cfg.ID, id)
	watchers := 0
	for c := range h.clients {
		c.mu.Lock()
		if c.subs[key] {
			delete(c.subs, key)
			watchers++
		}
		c.mu.Unlock()
	}
	h.mu.Unlock()
	for i := 0; i < watchers; i++ {
		m.watcherLeft(id)
	}
	if watchers > 0 {
		go m.syncUnwatch(id)
	}
	h.broadcast(deletedConversationEvent(m.cfg.ID, id))
}

// A delayed pre-delete fleet snapshot must not undo an acknowledged deletion.
func (m *Machine) overlayDeletedLocked(list []proto.Session) []proto.Session {
	return sessioncache.OverlayDeleted(list, m.deletedConversations)
}

func (m *Machine) rememberConversationDeleted(row proto.Session) bool {
	unlock := m.lockConversationResponse(row.SessionID)
	defer unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deletedConversations == nil {
		m.deletedConversations = map[string]proto.Session{}
	}
	_, known := m.deletedConversations[row.SessionID]
	m.deletedConversations[row.SessionID] = row
	delete(m.liveTools, row.SessionID)
	m.sessions = m.overlayDeletedLocked(m.sessions)
	m.raws, m.rawsOf = nil, keptList{}
	return !known
}

// Apply the owning manager's successful deletion to the hub's transport mirror
// before returning 200. fleet.sessions is a notification, not an applied ack.
func (h *Hub) acceptConversationDeletionReply(manager string, r *http.Request, requestBody []byte, res assistantwire.HTTPResponse) error {
	id, ok := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/conversations/")
	if !ok || id == "" || strings.Contains(id, "/") || r.Method != http.MethodDelete || res.Status != http.StatusOK {
		return nil
	}
	var request struct {
		Machine string `json:"machine_id"`
	}
	var result struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	if json.Unmarshal(requestBody, &request) != nil || json.Unmarshal(res.Body, &result) != nil || !result.OK || !result.Deleted {
		return errors.New("invalid conversation deletion acknowledgement")
	}
	m := h.localMachine(request.Machine)
	if m == nil || h.machineOwner(m.cfg.ID) != manager {
		return errors.New("conversation deletion acknowledgement belongs to another manager")
	}
	row := proto.Session{MachineID: m.cfg.ID, SessionID: id, Assistant: true, Status: proto.StatusOffline, Title: i18n.T(h.requestLang(r), "assistant-conversation_delete.deleted")}
	row.SetDeleted(true)
	m.rememberConversationDeleted(row)
	h.listCache.RecentStarts().Forget(m.cfg.ID, id)
	h.conversationDeletedPush(m, id)
	h.broadcastSessions(m, m.keptSessions())
	return nil
}
