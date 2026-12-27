package syncstore

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
)

type (
	Account   = wire.SyncAccount
	BotID     = wire.BotID
	AccountID = wire.AccountID
	AppID     = wire.AppID
	Run       = wire.SyncRun
	Finished  = wire.Finished
)

// Accounts are the accounts the host set up, by key.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Account
	err := s.scan(ctx, accountsColl, "", "~", func(r record) (bool, error) {
		var a Account
		err := json.Unmarshal(r.data, &a)
		out = append(out, a)
		return true, err
	})
	return out, err
}

// Run is how binding's runs went; the zero Run before the first.
func (s *Store) Run(ctx context.Context, binding string) (Run, error) {
	var out Run
	err := s.load(ctx, runsColl, binding, &out)
	return out, err
}

// SaveRun replaces it.
func (s *Store) SaveRun(ctx context.Context, binding string, r Run) error {
	return s.save(ctx, runsColl, binding, r)
}

// Pushed is the sequence of the last document row the knowledge base has taken.
func (s *Store) Pushed(ctx context.Context) (int64, error) {
	var out int64
	err := s.load(ctx, stateColl, pushedKey, &out)
	return out, err
}

func (s *Store) SavePushed(ctx context.Context, seq int64) error {
	return s.save(ctx, stateColl, pushedKey, seq)
}

// Last is the last sequence handed out.
func (s *Store) Last(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return 0, err
	}
	st, _, err := s.state(ctx)
	return st.Seq, err
}

func (s *Store) load(ctx context.Context, coll, key string, out any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.get(ctx, coll, []string{key})
	if err != nil || len(got) == 0 {
		return err
	}
	return json.Unmarshal(got[key].data, out)
}

func (s *Store) save(ctx context.Context, coll, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.get(ctx, coll, []string{key})
	if err != nil {
		return err
	}
	raw, err := encodeClean(v)
	if err != nil {
		return err
	}
	return s.commit(ctx, []change{{coll: coll, key: key, data: raw, rev: got[key].rev}})
}
