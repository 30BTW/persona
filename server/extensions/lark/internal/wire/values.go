package wire

import (
	"encoding/json"
	"strings"
)

type (
	// MessageID is the platform's id of a message (om_…).
	MessageID string
	// ThreadID is its id of a topic (omt_…).
	ThreadID string
	// SenderID is who sent a message: a person's OpenID, or the id of a bot's app (cli_…).
	SenderID string
	// ItemID is a document's or minutes' id in the knowledge base.
	ItemID string
	// RowPayload is an outbox row's content as it is stored: the JSON of a ChatBatch for KindChat, of an Item for KindDoc.
	RowPayload json.RawMessage
)

// MessageType is the platform's msg_type. One that is not named here is kept as it came: its text is "[<type>]".
type MessageType string

const (
	MessageText        MessageType = "text"
	MessagePost        MessageType = "post"
	MessageImage       MessageType = "image"
	MessageFile        MessageType = "file"
	MessageMedia       MessageType = "media"
	MessageAudio       MessageType = "audio"
	MessageInteractive MessageType = "interactive"
)

// ChatType is the platform's chat_mode, "" when it did not say. One that is not named here is kept as it came.
type ChatType string

const (
	ChatP2P   ChatType = "p2p"
	ChatGroup ChatType = "group"
	ChatTopic ChatType = "topic"
)

// ConversationKind is what the knowledge base files a chat as.
type ConversationKind string

const (
	ConversationDM    ConversationKind = "dm"
	ConversationGroup ConversationKind = "group"
)

// AttachmentKind is how the platform hands out an attachment. It is the last part of its Ref.
type AttachmentKind string

const (
	AttachmentImage AttachmentKind = "image"
	AttachmentFile  AttachmentKind = "file"
)

// RecordKind is what an index record stands for.
type RecordKind string

const (
	RecordMessage RecordKind = "message"
	RecordDoc     RecordKind = "doc"
	RecordMinute  RecordKind = "minute"
)

// ItemKind is what the knowledge base keeps a document as.
type ItemKind string

const (
	ItemDocs     ItemKind = "docs"
	ItemMeetings ItemKind = "meetings" // minutes
)

// ErrorKind is what an open-platform failure asks for, so that the caller can tell what to do.
type ErrorKind string

const (
	ErrKindAuth         ErrorKind = "auth"          // the access token was refused (refresh, or authorize again if that fails)
	ErrKindInvalidGrant ErrorKind = "invalid_grant" // the refresh token was refused: authorize again
	ErrKindScope        ErrorKind = "scope"         // a scope is missing (not granted or not approved)
	ErrKindRateLimited  ErrorKind = "rate_limited"  // still limited after the backoff
	ErrKindTransient    ErrorKind = "transient"     // a network or 5xx failure
	// ErrKindUnreadable: the open platform never hands out this resource's content through the API, whatever the
	// scopes (a group chat in restricted mode, which forbids copying and forwarding messages). The resource is skipped,
	// not failed: the run goes on and the binding's health stays as it is.
	ErrKindUnreadable ErrorKind = "unreadable"
	ErrKindOther      ErrorKind = "other"
)

// Valid reports whether k is one of the kinds.
func (k ErrorKind) Valid() bool {
	switch k {
	case ErrKindAuth, ErrKindInvalidGrant, ErrKindScope, ErrKindRateLimited, ErrKindTransient, ErrKindUnreadable, ErrKindOther:
		return true
	}
	return false
}

// Failure is why an account's last run failed: a code, and the words the settings page shows. The zero Failure is none.
// It is kept as the words alone, a JSON string, which every version of the hub reads. NewFailure finds the code in them,
// so a Failure is the same before it is kept and after.
type Failure struct {
	Code   ErrorKind
	Detail string
}

// NewFailure is the failure detail tells of. A run writes "<code>: …" or "<resource> <code> …"; words without a code are
// ErrKindOther.
func NewFailure(detail string) Failure {
	if detail == "" {
		return Failure{}
	}
	words := strings.Fields(detail)
	for _, w := range words[:min(len(words), 2)] {
		if code := ErrorKind(strings.TrimSuffix(w, ":")); code.Valid() {
			return Failure{code, detail}
		}
	}
	return Failure{ErrKindOther, detail}
}

// MarshalText gives the words, so that JSON has a Failure as it has any string.
func (f Failure) MarshalText() ([]byte, error) { return []byte(f.Detail), nil }

func (f *Failure) UnmarshalText(detail []byte) error {
	*f = NewFailure(string(detail))
	return nil
}
