package wire

import (
	"context"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// Kind is what an outbox row carries.
type Kind string

const (
	KindChat Kind = "chat" // a ChatBatch
	KindDoc  Kind = "doc"  // an Item
)

// Row is one row of the outbox. Seq and CreatedAt are the storage's.
type Row struct {
	Seq          int64
	Kind         Kind
	CanonicalKey string
	Payload      RowPayload
	CreatedAt    time.Time
}

// ChatBatch is a chat row's payload: the knowledge base's batch of one conversation, in the part the sync fills. Its JSON
// is the hub's to the byte (connectorwire.ChatBatch), so either sync reads the other's rows.
type ChatBatch struct {
	Chat     SourceChat              `json:"chat,omitempty"`
	Messages []history.SourceMessage `json:"messages,omitempty"`
}

// SourceChat is a batch's conversation.
type SourceChat struct {
	ID        ChatID           `json:"id"`
	Name      string           `json:"name"`
	Kind      ConversationKind `json:"kind"`
	Topic     bool             `json:"topic,omitempty"`
	UpdatedAt time.Time        `json:"updated_at,omitempty"` // never set, and written all the same
}

// Item is a document row's payload: the knowledge base's item (kbwire.Item), in the part the sync fills.
type Item struct {
	Kind         ItemKind    `json:"kind"`
	Source       string      `json:"source,omitempty"`
	ID           ItemID      `json:"id"`
	Title        string      `json:"title"`
	URL          string      `json:"url,omitempty"`
	At           time.Time   `json:"at,omitempty"`
	Note         string      `json:"note,omitempty"`
	Seen         time.Time   `json:"seen"`
	Signals      []string    `json:"signals,omitempty"`
	CanonicalKey string      `json:"canonical_key,omitempty"`
	Aliases      []string    `json:"aliases,omitempty"`
	Revision     int64       `json:"revision,omitempty"`
	BodyHash     string      `json:"body_hash,omitempty"`
	Content      string      `json:"content,omitempty"`
	Sources      []SourceRef `json:"sources,omitempty"`
	Relevance    int         `json:"relevance"`           // the knowledge base's own
	TaggedAt     time.Time   `json:"tagged_at,omitempty"` // likewise
}

// LinkStub is an entry of the knowledge base that has a link and no body.
type LinkStub struct {
	Source SourceRef
	URL    string
	At     time.Time
}

// Reader reads one account (syncread.Syncer).
type Reader interface {
	Run(ctx context.Context, b Binding, token func(context.Context) (string, error), cursors map[string]string, idx Index) (Result, error)
	ResolveNamesWithFallback(ctx context.Context, b Binding, token func(context.Context) (string, error), req NameResolveRequest) (NameResolveResult, error)
	ExtractDocLinks(text string) []PendingLinkCandidate
	MergePendingLinks(existingCursor string, add []PendingLinkCandidate) (updatedCursor string, added int)
}

// Store is where the account's cursors, the index of everything read and the outbox are kept.
type Store interface {
	Cursors(ctx context.Context) (map[string]string, error)
	Index(ctx context.Context, keys []string) (map[string]IndexRecord, error)
	OutboxAfter(ctx context.Context, kind Kind, after int64, limit int) ([]Row, error)
	// Commit saves cursors (those not named stay), merges recs into the index and appends rows, all of it or nothing. It
	// answers syncrun.ErrRefused once the run may not write any more.
	Commit(ctx context.Context, cursors map[string]string, recs []IndexRecord, rows []Row) error
}

// Env is what a run needs of whoever runs it.
type Env struct {
	Reader Reader
	Store  Store
	Token  func(context.Context) (string, error)
	// Refresh gets another token after the platform refused refused.
	Refresh func(ctx context.Context, refused string) error
	// Stubs are the knowledge base's entries from other sources that have a link and no body, at most limit.
	Stubs func(ctx context.Context, limit int) ([]LinkStub, error)
	// Committed is told the messages of the run's commit, once it is done.
	Committed func([]Message)
	Now       func() time.Time
	Logf      func(format string, args ...any)
}

// Job is the account and what is due besides reading it.
type Job struct {
	Binding Binding
	// NamesDue and LinksDue ask for the repairs of an earlier version's messages.
	NamesDue, LinksDue bool
	// OnlyChatReader: no other account reads chats, so a message without an index record is this one's.
	OnlyChatReader bool
}

// Outcome is how a run went. Err failed the reading and CommitErr the hand-over; neither moved anything.
type Outcome struct {
	Started              time.Time // when the run began
	Result               Result
	Err, CommitErr       error
	Chats, Docs          int  // rows handed over
	Progress             bool // something was read, or a cursor moved
	NamesDone, LinksDone bool
	NamesRan             bool
	NamesWarning         string // why the name repair stopped short
}
