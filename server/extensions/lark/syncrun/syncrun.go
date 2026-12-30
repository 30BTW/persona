// Package syncrun is one run of the Lark sync for one account: read what is new, repair what earlier runs left without a
// name or a body, and hand it all over in one commit (docs/extensions/bots.md "Reading as you: daily sync"). The hub's
// built-in sync and the extension's do the same run. Each brings its own storage, tokens and schedule (Env).
//
//persona:layer application
package syncrun

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// StubLimit caps how many link-only entries of the knowledge base one run looks at.
const StubLimit = 1000

// namesBudget bounds one round of the sender-name repair.
const namesBudget = 90 * time.Second

// ErrRefused marks a commit the storage does not take from this run any more: the account was removed, or another owner
// has the sync. The run ends there, and says nothing about the account.
var ErrRefused = errors.New("the run may not write any more")

type (
	Reader     = wire.Reader
	Store      = wire.Store
	Env        = wire.Env
	Job        = wire.Job
	Outcome    = wire.Outcome
	LinkStub   = wire.LinkStub
	Kind       = wire.Kind
	Row        = wire.Row
	ChatBatch  = wire.ChatBatch
	SourceChat = wire.SourceChat
	Item       = wire.Item
	ItemID     = wire.ItemID
	RowPayload = wire.RowPayload
	Failure    = wire.Failure
)

// What an outbox row carries.
const (
	Chat = wire.KindChat // a ChatBatch
	Doc  = wire.KindDoc  // an Item
)

type run struct {
	env    Env
	job    Job
	mu     sync.Mutex
	last   string // the last token handed to the reader
	staged index
}

func (r *run) logf(format string, args ...any) { r.env.Logf(format, args...) }

func (r *run) token(ctx context.Context) (string, error) {
	tok, err := r.env.Token(ctx)
	if err == nil {
		r.mu.Lock()
		r.last = tok
		r.mu.Unlock()
	}
	return tok, err
}

func (r *run) handed() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func errorKind(err error) syncread.ErrorKind {
	var e *syncread.Error
	if errors.As(err, &e) && e != nil {
		return e.Kind
	}
	return syncread.ErrKindOther
}

// Do runs job once. The error is an ErrRefused; anything else that goes wrong is in the Outcome.
func Do(ctx context.Context, env Env, job Job) (Outcome, error) {
	r := &run{env: env, job: job}
	out := Outcome{Started: env.Now()}
	cursors, err := env.Store.Cursors(ctx)
	if err != nil {
		out.Err = err
		return out, nil
	}
	given, queue := cursors, "" // what the reader starts from, with the links the repairs put back
	requeue := func(updated string) {
		if updated == "" {
			return
		}
		given = maps.Clone(given)
		if given == nil {
			given = map[string]string{}
		}
		given[syncread.PendingLinksCursor], queue = updated, updated
	}
	linksDone := false
	if job.LinksDue {
		updated, done := r.prepareDroppedLinksBackfill(ctx, cursors)
		if done {
			linksDone = true
			requeue(updated)
		}
	}
	if job.Binding.Mode == syncread.ModeFull {
		requeue(r.prepareExternalLinksBackfill(ctx, given))
	}
	res, err := r.read(ctx, given)
	out.Result, out.Err = res, err
	if err != nil {
		return out, nil
	}
	moved := syncread.MovedCursors(res)
	if queue != "" {
		if _, ok := moved[syncread.PendingLinksCursor]; !ok {
			moved[syncread.PendingLinksCursor] = queue
		}
	}
	out.Progress = madeProgress(cursors, res, moved)
	rows, chats, docs := Rows(job.Binding, res, env.Now())
	if err := env.Store.Commit(ctx, moved, r.staged.records(), rows); errors.Is(err, ErrRefused) {
		return out, err
	} else if err != nil {
		out.CommitErr = err
		return out, nil
	}
	out.Chats, out.Docs, out.LinksDone = chats, docs, linksDone
	r.logUnreadable(res)
	r.logSkippedChats(res.Errors)
	r.logSearchOutcome(moved, res.Errors)
	if len(res.Messages) > 0 {
		env.Committed(res.Messages)
	}
	if !job.NamesDue {
		return out, nil
	}
	book, ok := moved[syncread.SenderNamesCursor]
	if !ok {
		book = cursors[syncread.SenderNamesCursor]
	}
	repaired, done, err := r.backfillSenderNames(ctx, book, cursors[syncread.SenderNamesProgressCursor])
	if errors.Is(err, ErrRefused) {
		return out, err
	}
	out.Chats += repaired
	out.NamesRan, out.NamesDone = true, done
	if err != nil {
		if kind := errorKind(err); namesBlocking(kind) {
			// Only what the owner must fix (authorize again, approve the contact scope) reaches the account's health.
			out.Result.Errors = append(out.Result.Errors, syncread.ResourceError{
				Resource: syncread.SenderNamesCursor, Kind: kind, Detail: detail(err)})
		} else {
			// A lookup that timed out, was rate limited or failed passingly only degrades naming: the messages are
			// already committed, and the next round goes on from the saved progress.
			out.NamesWarning = strings.TrimSpace(syncread.SenderNamesCursor + " " + string(kind) + " " + detail(err))
		}
	}
	return out, nil
}

// read runs the reader, and once more from the same cursors when the platform refused the token before it ran out
// (revoked, or the app's secret changed) and another one could be had. Nothing of the first try is kept.
func (r *run) read(ctx context.Context, cursors map[string]string) (syncread.Result, error) {
	r.staged = index{store: r.env.Store}
	res, err := r.env.Reader.Run(ctx, r.job.Binding, r.token, cursors, &r.staged)
	if errorKind(err) != syncread.ErrKindAuth || ctx.Err() != nil {
		return res, err
	}
	refused := r.handed()
	if refused == "" {
		// No token was ever handed out: getting one failed (the settings, the seal), which the reader reports as auth.
		// That is not the owner's to fix by authorizing again.
		return res, &syncread.Error{Kind: syncread.ErrKindTransient, Op: "token", Msg: detail(err)}
	}
	if err := r.env.Refresh(ctx, refused); err != nil {
		return res, err
	}
	r.staged = index{store: r.env.Store}
	return r.env.Reader.Run(ctx, r.job.Binding, r.token, cursors, &r.staged)
}

// madeProgress reports whether a run delivered any content or advanced at least one cursor beyond its
// pre-run value. Used by ModeIM scheduling so a partial run that made forward progress keeps the 15-minute cadence
// instead of backing off for an hour.
func madeProgress(prev map[string]string, res syncread.Result, moved map[string]string) bool {
	if len(res.Messages) > 0 || len(res.Docs) > 0 {
		return true
	}
	for k, v := range moved {
		if v != "" && v != prev[k] {
			return true
		}
	}
	return false
}

// namesBlocking says whether a sender-name lookup error of kind is the owner's to fix (authorize again,
// approve a scope) and so shows in the binding's health. Anything else (a timeout, a rate limit, a passing failure)
// only degrades naming.
func namesBlocking(kind syncread.ErrorKind) bool {
	switch kind {
	case syncread.ErrKindAuth, syncread.ErrKindInvalidGrant, syncread.ErrKindScope:
		return true
	}
	return false
}
