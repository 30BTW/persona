package assistantwire

import (
	"context"
	"iter"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// KBHistoryAssets is bound to one open archive. Only the host can resolve
// a listing, authorize a page or merge it into the owner's day files.
type KBHistoryAssets interface {
	DataDir() string
	ReadOnly() bool
	Indexed() bool
	Zone() *time.Location
	CutoffFor(days int) time.Time
	ReadStop() (KBHistoryStop, bool)
	WriteStop(KBHistoryStop) error
	RemoveStop() error
	LoadPlan(source string) (KBHistoryPlan, bool, error)
	Selection() KBHistoryRules
	HistoryState(id string) (kbwire.HistoryState, bool, error)
	PutHistoryState(id string, state kbwire.HistoryState) error
	HasArchive(id string) bool
	Authorize(context.Context, KBHistoryRead) (time.Time, error)
	WriteHistory(context.Context, KBHistoryRead, []kbwire.SourceMessage, KBHistoryWindow) (int, error)
}

// KBHistoryPlan holds a host-owned listing. A missing listing starts empty.
// Approval and widening always use the host's current rules.
type KBHistoryPlan interface {
	Source() string
	GeneratedAt() time.Time
	ApprovedAt() *time.Time
	ChatCount() int
	Chats() iter.Seq[connectorwire.HistoryChat]
	Regenerate([]connectorwire.HistoryChat, time.Time) error
	RecordChats([]connectorwire.HistoryChat, time.Time) error
	Check() (KBHistoryWidening, error)
	RevokeIfWidened() (int, error)
	Review(refreshed bool) (int, error)
	Approve(time.Time) (KBHistoryRules, error)
}

// KBHistoryRules answers questions about a snapshot without exposing the
// selection document or accepting retention settings from the caller.
type KBHistoryRules interface {
	Stopgap() bool
	Need(source string, chat connectorwire.HistoryChat) kbwire.ReadPlan
	Anchors(source, filing string) KBHistoryAnchors
	BackDays(source string) int
	Item(filing, id string) *KBHistoryItem
}

type KBHistoryAnchors struct {
	Mine, Mentions int
	Mention        func(kbwire.SourceMessage) bool
	Excluded       func(kbwire.SourceMessage) bool
}

type KBHistoryRead struct {
	Source string
	Chat   connectorwire.HistoryChat
	Need   kbwire.ReadPlan
}

type KBHistoryWindow struct {
	// Download returns bytes only. The host owns attachment paths and publication.
	Download              func(context.Context, string) (connectorwire.Media, error)
	NearMine, NearMention func(kbwire.SourceMessage) bool
}

// KBHistoryItem is one edit to a listed chat. The host resolves its filing
// and name from the listing. A reset removes only this chat's override.
type KBHistoryItem struct {
	ID                 KBSourceChatID
	Reset, Read, Store bool
	Days               *int
}

type KBHistoryEdit struct {
	Items       []KBHistoryItem
	SetBackDays bool
	BackDays    *int
}

// HistoryImageAllowed is the limit shared by the resume cache and the host's writer.
func HistoryImageAllowed(m connectorwire.Media) bool {
	return len(m.Data) > 0 && len(m.Data) <= connectorwire.ArchiveMediaMost && strings.HasPrefix(strings.ToLower(m.Mime), "image/")
}
