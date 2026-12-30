package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The sync changes hands (docs/extensions/lark-migration.md "Switching writers"). HandOver gives it to the extension and
// TakeBack brings it back. Neither happens by itself, and nothing calls them yet: the extension is not registered. An
// error before the new owner is saved leaves the old one at work. After that the sync rests until somebody asks for either
// again, and both can be asked again at any time.

// Successor is the host's verified implementation of the extension side of the handover; its records use the pure
// wire contract, which newSyncStore adapts to the extension's ext.RecordBatch surface.
type Successor = larksyncwire.SyncSuccessor

// syncRecords adapts the host's wire records to syncstore.Records (the SDK ext batch shape).
type syncRecords struct {
	capabilitywire.Records
}

func (r syncRecords) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	return r.Records.RecordsCommit(ctx, wire.RecordsCommitParams{
		RequestID: batch.RequestID, Guards: batch.Guards, Ops: batch.Ops,
	})
}

func newSyncStore(records capabilitywire.Records, clock func() time.Time) *syncstore.Store {
	return syncstore.New(syncRecords{records}, clock)
}

// successorHost is a Host that has a verified successor. Any other keeps the sync here.
type successorHost interface {
	SyncSuccessor(ctx context.Context) (Successor, error)
}

// switchLocker is the manager's shared handover lock: it serializes the whole switch with package
// replacement, upgrade and uninstall for every capability, not just sync.
type switchLocker interface {
	SwitchLock() func()
}

var (
	errNoSuccessor = larksyncwire.ErrNoSuccessor
	errOtherApp    = errors.New("lark sync: an account reads through a sync app of its own, whose secret the extension does not have")
	errChanged     = errors.New("lark sync: the copy differs from its source")
)

func (s *Service) successor(ctx context.Context) (Successor, larksyncwire.SwitchStore, capabilitywire.Tenure, error) {
	host, ok := s.host.(successorHost)
	store, can := s.host.SyncStore().(larksyncwire.SwitchStore)
	if !ok || !can || s.host.IsMember() {
		return nil, nil, capabilitywire.Tenure{}, errNoSuccessor
	}
	next, err := host.SyncSuccessor(ctx)
	if err != nil {
		return nil, nil, capabilitywire.Tenure{}, err
	}
	held, err := store.LarkSyncTenure(ctx)
	return next, store, held, err
}

// holdRuns keeps new runs from starting until release. It fails while one is under way.
func (s *Service) holdRuns() (release func(), err error) {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	if s.held {
		return nil, errRunning
	}
	for _, rt := range s.runtimes {
		if rt.running.Load() {
			return nil, errRunning
		}
	}
	s.held = true
	return func() {
		s.rtMu.Lock()
		s.held = false
		s.rtMu.Unlock()
	}, nil
}

// holdSwitch serializes the whole handover with package replacement when the manager supplies its
// lock. The default no-op keeps module tests with a fake host working.
func (s *Service) holdSwitch() func() {
	if locker, ok := s.host.(switchLocker); ok {
		return locker.SwitchLock()
	}
	return func() {}
}

