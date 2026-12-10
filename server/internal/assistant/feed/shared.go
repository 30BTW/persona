package feed

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root package's names the feed reads, copied: each is the root's declaration, and says which root file has it.

// The feed's kinds (the root's tasks.go unless a line names another file).
const (
	feedPlan            = "plan"             // ref: the plan id
	feedTask            = "task"             // ref: the todo id
	feedReceipt         = "receipt"          // ref: the todo id
	feedRouted          = "routed"           // ref: the todo id
	feedReport          = "report"           // ref: the todo id
	feedMessage         = "message"          // ref: the inbox item id; body: MessageCard
	feedNotice          = "notice"           // schedule_ready.go: a line the hub writes; ref: the to-do id of a task notice
	feedReview          = "review"           // supervise_review.go: ref: the todo id
	feedStartRemedy     = "start_remedy"     // start_remedy.go: ref: the todo
	feedToday           = "today"            // today.go: ref: the user's date; body: the today digest
	feedInboxSuggestion = "inbox_suggestion" // inbox_handoff_card.go: ref: the inbox item id
)

// feedPage is the most cards a page of the feed holds (the root's tasks.go).
const feedPage = 500

// routineContributionNoticePrefix starts the id of the notice a report-only routine stores its provider digest as
// (the root's routine_contributions.go).
const routineContributionNoticePrefix = "feed_routine_contributions_"

// interactionRecorder is the store's one interaction with its outcome (db.DB; the root's fleet_delegate.go).
type interactionRecorder interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}

// parseLeaderRef is the machine and session a task leader's ref names (the root's task_leader.go).
func parseLeaderRef(ref string) (machine, session string, ok bool) {
	machine, session, ok = strings.Cut(ref, "/")
	return machine, session, ok && machine != "" && session != ""
}

// spaceOf is the space of an assistant conversation: its own Space when the hub set it, else its directory's (the
// root's health.go).
func spaceOf(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
}

// runSpace is the space session c works in for hiding and confirming: its own Space or its directory's, a directory
// inside a space counting as the space (identity.SpaceAt: this only hides, so a subfolder counts; the root's
// health.go).
func runSpace(c proto.Session) string {
	if sp := spaceOf(c); sp != "" {
		return sp
	}
	return identity.SpaceAt(c.Cwd)
}

// cardSentAt is when a message card's reply went out; nil while it has not (the root's tasks_messages.go).
func cardSentAt(it assistantwire.FeedItem) *time.Time {
	var b struct {
		SentAt *time.Time `json:"sent_at"`
	}
	_ = json.Unmarshal(it.Body, &b)
	return b.SentAt
}

// cardChangedAt is when a message card's dismissal last changed; nil if it never did (the root's
// tasks_draft_decisions.go).
func cardChangedAt(it assistantwire.FeedItem) *time.Time {
	var b struct {
		At *time.Time `json:"dismissal_updated_at"`
	}
	_ = json.Unmarshal(it.Body, &b)
	return b.At
}
