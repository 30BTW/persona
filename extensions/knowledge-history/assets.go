package main

import (
	"context"
	"iter"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// Assets is bound to one open archive. Only the host can resolve
// a listing, authorize a page or merge it into the owner's day files.
type Assets interface {
	commit(context.Context, history.KBHistoryRead, *history.HistoryState, []history.SourceMessage, history.KBHistoryWindow) error
	index(string, bool) (*historyAnchorsCache, error)

	Backup(time.Time) (string, error)
	ReadOnly() bool
	Indexed() bool
	Zone() *time.Location
	CutoffFor(days int) time.Time
	ReadStop() (history.KBHistoryStop, bool)
	WriteStop(history.KBHistoryStop) error

	LoadPlan(source string) (Plan, bool, error)
	Selection() Rules
	HistoryState(id string) (history.HistoryState, bool, error)

	HasArchive(id string) bool
	Authorize(context.Context, history.KBHistoryRead) (time.Time, error)
}

// Plan holds a host-owned listing. A missing listing starts empty.
// Approval and widening always use the host's current rules.
type Plan interface {
	Source() string

	ApprovedAt() *time.Time
	ChatCount() int
	Chats() iter.Seq[history.HistoryChat]
	Regenerate([]history.HistoryChat, time.Time) error

	Check() (history.KBHistoryWidening, error)
	RevokeIfWidened() (int, error)
	Review(refreshed bool) (int, error)
}

// Rules answers questions about a snapshot without exposing the
// selection document or accepting retention settings from the caller.
type Rules interface {
	Need(source string, chat history.HistoryChat) history.ReadPlan
	Anchors(source, filing string) history.KBHistoryAnchors
}

type runtimeIO interface {
	order(filing, chat string) string
	keyOf(history.SourceMessage) string
	lease(op, source string) (bool, error)
	beginCall(method, chat string) (bool, error)
	endCall()
	block(string, historyReason) bool
	log(logLine) error
	status(string) (sourceStatus, error)
	updateStatus(string, func(*sourceStatus)) error
}

func (d *historyDriver) keyOf(m history.SourceMessage) string {
	return d.io.keyOf(m)
}