// HandOver gives the sync to the extension. With the extension the owner already, it goes on with what an interruption
// left: starting it.
func (s *Service) HandOver(ctx context.Context) error {
	releaseSwitch := s.holdSwitch()
	defer releaseSwitch()
	next, store, held, err := s.successor(ctx)
	if err != nil {
		return err
	}
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(st.bindings, func(b syncBinding) bool { return b.readable() && b.BotID != larksyncwire.PrimaryBot }) {
		return errOtherApp
	}
	if app, err := s.app(ctx, &st, larksyncwire.PrimaryBot); err != nil {
		return err
	} else if app.Tokens == nil {
		return fmt.Errorf("%w: the app's secret is still here", errNoSuccessor)
	}
	var verified capabilitywire.SuccessorID
	if held.Owner == capabilitywire.OwnerBuiltin {
		// The token source can stop working after it was chosen (network or grants changed). Try a real exchange once
		// more before moving anything; on failure nothing below runs and the built-in sync goes on.
		if verified, err = next.VerifyToken(ctx); err != nil {
			return err
		}
	}
	release, err := s.holdRuns()
	if err != nil {
		return err
	}
	defer release()
	if held.Owner == capabilitywire.OwnerBuiltin {
		var size syncstore.Size
		if err := store.ReadLarkSync(ctx, fromHub{&size}); err != nil {
			return err
		}
		if err := size.Fits(); err != nil {
			return err
		}
		if held, err = s.copyOver(ctx, next, verified, store, held); err != nil {
			// The sync is still here. The extension goes on doing what it did, which is trading tokens.
			_, startErr := next.Start(context.WithoutCancel(ctx))
			return errors.Join(err, startErr)
		}
		s.host.Logf("lark sync: the extension has it")
	}
	records, err := next.Start(ctx)
	if err != nil {
		return err
	}
	theirs := newSyncStore(records, s.clock)
	if err := s.tellMessages(ctx, theirs, held); err != nil {
		return err
	}
	return s.admit(ctx, theirs)
}

func (s *Service) copyOver(ctx context.Context, next Successor, to capabilitywire.SuccessorID, store larksyncwire.SwitchStore, held capabilitywire.Tenure) (now capabilitywire.Tenure, err error) {
	records, err := next.Stop(ctx)
	if err != nil {
		return now, err
	}
	theirs := newSyncStore(records, s.clock)
	if err := theirs.Fill(ctx, func(to syncstore.Saved) error { return store.ReadLarkSync(ctx, fromHub{to}) }); err != nil {
		return now, err
	}
	var copied syncstore.Digest
	if err := theirs.Read(ctx, &copied); err != nil {
		return now, err
	}
	return store.HandOverLarkSync(ctx, held, to, fromHub{&sameAs{want: &copied}})
}

// admit gives the extension the accounts to read, which is what starts its runs.
func (s *Service) admit(ctx context.Context, theirs *syncstore.Store) error {
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	runs := map[string]syncstore.Run{}
	for _, b := range st.bindings {
		runs[b.Key] = syncstore.Run{AuthorizedAt: b.AuthorizedAt, State: b.State}
	}
	return theirs.SetAccounts(ctx, s.accountsFor(ctx, &st, nil), runs)
}

// accountsFor are the accounts as the owner set them up here. One of theirs that is not here any more was removed.
func (s *Service) accountsFor(ctx context.Context, st *syncState, theirs []syncstore.Account) []syncstore.Account {
	appID, _, domain := s.host.PrimaryApp(ctx)
	var out []syncstore.Account
	for _, b := range st.bindings {
		if b.pending() || b.BotID != larksyncwire.PrimaryBot {
			continue
		}
		label := b.Label
		if a := st.account(b.AccountID); a != nil && label == "" {
			label = a.Label
		}
		out = append(out, syncstore.Account{Key: b.Key, BotID: syncstore.BotID(b.BotID), AccountID: syncstore.AccountID(b.AccountID), Label: label,
			Tier: st.effectiveTier(b), AppID: syncstore.AppID(appID), Domain: domain, Enabled: b.readable(), ChatRuns: st.imPollEnabled(),
			Hour: st.scheduleHour(), AuthorizedAt: b.AuthorizedAt, GrantedScopes: b.GrantedScopes})
	}
	for _, a := range theirs {
		if !slices.ContainsFunc(out, func(o syncstore.Account) bool { return o.Key == a.Key }) {
			a.Removed = true
			out = append(out, a)
		}
	}
	return out
}

