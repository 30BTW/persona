package larksync

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	extauth "github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A binding's runs. Each binding has a runtime of its own: its refresh lock (the platform rotates the refresh token,
// so two refreshes of one token would leave the second with an invalid grant), its running flag and its reader (whose
// rate limits are its own). Nothing a binding does touches another's: its failures, its backoff and its health are
// its own.

// bindingRuntime is one binding's in-memory state.
type bindingRuntime struct {
	refreshMu sync.Mutex
	// unsaved is a rotated token pair the settings could not take yet: the old refresh token no longer works, so it
	// is kept here and saved before anything else is asked of the binding.
	unsaved *larksyncwire.Token
	// refreshActive counts callers holding or waiting on refreshMu (protected by s.rtMu), so tryDropRuntime never
	// detaches a runtime while an accessToken refresh or adopt shares its refreshMu.
	refreshActive int
	running       atomic.Bool

	// runMu protects gen, revoked, cursorsPendingDelete and runCancel (innermost leaf lock; never held across I/O).
	runMu                sync.Mutex
	gen                  uint64
	revoked              bool
	cursorsPendingDelete bool
	runCancel            context.CancelFunc

	// commitMu serializes CommitLarkSyncRun against DeleteLarkSyncCursors for this key so a revoked run never
	// writes stale cursors after deletion and a delayed forget never wipes a re-authorized binding's cursors.
	commitMu sync.Mutex

	syncerMu sync.Mutex
	syncer   reader
}

func (rt *bindingRuntime) beginRun(cancel context.CancelFunc) uint64 {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	rt.runCancel = cancel
	return rt.gen
}

func (rt *bindingRuntime) endRun(gen uint64) {
	rt.runMu.Lock()
	if rt.gen == gen {
		rt.runCancel = nil
	}
	rt.runMu.Unlock()
}

func (rt *bindingRuntime) isRevoked(gen uint64) bool {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	return rt.gen != gen
}

func (rt *bindingRuntime) markRevoked() context.CancelFunc {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	rt.gen++
	rt.revoked = true
	rt.cursorsPendingDelete = true
	cancel := rt.runCancel
	rt.runCancel = nil
	return cancel
}

func (rt *bindingRuntime) clearRevoked() {
	rt.runMu.Lock()
	rt.revoked = false
	rt.runMu.Unlock()
}

func (rt *bindingRuntime) hasPendingCursorDelete() bool {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	return rt.cursorsPendingDelete
}

func (rt *bindingRuntime) clearPendingCursorDelete() {
	rt.runMu.Lock()
	rt.cursorsPendingDelete = false
	rt.runMu.Unlock()
}

// runtime is key's runtime, made on first use.
func (s *Service) runtime(key string) *bindingRuntime {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	return s.runtimeLocked(key)
}

func (s *Service) runtimeLocked(key string) *bindingRuntime {
	if s.runtimes == nil {
		s.runtimes = map[string]*bindingRuntime{}
	}
	rt := s.runtimes[key]
	if rt == nil {
		rt = &bindingRuntime{}
		s.runtimes[key] = rt
	}
	return rt
}

// acquireRefreshRuntime pins key's runtime while a caller uses rt.refreshMu so deleting the binding cannot detach
// the runtime and split refreshMu across a concurrent re-authorization.
func (s *Service) acquireRefreshRuntime(key string) (*bindingRuntime, func()) {
	s.rtMu.Lock()
	rt := s.runtimeLocked(key)
	rt.refreshActive++
	s.rtMu.Unlock()
	return rt, func() {
		s.rtMu.Lock()
		rt.refreshActive--
		s.tryDropRuntimeLocked(key, rt)
		s.rtMu.Unlock()
	}
}

// claimRun acquires key's runtime and marks it running under s.rtMu so deletion cannot detach it before running is
// observed. Returns nil when a run is already under way on key, or the sync is
// changing hands.
func (s *Service) claimRun(key string) *bindingRuntime {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	rt := s.runtimeLocked(key)
	if s.held || !rt.running.CompareAndSwap(false, true) {
		return nil
	}
	return rt
}

func (s *Service) releaseRun(key string, rt *bindingRuntime) {
	s.rtMu.Lock()
	rt.running.Store(false)
	s.tryDropRuntimeLocked(key, rt)
	s.rtMu.Unlock()
}

