// Package syncjob is the sync of documents, chats and minutes in the extension (docs/extensions/lark-migration.md "The sync
// in the extension"). The host says whose content to read (syncstore.Account) and refreshes the tokens. Without an account
// nothing here reads or writes. The knowledge base takes the chats by sequence through the connector, and is handed the
// documents in batches.
//
//persona:layer application
package syncjob

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
)

const (
	firstTick   = 30 * time.Second // a host that has just started has more pressing things to do
	tickEvery   = 5 * time.Minute
	changesMost = 100      // chat batches one answer has by default
	pushRows    = 100      // documents in one connector.items.put, which takes 200
	answerBytes = 16 << 20 // of rows in one message to the host, which takes 64 MiB
	mediaMost   = 20 << 20 // what the host takes of archive.media
)

// Host is what the sync asks of the host (*ext.Hub).
type Host interface {
	syncstore.Records
	KBList(ctx context.Context, p wire.KBListParams) (wire.KBListResult, error)
	PutItems(ctx context.Context, p wire.ConnectorItemsPutParams) (wire.ConnectorItemsPut, error)
	ConnectorChanged(contribution, scope string) error
}

// Tokens are the accounts' access tokens, by account ID. Only the host gets new ones.
type Tokens interface {
	UserToken(ctx context.Context, account string) (string, error)
	// Refused drops a token the platform took no more before its end. nil: the host has brought another since.
	Refused(account, token string) error
}

// Sync is the extension's one sync.
type Sync struct {
	siteConfig *syncread.SiteConfig // set once at initialization, before starting the scheduler
	tokens     Tokens
	now        func() time.Time
	host       Host
	store      *syncstore.Store

	mu        sync.Mutex
	readers   map[string]*syncread.Syncer // by account: its rate limits are its own
	lastPrune time.Time                   // the scheduler's own
}

func New(tokens Tokens, now func() time.Time) *Sync {
	return &Sync{tokens: tokens, now: now, readers: map[string]*syncread.Syncer{}}
}

// ConfigureSites copies the extension settings before the scheduler starts.
// An empty configuration disables document access even if the process inherits site variables.
func (s *Sync) ConfigureSites(cfg syncread.SiteConfig) { s.siteConfig = &cfg }

// Use is called once, before anything else.
func (s *Sync) Use(host Host) { s.host, s.store = host, syncstore.New(host, s.now) }

// Loop looks for due accounts until ctx ends.
func (s *Sync) Loop(ctx context.Context) {
	next := time.NewTimer(firstTick)
	defer next.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		}
		if ctx.Err() != nil {
			return // it ended during a look so long that the next one was due as well
		}
		next.Reset(tickEvery) // before the look, whose length is not part of the wait
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("lark sync: %v", err)
		}
	}
}

