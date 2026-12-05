package assistantwire

import (
	"encoding/json"
	"time"
)

// FeedItem is one item the hub inserted into an assistant conversation. Clients merge it with the transcript by At.
type FeedItem struct {
	ID           string          `json:"id"`
	Conversation string          `json:"conversation"`
	At           time.Time       `json:"at"`
	Kind         string          `json:"kind"`
	Ref          string          `json:"ref,omitempty"`
	Body         json.RawMessage `json:"body,omitempty"`
}

// FeedEventType identifies a conversation feed broadcast.
type FeedEventType string

const FeedItemChanged FeedEventType = "assistant_feed"

// FeedEvent carries an inserted or updated item to the clients watching a conversation.
type FeedEvent struct {
	Conversation string        `json:"conversation"`
	Item         FeedItem      `json:"item"`
	Type         FeedEventType `json:"type"`
}

// TaskCard is a stable rendering slot for a task's plan, progress and completion.
// The feed remains an immutable audit log. These are upserts for the events in
// this response, not a replacement list; an empty page never deletes a card.
type TaskCard struct {
	ID        string    `json:"id"`
	TodoID    string    `json:"todo_id,omitempty"`
	PlanID    string    `json:"plan_id,omitempty"`
	Index     *int      `json:"index,omitempty"`
	At        time.Time `json:"at"`
	UpdatedAt time.Time `json:"updated_at"`
	State     string    `json:"state"`
	// Reason is why the card is in its current state when the hub knows: an admission-gate queue's waiting reason.
	// Clients that do not render it yet simply ignore the field.
	Reason    string `json:"reason,omitempty"`
	ReceiptID string `json:"receipt_id,omitempty"`
	ReportID  string `json:"report_id,omitempty"`
}