// tryDropRuntime removes rt from s.runtimes once it is revoked, has flushed its pending cursor deletion, and has no
// active run or token refresh referencing it.
func (s *Service) tryDropRuntime(key string, rt *bindingRuntime) {
	s.rtMu.Lock()
	s.tryDropRuntimeLocked(key, rt)
	s.rtMu.Unlock()
}

func (s *Service) tryDropRuntimeLocked(key string, rt *bindingRuntime) {
	if s.runtimes[key] != rt || rt.running.Load() || rt.refreshActive != 0 {
		return
	}
	rt.runMu.Lock()
	drop := rt.revoked && !rt.cursorsPendingDelete
	rt.runMu.Unlock()
	if drop {
		delete(s.runtimes, key)
	}
}

// markRevokedLocked marks each deleted binding's runtime revoked and returns any active run cancel functions for the
// caller to invoke after releasing s.mu.
func (s *Service) markRevokedLocked(keys ...string) []context.CancelFunc {
	var cancels []context.CancelFunc
	s.rtMu.Lock()
	for _, k := range keys {
		if cancel := s.runtimeLocked(k).markRevoked(); cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	s.rtMu.Unlock()
	return cancels
}

// flushPendingCursorDelete removes deleted cursors once under rt.commitMu. cursorsPendingDelete stays true until
// DeleteLarkSyncCursors completes so tryDropRuntime cannot detach rt while cursor deletion is in flight.
func (s *Service) flushPendingCursorDelete(ctx context.Context, key string, rt *bindingRuntime) {
	if !rt.hasPendingCursorDelete() {
		return
	}
	if store := s.host.SyncStore(); store != nil {
		ctx := context.WithoutCancel(ctx)
		held, err := store.LarkSyncTenure(ctx)
		if err == nil {
			err = store.DeleteLarkSyncCursors(ctx, held, key)
		}
		if err != nil {
			s.host.Logf("lark sync: %s: drop cursors: %v", key, err)
		}
	}
	rt.clearPendingCursorDelete()
}

// readerOf is the runtime's reader, made on first use.
func (s *Service) readerOf(rt *bindingRuntime) reader {
	rt.syncerMu.Lock()
	defer rt.syncerMu.Unlock()
	if rt.syncer == nil {
		rt.syncer = s.makeSyncer()
	}
	return rt.syncer
}

// errorKindOf is the error kind of err (ErrKindOther when it is not the module's).
func errorKindOf(err error) string {
	var e *larksyncwire.Error
	if errors.As(err, &e) && e != nil {
		return e.Kind
	}
	return larksyncwire.ErrKindOther
}

// accessToken is key's access token, refreshed when it ends soon or is refused (the token a reader saw
// refused). Refreshing is single-flight per binding: a caller that waited for another's refresh reads the token it
// saved and does not refresh again. The rotated pair is saved, sealed, before it is handed out; an invalid grant marks
// the binding needs_reauth, and nothing tries again until the owner authorizes again.
func (s *Service) accessToken(ctx context.Context, key, refused string) (string, error) {
	rt, release := s.acquireRefreshRuntime(key)
	defer release()
	rt.refreshMu.Lock()
	defer rt.refreshMu.Unlock()
	if rt.unsaved != nil {
		if err := s.saveToken(ctx, key, *rt.unsaved); err != nil {
			if errors.Is(err, errNoBinding) {
				rt.unsaved = nil
			}
			return "", err
		}
		rt.unsaved = nil
	}
	st, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	b := st.binding(key)
	if b == nil || !b.authorized() {
		return "", &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "token", Msg: "not authorized"}
	}
	if b.Health == larksyncwire.HealthNeedsReauth {
		return "", &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "token", Msg: "authorize again"}
	}
	access, err := s.open(b.AccessTokenEnc)
	if err != nil {
		return "", err
	}
	now := s.clock()
	// An end the platform never gave (zero) is not "ending soon": the token is refreshed only once it is refused.
	fresh := b.TokenExpiresAt.IsZero() || b.TokenExpiresAt.After(now.Add(refreshAt))
	if access != "" && access != refused && fresh {
		return access, nil
	}
	refresh, err := s.open(b.RefreshTokenEnc)
	if err != nil {
		return "", err
	}
	ua := s.getUserAuth()
	if ua == nil {
		return "", errUnavailable
	}
	app, err := s.app(ctx, &st, b.BotID)
	if err != nil {
		return "", err
	}
	tok, err := extauth.RefreshToken(ctx, func(rctx context.Context) (larksyncwire.Token, error) { return ua.Refresh(rctx, app, refresh) })
	if err != nil {
		if errorKindOf(err) == larksyncwire.ErrKindInvalidGrant {
			detail := errorDetail(err)
			s.host.Logf("lark sync: %s: the refresh token was refused (%s): authorize again", key, detail)
			_, _ = s.change(context.WithoutCancel(ctx), func(st *syncState) error {
				if b := st.binding(key); b != nil {
					b.Health, b.LastError, b.AuthFailedAt = larksyncwire.HealthNeedsReauth, syncrun.NewFailure(detail), now
				}
				return nil
			})
		}
		return "", err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refresh // a platform that did not rotate it
	}
	if err := s.saveToken(ctx, key, tok); err != nil {
		if !errors.Is(err, errNoBinding) {
			rt.unsaved = &tok
			s.host.Logf("lark sync: %s: persist rotated token failed after retries (kept in memory): %v", key, err)
		}
		return "", err
	}
	return tok.AccessToken, nil
}

