package rollout

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

// envelope is the outer line shape. Some writers add "ordinal" next to
// timestamp/type.
type envelope struct {
	Timestamp json.RawMessage `json:"timestamp"`
	Type      string          `json:"type"`
	Ordinal   int64           `json:"ordinal"`
	Payload   json.RawMessage `json:"payload"`
}

// Decode parses one complete rollout line into an Event. A line that is not a
// JSON object or that fails to parse returns an error; callers scanning a
// live file decide whether to skip malformed lines. Decode never panics on
// unknown or null payloads.
func Decode(line []byte, offset int64) (*Event, error) {
	var env envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}
	if isJSONNull(line) {
		return nil, errors.New("rollout: line must be a JSON object")
	}
	ev := &Event{
		Offset:    offset,
		Timestamp: parseOptionalTimestamp(env.Timestamp),
		Type:      env.Type,
		Ordinal:   env.Ordinal,
		Payload:   env.Payload,
	}
	trimmedPayload := trimJSONSpace(env.Payload)
	if len(trimmedPayload) == 0 || bytes.Equal(trimmedPayload, []byte("null")) {
		// Some records (world_state) carry fields at the outer level or no
		// payload at all; the envelope itself is still a valid event.
		return ev, nil
	}
	if err := decodePayload(ev, trimmedPayload); err != nil {
		// A payload shape this version cannot model must not lose the event:
		// the raw payload is retained and the typed fields stay zero.
		return ev, nil
	}
	return ev, nil
}

// trimJSONSpace trims only RFC 8259 JSON whitespace (space, tab, LF, CR).
func trimJSONSpace(b []byte) []byte {
	return bytes.Trim(b, " \t\n\r")
}

func isJSONNull(b []byte) bool {
	return bytes.Equal(trimJSONSpace(b), []byte("null"))
}

func parseOptionalTimestamp(raw json.RawMessage) time.Time {
	trimmed := trimJSONSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return time.Time{}
	}
	var ts time.Time
	if err := json.Unmarshal(trimmed, &ts); err == nil {
		return ts
	}
	return time.Time{}
}

func unmarshalItem(raw []byte) (Item, error) {
	var it Item
	if err := json.Unmarshal(raw, &it); err == nil {
		return it, nil
	}
	var fallback struct {
		Type json.RawMessage `json:"type"`
		Item
	}
	if err := json.Unmarshal(raw, &fallback); err != nil {
		return Item{}, err
	}
	return fallback.Item, nil
}

func unmarshalMessageEvent(raw []byte) (MessageEvent, error) {
	var m MessageEvent
	if err := json.Unmarshal(raw, &m); err == nil {
		return m, nil
	}
	var fallback struct {
		Type json.RawMessage `json:"type"`
		Item json.RawMessage `json:"item"`
		MessageEvent
	}
	if err := json.Unmarshal(raw, &fallback); err != nil {
		return MessageEvent{}, err
	}
	m = fallback.MessageEvent
	if len(fallback.Type) > 0 {
		var s string
		if json.Unmarshal(fallback.Type, &s) == nil {
			m.Type = s
		}
	}
	if trimmedItem := trimJSONSpace(fallback.Item); len(trimmedItem) > 0 && !bytes.Equal(trimmedItem, []byte("null")) {
		it, err := unmarshalItem(trimmedItem)
		if err != nil {
			return MessageEvent{}, err
		}
		m.Item = &it
	}
	return m, nil
}

func decodePayload(ev *Event, raw json.RawMessage) error {
	trimmed := trimJSONSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("rollout: payload must be a JSON object")
	}
	var head struct {
		Type json.RawMessage `json:"type"`
	}
	if err := json.Unmarshal(trimmed, &head); err != nil {
		return err
	}
	if len(head.Type) > 0 {
		var payloadType string
		if err := json.Unmarshal(head.Type, &payloadType); err == nil {
			ev.PayloadType = payloadType
		}
	}

	switch ev.Type {
	case TypeSessionMeta:
		var rawMeta struct {
			ID         string          `json:"id"`
			SessionID  string          `json:"session_id"`
			Cwd        string          `json:"cwd"`
			CLIVersion string          `json:"cli_version"`
			Originator string          `json:"originator"`
			Timestamp  json.RawMessage `json:"timestamp"`
		}
		if err := json.Unmarshal(trimmed, &rawMeta); err != nil {
			return err
		}
		ev.Session = &SessionMeta{
			ID:         rawMeta.ID,
			SessionID:  rawMeta.SessionID,
			Cwd:        rawMeta.Cwd,
			CLIVersion: rawMeta.CLIVersion,
			Originator: rawMeta.Originator,
			Timestamp:  parseOptionalTimestamp(rawMeta.Timestamp),
		}
	case TypeTurnContext:
		var c TurnContext
		if err := json.Unmarshal(trimmed, &c); err != nil {
			return err
		}
		ev.Context = &c
	case TypeTokenUsage:
		var u UsageRecord
		if err := json.Unmarshal(trimmed, &u); err != nil {
			return err
		}
		ev.UsageRecord = &u
	case TypeHistoryMutation:
		var hm HistoryMutation
		if err := json.Unmarshal(trimmed, &hm); err != nil {
			return err
		}
		for i := range hm.DisplayCompletions {
			if hm.DisplayCompletions[i].TurnID == "" {
				hm.DisplayCompletions[i].TurnID = hm.TurnID
			}
			if hm.DisplayCompletions[i].Item != nil {
				hydrateItem(hm.DisplayCompletions[i].Item)
			}
		}
		ev.HistoryMutation = &hm
	case TypeResponseItem:
		it, err := unmarshalItem(trimmed)
		if err != nil {
			return err
		}
		hydrateItem(&it)
		ev.Item = &it
	case TypeEventMsg:
		m, err := unmarshalMessageEvent(trimmed)
		if err != nil {
			return err
		}
		if m.Item != nil {
			hydrateItem(m.Item)
		}
		ev.Message = &m
		if ev.PayloadType == PayloadItemCompleted || ev.PayloadType == PayloadItemStarted {
			ev.Item = m.Item
		}
	}
	return nil
}

// hydrateItem fills convenience slices and text fields from structured shapes
// (reasoning "summary" arrays and tool output payloads).
func hydrateItem(it *Item) {
	if len(it.SummaryText) == 0 {
		for _, s := range it.Summary {
			if s.Text != "" {
				it.SummaryText = append(it.SummaryText, s.Text)
			}
		}
	}
	if it.Text == "" && len(it.Output) > 0 {
		it.Text = extractOutputText(it.Output)
	}
	if !it.IsError && len(it.Output) > 0 && outputIndicatesError(it.Output) {
		it.IsError = true
	}
}

// SessionID returns the event's best-known session/thread id across the
// envelope shapes.
func (e *Event) SessionID() string {
	if e == nil {
		return ""
	}
	if e.Session != nil {
		if e.Session.ID != "" {
			return e.Session.ID
		}
		return e.Session.SessionID
	}
	if e.UsageRecord != nil {
		if e.UsageRecord.ThreadID != "" {
			return e.UsageRecord.ThreadID
		}
		return e.UsageRecord.SessionID
	}
	if e.Message != nil {
		return e.Message.ThreadID
	}
	return ""
}
