package assistantwire

import (
	"context"
	"fmt"
	"iter"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// ErrHistoryAccountMismatch is distinct from a lost grant or a failed plan read.
var ErrHistoryAccountMismatch = fmt.Errorf("approved account changed: %w", history.ErrHistoryNotApproved)

// KBHistoryAssets is bound to one open archive. Only the host can resolve
// a listing, authorize a page or merge it into the owner's day files.
// The methods below are process-local. No extension receives this handle.
type KBHistoryAssets interface {
	HistoryRevision() uint64
	Handoff(ctx context.Context, source, owner string, media bool, confirmed *time.Time, revision uint64) (bool, error)
	CommitPage(context.Context, KBHistoryCommit) error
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
	HasArchive(id string) bool
	Authorize(context.Context, KBHistoryRead) (time.Time, error)
}

// KBHistoryCommit holds one verified read and the exact checkpoint it read.
// Fence serializes only local publication with installation turnover.
type KBHistoryCommit struct {
	Read           KBHistoryRead
	Messages       []kbwire.SourceMessage
	Window         KBHistoryWindow
	Previous, Next kbwire.HistoryState
	Revision       uint64
	Owner          string
	Media          bool
	Fence          func(func() error) error
	// Source-wide boundaries and pauses use the same grant and
	// installation lock as a message page.
	SaveSource func() error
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
	Check() (widening KBHistoryWidening, ownerRecorded bool, err error)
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

type KBHistoryAnchors = history.KBHistoryAnchors
type KBHistoryRead = history.KBHistoryRead
type KBHistoryWindow = history.KBHistoryWindow
type KBHistoryItem = history.KBHistoryItem
type KBHistoryEdit = history.KBHistoryEdit

// HistoryImageAllowed is the limit shared by the resume cache and the host's writer.
func HistoryImageAllowed(m connectorwire.Media) bool {
	return history.HistoryImageAllowed(m)
}
