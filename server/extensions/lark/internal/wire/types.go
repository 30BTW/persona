// Package wire is what the Lark sync's reader (syncread) and its run (syncrun) are given and give back. The hub has types
// of its own for what it stores and sends on (larksyncwire), which the built-in sync converts to and from
// (server/internal/modules/lark/larksync/reader.go). Values that reach storage (keys, cursors, entries) are the same in both.
//
//persona:layer contract
package wire

import (
	"context"
	"time"
)

// ConnectorID is the knowledge-base connector the sync files everything under.
const ConnectorID = "larksync"

// Scope tiers: what the owner lets a bot's app read as them. Docs is the standard pack a company tenant's admin more
// readily approves; Full adds the chat history and file downloads.
const (
	TierDocs = "docs_standard"
	TierFull = "full_with_im"
)

// Resources: what one run reads. A binding's cursors are keyed by "<resource>" or "<resource>:<scope id>".
const (
	ResIM      = "im"
	ResSearch  = "search"
	ResDrive   = "drive"
	ResWiki    = "wiki"
	ResMinutes = "minutes"
	// ResDocSearch finds every document the owner can read (shared with them included) through document search;
	// ResMinuteSearch lists the minutes the owner owns or took part in. Each one's cursor is its own progress (JSON).
	ResDocSearch    = "docs_search"
	ResMinuteSearch = "minutes_search"

	// PendingLinksCursor is the per-binding cursor key in lark_sync_cursors holding the persistent queue of unfetched
	// or retryable linked cloud documents discovered in synced messages.
	PendingLinksCursor = "links_queue"

	// SenderNamesCursor is the per-binding cursor key holding the name book: display names the sync learned for
	// senders and mentioned users (open_id or app_id -> name), so a member who left a group or a bot another message
	// mentioned is still named.
	SenderNamesCursor = "sender_names"
	// SenderNamesProgressCursor is the per-binding cursor key holding how far the sender-name backfill got: each
	// large group's member list position, and the lookups that already found nothing (retried after a week), so the
	// backfill runs in rounds that each have their own budget and resume where the last one stopped. Opaque to the
	// manager; an older hub ignores it.
	SenderNamesProgressCursor = "sender_names:progress"
)

// Canonical-key prefixes: one piece of content has one key whichever bot, account or entry point read it.
const (
	KeyMessage = "feishu_msg:"    // + om_ message id
	KeyDoc     = "feishu_doc:"    // + obj_token (docx, sheet, bitable, file; a wiki node resolves to its obj_token)
	KeyMinute  = "feishu_minute:" // + minute token
)

// Entry points a piece of content was found through (SourceRef.Entry).
const (
	EntryChat         = "chat"
	EntrySearch       = "search"
	EntryDrive        = "drive"
	EntryWiki         = "wiki"
	EntryDocSearch    = "doc_search"    // found by document search (a document shared with the owner, say)
	EntryMinuteSearch = "minute_search" // found by listing the owner's minutes
	EntryMessage      = "message_link"  // a link in a message
	EntryGateway      = "gateway"       // already in the knowledge base from the Lark gateway
)

// SourceRef is one place a piece of content was read from.
type SourceRef struct {
	Channel string    `json:"channel"`
	Binding string    `json:"binding,omitempty"`
	Account string    `json:"account,omitempty"`
	Entry   string    `json:"entry,omitempty"`
	SeenAt  time.Time `json:"seen_at,omitempty"`
}

// App is the app a run reads through. Domain is "", "feishu", "lark" or the open platform's URL.
type App struct {
	AppID  string
	Domain string
}

// Errors the readers and the OAuth return are *Error with one of these kinds, so the manager can tell what to do.
const (
	ErrKindAuth         = "auth"          // the access token was refused (refresh, or authorize again if that fails)
	ErrKindInvalidGrant = "invalid_grant" // the refresh token was refused: authorize again
	ErrKindScope        = "scope"         // a scope is missing (not granted or not approved)
	ErrKindRateLimited  = "rate_limited"  // still limited after the backoff
	ErrKindTransient    = "transient"     // a network or 5xx failure
	// ErrKindUnreadable: the open platform never hands out this resource's content through the API, whatever the
	// scopes (a group chat in restricted mode, which forbids copying and forwarding messages). The resource is skipped,
	// not failed: the run goes on and the binding's health stays as it is.
	ErrKindUnreadable = "unreadable"
	ErrKindOther      = "other"
)

// Error is an open-platform failure.
type Error struct {
	Kind       string
	Op         string
	Code       int
	HTTPStatus int
	Msg        string
	// RetryAfter is how long the platform asked to wait (rate limits), 0 when it did not say.
	RetryAfter time.Duration
}

func (e *Error) Transient() bool { return e != nil && e.Kind == ErrKindTransient }

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	return "lark " + e.Op + ": " + e.Kind + " " + e.Msg
}

// Sync modes (Binding.Mode): ModeFull ("", the default) runs the full daily sync; ModeIM runs only the lightweight
// IM incremental sync (new messages since cursors, plus cloud document and minutes links in those messages).
const (
	ModeFull = ""
	ModeIM   = "im"
)