// saveToken keeps a refreshed pair on key's binding, sealed (rt.refreshMu held).
func (s *Service) saveToken(ctx context.Context, key string, tok larksyncwire.Token) error {
	access, refresh, err := extauth.SealTokenPair(tok.AccessToken, tok.RefreshToken, s.seal)
	if err != nil {
		return err
	}
	return extauth.PersistToken(ctx, func(attemptCtx context.Context) (syncState, error) {
		return s.change(attemptCtx, func(st *syncState) error {
			b := st.binding(key)
			if b == nil {
				return errNoBinding
			}
			b.AccessTokenEnc, b.RefreshTokenEnc, b.TokenExpiresAt = access, refresh, tok.ExpiresAt
			if !tok.RefreshExpiresAt.IsZero() {
				b.RefreshExpiresAt = tok.RefreshExpiresAt
			}
			if len(tok.Scopes) > 0 {
				b.GrantedScopes = slices.Clone(tok.Scopes)
				st.clearDegradedIfVerified(b.BotID)
			}
			return nil
		})
	}, errNoBinding)
}

// errorDetail is err as a binding's last error: the platform's words, never a token.
func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	var e *larksyncwire.Error
	if errors.As(err, &e) && e != nil {
		return extauth.FormatErrorDetail(e.Kind, e.Code, e.Msg)
	}
	return cutUTF8(err.Error(), 300)
}

// startRun starts a full run of key unless one is running; false when one is.
func (s *Service) startRun(ctx context.Context, key string) bool {
	rt := s.claimRun(key)
	if rt == nil {
		return false
	}
	go func() {
		defer s.releaseRun(key, rt)
		if err := s.runHeld(ctx, key, larksyncwire.ModeFull, rt); err != nil {
			s.host.Logf("lark sync: %s: %v", key, err)
		}
	}()
	return true
}

// runSync runs a full sync of key now and waits for it; errRunning when a run is already under way.
func (s *Service) runSync(ctx context.Context, key string) error {
	return s.runMode(ctx, key, larksyncwire.ModeFull)
}

// runMode runs key in mode (ModeFull or ModeIM) and waits for it; errRunning when a run of either mode
// is already under way on this binding (full and IM incremental runs share rt.running and never overlap).
func (s *Service) runMode(ctx context.Context, key, mode string) error {
	rt := s.claimRun(key)
	if rt == nil {
		return errRunning
	}
	defer s.releaseRun(key, rt)
	return s.runHeld(ctx, key, mode, rt)
}

