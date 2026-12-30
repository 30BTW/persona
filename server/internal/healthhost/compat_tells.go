package healthhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
)

const compatTellExecutedSuffix = "/tells/executed"

// ClaimedTells is the host-side client for the claimed Health extension's tell
// inbox. The plugin owns the received/delivered/executed lifecycle; the host only
// reports the turn execution fact it observed in the conversation pipeline.
type ClaimedTells struct {
	transport CompatTransport
}

// NewClaimedTells adapts the extension transport when the composition provides one.
// A nil transport fails every write closed instead of acknowledging a receipt that
// was not stored.
func NewClaimedTells(source any) ClaimedTells {
	transport, _ := source.(CompatTransport)
	return ClaimedTells{transport: transport}
}

// MarkExecuted reports that the conversation turn carrying tellID actually ran.
// The plugin rejects a tell still in the received state, so callers must invoke this
// only after a real turn completion, never from the send acknowledgement.
func (c ClaimedTells) MarkExecuted(ctx context.Context, tellID, executionID, conversationID string) error {
	if c.transport == nil {
		return errors.New("claimed Health tell transport is unavailable")
	}
	body, err := json.Marshal(struct {
		TellID         string `json:"tell_id"`
		ExecutionID    string `json:"execution_id"`
		ConversationID string `json:"conversation_id,omitempty"`
	}{TellID: tellID, ExecutionID: executionID, ConversationID: conversationID})
	if err != nil {
		return err
	}
	req, err := newCompatRequest(ctx, http.MethodPost, compatTellExecutedSuffix, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, compatTellExecutedSuffix); err != nil {
		return err
	}
	if answer.Code != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(answer.Body.Bytes(), &failure)
		return &CompatHTTPError{status: answer.Code, code: failure.Code, message: failure.Error}
	}
	return nil
}