// Binding is one (account, bot) pair a run reads for.
type Binding struct {
	Key       string // stable: "<bot_id>~<account_id>"
	BotID     string
	AccountID string
	// Label is the account's name the owner gave it ("Work"), for logs and the sources.
	Label string
	Tier  string
	// Mode selects which readers run: ModeFull ("") runs every reader; ModeIM reads only IM messages since cursors
	// and follows linked cloud documents and minutes found in those messages.
	Mode string
	App  App
	// Backfill is how far back the first run reads (no cursor yet).
	Backfill time.Duration
	// Budget bounds one run; what is left is read next time, from where the cursors stopped.
	Budget time.Duration
	// AuthorizedAt and GrantedScopes describe the binding's current user authorization, so readers can detect
	// re-authorization or newly granted scopes and immediately retry previously blocked linked documents.
	AuthorizedAt  time.Time
	GrantedScopes []string
}

// Attachment is a file or image of a message; the knowledge base fetches it lazily through the connector
// (connector.ArchiveMedia) with Ref.
type Attachment struct {
	Ref  string `json:"ref"` // "<binding key>|<message id>|<file key>|<image|file>"
	Name string `json:"name,omitempty"`
	Kind string `json:"kind"` // image | file
}

// Message is one chat message read as the owner.
type Message struct {
	ID         string       `json:"id"` // om_…
	ChatID     string       `json:"chat_id"`
	ChatName   string       `json:"chat_name,omitempty"`
	ChatType   string       `json:"chat_type,omitempty"` // p2p | group | topic
	ThreadID   string       `json:"thread_id,omitempty"`
	SenderID   string       `json:"sender_id,omitempty"`
	SenderName string       `json:"sender_name,omitempty"`
	Mine       bool         `json:"mine,omitempty"`
	Type       string       `json:"type,omitempty"` // text | post | image | file | interactive …
	Text       string       `json:"text"`
	At         time.Time    `json:"at"`
	Files      []Attachment `json:"files,omitempty"`
	Sources    []SourceRef  `json:"sources,omitempty"`
}

// Doc is one document's current revision: a docx, sheet, bitable, file or minutes, keyed by Key.
type Doc struct {
	Key      string `json:"key"`  // KeyDoc+obj_token or KeyMinute+token
	Kind     string `json:"kind"` // kbwire item kind: docs | meetings
	ObjToken string `json:"obj_token"`
	ObjType  string `json:"obj_type"` // docx | sheet | bitable | file | doc | mindnote | minutes
	// Aliases are other tokens the same content is known by (a wiki node token), for aligning with what is already
	// in the knowledge base.
	Aliases  []string    `json:"aliases,omitempty"`
	Revision int64       `json:"revision"`
	Title    string      `json:"title"`
	URL      string      `json:"url,omitempty"`
	Note     string      `json:"note,omitempty"` // why a body was not read (e.g. forbidden, export disabled, non-text file)
	Body     string      `json:"body,omitempty"` // Markdown, bounded
	BodyHash string      `json:"body_hash,omitempty"`
	At       time.Time   `json:"at"` // last edited
	Sources  []SourceRef `json:"sources,omitempty"`
	// Signals are why the document concerns the owner (kbwire.Signal*), normalized with kbwire.CanonicalSignals.
	// Omitted for meetings (minutes).
	Signals []string `json:"signals,omitempty"`
}

// ResourceError is one resource a run could not read: its cursor did not move.
type ResourceError struct {
	Resource string `json:"resource"` // a cursor key
	Kind     string `json:"kind"`     // ErrKind*
	Detail   string `json:"detail,omitempty"`
	// Name is the resource's display name where it has one (a chat's name), so the owner can tell which it is.
	Name string `json:"name,omitempty"`
}

// Result is what one run read. Messages and Docs are only what is new or newer (the Index decided); Cursors are the
// cursors to save, moved only for what was read and handed over in full.
type Result struct {
	Messages []Message         `json:"messages,omitempty"`
	Docs     []Doc             `json:"docs,omitempty"`
	Cursors  map[string]string `json:"cursors,omitempty"`
	Errors   []ResourceError   `json:"errors,omitempty"`
	// Partial: the budget ran out; the rest is read next time.
	Partial bool `json:"partial,omitempty"`
	// Completed are the chat and message search steps read to their end, by the Resource their errors carry. A partial
	// run has them too: they say which earlier failures are over.
	Completed []string `json:"completed,omitempty"`
}

// IndexRecord is the dedup index's line for one canonical key.
type IndexRecord struct {
	Key      string
	Kind     string // message | doc | minute
	Revision int64
	BodyHash string
	Sources  []SourceRef
	Updated  time.Time
}

// Index is the dedup index the manager keeps (Postgres): one record per canonical key, across every binding.
type Index interface {
	Lookup(ctx context.Context, keys []string) (map[string]IndexRecord, error)
	Put(ctx context.Context, recs []IndexRecord) error
}

