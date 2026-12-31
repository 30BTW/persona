package larkxdm

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start a visitor's tree makes (a conversation, an Agent, a scheduled run, a child of any of them) is given a
// session id by the hub, kept in a book of its own as that visitor's before its computer is asked; a start that
// cannot be kept so is not made (KeepStart), and one a node answers under another id is kept under that one too, or
// stopped, unless that id names a session the hub knows, when the start is refused with nothing kept (KeepAnswer).
// The book keeps each id for good: an id the hub gives names no other session, so nothing is guessed of the sessions a
// computer lists, and none of the owner's is ever read as a visitor's.

const startsKey = "assistant.larkx_dm_visitor_starts"

// ownersKey keeps the owner's book (ownerBook): what KeepAnswer goes by of the owner's starts and of the ids starts are
// given, saved as it changes, so a manager that restarts while an owner's start is under way still knows it is.
const ownersKey = "assistant.larkx_dm_owner_starts"

type visitorStarts struct {
	mu            sync.Mutex
	loaded        bool
	pending       map[string]*visitorBinding
	book          map[string]string  // the root of the visitor's tree, by session id
	read          bool               // the owner's book was read (readOwners)
	ownersDirty   bool               // in-memory ownerBook mutations not yet persisted to ownersKey
	unsavedOwners map[int]bool       // local in-memory Owners keys not yet confirmed persisted to ownersKey
	deletedOwners map[int]ownerStart // persisted Owners entries answered locally, matched by stable identity on reload
	ownerBook
}

// batchStore is the optional multi-key transactional write surface implemented by *db.DB.
type batchStore interface {
	PutSettings(ctx context.Context, values map[string]any) error
}

// ownerBook is what this manager knows of starts besides the visitors' book: the ids given to starts or answered by
// them (Given), the owner's starts sent and not answered yet (Owners, keyed up to Next), the sessions stopped as a
// visitor's start's answer while an owner's start was under way (Stopped), the waiting rows whose first message's
// answer named the thread it began (Began, by machine/row: a message after it begins none, FirstMessage), visitor
// session ids committed by launchers that pick their own id (NoRetry, active only when startsKey holds the session,
// never eligible for same-root idempotent retry), actual caller-raw-id to runtime-prefixed-id mappings established by
// committed starts (RawAlias, active only when startsKey holds the mapped session), prefixed conversation ids committed
// directly without a raw caller id (DirectPrefixed, so a later raw-id call cannot treat them as legacy alias retries),
// and short-lived per-commit nonces (Commits) used to verify ownership of an ambiguous write-then-error readback.
type ownerBook struct {
	Given          map[string]time.Time `json:"given,omitempty"`
	Owners         map[int]ownerStart   `json:"owners,omitempty"`
	Next           int                  `json:"next,omitempty"`
	Stopped        map[string]time.Time `json:"stopped,omitempty"`
	Began          map[string]time.Time `json:"began,omitempty"`
	NoRetry        map[string]bool      `json:"no_retry,omitempty"`
	RawAlias       map[string]string    `json:"raw_alias,omitempty"`
	DirectPrefixed map[string]bool      `json:"direct_prefixed,omitempty"`
	Commits        map[string]string    `json:"commits,omitempty"`
}

func cloneOwnerBook(src ownerBook) ownerBook {
	return ownerBook{
		Given:          maps.Clone(src.Given),
		Owners:         maps.Clone(src.Owners),
		Next:           src.Next,
		Stopped:        maps.Clone(src.Stopped),
		Began:          maps.Clone(src.Began),
		NoRetry:        maps.Clone(src.NoRetry),
		RawAlias:       maps.Clone(src.RawAlias),
		DirectPrefixed: maps.Clone(src.DirectPrefixed),
		Commits:        maps.Clone(src.Commits),
	}
}

// sameOwnerStartIdentity reports whether a and b represent the same owner start, ignoring mutable Lost state.
func sameOwnerStartIdentity(a, b ownerStart) bool {
	return a.Machine == b.Machine && a.At.Equal(b.At) && a.Hub == b.Hub && a.Ref == b.Ref && a.Row == b.Row
}

// ownerStart is an owner's start sent to Machine at At: one the hub sends for an app (Hub, under the key it names it by:
// Ref, none from an older hub), else the manager's own; Lost, one whose answer was lost: under way until
// ownerStartingFor, as it may be; Row, the waiting row whose first message it is (FirstMessage).
type ownerStart struct {
	Machine string                 `json:"machine"`
	At      time.Time              `json:"at"`
	Hub     bool                   `json:"hub,omitempty"`
	Ref     assistantwire.StartKey `json:"ref,omitempty"`
	Lost    bool                   `json:"lost,omitempty"`
	Row     string                 `json:"row,omitempty"`
}

// ownerLost is what an owner's start whose answer was lost answers (KeepStart's func): it stays under way.
const ownerLost = "\x00lost"

// givenFor is how long the id the hub gives a start (anyone's), or one any start is answered under, names that start:
// until its own records hold it. ownerStartingFor is how long an owner's start whose answer is never heard of is taken
// for one under way: the longest a start waits for its computer, and a message carrying out an engine switch may take
// to make its session (the hub's wait for it, the switch's own clock, then the node's look for a late Codex thread, one
// after another; archguard adds them up).
const givenFor, ownerStartingFor = 30 * time.Minute, 21 * time.Minute