// runHeld is one run of key in mode (rt.running held): read with the binding's reader (sharing its per-binding
// rate limiter across full and IM incremental runs), then commit the cursors, the staged index records and the outbox
// rows in one transaction, so a run that fails before or during the hand-over moves nothing; then the binding's health
// and schedule, and the knowledge base is told.
func (s *Service) runHeld(ctx context.Context, key, mode string, rt *bindingRuntime) error {
	store := s.host.SyncStore()
	if store == nil {
		return errUnavailable
	}
	// Read before the cursors: whatever this run commits is refused once the sync has changed hands since.
	held, err := store.LarkSyncTenure(ctx)
	if err != nil {
		return err
	}
	if held.Owner != capabilitywire.OwnerBuiltin {
		return capabilitywire.ErrNotOwner
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	runGen := rt.beginRun(cancelRun)
	defer func() {
		rt.endRun(runGen)
		cancelRun()
	}()
	st, err := s.load(runCtx)
	if err != nil {
		if rt.isRevoked(runGen) {
			return errNoBinding
		}
		return err
	}
	b := st.binding(key)
	if b == nil || b.pending() {
		return errNoBinding
	}
	app, err := s.app(runCtx, &st, b.BotID)
	if err != nil {
		if rt.isRevoked(runGen) {
			return errNoBinding
		}
		s.finishRun(ctx, key, mode, syncrun.Outcome{Err: readerError(err)}, b.AuthorizedAt)
		return err
	}
	reader := s.readerOf(rt)
	if reader == nil {
		return errUnavailable
	}
	tier := b.Tier
	if !larksyncwire.ValidTier(tier) {
		tier = st.tierOf(b.BotID)
	}
	label := b.Label
	if a := st.account(b.AccountID); a != nil && label == "" {
		label = a.Label
	}
	budget := syncrun.FullBudget
	if mode == larksyncwire.ModeIM {
		budget = syncrun.IMBudget
	}
	binding := syncread.Binding{Key: key, BotID: b.BotID, AccountID: b.AccountID, Label: label, Tier: tier, Mode: mode,
		App: readerApp(app), Backfill: syncrun.Backfill, Budget: budget, AuthorizedAt: b.AuthorizedAt, GrantedScopes: slices.Clone(b.GrantedScopes)}
	token := func(tctx context.Context) (string, error) {
		if rt.isRevoked(runGen) {
			return "", errNoBinding
		}
		return s.accessToken(tctx, key, "")
	}
	full := 0 // authorized accounts that read chats
	for _, other := range st.bindings {
		if other.authorized() && st.effectiveTier(other) == larksyncwire.TierFull {
			full++
		}
	}
	out, err := syncrun.Do(runCtx, syncrun.Env{
		Reader: reader,
		Store: runStore{store: store, key: key, commit: func(cctx context.Context, cursors map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) error {
			rt.commitMu.Lock()
			defer rt.commitMu.Unlock()
			if rt.isRevoked(runGen) {
				return errNoBinding
			}
			return store.CommitLarkSyncRun(cctx, held, key, cursors, recs, rows)
		}},
		Token: readerToken(token),
		Refresh: func(rctx context.Context, refused string) error {
			_, err := s.accessToken(rctx, key, refused)
			return readerError(err)
		},
		Stubs: s.linkStubs,
		Committed: func(messages []syncread.Message) {
			if !rt.isRevoked(runGen) {
				s.host.EmitLarkMessages(key, each(messages, hubMessage))
			}
		},
		Now: s.clock,
		Logf: func(format string, args ...any) {
			s.host.Logf("lark sync: %s: "+format, append([]any{key}, args...)...)
		},
	}, syncrun.Job{Binding: binding, NamesDue: tier == larksyncwire.TierFull && b.BackfillVersion < syncrun.NamesVersion,
		LinksDue: tier == larksyncwire.TierFull && b.LinksBackfillVersion < syncrun.LinksVersion, OnlyChatReader: full <= 1})
	switch {
	case rt.isRevoked(runGen), errors.Is(err, errNoBinding):
		return errNoBinding
	case err != nil:
		return capabilitywire.ErrNotOwner // not a failure of the binding: its health and schedule are the new owner's to report
	}
	runErr, commitErr := hubError(out.Err), out.CommitErr
	if gone := s.finishRun(ctx, key, mode, out, b.AuthorizedAt); gone {
		// The binding was removed while it ran without going through the delete route: drop its cursors only if it is
		// still absent so a concurrent re-authorization's cursors are never wiped.
		rt.commitMu.Lock()
		if cur, err := s.load(context.WithoutCancel(ctx)); err == nil {
			if curBinding := cur.binding(key); curBinding == nil || curBinding.pending() {
				if derr := store.DeleteLarkSyncCursors(context.WithoutCancel(ctx), held, key); derr != nil {
					s.host.Logf("lark sync: %s: drop cursors: %v", key, derr)
				}
			}
		}
		rt.commitMu.Unlock()
		return errNoBinding
	}
	if runErr == nil && commitErr == nil {
		if out.Chats > 0 {
			s.host.KBKick(larksyncwire.ConnectorID, connectorwire.ScopeChats)
		}
		if out.Docs > 0 {
			s.host.KBKick(larksyncwire.ConnectorID, connectorwire.ScopeItems)
		}
	}
	return errors.Join(runErr, commitErr)
}

// linkStubs are the link-only document, wiki and minutes entries other connectors recorded in the knowledge base, for a
// run to fetch their bodies (when the Host has them).
func (s *Service) linkStubs(ctx context.Context, limit int) ([]syncrun.LinkStub, error) {
	host, ok := s.host.(interface {
		BodylessKBItems(ctx context.Context, excludeSource string, limit int) ([]kbwire.Item, error)
	})
	if !ok {
		return nil, nil
	}
	items, err := host.BodylessKBItems(ctx, larksyncwire.ConnectorID, limit)
	return each(items, func(it kbwire.Item) syncrun.LinkStub { return syncrun.LinkStub{URL: it.URL, At: it.At} }), err
}

// finishRun keeps how a run of key went and when it runs next (syncrun.Finish), and the health the notices follow. gone:
// the binding was removed meanwhile.
func (s *Service) finishRun(ctx context.Context, key, mode string, out syncrun.Outcome, authorizedAt time.Time) (gone bool) {
	now := s.clock()
	_, err := s.change(context.WithoutCancel(ctx), func(st *syncState) error {
		b := st.binding(key)
		if b == nil {
			return errNoBinding
		}
		if !b.AuthorizedAt.Equal(authorizedAt) {
			// A grant renewed during this run is already due now. Its health and schedule must not be
			// overwritten by the old grant's missing-scope result or daily backoff.
			return nil
		}
		slot, tier := b.NextRunAt, st.effectiveTier(*b)
		report := syncrun.Finish(&b.State, syncrun.Account{Key: key, Tier: tier, GrantedScopes: b.GrantedScopes, Hour: st.scheduleHour()}, mode, now, out)
		b.observe(mode == larksyncwire.ModeIM, tier == larksyncwire.TierFull, runOutcome{at: now, slot: slot, code: syncHealthCode(report.Health),
			partial: out.Result.Partial, failed: report.Failed, completed: report.Completed})
		return nil
	})
	if err != nil && !errors.Is(err, errNoBinding) {
		s.host.Logf("lark sync: %s: keep the run: %v", key, err)
	}
	return errors.Is(err, errNoBinding)
}

// Loop is the scheduler: every tickEvery it runs the due bindings, reminds of authorizations that end
// soon and prunes the outbox. A member hub and a hub without the database run none, and while an extension has the sync
// it reminds and keeps the grants fresh.
func (s *Service) Loop(ctx context.Context) {
	if !s.available() {
		return
	}
	tick := s.tick
	if tick == nil {
		t := time.NewTicker(tickEvery)
		defer t.Stop()
		tick = t.C
	}
	s.tickOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			s.tickOnce(ctx)
		}
	}
}