// TakeBack brings the sync back from the extension, whose process and permission to write end first. Until the tables and
// the owner are saved together the sync stays with the extension.
func (s *Service) TakeBack(ctx context.Context) error {
	releaseSwitch := s.holdSwitch()
	defer releaseSwitch()
	next, store, held, err := s.successor(ctx)
	if err != nil || held.Owner != capabilitywire.OwnerExtension {
		return err
	}
	if err := s.copyBack(ctx, next, store, held); err != nil {
		// The extension still has the sync, and still trades the app's tokens.
		_, startErr := next.Start(context.WithoutCancel(ctx))
		return errors.Join(err, startErr)
	}
	s.host.Logf("lark sync: back from the extension")
	// It still trades the app's tokens, and without accounts it reads nothing.
	_, err = next.Start(ctx)
	return err
}

func (s *Service) copyBack(ctx context.Context, next Successor, store larksyncwire.SwitchStore, held capabilitywire.Tenure) error {
	records, err := next.Stop(ctx)
	if err != nil {
		return err
	}
	theirs := newSyncStore(records, s.clock)
	accounts, err := theirs.Accounts(ctx)
	if err != nil {
		return err
	}
	if err := errors.Join(s.follow(ctx, theirs, accounts), s.tellMessages(ctx, theirs, held)); err != nil {
		return err
	}
	if err := theirs.SetAccounts(ctx, nil, nil); err != nil {
		return err
	}
	var kept syncstore.Digest
	if err := theirs.Read(ctx, &kept); err != nil {
		return err
	}
	_, err = store.TakeBackLarkSync(ctx, held, func(to larksyncwire.Saved) error { return theirs.Read(ctx, toHub{to}) }, fromHub{&sameAs{want: &kept}})
	return err
}

// attend is the hub's part while the extension has the sync: it takes over how the runs went, passes on what the owner
// changed here, and tells of new messages. Without accounts the extension was not admitted, or was stopped for the way
// back: nothing here starts it again.
func (s *Service) attend(ctx context.Context) error {
	next, _, held, err := s.successor(ctx)
	if err != nil || held.Owner != capabilitywire.OwnerExtension {
		return err
	}
	records, err := next.Records(ctx)
	if err != nil {
		return err
	}
	theirs := newSyncStore(records, s.clock)
	accounts, err := theirs.Accounts(ctx)
	if err != nil || len(accounts) == 0 {
		return err
	}
	if err := s.follow(ctx, theirs, accounts); err != nil {
		return err
	}
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	return errors.Join(theirs.SetAccounts(ctx, s.accountsFor(ctx, &st, accounts), nil), s.tellMessages(ctx, theirs, held))
}

// told is how far the extension's messages were told of under one tenure.
type told struct {
	generation, seq int64
}

// tellMessages tells of the messages the extension stored since the last time, as a run here does for its own. It begins
// where the sync was handed over. After a restart of the hub it begins at the first look: what was told before is not
// known, and nothing is told twice.
func (s *Service) tellMessages(ctx context.Context, theirs *syncstore.Store, held capabilitywire.Tenure) error {
	s.toldMu.Lock()
	defer s.toldMu.Unlock()
	if s.told.generation != held.Generation {
		last, err := theirs.Last(ctx)
		if err == nil {
			s.told = told{held.Generation, last}
		}
		return err
	}
	for {
		rows, more, err := theirs.Page(ctx, syncrun.Chat, s.told.seq, 100, 16<<20)
		if err != nil {
			return err
		}
		for _, r := range rows {
			var batch syncrun.ChatBatch
			if err := json.Unmarshal(r.Payload, &batch); err != nil {
				return err
			}
			keys := make([]string, len(batch.Messages))
			for i, m := range batch.Messages {
				keys[i] = syncread.KeyMessage + m.ID
			}
			index, err := theirs.For("").Index(ctx, keys)
			if err != nil {
				return err
			}
			by := map[string][]larksyncwire.Message{}
			for i, m := range batch.Messages {
				if from := index[keys[i]].Sources; len(from) > 0 {
					by[from[0].Binding] = append(by[from[0].Binding], larksyncwire.Message{ID: m.ID, ChatID: string(batch.Chat.ID), SenderID: m.SenderID, Type: m.Type, At: m.At})
				}
			}
			for binding, messages := range by {
				s.host.EmitLarkMessages(binding, messages)
			}
			s.told.seq = r.Seq
		}
		if !more {
			return nil
		}
	}
}