// readOwners reads the owner's book into b once (b.mu held; with no store there is none), keeping what was noted while
// it could not be read and flushing any pending in-memory mutations once readable.
func (b *visitorStarts) readOwners(h Host) error {
	if h == nil || h.Store() == nil {
		return nil
	}
	if b.read {
		if b.ownersDirty {
			b.flushOwnersLocked(context.Background(), h)
		}
		return nil
	}
	var saved ownerBook
	if _, err := h.Store().Setting(context.Background(), ownersKey, &saved); err != nil {
		return err
	}
	b.Next = max(b.Next, saved.Next)
	// Preserve only local unsaved in-memory owner starts (keeping their live keys for in-flight closures),
	// then merge saved entries without duplicating entries already present or locally answered.
	merged := map[int]ownerStart{}
	for k := range b.unsavedOwners {
		if o, ok := b.Owners[k]; ok {
			merged[k] = o
		}
	}
	for k, o := range saved.Owners {
		if del, ok := b.deletedOwners[k]; ok && sameOwnerStartIdentity(del, o) {
			continue
		}
		dup := false
		for _, existing := range merged {
			if sameOwnerStartIdentity(existing, o) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if _, taken := merged[k]; taken {
			b.Next++
			k = b.Next
		}
		merged[k] = o
	}
	b.Owners = merged
	for _, m := range [][2]*map[string]time.Time{{&b.Given, &saved.Given}, {&b.Stopped, &saved.Stopped}, {&b.Began, &saved.Began}} {
		for id, at := range *m[1] {
			if at.After(made(m[0])[id]) {
				(*m[0])[id] = at
			}
		}
	}
	for id, v := range saved.NoRetry {
		if v {
			made(&b.NoRetry)[id] = true
		}
	}
	for raw, eff := range saved.RawAlias {
		if eff != "" && made(&b.RawAlias)[raw] == "" {
			b.RawAlias[raw] = eff
		}
	}
	for id, v := range saved.DirectPrefixed {
		if v {
			made(&b.DirectPrefixed)[id] = true
		}
	}
	for id, nonce := range saved.Commits {
		if nonce != "" && made(&b.Commits)[id] == "" {
			b.Commits[id] = nonce
		}
	}
	b.read = true
	if b.ownersDirty {
		b.flushOwnersLocked(context.Background(), h)
	}
	return nil
}

// flushOwnersLocked persists b.ownerBook when read and dirty (b.mu held).
func (b *visitorStarts) flushOwnersLocked(ctx context.Context, h Host) error {
	if !b.ownersDirty || !b.read || h == nil || h.Store() == nil {
		return nil
	}
	err := h.Store().PutSetting(context.WithoutCancel(ctx), ownersKey, b.ownerBook)
	if err == nil {
		b.ownersDirty = false
		b.unsavedOwners = nil
		b.deletedOwners = nil
	} else {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", err)
	}
	return err
}

// owners applies change to the owner's book and saves what it changed, once the book was read: while it cannot be,
// memory alone holds the change until the next successful read flushes it.
func (b *visitorStarts) owners(h Host, change func(now time.Time) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	if changed := change(time.Now()); changed {
		b.ownersDirty = true
	}
	if err == nil {
		_ = b.flushOwnersLocked(context.Background(), h)
	} else if h != nil {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", err)
	}
}

// made is *m, made first when nil.
func made[K comparable, V any](m *map[K]V) map[K]V {
	if *m == nil {
		*m = map[K]V{}
	}
	return *m
}

// give notes id as given to a start now.
func (b *visitorStarts) give(h Host, id string) {
	b.owners(h, func(now time.Time) bool {
		return b.noteGiven(now, id)
	})
}

func (b *ownerBook) noteGiven(now time.Time, id string) bool {
	maps.DeleteFunc(made(&b.Given), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
	b.Given[id] = now
	if len(b.Commits) > 0 {
		maps.DeleteFunc(b.Commits, func(k string, _ string) bool {
			at, ok := b.Given[k]
			return !ok || now.Sub(at) > givenFor
		})
	}
	return true
}

// noteAndSaveGivenLocked notes ids as given (b.mu held), optionally marks them non-retryable (for launchers that pick
// their own session id), and saves the owner's book once read. readErr is the error from b.readOwners(h) if already
// attempted in the same critical section.
func (b *visitorStarts) noteAndSaveGivenLocked(ctx context.Context, h Host, now time.Time, ids []string, noRetry bool, readErr error) {
	noted := false
	for _, id := range ids {
		if id == "" {
			continue
		}
		b.noteGiven(now, id)
		if noRetry {
			made(&b.NoRetry)[id] = true
		}
		noted = true
	}
	if !noted {
		return
	}
	b.ownersDirty = true
	if readErr == nil {
		_ = b.flushOwnersLocked(ctx, h)
	} else if h != nil {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", readErr)
	}
}

func (b *visitorStarts) isReservedLocked(now time.Time, id string) (reserved, stopped bool) {
	stopped = !b.Stopped[id].IsZero() && now.Sub(b.Stopped[id]) <= givenFor
	reserved = stopped || (!b.Given[id].IsZero() && now.Sub(b.Given[id]) <= givenFor)
	return reserved, stopped
}

func (b *visitorStarts) isNoRetryLocked(id string) bool {
	return id != "" && b.NoRetry[id] && b.book[id] != ""
}

func (b *visitorStarts) activeRawAliasLocked(rawID string) string {
	if rawID == "" {
		return ""
	}
	if eff := b.RawAlias[rawID]; eff != "" && b.book[eff] != "" {
		return eff
	}
	return ""
}

// visitorOwnsIDLocked reports whether id (or an actual recorded raw-id alias of a kept visitor session) is already
// owned by any visitor (b.mu held).
func (b *visitorStarts) visitorOwnsIDLocked(id string) bool {
	if id == "" {
		return false
	}
	return b.book[id] != "" || b.activeRawAliasLocked(id) != ""
}

// isPrefixedConversationID reports whether session carries a prefixed conversation runtime name (kiro-/opencode-).
func isPrefixedConversationID(session string) bool {
	return strings.HasPrefix(session, "kiro-") || strings.HasPrefix(session, "opencode-")
}

// VisitorAllowsRawRetry reports whether rawID is eligible for a same-root prefixed-conversation retry (Kiro/OpenCode)
// whose own persisted conversation origin should not be treated as an independent conflict after a lost answer.
// It fails closed (false) if either book is unreadable or rawID itself is directly owned, stopped, or non-retryable.
func (s *Service) VisitorAllowsRawRetry(ctx context.Context, root, rawID string) bool {
	if s == nil || root == "" || rawID == "" || s.host == nil || s.host.Store() == nil {
		return false
	}
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.load(ctx, s.host) != nil || b.readOwners(s.host) != nil {
		return false
	}
	now := time.Now()
	if b.book[rawID] != "" || b.isNoRetryLocked(rawID) {
		return false
	}
	if _, rawStopped := b.isReservedLocked(now, rawID); rawStopped {
		return false
	}
	if eff := b.activeRawAliasLocked(rawID); eff != "" {
		_, effStopped := b.isReservedLocked(now, eff)
		return b.book[eff] == root && !effStopped && !b.isNoRetryLocked(eff)
	}
	// Legacy upgrade compatibility: a prefixed entry committed by an older binary without RawAlias.
	// Direct prefixed starts from this version record DirectPrefixed[eff] and are never treated as raw retries.
	for _, rt := range []string{"kiro", "opencode"} {
		eff := rt + "-" + rawID
		if b.book[eff] == root && !b.DirectPrefixed[eff] && !b.isNoRetryLocked(eff) {
			if _, effStopped := b.isReservedLocked(now, eff); !effStopped {
				return true
			}
		}
	}
	return false
}

// commitBooksLocked persists a new visitor reservation in startsKey together with its ownerBook records
// (Given, optional NoRetry, optional RawAlias/DirectPrefixed, and a unique per-commit Nonce). Callers hold b.mu
// with both books loaded (b.loaded && b.read).
//
// When the store implements batchStore (*db.DB, platformtest.MemStore), both keys commit atomically in one transaction.
// For non-transactional single-key stores, commitBooksLocked uses a two-phase protocol without overwriting ownersKey on
// failure: Phase 1 writes prepare metadata (NoRetry, RawAlias/DirectPrefixed, Commits[session]=nonce) to ownersKey
// without adding Given; Phase 2 commits startsKey; Phase 3 finalizes Given once startsKey is durable. Because NoRetry
// and RawAlias take effect only while startsKey holds the session, a Phase 2 failure never burns the ID or clobbers
// concurrent writers. On any ambiguous write error, readback accepts the commit ONLY when startsKey holds session -> root
// AND ownersKey.Commits[session] matches this call's unique random nonce.
func (b *visitorStarts) commitBooksLocked(ctx context.Context, h Host, root, session string, now time.Time, givenIDs []string, noRetry bool, rawAliasRaw, rawAliasEff string) error {
	prevBookVal, hadBookVal := b.book[session]
	prevOwners := cloneOwnerBook(b.ownerBook)
	prevDirty := b.ownersDirty

	nonce := rand.Text()
	b.book[session] = root
	if noRetry {
		made(&b.NoRetry)[session] = true
	} else {
		delete(b.NoRetry, session)
	}
	if rawAliasRaw != "" && rawAliasEff != "" {
		made(&b.RawAlias)[rawAliasRaw] = rawAliasEff
		delete(b.DirectPrefixed, session)
	} else {
		if len(b.RawAlias) > 0 {
			maps.DeleteFunc(b.RawAlias, func(_ string, eff string) bool { return eff == session })
		}
		if isPrefixedConversationID(session) {
			made(&b.DirectPrefixed)[session] = true
		}
	}
	made(&b.Commits)[session] = nonce
	b.ownersDirty = true

	writeCtx := context.WithoutCancel(ctx)
	var err error
	if bs, ok := h.Store().(batchStore); ok {
		for _, id := range givenIDs {
			if id != "" {
				b.noteGiven(now, id)
			}
		}
		err = bs.PutSettings(writeCtx, map[string]any{
			startsKey: b.book,
			ownersKey: b.ownerBook,
		})
		if err == nil {
			b.ownersDirty = false
			b.unsavedOwners = nil
			b.deletedOwners = nil
			return nil
		}
	} else {
		// Non-transactional two-phase commit: prepare metadata in ownersKey without Given, then commit startsKey.
		if err = h.Store().PutSetting(writeCtx, ownersKey, b.ownerBook); err == nil {
			b.ownersDirty = false
			b.unsavedOwners = nil
			b.deletedOwners = nil
			if err = h.Store().PutSetting(writeCtx, startsKey, b.book); err == nil {
				b.noteAndSaveGivenLocked(ctx, h, now, givenIDs, false, nil)
				return nil
			}
		}
	}

	// Verify via readback ONLY if our own unique commit nonce landed together with session -> root.
	// Another manager's concurrent write (e.g. after ErrWriterLeaseLost) has a different random nonce
	// and can never match. Never overwrite ownersKey with prevOwners on failure.
	var persistedBook map[string]string
	var persistedOwners ownerBook
	_, bookReadErr := h.Store().Setting(writeCtx, startsKey, &persistedBook)
	_, ownersReadErr := h.Store().Setting(writeCtx, ownersKey, &persistedOwners)
	if bookReadErr == nil && ownersReadErr == nil {
		if persistedBook == nil {
			persistedBook = map[string]string{}
		}
		if persistedBook[session] == root && persistedOwners.Commits[session] == nonce {
			b.book, b.loaded = persistedBook, true
			b.ownerBook, b.read, b.ownersDirty = persistedOwners, true, false
			b.unsavedOwners = nil
			b.deletedOwners = nil
			if _, ok := h.Store().(batchStore); !ok {
				b.noteAndSaveGivenLocked(ctx, h, now, givenIDs, false, nil)
			}
			return nil
		}
	}

	if !hadBookVal {
		delete(b.book, session)
	} else {
		b.book[session] = prevBookVal
	}
	b.ownerBook = prevOwners
	b.ownersDirty = prevDirty
	b.loaded = false
	b.read = false
	return err
}

func (b *visitorStarts) gave(h Host, id string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	at, ok := b.Given[id]
	return ok && time.Since(at) <= givenFor, err
}

// reserveStart checks both books and keeps id for root under b.mu so concurrent starts under one id serialize and a
// refused start leaves neither book changed. When requestedID differs from id (a runtime-prefixed conversation id),
// both keys are checked and recorded together with an explicit RawAlias mapping. When allowAgain is true (a runtime
// that takes the hub's id), a start already kept for root, not stopped since, not originally committed by a self-ID
// launcher (NoRetry), and whose raw alias matches (when requestedID != id) may proceed again under id; otherwise any
// prior entry in book, Given, Stopped, NoRetry, active RawAlias, or an independent conflict on requestedID refuses it.
func (b *visitorStarts) reserveStart(ctx context.Context, h Host, root, requestedID, id string, allowAgain, effTaken, rawTaken bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.load(ctx, h) != nil || b.readOwners(h) != nil {
		return ErrOwnershipUnavailable
	}
	now := time.Now()
	reserved, stopped := b.isReservedLocked(now, id)
	noRetry := b.isNoRetryLocked(id)
	effRawAlias := b.activeRawAliasLocked(id)
	hasRaw := requestedID != "" && requestedID != id
	var rawReserved, rawStopped, rawNoRetry bool
	var rawBook, rawMapped string
	if hasRaw {
		rawReserved, rawStopped = b.isReservedLocked(now, requestedID)
		rawNoRetry = b.isNoRetryLocked(requestedID)
		rawBook = b.book[requestedID]
		rawMapped = b.activeRawAliasLocked(requestedID)
	}
	aliasAgain := rawMapped == id && !rawTaken
	legacyAgain := rawMapped == "" && !b.DirectPrefixed[id] && !rawReserved && !rawTaken
	again := allowAgain && b.book[id] == root && !stopped && !noRetry && effRawAlias == "" &&
		(!hasRaw || ((aliasAgain || legacyAgain) && !rawStopped && !rawNoRetry && (rawBook == "" || rawBook == root)))
	if !again && (effTaken || rawTaken || reserved || noRetry || b.book[id] != "" || effRawAlias != "" || (hasRaw && (rawReserved || rawNoRetry || rawBook != "" || (rawMapped != "" && rawMapped != id)))) {
		return unconfirmed("the assigned session is already known")
	}
	ids := []string{id}
	rawAliasRaw, rawAliasEff := "", ""
	if hasRaw {
		ids = append(ids, requestedID)
		rawAliasRaw, rawAliasEff = requestedID, id
	}
	if b.book[id] != root {
		if err := b.commitBooksLocked(ctx, h, root, id, now, ids, !allowAgain, rawAliasRaw, rawAliasEff); err != nil {
			return refusedAs(ErrOwnershipUnavailable.Code, "a visitor's start is kept as theirs before it is made, and it could not be (%v); nothing was started", err)
		}
		return nil
	}
	if hasRaw && b.RawAlias[requestedID] != id {
		made(&b.RawAlias)[requestedID] = id
	}
	b.noteAndSaveGivenLocked(ctx, h, now, ids, false, nil)
	return nil
}

// ownerStarting notes o, an owner's start sent now, and answers its key.
func (b *visitorStarts) ownerStarting(h Host, o ownerStart) (key int) {
	key, _ = b.ownerStartingWithID(context.Background(), h, o, "")
	return key
}

// ownerStartingWithID notes an owner's start under b.mu. When id is explicitly supplied, both books must be readable
// so we can prove no visitor already owns id (directly or via a committed RawAlias) before recording the owner start
// and marking Given; when id is empty, owner starts still degrade in memory while ownersKey is unreadable.
func (b *visitorStarts) ownerStartingWithID(ctx context.Context, h Host, o ownerStart, id string) (key int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	readErr := b.readOwners(h)
	if id != "" && h != nil && h.Store() != nil {
		if readErr != nil || b.load(ctx, h) != nil {
			return 0, ErrOwnershipUnavailable
		}
		if b.visitorOwnsIDLocked(id) {
			return 0, unconfirmed("the assigned session is already owned by a visitor")
		}
	}
	now := time.Now()
	b.prune(now)
	b.Next++
	o.At = now
	key, b.Owners[b.Next] = b.Next, o
	made(&b.unsavedOwners)[key] = true
	delete(b.deletedOwners, key)
	if id != "" {
		b.noteGiven(now, id)
	}
	b.ownersDirty = true
	if readErr == nil {
		_ = b.flushOwnersLocked(ctx, h)
	} else if h != nil {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", readErr)
	}
	return key, nil
}

// begun says whether machine's waiting row began its thread within givenFor (Began); not while the book cannot be read.
func (b *visitorStarts) begun(h Host, machine, row string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	at, ok := b.Began[machine+"/"+row]
	return err == nil && ok && time.Since(at) <= givenFor
}

// prune drops the owner's starts past ownerStartingFor, which are under way no more, and says whether there were any.
func (b *ownerBook) prune(now time.Time) bool {
	n := len(b.Owners)
	maps.DeleteFunc(made(&b.Owners), func(_ int, o ownerStart) bool { return now.Sub(o.At) > ownerStartingFor })
	return len(b.Owners) < n
}

// ownerAnswered is the owner's start which picks once those past ownerStartingFor are dropped (0, or one not under
// way: none) answered under session id ("" none): it is no longer under way, and id names it (give); ownerLost: its
// answer was lost, so it stays (and "" leaves it). It says whether id was stopped as a visitor's start's answer meanwhile.
func (b *visitorStarts) ownerAnswered(h Host, which func(now time.Time) int, id string) (stopped bool) {
	b.owners(h, func(now time.Time) bool {
		pruned := b.prune(now)
		key := which(now)
		if o, ok := b.Owners[key]; id == ownerLost || ok && id == "" && o.Lost {
			o.Lost = true
			if ok {
				b.Owners[key] = o
				made(&b.unsavedOwners)[key] = true
			}
			return ok || pruned
		}
		o, ended := b.Owners[key]
		delete(b.Owners, key)
		if ended {
			wasUnsaved := b.unsavedOwners[key]
			delete(b.unsavedOwners, key)
			if !(wasUnsaved && !b.read) {
				made(&b.deletedOwners)[key] = o
			}
		}
		maps.DeleteFunc(made(&b.Began), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
		if ended && o.Row != "" && id != "" {
			b.Began[o.Machine+"/"+o.Row] = now // the row's thread: a message after it begins none
		}
		stopped = id != "" && !b.Stopped[id].IsZero() && now.Sub(b.Stopped[id]) <= givenFor
		return id != "" && b.noteGiven(now, id) || ended || pruned
	})
	return stopped
}

// hubStart is the key of the hub's start named ref on machine, answered under session id ("" none), 0 for none. An
// older hub names none (ref ""): its report is the one such start under way there, when it is the only one and id
// names no start yet (a second report of one start, a to-do's link after its start_ended, ends nothing), so it can be
// no other's; else none, and those stay under way until ownerStartingFor.
func (b *ownerBook) hubStart(now time.Time, machine string, ref assistantwire.StartKey, id string) int {
	key, n := 0, 0
	for k, o := range b.Owners {
		if o.Hub && o.Ref == ref && (ref != "" || o.Machine == machine) {
			key, n = k, n+1
		}
	}
	at, given := b.Given[id]
	return map[bool]int{true: key}[n == 1 && (ref != "" || id == "" || !given || now.Sub(at) > givenFor)]
}

// Only fresh conversations and terminal Agents bind a Codex thread.
// In particular, opening an aside does not use the visitor handshake.
func codexStartMethod(method string) bool {
	return method == assistantwire.DeviceAssistantSend || method == assistantwire.DeviceSessionStart || method == "session.start.work"
}

// takesGivenID says whether what p asks for (startIDField), where its launcher runs as runtime, runs under the id it is
// given: an Agent, but not on OpenCode, whose Agents share a process, or a conversation, but not on Hermes, which has none.
func takesGivenID(key string, agent bool, runtime string, p map[string]any) bool {
	return proto.RuntimeTakesSessionID(runtime) && stringField(p, "in_pane") == "" && (agent && runtime != "opencode" || key == "new_session_id" && runtime != "hermes")
}

// startIDField identifies the placeholder and whether the response carries
// a nested Agent session. Asides use session_id but cannot bind a runtime.
func startIDField(method string) (key string, agentStart bool) {
	if method == assistantwire.DeviceAssistantSend {
		return "new_session_id", false
	}
	return "session_id", method == assistantwire.DeviceSessionStart
}

// KeepStart readies p, the request of method starting a session on machine (session.start; assistant.send of a new
// conversation), when root's tree makes it ("" none): it names the id the hub gives the session (session_id,
// new_session_id), kept as root's before the computer is asked, and answers the root it is kept under ("" none: no
// visitor's start). Claude Code takes that id. Pi starts empty and takes its first input
// only after the id it returns is kept too. Hermes, Kiro and OpenCode take the id (visitor_runtime names the one asked, for
// its node; the same start may be asked again under it), and a session they answer under another id is stopped, and the
// start refused. Built-in Codex on a capable node uses the
// assigned id for tools until KeepAnswer can also verify and keep the native thread.
// The verified Antigravity companion must bind its native ID before loading tools.
// A resume makes no session, and a guest's start is held by the guest's own record.
//
// While whose tree it is cannot be told (root Unsure: the books cannot be read), a start that comes from somewhere
// (from: its to-do's origin, or the session that started it, machine/session) is kept as come from there, and
// requestrole.VisitorTree walks on to it once the books read; one from nowhere waits, refused with nothing started, as does one that
// would not run under the id it is given: an owner's too, until the books read again.
//
// A visitor's start also takes what the hub knows of machine's sessions before it is sent (before: listed, noted,
// recorded), for its answer (KeepAnswer); while what its computer lists there, or its to-dos, cannot be read it is not
// sent. The id any start is given is noted too, so no visitor's start answered under another start's id is kept as theirs;
// and an owner's start (root "") is noted as under way on machine until it answers, under the id it answers (the func
// answered: KeepAnswer), or until the func is answered "" (its call returned: a start not sent, or answered).
func (s *Service) KeepStart(ctx context.Context, root, from, machine, method string, p map[string]any,
	runs func(ctx context.Context, machine, launcher string) (agent, engine string, ownID bool),
	before func(ctx context.Context, machine string) (func(id string) (bool, error), error)) (string, func(string) (bool, error), error) {
	delete(p, "visitor_bind")
	delete(p, "visitor_runtime")
	key, agentStart := startIDField(method)
	id, _ := p[key].(string)
	requestedID := id
	if resume, _ := p["resume_session_id"].(string); resume != "" || p["guest"] != nil {
		if id != "" && (root == "" || !piLauncher(p)) {
			s.starts.give(s.host, id)
		}
		return "", nil, nil
	} else if root == "" { // the owner's: under way on machine until it answers (KeepAnswer), or is not sent ("")
		k, err := s.starts.ownerStartingWithID(ctx, s.host, ownerStart{Machine: machine}, id)
		if err != nil {
			return "", nil, err
		}
		which := func(time.Time) int { return k }
		return "", func(id string) (bool, error) { return s.starts.ownerAnswered(s.host, which, id), nil }, nil
	} else if p == nil || root == Unsure && from == "" {
		return "", nil, refusedAs(ErrOwnershipUnavailable.Code, "whose conversation this start is for cannot be told yet (what says so cannot be read); nothing was started, try again shortly")
	}
	launcher, _ := p["launcher"].(string)
	kind, _ := p["agent_type"].(string)
	setting := models.PurposeLarkxGuestAgent
	if method == assistantwire.DeviceAssistantSend {
		setting = models.PurposeLarkxGuest
	}
	agent, engine, ownID := runs(models.WithVisitorStart(ctx, setting), machine, launcher)
	if agent == models.UnreadLauncher {
		return "", nil, unconfirmed("what %s is on that computer cannot be told now (its launchers cannot be read); nothing was started, try again shortly", launcher)
	}
	host, _ := p["host"].(string)
	own := host == "" && !ownID && proto.RuntimeTakesSessionID(agent) // the launcher's own runtime, wherever others start
	if method != assistantwire.DeviceAssistantSend && proto.RuntimeEngine(cmp.Or(host, engine)) && !own {
		launcher, ownID = cmp.Or(host, engine), true
	}
	given := !ownID && root != Unsure && !strings.HasPrefix(root, startedFrom) && takesGivenID(key, agentStart, agent, p)
	kind = cmp.Or(kind, agent, launcher, "claude")
	codex := kind == "codex" && agent == "codex" && launcher == "codex" && !ownID &&
		codexStartMethod(method)
	bind := kind == "agy" && agent == "agy" && !ownID && root != Unsure && !strings.HasPrefix(root, startedFrom) &&
		(method == assistantwire.DeviceAssistantSend || agentStart && (host == "" || host == proto.HostAgy) && stringField(p, "in_pane") == "")
	needsBinding := kind != "claude" || ownID || agent == "codex" || launcher == "codex" || agent == "agy"
	if !given && root != Unsure && (piLauncher(p) || kind == "pi" || agent == "pi") {
		if kind != "pi" || agent != "pi" || !ownID || !piStartRoute(method, launcher) {
			return "", nil, refusedAs(codeVisitorUnsupported, "this Pi route cannot prepare a visitor session safely; nothing was started")
		}
	} else if !given && needsBinding && !bind && (!codex || root == Unsure) {
		if root == Unsure {
			return "", nil, refusedAs(ErrOwnershipUnavailable.Code, "whose conversation this start is for cannot be told yet (what says so cannot be read), and %s "+
				"picks its own session id, so it could not be kept before it starts; nothing was started, try again shortly", cmp.Or(launcher, kind))
		} else if host == "" && takesGivenID(key, agentStart, agent, p) { // its runtime would, were its computer able to hold it to the id
			return "", nil, ErrNodeNeedsVisitorUpdate
		}
		return "", nil, refusedAs(codeVisitorUnsupported, "a visitor's conversations and Agents need a launcher that takes the hub's session id or prepares "+
			"a safely bound session before its first input; %s picks its own, so nothing was started", cmp.Or(launcher, kind))
	}
	known, err := before(ctx, machine)
	if err != nil {
		return "", nil, refusedAs(ErrOwnershipUnavailable.Code, "what the hub knows of the sessions on %s cannot be read (%v), so a session a visitor's start makes "+
			"there could not be told from one already there; nothing was started, try again shortly", machine, err)
	}
	if id == "" {
		id = s.nextSessionID()
	}
	if given && !agentStart && !strings.HasPrefix(id, agent+"-") {
		id = agent + "-" + id // as that runtime's conversations are named
	}
	if codex || given {
		// A thread allocated later cannot be distinguished from an existing session if even
		// one of the sources consulted at answer time is unavailable now.
		if known == nil {
			return "", nil, ErrOwnershipUnavailable
		}
		seen, missing := known(id)
		kept, unread := s.VisitorKept(ctx, id)
		effTaken := seen || kept != "" && kept != root
		rawTaken := false
		if requestedID != "" && requestedID != id {
			rawSeen, rawMissing := known(requestedID)
			rawKept, rawUnread := s.VisitorKept(ctx, requestedID)
			if rawMissing != nil || rawUnread != nil {
				return "", nil, ErrOwnershipUnavailable
			}
			rawTaken = rawSeen || rawKept != "" && rawKept != root
		}
		if missing != nil || unread != nil {
			return "", nil, ErrOwnershipUnavailable
		}
		if err := s.starts.reserveStart(ctx, s.host, root, requestedID, id, given, effTaken, rawTaken); err != nil {
			return "", nil, err
		}
		if given {
			p["visitor_runtime"] = agent
		}
		p[key] = id
		return root, known, nil
	}
	if agent == "pi" {
		if known == nil {
			return "", nil, ErrOwnershipUnavailable
		}
		existing, unread := known(id)
		kept, bookErr := s.VisitorKept(ctx, id)
		// A full DM already reserved its own origin under this ID before calling us.
		if unread != nil || bookErr != nil || kept != "" && kept != root || existing && !(method == assistantwire.DeviceAssistantSend && kept == id && id == root) {
			return "", nil, ErrOwnershipUnavailable
		}
		if err := s.starts.reservePi(ctx, s.host, root, id); err != nil {
			return "", nil, err
		}
		p[key] = id
		return root, known, nil
	}
	if bind {
		if known == nil {
			return "", nil, ErrOwnershipUnavailable
		}
		if err := s.beginBinding(ctx, p, agentStart, &visitorBinding{machine: machine, root: root, given: id, known: known}); err != nil {
			return "", nil, err
		}
		p[key] = id
		if agentStart {
			p["host"] = proto.HostAgy
		}
		return root, known, nil
	}
	if root == Unsure {
		root = startedFrom + from
	}
	if err := s.keepStartWithExplicit(ctx, root, id, requestedID != ""); err != nil {
		return "", nil, refusedAs(ErrOwnershipUnavailable.Code, "a visitor's start is kept as theirs before it is made, and it could not be (%v); nothing was started", err)
	}
	p[key] = id
	return root, known, nil
}

// Attested starts must return the exact bound ID. They never adopt or stop
// a session named only by an unexpected answer.
//
// For other starts, KeepAnswer is res and err, the answer to a start kept under root (KeepStart; "" none), once a session it names under
// another id than the one p gave it is kept as root's too, before the start's caller hears of it: a runtime that picks
// its own id answers so, and the session the start made is the visitor's whatever its id, also when its computer
// listed it, or the hub noted it, while the start was under way. That holds only for an id the hub did not know before
// the start was sent (known, KeepStart's before: a conversation's origin, a session the computer listed, main, the
// background supervisor, a meeting's room, an Agent's to-do or custody record; else these books: a full session, a
// kept start; or another start's id, given or answered): one it knew is someone else's, so the start is refused with
// nothing kept, nothing stopped and no answer (nil) for its caller to read an id from. One no record it read knows,
// while another cannot be read (known's error, or these books') or an owner's start on that computer has not answered
// yet (so it may be that one's), was not on its computer before the start: it is stopped, nothing kept, and the start
// refused; so is one that cannot be kept.
//
// The answer to an owner's start (root "", known its KeepStart's) names that start from then on: its id is noted as
// given, and the start is no longer under way. One answered under a session larkx's books keep for a visitor, or one
// stopped as a visitor's start's answer while it was under way, is refused (nil): nothing of it is the owner's, start it
// again. One whose answer was lost stays under way until ownerStartingFor: it may be under way still.
func (s *Service) KeepAnswer(ctx context.Context, root, machine, method string, params any, res json.RawMessage, err error,
	known func(id string) (bool, error)) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	var a struct {
		Existed bool   `json:"existed"`
		ID      string `json:"session_id"`
		Session struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	field, agentStart := startIDField(method)
	given, _ := p[field].(string)
	if re := (*rpc.Error)(nil); root == "" && known != nil && err != nil && (!errors.As(err, &re) || re.Code == proto.CodeStartOutcomeUnknown ||
		re.Message == rpc.ErrClosed.Error()) { // its answer lost (as agent_start tells: startResultUnknown)
		_, _ = known(ownerLost)
		return res, err
	} else if root == "" && known == nil {
		return res, err
	} else if root == "" {
		if err != nil || json.Unmarshal(res, &a) != nil {
			a.ID, a.Session.ID = "", ""
		}
		id := cmp.Or(a.Session.ID, a.ID)
		stopped, _ := known(id) // answered: no longer under way, and id names it
		if kept, _ := s.VisitorKept(ctx, id); id != "" && (stopped || kept != "") {
			s.host.Logf("larkx dm: an owner's start was answered as %s on %s, a visitor's start's (stopped: %v); refused", id, machine, stopped)
			return nil, refused("this start was answered under the session of a visitor's start on the same computer (%s), which "+
				"was %s; nothing of it is yours: start it again", id, map[bool]string{true: "stopped", false: "kept as theirs"}[stopped])
		}
		return res, err
	}
	if key, _ := p["visitor_bind"].(string); key != "" {
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(res, &a) != nil || a.Existed || a.Session.ID != "" && a.ID != "" && a.ID != a.Session.ID {
			return nil, unconfirmed("invalid visitor start answer")
		}
		id := a.ID
		if agentStart {
			id = a.Session.ID
		}
		if !s.boundAnswer(key, machine, root, given, id) {
			return nil, unconfirmed("the runtime did not confirm this visitor start")
		}
		return res, nil
	}
	pi := piLauncher(p)
	if err != nil {
		if pi { // no input has been released
			return nil, piFailure(given == root, err, "Pi could not prepare the visitor session; no input was sent")
		} else if refusalCode(err) == codeVisitorSystem {
			err = refusedAs(codeVisitorSystem, "%s", i18n.T(s.host.Lang(ctx), "rpc-errors.visitor_system_unsupported", i18n.Args{"launcher": fmt.Sprint(p["launcher"])}))
		}
		return res, err
	}
	decodeErr := json.Unmarshal(res, &a)
	id := cmp.Or(a.Session.ID, a.ID)
	toGiven := p["visitor_runtime"] != nil
	if toGiven && (decodeErr != nil || id == "" || a.ID != "" && a.Session.ID != "" && a.ID != a.Session.ID) {
		return nil, unconfirmed("the runtime did not say which session it started")
	}
	if p["launcher"] == "codex" && (decodeErr != nil || a.Existed || strings.TrimSpace(id) == "" || id != strings.TrimSpace(id) ||
		a.ID != "" && a.Session.ID != "" && a.ID != a.Session.ID) {
		return nil, unconfirmed("Codex did not answer with a unique fresh thread id")
	}
	if pi && (decodeErr != nil || a.Existed || given == "" || id == given || strings.TrimSpace(id) == "" || strings.TrimSpace(id) != id ||
		method != assistantwire.DeviceAssistantSend && a.ID != "" || method == assistantwire.DeviceAssistantSend && a.Session.ID != "") {
		return nil, unconfirmed("Pi did not return a fresh session")
	}
	if decodeErr != nil || id == "" || id == given {
		return res, nil
	}
	kept, unread := s.VisitorKept(ctx, id)
	knew := known == nil
	if !knew {
		k, e := known(id)
		knew, unread = k, errors.Join(unread, e)
	}
	if toGiven { // it runs what it is given, so this is not the session asked for
		unread = errors.Join(unread, errors.New("its runtime takes the id it is given"))
	}
	taken, err := s.starts.claim(ctx, s.host, root, machine, id, knew || kept != "", unread)
	if taken {
		s.host.Logf("larkx dm: a visitor's start (%s) was answered as %s on %s, a session the hub knows; refused, nothing kept", root, id, machine)
		return nil, unconfirmed("a visitor's start was answered under another session id than the one it was given, which names a " +
			"session already known; nothing was kept as theirs or stopped")
	}
	if err == nil && pi {
		if err = s.sendPiInput(ctx, machine, method, root, given, id, p); err != nil && given == root {
			err = piMade{err}
		}
	}
	if err != nil {
		if wh, ok := s.workspaceHost(); !ok || !wh.StopGuestSession(context.WithoutCancel(ctx), machine, id) {
			s.host.Logf("larkx dm: could not stop a failed visitor start on %s: %v", machine, err)
		}
		if pi {
			return nil, piFailure(given == root, err, "Pi could not confirm the visitor session or its first turn; its computer was asked to stop it")
		}
		return nil, refusedAs(refusalCode(err), "a visitor's start was answered under another session id than the one it was given, which could not be told of "+
			"or kept as theirs (%v); it was not on its computer before the start, which was asked to stop it", err)
	}
	return res, nil
}

// claim checks and records an answer in the same critical section as ownerAnswered.
// A concurrent start can neither take a settled ID nor miss a decision to stop it.
func (b *visitorStarts) claim(ctx context.Context, h Host, root, machine, id string, taken bool, unread error) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := errors.Join(unread, b.load(ctx, h), b.readOwners(h))
	now := time.Now()
	if taken || b.book[id] != "" || now.Sub(b.Given[id]) <= givenFor || now.Sub(b.Stopped[id]) <= givenFor {
		return true, nil
	}
	if err == nil && b.ownerStartingOn(machine) {
		err = unconfirmed("another start there had not answered yet")
	} else {
		if err == nil {
			err = b.keep(ctx, h, root, id)
		}
		err = RecordsUnavailable(err)
	}
	if err != nil {
		maps.DeleteFunc(made(&b.Stopped), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
		b.Stopped[id] = now
		b.ownersDirty = true
		if b.read && h != nil && h.Store() != nil {
			if saveErr := h.Store().PutSetting(context.WithoutCancel(ctx), ownersKey, b.ownerBook); saveErr == nil {
				b.ownersDirty = false
			} else {
				err = errors.Join(err, saveErr)
			}
		}
	}
	return false, err
}

// KnownBefore snapshots the complete node list before dispatch. An attestation
// and a final answer must also account for a switch that happened in the meantime.
func (s *Service) KnownBefore(todos map[string]bool, todosRead, originsRead bool,
	list func() ([]proto.Session, bool, bool), recorded func(string) (bool, error)) (func(string) (bool, error), error) {
	listed, read, whole := list()
	if !read || !whole || !todosRead {
		return nil, fmt.Errorf("its list %v, the to-dos %v", read && whole, todosRead)
	}
	_, switching := s.Carries(listed, true)("")
	known := make(map[string]bool, len(listed))
	for _, c := range listed {
		known[c.SessionID] = true
	}
	return func(id string) (bool, error) {
		noted, err := recorded(id)
		if !originsRead {
			err = cmp.Or(err, errors.New("the origins could not be read before it was sent"))
		}
		rows, read, whole := list()
		carried, untold := s.Carries(rows, read && whole)(id)
		return id == "" || known[id] || todos[id] || noted || carried, cmp.Or(err, untold, switching)
	}, nil
}

// Carries is KeepAnswer's look at a computer's sessions as the hub lists them now (rows; read: whether they could be
// read whole, as its node sent them since it last connected) for a session id a start was answered under: whether its row carries on a conversation under other ids (the
// session an engine switch moves one to, EngineHistory; Aliases), so it is no session a start made, and why that
// cannot be told: the list cannot be read, or a switch to another engine waits there or is under way (the message
// that carries it out makes a session under an id its node picks, which a start's answer could not be told from).
func (*Service) Carries(rows []proto.Session, read bool) func(id string) (bool, error) {
	return func(id string) (carried bool, err error) {
		if !read {
			err = errors.New("its sessions could not be listed")
		}
		for _, r := range rows {
			if ps := r.SessionPending.PendingSwitchValue(); ps != nil && ps.Agent != "" {
				err = cmp.Or(err, errors.New("another start there had not answered yet"))
			}
			carried = carried || proto.SessionNamesID(r, id) && len(r.EngineHistory())+len(r.Aliases()) > 0
		}
		return carried, err
	}
}

// Starting notes the manager's call of method on machine, when it makes a session under an id its node picks outside
// the calls KeepStart reads (assistant.segment.prepare: a conversation's next segment), as a start under way there
// until it answers, as KeepStart notes the manager's own; the func it answers reads that answer as KeepAnswer does,
// once the call returns (a no-op for any other method).
func (s *Service) Starting(machine, method string) func(res *json.RawMessage, err *error) {
	if method != "assistant.segment.prepare" {
		return func(*json.RawMessage, *error) {}
	}
	_, answered, _ := s.KeepStart(context.Background(), "", "", machine, method, map[string]any{}, nil, nil)
	return func(res *json.RawMessage, err *error) {
		*res, *err = s.KeepAnswer(context.Background(), "", machine, method, nil, *res, *err, answered)
	}
}

// firstMessageMethods are the manager's node calls that send a session a message its node types in: session.send,
// session.send_once (the hub's once-only guard on it), and an A2A delivery (session.a2a.send, a2ahop: its node sends it
// as session.send once the session is idle, as a waiting row is). session.a2a.wake resumes a session stopped idle or
// for a restart, which a waiting row is not (its node refuses it), and begins no thread.
var firstMessageMethods = map[string]bool{assistantwire.DeviceSessionSend: true, assistantwire.DeviceSessionSendOnce: true, "session.a2a.send": true}

// FirstMessage is call(), the manager's own send of method on machine (params, read as StartRequest reads a start; a
// message: firstMessageMethods). One to a waiting row (listed: the row its computer lists under that id;
// proto.Session.AwaitingFirstMessage, a Codex opened with no first message) begins a thread under an id its node picks,
// so it is an owner's start under way there, as KeepStart notes the manager's own, whoever's conversation sends it (an
// A2A delivery too): until its answer names that thread, which names the start from then on (and the row's next message
// begins none: begun), or says nothing went in (sent_before: one sent before under its message id,
// hub/assistant_channels.go). Else (no thread named, an answer lost, or one that does not say nothing went in) the
// thread may come still, and it stays under way until ownerStartingFor. A thread named that was stopped as a visitor's
// start's answer meanwhile is logged: the message went in, so its caller keeps the answer.
func (s *Service) FirstMessage(machine, method string, params any, listed func(machine, id string) (proto.Session, bool),
	call func() (json.RawMessage, error)) (json.RawMessage, error) {
	id := ""
	if firstMessageMethods[method] {
		id, _ = s.StartRequest(params, true)["session_id"].(string)
	}
	if id == "" {
		return call()
	} else if row, ok := listed(machine, id); !ok || !row.AwaitingFirstMessage || s.starts.begun(s.host, machine, id) {
		return call()
	}
	k := s.starts.ownerStarting(s.host, ownerStart{Machine: machine, Row: id})
	res, err := call()
	var a struct {
		SentBefore bool `json:"sent_before"`
		Session    struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	thread := ownerLost
	if err != nil && callerror.A2ANoDelivery(err) {
		thread = ""
	} else if err == nil && json.Unmarshal(res, &a) == nil && (a.Session.ID != "" || a.SentBefore) {
		thread = a.Session.ID
	}
	if s.starts.ownerAnswered(s.host, func(time.Time) int { return k }, thread) && s.host != nil {
		s.host.Logf("larkx dm: a waiting Codex's first message began %s on %s, a visitor's start's answer stopped as theirs; start it again", thread, machine)
	}
	return res, err
}

// OwnerStarting notes p, a start the hub is about to send for an app (its params asked of this manager, under the key
// p.Start names it by; a resume makes no session), as an owner's start under way on its machine until the hub reports
// that start's end (OwnerStartEnded, OwnerLinked), or for ownerStartingFor when it does not (a background start's), as
// KeepStart notes the manager's own.
func (s *Service) OwnerStarting(p assistantwire.AgentStartParams) {
	if resume, _ := p.Params["resume_session_id"].(string); resume == "" && (p.Plan == nil || p.Plan.ResumeSessionID == "") {
		s.starts.ownerStarting(s.host, ownerStart{Machine: p.MachineID, Hub: true, Ref: p.Start})
	}
}

// OwnerForks is forks, this manager's answer to the hub's agents.forks of p: whether a new session may carry p's
// session's conversation. One it lets the hub make (p.Start: a branch, a side chat, a cleared session, a switch's
// message, a plain message to a waiting row) is an owner's start under way on its machine until the hub reports that
// start's end (OwnerStartEnded), as OwnerStarting notes an app's. Only a waiting row's message (p.FirstMessage, as the
// hub says: none from an older hub) marks the row begun once its end names the thread, and only such a message to a
// row begun already is no start (it goes on to that thread). Any other start from the row, a clear or a switch's
// message to it included, makes a session of its own: it is noted, and marks nothing, whatever the row's first did.
func (s *Service) OwnerForks(p assistantwire.AgentForksParams, forks bool) bool {
	if forks && p.Start != "" && !(p.FirstMessage && s.starts.begun(s.host, p.MachineID, p.SessionID)) {
		s.starts.ownerStarting(s.host, ownerStart{Machine: p.MachineID, Hub: true, Ref: p.Start, Row: map[bool]string{true: p.SessionID}[p.FirstMessage]})
	}
	return forks
}

// OwnerStartEnded is the hub's report of a start it sent (OwnerStarting, OwnerForks; a resume's made no session): the
// start it names (hubStart) is no more, and the session it answered under names it (KeepAnswer). One answered
// without saying its id (a to-do's start, or one through a manager that takes no agent_start_results) stays under way
// until its to-do's link names it (OwnerLinked), or for ownerStartingFor.
func (s *Service) OwnerStartEnded(r assistantwire.StartEnded) {
	id := ""
	if r.Result != nil {
		id = string(r.Result.SessionID)
	} else if r.Started != nil { // Claude's desktop app's
		id = string(r.Started.SessionID)
	}
	if r.SessionID == "" && (id != "" || r.Result != nil || !r.OK) {
		s.hubAnswered(r.MachineID, r.Start, id)
	}
}

// OwnerLinked is the hub's link of a to-do to a session: one an app's start for it made (Start, or Started from an
// older hub), which ends that start if its start_ended left it under way (hubStart: once only), or one its messages
// went to (the thread a waiting Codex's first message began, hub/send.go). Either names a start (KeepAnswer).
func (s *Service) OwnerLinked(p assistantwire.TodoLinkParams) {
	if p.SessionID != "" && (p.Started || p.Start != "") {
		s.hubAnswered(p.MachineID, p.Start, p.SessionID)
	} else if p.SessionID != "" {
		s.starts.give(s.host, p.SessionID)
	}
}

// hubAnswered is visitorStarts.ownerAnswered of the start the hub sent named ref (hubStart), logged when id names a
// session a visitor's start's answer was stopped as: the app shows that one.
func (s *Service) hubAnswered(machine string, ref assistantwire.StartKey, id string) {
	which := func(now time.Time) int { return s.starts.hubStart(now, machine, ref, id) }
	if stopped := s.starts.ownerAnswered(s.host, which, id); stopped && s.host != nil {
		s.host.Logf("larkx dm: an app's start was answered as %s on %s, a visitor's start's answer stopped as theirs; start it again", id, machine)
	}
}

// AdoptsOnlyByID says whether a start whose answer was lost is found on its computer only under expectID, the id the
// hub gave it (session_adopt.go): a visitor's start (kept as theirs before it is sent), or one while larkx's books
// cannot be read. No other session is guessed to be such a start's: one the owner started by hand in the same folder
// would be taken for the visitor's.
func (s *Service) AdoptsOnlyByID(ctx context.Context, expectID string) bool {
	kept, err := s.VisitorKept(ctx, expectID)
	return expectID != "" && (kept != "" || err != nil)
}

// StartRequest is params as KeepStart reads them: a map as it is; when start (a call starting a session: session.start,
// assistant.send) a typed request read as its node reads it, so that it says what it starts for as a map does (nil: one
// that cannot be read).
func (*Service) StartRequest(params any, start bool) map[string]any {
	p, ok := params.(map[string]any)
	if ok || !start || params == nil {
		return p
	}
	raw, err := json.Marshal(params)
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber() // as sent: a number keeps its digits
		err = d.Decode(&p)
	}
	return map[bool]map[string]any{true: p}[err == nil]
}

// ErrOwnershipUnavailable is returned when visitor-tree ownership cannot be verified (larkxdm.Unsure); callers
// should retry rather than marking an owner session as a visitor or running a visitor session unrestricted.
var ErrOwnershipUnavailable = &rpc.Error{
	Code:    "visitor_ownership_unavailable",
	Message: "session ownership could not be verified right now; please retry shortly",
	Data:    json.RawMessage(`{"retryable":true}`),
}

// ErrNodeNeedsVisitorUpdate is returned when a visitor-tree start or send targets a computer whose Persona build
// does not announce visitor_isolation_v1.
var ErrNodeNeedsVisitorUpdate = &rpc.Error{
	Code:    proto.CodeNodeOutdated,
	Message: "This computer's Persona needs an update to run visitor sessions.",
}

// EndorseNodeCall strips any caller-supplied visitor mark and attaches "visitor": true on every node start, send,
// resume, compact, or content-check RPC that is confirmed to belong to a private-DM visitor's tree (confirmed root
// non-empty and not Unsure). On session-creating or resume-starting calls, if ownership cannot be verified (Unsure or
// a KeepStart kept only under startedFrom), it refuses retryably with ErrOwnershipUnavailable rather than launching a
// visitor unrestricted or permanently marking an owner session as a visitor. On sends to an existing session, when
// ownership is Unsure it omits "visitor" (mirroring managerOriginDecision) so owner sends continue unmarked while
// existing visitor sessions stay protected by the node's persisted sticky mark.
// If the target computer does not support visitor isolation, it refuses with ErrNodeNeedsVisitorUpdate.
// Narrow guest conversations keep their own guest params and are left untouched.
func (s *Service) EndorseNodeCall(method string, params any, kept string, visitorOf func(id string) string, supportsVisitor func() bool) (any, error) {
	if params == nil {
		return nil, nil
	}
	switch method {
	case "session.start", "session.start.work",
		assistantwire.DeviceAssistantSend, assistantwire.DeviceAssistantAnswerAgain,
		assistantwire.DeviceAssistantResumeTurn, assistantwire.DeviceAssistantCompact,
		"assistant.content", assistantwire.DeviceAssistantWarm, "assistant.segment.prepare",
		assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce,
		proto.MethodSessionSendUnseen, "session.a2a.send", "session.a2a.wake":
	default:
		return params, nil
	}
	p, isMap := params.(map[string]any)
	if isMap {
		delete(p, "visitor")
	}
	check := p
	if !isMap {
		check = s.StartRequest(params, true)
	}
	if check == nil || check["guest"] != nil {
		return params, nil
	}
	// Session-creating and resume-starting calls must refuse retryably on Unsure so a new visitor session never
	// starts unrestricted and an owner session is never marked as visitor. Existing-session sends omit "visitor" on
	// Unsure, relying on the node's persisted sticky Visitor mark for visitor sessions.
	refuseUnsure := method == "session.start" || method == "session.start.work" ||
		method == assistantwire.DeviceAssistantWarm || method == "assistant.segment.prepare" ||
		(method == assistantwire.DeviceAssistantSend && (stringField(check, "new_session_id") != "" || stringField(check, "session_id") == ""))
	visitor := false
	if kept != "" {
		if kept == Unsure || strings.HasPrefix(kept, startedFrom) {
			return params, ErrOwnershipUnavailable
		}
		visitor = true
	} else if visitorOf != nil {
		for _, key := range [3]string{"session_id", "resume_session_id", "new_session_id"} {
			if id, _ := check[key].(string); id != "" {
				root := visitorOf(id)
				if root == Unsure {
					if refuseUnsure {
						return params, ErrOwnershipUnavailable
					}
					return params, nil
				}
				if root != "" {
					visitor = true
					break
				}
			}
		}
	}
	if !visitor {
		return params, nil
	}
	if supportsVisitor != nil && !supportsVisitor() {
		return params, ErrNodeNeedsVisitorUpdate
	}
	check["visitor"] = true
	return check, nil
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// EndorseSendParams strips any caller-supplied visitor mark and attaches "visitor": true only when root is a
// confirmed visitor tree (non-empty and not Unsure). On Unsure it omits "visitor" (matching managerOriginDecision and
// TestGuestRecordUnreadable) so owner sessions are never marked as visitor while existing visitor sessions keep the
// node's persisted sticky isolation mark.
func EndorseSendParams(params map[string]any, root string) error {
	delete(params, "visitor")
	if root != "" && root != Unsure {
		params["visitor"] = true
	}
	return nil
}

// EndorseAgentResume strips any caller-supplied visitor mark on agents.start_params and attaches "visitor": true
// only when resuming a confirmed visitor-tree session. On Unsure it returns ErrOwnershipUnavailable.
func EndorseAgentResume(params map[string]any, resume string, visitorOf func(string) string) error {
	delete(params, "visitor")
	if resume != "" && visitorOf != nil {
		root := visitorOf(resume)
		if root == Unsure {
			return ErrOwnershipUnavailable
		}
		if root != "" {
			params["visitor"] = true
		}
	}
	return nil
}

// RunStartGuest executes the private-DM visitor start sequence (full session or narrow guest with pre-registration,
// rollback on start error, and session-ID verification). A verified guest-isolated runtime may return its own runtime
// session ID (such as agy-...) once durably adopted onto expectID in the guest ledger (GuestRuntimeAdopted); any
// empty or unadopted mismatch drops the placeholder before failing.
func RunStartGuest(fullSession bool, tools []string, startFull func() (string, error), register func([]string) error, startNarrow func([]string) (string, error), drop func(), machine, key, expectID string, lookup GuestSessionLookup) (string, error) {
	if fullSession {
		return startFull()
	}
	if len(tools) == 0 {
		tools = []string{ReplyTool}
	}
	if err := register(tools); err != nil {
		return "", err
	}
	sid, err := startNarrow(tools)
	if err != nil {
		drop()
		return "", err
	}
	if sid == "" {
		drop()
		return "", unconfirmed("guest session id is empty")
	}
	if sid != expectID && !GuestRuntimeAdopted(machine, key, expectID, sid, tools, lookup) {
		drop()
		return "", unconfirmed("guest session id changed")
	}
	return sid, nil
}

// SessionReusableCheck evaluates whether a visitor session may be reused given archive, deletion, and live state.
func SessionReusableCheck(archivedDirect, archivedEff, deleted bool, liveErr, missing, present, sessArchived, sessDeleted bool) bool {
	if archivedDirect || archivedEff || deleted {
		return false
	}
	return SessionLiveReusable(liveErr, missing, present, sessArchived, sessDeleted)
}

// refused is an owner's start this book does not let be made: the request's fault, not its launcher's (startfailure
// counts a bad_request, and a visitor's codes below, as the one attempt's).
func refused(format string, a ...any) error { return refusedAs("bad_request", format, a...) }

// codeVisitorUnsupported is also the node's: a visitor's session cannot be had that way (startfailure reads it as refused's).
const codeVisitorUnsupported = "visitor_unsupported"

// codeVisitorSystem is the node's: that launcher cannot run a visitor's session on that computer's system.
const codeVisitorSystem = "visitor_system_unsupported"

// codeVisitorUnconfirmed is also the node's (nodekit.CheckAttestedGuestStart): a visitor's start that could not be
// confirmed as made for them alone. A code of its own: bad_request also says a setting is wrong, which is not that.
const codeVisitorUnconfirmed = "visitor_start_unconfirmed"

func unconfirmed(format string, a ...any) error {
	return refusedAs(codeVisitorUnconfirmed, format, a...)
}

func refusedAs(code, format string, a ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// startedFrom marks a kept start whose tree could not be told when it was made: the rest is the session it came from.
const startedFrom = "from:"

// VisitorKept is the root of the visitor's tree session is as larkx's books keep it (a full session: itself; one a
// visitor's start made: its root; one made while that could not be told: startedFrom and where it came from; "" none),
// or why they cannot be read. A confirmed entry already recorded in the visitor-starts book still holds even when the
// full-session table cannot be read right now.
func (s *Service) VisitorKept(ctx context.Context, session string) (string, error) {
	if s.UnrestrictedSession(ctx, session) {
		return "", nil
	}
	full, fullErr := s.FullSession(ctx, session)
	if fullErr == nil && full {
		return session, nil
	}
	if s.host == nil || s.host.Store() == nil { // no store, no book: nothing was kept (no visitor's start is made)
		return "", fullErr
	}
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return "", cmp.Or(fullErr, err)
	}
	if kept := b.book[session]; kept != "" {
		return kept, nil
	}
	return "", fullErr
}

// VisitorSource is VisitorKept for the walk to a visitor's root (requestrole.VisitorTree): the root, or else the session
// it came from while that could not be told.
func (s *Service) VisitorSource(ctx context.Context, session string) (root, from string, err error) {
	kept, err := s.VisitorKept(ctx, session)
	if came, ok := strings.CutPrefix(kept, startedFrom); ok {
		return "", came, err
	}
	return kept, "", err
}

// keepStart keeps session as root's for good; what is saved is what holds.
func (s *Service) keepStart(ctx context.Context, root, session string) error {
	return s.keepStartWithExplicit(ctx, root, session, false)
}

func (s *Service) keepStartWithExplicit(ctx context.Context, root, session string, explicitID bool) error {
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return err
	}
	now := time.Now()
	ownersErr := b.readOwners(s.host)
	if explicitID && ownersErr != nil {
		return ownersErr
	}
	reserved, stopped := b.isReservedLocked(now, session)
	if b.activeRawAliasLocked(session) != "" {
		return errors.New("session already belongs to a visitor")
	}
	if b.book[session] == root {
		if stopped || b.isNoRetryLocked(session) {
			return errors.New("session cannot be reused")
		}
		b.noteAndSaveGivenLocked(ctx, s.host, now, []string{session}, false, ownersErr)
		return nil
	}
	if b.book[session] != "" {
		return errors.New("session already belongs to a visitor")
	}
	if reserved || b.isNoRetryLocked(session) {
		return errors.New("session id is already given")
	}
	if ownersErr == nil {
		return b.commitBooksLocked(ctx, s.host, root, session, now, []string{session}, false, "", "")
	}
	if err := b.keep(ctx, s.host, root, session); err != nil {
		return err
	}
	b.noteAndSaveGivenLocked(ctx, s.host, now, []string{session}, false, ownersErr)
	return nil
}

// keep is called with the visitor book loaded and locked for single-book writes (e.g. KeepAnswer claim or degraded
// fresh-ID Claude starts while ownersKey is unreadable). Any PutSetting error rolls back and forces reload.
func (b *visitorStarts) keep(ctx context.Context, h Host, root, session string) error {
	previous := b.book[session]
	b.book[session] = root
	err := h.Store().PutSetting(context.WithoutCancel(ctx), startsKey, b.book)
	if err != nil {
		if previous == "" {
			delete(b.book, session)
		} else {
			b.book[session] = previous
		}
		b.loaded = false // read again
	}
	return err
}

// load reads the book once; b.mu is held. A failed read is tried again on the next.
func (b *visitorStarts) load(ctx context.Context, h Host) error {
	if b.loaded {
		return nil
	}
	if h == nil || h.Store() == nil {
		return errors.New("a visitor's starts are kept in the manager store, and there is none")
	}
	book := map[string]string{}
	if _, err := h.Store().Setting(ctx, startsKey, &book); err != nil {
		return err
	}
	if book == nil {
		book = map[string]string{}
	}
	b.book, b.loaded = book, true
	return nil
}