// Tick is one look of the scheduler. It returns once the runs it started are over.
func (s *Sync) Tick(ctx context.Context) error {
	accounts, err := s.store.Accounts(ctx)
	if err != nil || len(accounts) == 0 {
		return err
	}
	now := s.now()
	var failed error
	if s.lastPrune.IsZero() || now.Sub(s.lastPrune) >= syncrun.PruneEvery {
		if _, err := s.store.Prune(ctx, now.Add(-syncrun.OutboxKeep)); err != nil {
			failed = err
		} else {
			s.lastPrune = now
		}
	}
	chatReaders := 0
	for _, a := range accounts {
		if !a.Removed && a.Tier == syncread.TierFull {
			chatReaders++
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, syncrun.ParallelRuns)
	for _, a := range accounts {
		if a.Removed {
			failed = errors.Join(failed, s.store.Forget(ctx, a.Key))
			continue
		}
		run, err := s.runOf(ctx, a)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		mode := syncread.ModeFull
		switch {
		case !a.Enabled:
			continue
		case syncrun.Due(run.State, now):
		case a.ChatRuns && a.Tier == syncread.TierFull && syncrun.IMDue(run.State, now):
			mode = syncread.ModeIM
		default:
			continue
		}
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			if err := s.run(ctx, a, run, mode, chatReaders <= 1); err != nil && ctx.Err() == nil {
				log.Printf("lark sync: %s: %v", a.Key, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(failed, s.push(ctx))
}

// runOf is how a's runs went, or what a new authorization leaves of it: due now, with a clean record.
func (s *Sync) runOf(ctx context.Context, a syncstore.Account) (syncstore.Run, error) {
	run, err := s.store.Run(ctx, a.Key)
	if err == nil && !run.AuthorizedAt.Equal(a.AuthorizedAt) {
		run.AuthorizedAt = a.AuthorizedAt
		syncrun.Reauthorized(&run.State, s.now())
	}
	return run, err
}

// run reads a once and hands over what is new. Without an access token there is nothing to start: the host refreshes it
// within minutes, or has told the owner that the account needs a new authorization.
func (s *Sync) run(ctx context.Context, a syncstore.Account, run syncstore.Run, mode string, onlyChatReader bool) error {
	if _, err := s.tokens.UserToken(ctx, string(a.AccountID)); err != nil {
		return err
	}
	b := binding(a)
	b.SiteConfig = s.siteConfig
	b.Mode, b.Budget = mode, syncrun.FullBudget
	if mode == syncread.ModeIM {
		b.Budget = syncrun.IMBudget
	}
	out, err := syncrun.Do(ctx, syncrun.Env{
		Reader:  s.reader(a.Key),
		Store:   s.store.For(a.Key),
		Token:   s.tokenOf(a),
		Refresh: func(_ context.Context, refused string) error { return s.tokens.Refused(string(a.AccountID), refused) },
		Stubs:   s.linkStubs,
		// The host tells its own about new messages when it takes the batch.
		Committed: func([]syncread.Message) {},
		Now:       s.now,
		Logf: func(format string, args ...any) {
			log.Printf("lark sync: %s: "+format, append([]any{a.Key}, args...)...)
		},
	}, syncrun.Job{Binding: b, OnlyChatReader: onlyChatReader,
		NamesDue: a.Tier == syncread.TierFull && run.State.BackfillVersion < syncrun.NamesVersion,
		LinksDue: a.Tier == syncread.TierFull && run.State.LinksBackfillVersion < syncrun.LinksVersion})
	if err != nil || ctx.Err() != nil {
		return cmp.Or(err, ctx.Err()) // stopping says nothing about the account
	}
	done := syncstore.Finished{At: s.now(), Slot: run.State.NextRunAt, Partial: out.Result.Partial}
	done.Report = syncrun.Finish(&run.State, syncrun.Account{Key: a.Key, Tier: a.Tier, GrantedScopes: a.GrantedScopes, Hour: a.Hour}, mode, done.At, out)
	if mode == syncread.ModeIM {
		run.Chat = done
	} else {
		run.Full = done
	}
	err = errors.Join(out.Err, out.CommitErr, s.store.SaveRun(ctx, a.Key, run))
	if out.Chats > 0 {
		err = errors.Join(err, s.host.ConnectorChanged(syncread.ConnectorID, wire.ConnectorScopeChats))
	}
	return err
}

func binding(a syncstore.Account) syncread.Binding {
	return syncread.Binding{Key: a.Key, BotID: string(a.BotID), AccountID: string(a.AccountID), Label: a.Label, Tier: a.Tier,
		App: syncread.App{AppID: a.AppID, Domain: a.Domain}, Backfill: syncrun.Backfill, AuthorizedAt: a.AuthorizedAt, GrantedScopes: a.GrantedScopes}
}

func (s *Sync) reader(key string) *syncread.Syncer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readers[key] == nil {
		s.readers[key] = syncread.NewSyncer(nil, s.now)
	}
	return s.readers[key]
}

// tokenOf gives the reader a's access token. A missing one ends the run as something that passes, never as a refusal the
// owner has to fix: only the host can tell those apart.
func (s *Sync) tokenOf(a syncstore.Account) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		token, err := s.tokens.UserToken(ctx, string(a.AccountID))
		if err != nil {
			err = &syncread.Error{Kind: syncread.ErrKindTransient, Op: "token", Msg: err.Error()}
		}
		return token, err
	}
}

// linkStubs are the documents and minutes other sources left in the knowledge base with a link and no body.
func (s *Sync) linkStubs(ctx context.Context, limit int) ([]syncrun.LinkStub, error) {
	list, err := s.host.KBList(ctx, wire.KBListParams{BodylessOnly: true, ExcludeSource: syncread.ConnectorID, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]syncrun.LinkStub, len(list.Items))
	for i, e := range list.Items {
		at := e.Updated
		if at.IsZero() {
			at = e.Seen // as the hub does for its own sync
		}
		out[i] = syncrun.LinkStub{URL: e.Extra, At: at} // a document's link is its extra; url is an event's
	}
	return out, nil
}

// push hands the knowledge base the documents it has not taken yet, oldest first. The position moves once a batch is
// acknowledged, so a batch whose answer was lost goes again, which changes nothing there.
func (s *Sync) push(ctx context.Context) error {
	pushed, err := s.store.Pushed(ctx)
	for err == nil {
		var rows []syncrun.Row
		if rows, _, err = s.store.Page(ctx, syncrun.Doc, pushed, pushRows, answerBytes); err != nil || len(rows) == 0 {
			return err
		}
		var items []wire.ConnectorKBItem
		for _, r := range rows {
			var it wire.ConnectorKBItem
			if err := json.Unmarshal(r.Payload, &it); err != nil {
				return err
			}
			// Only the newest of an item in the batch counts.
			items = append(slices.DeleteFunc(items, func(o wire.ConnectorKBItem) bool { return o.Kind == it.Kind && o.ID == it.ID }), it)
		}
		if _, err = s.host.PutItems(ctx, wire.ConnectorItemsPutParams{Contribution: syncread.ConnectorID, Items: items}); err == nil {
			pushed = rows[len(rows)-1].Seq
			err = s.store.SavePushed(ctx, pushed)
		}
	}
	return err
}

// Handler answers the knowledge base for the connector.
func (s *Sync) Handler() ext.Handler {
	return ext.Methods{
		"status":          ext.Method(s.status),
		"archive.changes": ext.Method(s.changes),
		"archive.media":   ext.Method(s.media),
		// The documents are pushed (push), so there is never one to fetch.
		"items.list": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorItems, error) {
			return wire.ConnectorItems{Items: []wire.ConnectorKBItem{}}, nil
		}),
	}.For(syncread.ConnectorID)
}