// follow takes over how the extension's runs went, for the view, the notices and the day the sync comes back.
func (s *Service) follow(ctx context.Context, theirs *syncstore.Store, accounts []syncstore.Account) error {
	runs := map[string]syncstore.Run{}
	for _, a := range accounts {
		run, err := theirs.Run(ctx, a.Key)
		if err != nil {
			return err
		}
		runs[a.Key] = run
	}
	_, err := s.change(ctx, func(st *syncState) error {
		for i := range st.bindings {
			b := &st.bindings[i]
			run, ok := runs[b.Key]
			if !ok || !run.AuthorizedAt.Equal(b.AuthorizedAt) {
				continue // it has not run under this authorization
			}
			// Only the host learns that a grant is gone: it is the one that refreshes.
			gone, why := b.Health == larksyncwire.HealthNeedsReauth, b.LastError
			b.State = run.State
			if gone {
				b.Health, b.LastError = larksyncwire.HealthNeedsReauth, why
			}
			observe := func(imOnly bool, f syncstore.Finished, seen connectorwire.SyncHealth) {
				if f.At.After(seen.LastAttemptAt) {
					b.observe(imOnly, st.effectiveTier(*b) == larksyncwire.TierFull, runOutcome{at: f.At, slot: f.Slot, partial: f.Partial,
						code: syncHealthCode(f.Report.Health), failed: f.Report.Failed, completed: f.Report.Completed})
				}
			}
			if run.Chat.At.Before(run.Full.At) { // in the order they happened: a full run without a failure speaks for the chats
				observe(true, run.Chat, b.IncrementalSync)
				observe(false, run.Full, b.FullSync)
			} else {
				observe(false, run.Full, b.FullSync)
				observe(true, run.Chat, b.IncrementalSync)
			}
		}
		return nil
	})
	return err
}

// sameAs is a Saved that ends in errChanged unless it was given what want was.
type sameAs struct {
	syncstore.Digest
	want *syncstore.Digest
}

func (c *sameAs) Seq(last int64) error {
	if err := c.Digest.Seq(last); err != nil {
		return err
	}
	if !c.Digest.Holds(c.want) {
		return fmt.Errorf("%w: %s, not %s", errChanged, &c.Digest, c.want)
	}
	return nil
}

// fromHub hands the hub's values to the extension's storage, toHub the other way round.
type fromHub struct{ to syncstore.Saved }

func (f fromHub) Cursor(binding, resource, value string, at time.Time) error {
	return f.to.Cursor(binding, resource, value, at)
}
func (f fromHub) Index(r larksyncwire.IndexRecord) error { return f.to.Index(readerRecord(r)) }
func (f fromHub) Row(o larksyncwire.OutboxRow) error {
	return f.to.Row(syncrun.Row{Seq: o.Seq, Kind: syncrun.Kind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: syncrun.RowPayload(o.Payload), CreatedAt: o.CreatedAt})
}
func (f fromHub) Seq(last int64) error { return f.to.Seq(last) }

type toHub struct{ to larksyncwire.Saved }

func (t toHub) Cursor(binding, resource, value string, at time.Time) error {
	return t.to.Cursor(binding, resource, value, at)
}
func (t toHub) Index(r syncread.IndexRecord) error { return t.to.Index(hubRecord(r)) }
func (t toHub) Row(o syncrun.Row) error {
	return t.to.Row(larksyncwire.OutboxRow{Seq: o.Seq, Kind: larksyncwire.OutboxKind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: larksyncwire.OutboxPayload(o.Payload), CreatedAt: o.CreatedAt})
}
func (t toHub) Seq(last int64) error { return t.to.Seq(last) }
