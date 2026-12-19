package hub

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// An extension's token may open GET /api/v1/ws when it holds agents.read (extwire/agents_scopes.go), as a scoped
// device holding agents.read does (httpauth.DeviceScope). Its socket is not an app's: it never replays the owner's
// event log, takes only the subscription commands, and its frames are projected to its own manager's machines and the
// conversations and cards that manager may show an extension (extension_private.go). The built-in voice extension's
// link (server/internal/modules/voice/hublink.go) is the caller: it follows the conversations it watches, learns at
// once that a turn ended, and hears the live_calls message that ends a call from another device (reporting its calls
// needs assistant.live_calls.report).

// extensionSocketCommand is the uplink allowlist for an extension's socket: its link subscribes, unsubscribes and
// pings, nothing else.
func extensionSocketCommand(command string) bool {
	switch command {
	case "subscribe", "unsubscribe", "ping":
		return true
	default:
		return false
	}
}

// extensionSocketEvent reports whether an extension's socket may receive a frame of type typ, before its own
// filtering: the events a scoped agents.read socket may see, plus what the voice link reads (the machines' hub ids,
// hook events, interaction events and the live_calls message).
func extensionSocketEvent(typ string) bool {
	switch typ {
	case "hello", "pong", "machines", "sessions", "interaction", "interaction_resolved",
		"items", "delta", "live", "screen", "hook_event", "live_calls":
		return true
	default:
		return false
	}
}

// extensionSessionVisible says whether conversation sid on computer machine is one extension c may see: its manager's
// machine and a listed conversation, not one in a space when spaces are hidden from it (extension_private.go).
func (c *client) extensionSessionVisible(machine, sid string) bool {
	if c.hub == nil || machine == "" || sid == "" {
		return false
	}
	if c.manager != "" && c.hub.machineOwner(machine) != c.manager {
		return false
	}
	m := c.hub.localMachine(machine)
	if m == nil {
		return false
	}
	s, ok := m.session(sid)
	if !ok {
		return false
	}
	return !(c.extSpacesHidden && spaceSession(&s))
}

// extensionSeenInteractionsMost bounds the card ids one extension's socket remembers as forwarded: a resolution of
// a card older than the bound is dropped, as an extension that old cannot still be waiting on it.
const extensionSeenInteractionsMost = 256

// noteExtensionInteraction remembers that card id was forwarded to the extension, dropping the oldest when the
// bound is reached (extensionSocketFrame runs on the connection's own goroutine).
func (c *client) noteExtensionInteraction(id string) {
	if id == "" {
		return
	}
	if c.seenInteractions == nil {
		c.seenInteractions = map[string]struct{}{}
	}
	if _, ok := c.seenInteractions[id]; ok {
		return
	}
	c.seenInteractions[id] = struct{}{}
	c.seenInteractionOrder = append(c.seenInteractionOrder, id)
	if len(c.seenInteractionOrder) > extensionSeenInteractionsMost {
		oldest := c.seenInteractionOrder[0]
		c.seenInteractionOrder = c.seenInteractionOrder[1:]
		delete(c.seenInteractions, oldest)
	}
}

// takeExtensionInteraction reports whether card id was forwarded to the extension and forgets it.
func (c *client) takeExtensionInteraction(id string) bool {
	if _, ok := c.seenInteractions[id]; !ok {
		return false
	}
	delete(c.seenInteractions, id)
	for i, seen := range c.seenInteractionOrder {
		if seen == id {
			c.seenInteractionOrder = append(c.seenInteractionOrder[:i], c.seenInteractionOrder[i+1:]...)
			break
		}
	}
	return true
}

// extensionInteractionVisible says whether card ix is one extension c may see: its own manager's, never a private
// one, and not one of a space when spaces are hidden from it (as GET /api/v1/interactions filters them).
func (c *client) extensionInteractionVisible(ix proto.Interaction) bool {
	if ix.Private || c.hub == nil {
		return false
	}
	if c.manager != "" && cmp.Or(ix.Manager, assistantwire.AssistantID) != c.manager {
		return false
	}
	return !(c.extSpacesHidden && c.hub.hiddenFromExtensions(ix))
}