func (s *Sync) status(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
	out := wire.ConnectorStatus{State: wire.ConnectorStateNotConfigured}
	accounts, err := s.store.Accounts(ctx)
	if err != nil {
		return out, err
	}
	reauth := true
	for _, a := range accounts {
		if a.Removed || !a.Enabled {
			continue
		}
		run, err := s.runOf(ctx, a)
		if err != nil {
			return out, err
		}
		reauth = reauth && run.State.Health == syncrun.HealthNeedsReauth
		out.State = wire.ConnectorStateOk
		for _, at := range []time.Time{run.State.LastRunAt, run.State.LastIMRunAt} {
			if at.After(out.LastSync) {
				out.LastSync = at
			}
		}
	}
	if out.State == wire.ConnectorStateOk && reauth {
		out.State = wire.ConnectorStateNotSignedIn
	}
	return out, nil
}

// changes are the chat batches after the cursor, which is the sequence of the last one taken.
func (s *Sync) changes(ctx context.Context, p wire.ConnectorChangesParams) (wire.ConnectorChangesResult, error) {
	after := int64(0)
	if p.Cursor != "" {
		var err error
		if after, err = strconv.ParseInt(p.Cursor, 10, 64); err != nil {
			return wire.ConnectorChangesResult{}, err
		}
	}
	rows, more, err := s.store.Page(ctx, syncrun.Chat, after, cmp.Or(max(p.Limit, 0), changesMost), answerBytes)
	if err != nil {
		return wire.ConnectorChangesResult{}, err
	}
	out := wire.ConnectorChangesResult{Next: p.Cursor, More: more}
	for _, r := range rows {
		var batch wire.ConnectorChatBatch
		if err := json.Unmarshal(r.Payload, &batch); err != nil {
			return wire.ConnectorChangesResult{}, err
		}
		out.Batches, out.Next = append(out.Batches, batch), strconv.FormatInt(r.Seq, 10)
	}
	return out, nil
}

// media fetches a message's attachment as the account that read it, whose key its ref begins with.
func (s *Sync) media(ctx context.Context, p wire.ConnectorMediaParams) (wire.ConnectorMedia, error) {
	key, _, _ := strings.Cut(p.Ref, "|")
	accounts, err := s.store.Accounts(ctx)
	if err != nil {
		return wire.ConnectorMedia{}, err
	}
	i := slices.IndexFunc(accounts, func(a syncstore.Account) bool { return a.Key == key && !a.Removed })
	if i < 0 {
		return wire.ConnectorMedia{}, errors.New("the account that read this attachment is gone")
	}
	data, mime, err := s.reader(key).Media(ctx, binding(accounts[i]), s.tokenOf(accounts[i]), p.Ref, mediaMost)
	return wire.ConnectorMedia{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}, err
}
