package codexdaemon

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
)

// RemoteThreadStatus is the decoded status object of a Codex thread.
type RemoteThreadStatus struct {
	statusType  string
	activeFlags []string
}

// UnmarshalJSON decodes a thread status object from a Codex app-server payload.
func (s *RemoteThreadStatus) UnmarshalJSON(raw []byte) error {
	var wire struct {
		Type        string   `json:"type"`
		ActiveFlags []string `json:"activeFlags"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	s.statusType, s.activeFlags = wire.Type, wire.ActiveFlags
	return nil
}

// Type returns the raw Codex thread status type string.
func (s RemoteThreadStatus) Type() string { return s.statusType }

// ActiveFlags returns the raw Codex thread active status flags.
func (s RemoteThreadStatus) ActiveFlags() []string { return s.activeFlags }

// SessionStatus maps the thread status into Persona's session status string.
func (s RemoteThreadStatus) SessionStatus() string {
	return SessionStatus(s.statusType, s.activeFlags)
}

// RemoteNotification is the parsed JSON payload of a Codex app-server event.
type RemoteNotification struct {
	threadID   string
	turnID     string
	itemID     string
	delta      string
	requestID  json.RawMessage
	turnObjID  string
	turnStatus string
	turnError  json.RawMessage
	item       RemoteEventItem
	settings   codex.SettingsEvent
	status     RemoteThreadStatus
	threadName *string
}

// UnmarshalJSON decodes a Codex app-server notification payload.
func (n *RemoteNotification) UnmarshalJSON(raw []byte) error {
	var wire struct {
		ThreadID  string          `json:"threadId"`
		TurnID    string          `json:"turnId"`
		ItemID    string          `json:"itemId"`
		Delta     string          `json:"delta"`
		RequestID json.RawMessage `json:"requestId"`
		Turn      struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"turn"`
		Item       RemoteEventItem     `json:"item"`
		Settings   codex.SettingsEvent `json:"threadSettings"`
		Status     RemoteThreadStatus  `json:"status"`
		ThreadName *string             `json:"threadName"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	n.threadID = wire.ThreadID
	n.turnID = wire.TurnID
	n.itemID = wire.ItemID
	n.delta = wire.Delta
	n.requestID = wire.RequestID
	n.turnObjID = wire.Turn.ID
	n.turnStatus = wire.Turn.Status
	n.turnError = wire.Turn.Error
	n.item = wire.Item
	n.settings = wire.Settings
	n.status = wire.Status
	n.threadName = wire.ThreadName
	return nil
}

func (n RemoteNotification) ThreadID() string              { return n.threadID }
func (n RemoteNotification) TurnID() string                { return n.turnID }
func (n RemoteNotification) ItemID() string                { return n.itemID }
func (n RemoteNotification) Delta() string                 { return n.delta }
func (n RemoteNotification) RequestID() json.RawMessage    { return n.requestID }
func (n RemoteNotification) TurnObjID() string             { return n.turnObjID }
func (n RemoteNotification) TurnStatus() string            { return n.turnStatus }
func (n RemoteNotification) TurnError() json.RawMessage    { return n.turnError }
func (n RemoteNotification) Item() RemoteEventItem         { return n.item }
func (n RemoteNotification) Settings() codex.SettingsEvent { return n.settings }
func (n RemoteNotification) Status() RemoteThreadStatus    { return n.status }
func (n RemoteNotification) ThreadName() *string           { return n.threadName }

// ShouldNotifyMethod reports whether a Codex notification method triggers a
// node-level Codex state notification.
func ShouldNotifyMethod(method string) bool {
	switch method {
	case "turn/started", "turn/completed", "thread/settings/updated", "thread/reverted",
		"thread/status/changed", "thread/archived", "thread/unarchived", "thread/closed",
		"thread/name/updated", "thread/queue/changed", "item/plan/delta", "turn/plan/updated":
		return true
	}
	return false
}

// RemoteEventItem is the `item` object of a Codex app-server event. Some
// servers nest it under `payload`; UnmarshalJSON accepts both shapes.
type RemoteEventItem = remoteEventItem

type remoteEventItem struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	ClientID string `json:"clientId"` // userMessage: the id its sender gave it
	Phase    string `json:"phase"`    // agentMessage: "commentary" | "final_answer"
	Text     string `json:"text"`
	Changes  []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

// UnmarshalJSON reads either a flat item or an envelope carrying the item in
// its payload field.
func (it *remoteEventItem) UnmarshalJSON(raw []byte) error {
	type plain remoteEventItem
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
		*plain
	}
	envelope.plain = (*plain)(it)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if len(envelope.Payload) > 0 && string(envelope.Payload) != "null" {
		return json.Unmarshal(envelope.Payload, (*plain)(it))
	}
	return nil
}

// EventTurnMatches reports whether an item event's turnId belongs to the
// thread's active turn (or is empty). Late notifications from an already-ended
// turn or a different active turn return false.
func EventTurnMatches(eventTurn, activeTurn, endedTurn string) bool {
	if eventTurn == "" {
		return true
	}
	if activeTurn != "" {
		return eventTurn == activeTurn
	}
	return eventTurn != endedTurn
}

// ItemClearsLiveText reports whether a non-message Codex turn item boundary
// supersedes any previously completed live reply text for the current turn.
func ItemClearsLiveText(itemType string) bool {
	return itemType != "" && itemType != "agentMessage" && itemType != "plan" && itemType != "subAgentActivity"
}
