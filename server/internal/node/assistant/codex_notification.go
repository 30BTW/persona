// Wave 12-3 Codex notification parsing and turn-completion classification.
// The connection keeps the state machine and its locks; this package owns the
// typed wire projection and the pure failure classification.
package assistant

import (
	"cmp"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// W123CodexNotification is the subset of an app-server notification params
// the assistant connection reads.
type W123CodexNotification struct {
	threadID      string
	settings      codex.SettingsEvent
	turnID        string
	delta         string
	turnIDObj     string
	turnStatus    string
	turnError     json.RawMessage
	itemType      string
	itemID        string
	itemPhase     string
	itemText      string
	itemChanges   []string
	errorMsg      string
	willRetry     bool
	requestID     json.RawMessage
	inputTokens   int64
	contextWindow int64
}

// ParseW123CodexNotification decodes one notification. It returns false when
// the frame is not a shape the connection handles.
func ParseW123CodexNotification(params json.RawMessage) (W123CodexNotification, bool) {
	var ev struct {
		ThreadID string              `json:"threadId"`
		Settings codex.SettingsEvent `json:"threadSettings"`
		TurnID   string              `json:"turnId"`
		ItemID   string              `json:"itemId"`
		Delta    string              `json:"delta"`
		Turn     struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"turn"`
		Item struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Phase   string `json:"phase"`
			Text    string `json:"text"`
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		} `json:"item"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		WillRetry bool            `json:"willRetry"`
		RequestID json.RawMessage `json:"requestId"`
		// TokenUsage: thread/tokenUsage/updated, a request's usage and the model's window (#10278).
		TokenUsage struct {
			Last struct {
				InputTokens int64 `json:"inputTokens"`
			} `json:"last"`
			ModelContextWindow int64 `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return W123CodexNotification{}, false
	}
	changes := make([]string, 0, len(ev.Item.Changes))
	for _, ch := range ev.Item.Changes {
		changes = append(changes, ch.Path)
	}
	return W123CodexNotification{
		threadID: ev.ThreadID, settings: ev.Settings, turnID: ev.TurnID, delta: ev.Delta,
		turnIDObj: ev.Turn.ID, turnStatus: ev.Turn.Status, turnError: ev.Turn.Error,
		itemType: ev.Item.Type, itemID: cmp.Or(ev.Item.ID, ev.ItemID), itemPhase: ev.Item.Phase, itemText: ev.Item.Text, itemChanges: changes,
		errorMsg: ev.Error.Message, willRetry: ev.WillRetry, requestID: ev.RequestID,
		inputTokens: ev.TokenUsage.Last.InputTokens, contextWindow: ev.TokenUsage.ModelContextWindow,
	}, true
}

// ThreadID returns the notification's thread id.
func (e W123CodexNotification) ThreadID() string { return e.threadID }

// Settings returns the thread settings event.
func (e W123CodexNotification) Settings() codex.SettingsEvent { return e.settings }

// TurnID returns the top-level turnId field.
func (e W123CodexNotification) TurnID() string { return e.turnID }

// Delta returns the streaming text delta.
func (e W123CodexNotification) Delta() string { return e.delta }

// TurnObjectID returns the nested turn.id field.
func (e W123CodexNotification) TurnObjectID() string { return e.turnIDObj }

// TurnStatus returns the nested turn.status field.
func (e W123CodexNotification) TurnStatus() string { return e.turnStatus }

// TurnError returns the nested turn.error raw JSON.
func (e W123CodexNotification) TurnError() json.RawMessage { return e.turnError }

// ItemType returns the item type.
func (e W123CodexNotification) ItemType() string { return e.itemType }

// ItemID returns the item id.
func (e W123CodexNotification) ItemID() string { return e.itemID }

// ItemPhase returns the item phase (e.g. "commentary" or "final_answer").
func (e W123CodexNotification) ItemPhase() string { return e.itemPhase }

// ItemText returns the item text.
func (e W123CodexNotification) ItemText() string { return e.itemText }

// ItemChangePaths returns the file paths in a fileChange item.
func (e W123CodexNotification) ItemChangePaths() []string { return e.itemChanges }

// ErrorMessage returns the error notification message.
func (e W123CodexNotification) ErrorMessage() string { return e.errorMsg }

// WillRetry reports whether the error notification says it will retry.
func (e W123CodexNotification) WillRetry() bool { return e.willRetry }

// RequestID returns the serverRequest/resolved request id raw JSON.
func (e W123CodexNotification) RequestID() json.RawMessage { return e.requestID }

// InputTokens returns the last request's input token count.
func (e W123CodexNotification) InputTokens() int64 { return e.inputTokens }

// ContextWindow returns the model context window.
func (e W123CodexNotification) ContextWindow() int64 { return e.contextWindow }

// W123CodexTurnFailure classifies a turn/completed failure from its status
// and error payload. Interrupted turns are not failures.
func W123CodexTurnFailure(status string, turnError json.RawMessage) (failure, failureKind string, modelServiceFailure bool) {
	if status == "interrupted" {
		return "", "", false
	}
	if len(turnError) > 0 && string(turnError) != "null" {
		failure, failureKind, modelServiceFailure = transcript.CodexTurnErrorRecovery(turnError)
	}
	if failure == "" && (status == "failed" || (status != "completed" && status != "")) {
		failure = transcript.CodexTurnFailed
	}
	return failure, failureKind, modelServiceFailure
}

// W123CodexFailureKinds builds the error-kind list, adding the model service
// failure kind and downgrading the effective kind to transient except user
// and usage-limit kinds.
func W123CodexFailureKinds(failureKind string, modelServiceFailure bool, serviceFailureKind string) (kinds []string, effectiveKind string) {
	kinds = []string{failureKind}
	effectiveKind = failureKind
	if modelServiceFailure {
		kinds = append(kinds, serviceFailureKind)
		if failureKind != proto.TurnErrorUser && failureKind != proto.TurnErrorUsageLimit {
			effectiveKind = proto.TurnErrorTransient
		}
	}
	return kinds, effectiveKind
}