// tickOnce is one look of the scheduler; it returns once the runs it started are over.
func (s *Service) tickOnce(ctx context.Context) {
	if s.host.IsMember() || ctx.Err() != nil {
		return
	}
	now := s.clock()
	s.remind(ctx)
	store := s.host.SyncStore()
	if store == nil {
		return
	}
	held, err := store.LarkSyncTenure(ctx)
	if err != nil {
		s.host.Logf("lark sync: owner: %v", err)
		return
	}
	if held.Owner != capabilitywire.OwnerBuiltin {
		s.keepGrants(ctx)
		if err := s.attend(ctx); err != nil && !errors.Is(err, errNoSuccessor) {
			s.host.Logf("lark sync: beside the extension: %v", err)
		}
		return
	}
	if s.lastPrune.IsZero() || now.Sub(s.lastPrune) >= syncrun.PruneEvery {
		if n, err := store.PruneLarkSyncOutbox(ctx, held, now.Add(-syncrun.OutboxKeep)); err != nil {
			s.host.Logf("lark sync: prune: %v", err)
		} else {
			s.lastPrune = now
			if n > 0 {
				s.host.Logf("lark sync: pruned %d outbox rows", n)
			}
		}
	}
	st, err := s.load(ctx)
	if err != nil {
		return
	}
	type dueRun struct {
		key, mode string
	}
	var due []dueRun
	imPoll := st.imPollEnabled()
	for _, b := range st.bindings {
		if b.readable() && syncrun.Due(b.State, now) {
			due = append(due, dueRun{key: b.Key, mode: larksyncwire.ModeFull})
		} else if imPoll && b.readable() && st.effectiveTier(b) == larksyncwire.TierFull && syncrun.IMDue(b.State, now) {
			due = append(due, dueRun{key: b.Key, mode: larksyncwire.ModeIM})
		}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, syncrun.ParallelRuns)
	for _, item := range due {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if err := s.runMode(ctx, item.key, item.mode); err != nil && !errors.Is(err, errRunning) {
				s.host.Logf("lark sync: %s: %v", item.key, err)
			}
		}()
	}
	wg.Wait()
}