// extensionSocketFrame filters one outbound frame for an extension's socket; nil drops it. It mirrors the scoped
// socket's projection for the events it shares and keeps what the voice link needs, filtered to what agents.read
// (and machines.read for the machine list) would show the extension over HTTP.
func (c *client) extensionSocketFrame(data []byte) []byte {
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil {
		return nil
	}
	var kind string
	if json.Unmarshal(frame["type"], &kind) != nil || !extensionSocketEvent(kind) {
		return nil
	}
	switch kind {
	case "hello":
		out := map[string]json.RawMessage{"type": frame["type"]}
		for _, key := range []string{"server_version", "protocol", "client_id", "locale", "hub_id"} {
			if v, ok := frame[key]; ok {
				out[key] = v
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "pong":
		out := map[string]json.RawMessage{"type": frame["type"]}
		if v, ok := frame["id"]; ok {
			out["id"] = v
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "machines":
		if !slices.Contains(c.scopes, extwire.ScopeMachinesRead) || c.hub == nil {
			return nil
		}
		var list []proto.Machine
		if json.Unmarshal(frame["machines"], &list) != nil {
			return nil
		}
		shown := make([]proto.Machine, 0, len(list))
		for _, m := range list {
			if c.manager == "" || cmp.Or(m.Manager, c.hub.machineOwner(m.ID)) == c.manager {
				shown = append(shown, m)
			}
		}
		raw, err := json.Marshal(shown)
		if err != nil {
			return nil
		}
		frame["machines"] = raw
		b, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return b
	case "sessions":
		if c.hub == nil {
			return nil
		}
		var mid string
		_ = json.Unmarshal(frame["machine_id"], &mid)
		var rows []proto.Session
		if json.Unmarshal(frame["sessions"], &rows) != nil {
			return nil
		}
		shown := make([]proto.Session, 0, len(rows))
		for _, s := range rows {
			if c.manager != "" && cmp.Or(s.Manager, c.hub.machineOwner(s.MachineID)) != c.manager {
				continue
			}
			if c.extSpacesHidden && spaceSession(&s) {
				continue
			}
			shown = append(shown, s)
		}
		if len(shown) == len(rows) && (mid == "" || c.manager == "" || c.hub.machineOwner(mid) == c.manager) {
			return data
		}
		raw, err := json.Marshal(shown)
		if err != nil {
			return nil
		}
		frame["sessions"] = raw
		b, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return b
	case "interaction":
		var ev proto.InteractionEvent
		if json.Unmarshal(data, &ev) != nil || !c.extensionInteractionVisible(ev.Interaction) {
			return nil
		}
		c.noteExtensionInteraction(ev.Interaction.ID)
		return data
	case "interaction_resolved":
		// Only a card this socket saw may be withdrawn, and only its type, id and created_at: the answers, reason
		// and answerer belong to the card's own conversation, not the extension (the voice link reads only the id).
		var ev struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &ev) != nil || !c.takeExtensionInteraction(ev.ID) {
			return nil
		}
		out := map[string]json.RawMessage{"type": frame["type"], "id": frame["id"]}
		if v, ok := frame["created_at"]; ok {
			out["created_at"] = v
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "live_calls":
		if !slices.Contains(c.scopes, extwire.ScopeAssistantLiveCallsReport) {
			return nil
		}
		return data
	case "items", "delta", "live", "screen", "hook_event":
		var mid, sid string
		if json.Unmarshal(frame["machine_id"], &mid) != nil || json.Unmarshal(frame["session_id"], &sid) != nil ||
			!c.extensionSessionVisible(mid, sid) {
			return nil
		}
		c.mu.Lock()
		subscribed := c.subs[[2]string{mid, sid}]
		c.mu.Unlock()
		if !subscribed {
			return nil
		}
		return data
	}
	return nil
}