// Decision is what to do with content read again (Decide).
const (
	DecideNew   = "new"   // never seen: write it
	DecideNewer = "newer" // a higher revision: write it over the old one in place
	DecideSame  = "same"  // the same revision: only add the source
	DecideStale = "stale" // an older revision arrived late: keep the newer body, only add the source
)

// Decide is the revision state machine for a canonical key: old is the stored record (ok false when none). A body
// hash that changed at the same revision counts as newer (a platform that does not bump the revision).
func Decide(old IndexRecord, ok bool, revision int64, bodyHash string) string {
	switch {
	case !ok:
		return DecideNew
	case revision > old.Revision:
		return DecideNewer
	case revision < old.Revision:
		return DecideStale
	case bodyHash != "" && old.BodyHash != "" && bodyHash != old.BodyHash:
		return DecideNewer
	default:
		return DecideSame
	}
}

// MergeSources is have with every ref of add whose (channel, binding, entry) is new, keeping have's order.
func MergeSources(have, add []SourceRef) []SourceRef {
	out := append([]SourceRef(nil), have...)
	for _, a := range add {
		dup := false
		for _, h := range out {
			if h.Channel == a.Channel && h.Binding == a.Binding && h.Entry == a.Entry {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, a)
		}
	}
	return out
}

// Why a document concerns the owner, as the knowledge base names it.
const (
	SignalMentions        = "mentions"         // the document mentions the owner
	SignalCommentMentions = "comment_mentions" // a comment or reply on it mentions the owner
	SignalAuthored        = "authored"         // the owner owns it
	SignalViewed          = "viewed"           // the owner opened it recently
)

// Signals are all of them, in the order CanonicalSignals keeps.
var Signals = []string{SignalMentions, SignalCommentMentions, SignalAuthored, SignalViewed}

// CanonicalSignals is a source's signals as the knowledge base keeps them: each known one once, in Signals' order, and
// nil for none. A source may list them in any order or repeat one; an unknown one is left out.
func CanonicalSignals(in []string) []string {
	var out []string
	for _, s := range Signals {
		for _, v := range in {
			if v == s {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// OpenID is a Feishu/Lark user open_id in the sync contract.
type OpenID string

// ChatID is a Feishu/Lark chat_id (oc_…) in the sync contract.
type ChatID string

// NameResolveRequest describes the unnamed senders and chats a binding's sender-name backfill wants to resolve.
type NameResolveRequest struct {
	// OpenIDs are unique human sender open_ids to look up.
	OpenIDs []OpenID
	// ChatSenders maps chat_id -> unique unnamed sender_ids seen in that chat (group, topic, or p2p), used to
	// fetch GET /open-apis/im/v1/chats/:chat_id/members per chat when contact/v3 misses external users.
	ChatSenders map[string][]string
	// P2PChatIDs are unnamed p2p chat_ids whose display name should be resolved via chat info and chat members.
	P2PChatIDs []ChatID
	// SampleMessages maps sender_id -> a sample message_id from that sender for message-carried fallback when
	// both contact/v3 and chat members miss.
	SampleMessages map[string]string
	// SampleTimes maps sender_id -> the time of its sample message, around which the chat is read for an @mention of
	// a sender no member list names (one who left the group).
	SampleTimes map[string]time.Time
	// SampleChats maps sender_id -> the chat of its sample message.
	SampleChats map[string]string
	// NameBook is the binding's stored SenderNamesCursor value: names learned before, for senders nothing else names.
	NameBook string
	// Progress is the binding's stored SenderNamesProgressCursor value ("" for a first round).
	Progress string
}

// NameResolveResult holds display names resolved for senders and unnamed p2p chats.
type NameResolveResult struct {
	// UserNames maps sender_id -> display name.
	UserNames map[string]string
	// P2PChatNames maps p2p chat_id -> peer display name.
	P2PChatNames map[string]string
	// Partial is true when the round's budget ran out before every lookup was tried: not a failure, the next round
	// resumes from Progress.
	Partial bool
	// Progress is the new SenderNamesProgressCursor value to store, returned with or without an error ("" when
	// nothing is left to remember).
	Progress string
	// NameBook is the name book with the names this round learned ("" when unchanged).
	NameBook string
}

// LinkObjType is the canonical cloud object type of a Feishu / Lark document or wiki link.
type LinkObjType string

// Supported cloud object types for linked documents.
const (
	LinkObjDocx     LinkObjType = "docx"
	LinkObjDoc      LinkObjType = "doc"
	LinkObjSheet    LinkObjType = "sheet"
	LinkObjBitable  LinkObjType = "bitable"
	LinkObjFile     LinkObjType = "file"
	LinkObjMindnote LinkObjType = "mindnote"
	LinkObjSlides   LinkObjType = "slides"
	LinkObjWiki     LinkObjType = "wiki"
)

// PendingLinkCandidate is a cloud document or wiki link extracted from a synced message during one-time remediation.
type PendingLinkCandidate struct {
	Token     string
	ObjType   LinkObjType
	URL       string
	MessageAt time.Time
}