// keepGrants refreshes the grants an extension's sync reads with, as the built-in's runs do for their own. Only the host
// holds the refresh tokens, so without a run here nobody else would: the extension keeps the access token of each refresh
// it carried out, and never asks for one (docs/extensions/lark-token-providers.md).
func (s *Service) keepGrants(ctx context.Context) {
	st, err := s.load(ctx)
	if err != nil {
		return
	}
	now := s.clock()
	for _, b := range st.bindings {
		if !b.Enabled || !b.authorized() || b.Health == larksyncwire.HealthNeedsReauth || now.Before(s.grantRetry[b.Key]) {
			continue
		}
		if _, err := s.accessToken(ctx, b.Key, ""); err != nil { // refreshes only what ends soon
			s.host.Logf("lark sync: %s: refresh for the extension: %s", b.Key, errorDetail(err))
			s.grantRetry[b.Key] = now.Add(grantRetryEvery)
			continue
		}
		delete(s.grantRetry, b.Key)
	}
}

// daysLeft is how many days (rounded up) b's authorization has left at now.
func daysLeft(b syncBinding, now time.Time) int {
	return int(math.Ceil(b.authEnds().Sub(now).Hours() / 24))
}

// remind tells the owner, once each at 14, 7 and 1 days before, that a binding's authorization ends; an
// authorization that ended leaves the binding needs_reauth.
func (s *Service) remind(ctx context.Context) {
	now := s.clock()
	type item struct {
		key, label string
		days       int
	}
	var tell []item
	_, err := s.change(ctx, func(st *syncState) error {
		// Authorizations started on the page and never finished are dropped once they ran out (their sealed
		// verifier or device code with them).
		st.bindings = slices.DeleteFunc(st.bindings, func(b syncBinding) bool {
			if !b.pending() {
				return false
			}
			if !b.AuthExpiresAt.IsZero() {
				return now.After(b.AuthExpiresAt.Add(staleAuth - authFor))
			}
			return now.After(b.AuthStartedAt.Add(staleAuth))
		})
		for i := range st.bindings {
			b := &st.bindings[i]
			if !b.authorized() || b.Health == larksyncwire.HealthNeedsReauth {
				continue
			}
			if end := b.authEnds(); !b.RemindedFor.Equal(end) {
				b.RemindedDays, b.RemindedFor = nil, end
			}
			days := daysLeft(*b, now)
			if days <= 0 {
				b.Health, b.LastError = larksyncwire.HealthNeedsReauth, syncrun.NewFailure("authorization ended")
				b.FullSync = b.FullSync.Observe(now, 0, connectorwire.SyncReadLoginRefused)
				continue
			}
			fresh := false
			for _, th := range reauthReminders {
				if days <= th && !slices.Contains(b.RemindedDays, th) {
					b.RemindedDays = append(b.RemindedDays, th)
					fresh = true
				}
			}
			// A binding whose daily sync is off (one a meeting's authorization made, say) is not the sync's to remind of.
			if fresh && b.Enabled {
				label := b.Label
				if a := st.account(b.AccountID); label == "" && a != nil {
					label = textfmt.FirstNonEmpty(a.Label, a.Name)
				}
				tell = append(tell, item{b.Key, label, days})
			}
		}
		return nil
	})
	if err != nil {
		return
	}
	for _, r := range tell {
		args := i18n.Args{"label": r.label, "count": r.days}
		s.host.PushLocalized(func(l i18n.Lang) map[string]any {
			return map[string]any{
				"aps": map[string]any{"alert": map[string]any{
					"title": i18n.T(l, "hub-larksync.reauth_title", args),
					"body":  i18n.T(l, "hub-larksync.reauth_body", args),
				}, "thread-id": "lark_sync", "interruption-level": "passive"},
				"lark_sync": map[string]any{"binding": r.key, "reauth_due_days": r.days},
			}
		}, "lark_sync.reauth."+r.key)
	}
}
