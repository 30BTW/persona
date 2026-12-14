package mail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	portable "github.com/nwverse/persona/server/extensions/mail"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// store keeps accounts in Records with their secrets encrypted: with the manager's secret.key, and while a rotation
// keeps them, its old keys for reading (secretkey.NewWithFallback).
type store struct {
	recs Records
	box  *secretkey.Box
	mu   sync.Mutex
}

// openStore loads (or creates) the key at keyPath and imports a legacy dataDir/mail_accounts.json into recs.
func openStore(dataDir, keyPath string, recs Records) (*store, error) {
	if dataDir == "" {
		return nil, errors.New("mail: data dir is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("mail: create data dir: %w", err)
	}
	box := secretkey.NewWithFallback(keyPath)
	if _, err := box.Key(); err != nil { // read or made now: a key that does not read stops the service at its start
		return nil, fmt.Errorf("mail: secret key: %w", err)
	}
	st := &store{recs: recs, box: box}
	if err := st.importLegacy(filepath.Join(dataDir, "mail_accounts.json")); err != nil {
		return nil, err
	}
	return st, nil
}

// importLegacy moves accounts from the old JSON file into Records (only when Records is still empty),
// then renames the file so it is not imported twice.
func (s *store) importLegacy(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mail: read legacy accounts: %w", err)
	}
	existing, err := s.recs.MailAccounts(context.Background())
	if err != nil {
		return err
	}
	if len(existing) == 0 {
		records, err := portable.LegacyRows(b)
		if err != nil {
			return err
		}
		rows := make([]AccountRow, len(records))
		for i, r := range records {
			rows[i] = hostRow(r)
		}
		if err := s.recs.ReplaceMailAccounts(context.Background(), rows); err != nil {
			return fmt.Errorf("mail: import legacy accounts: %w", err)
		}
	}
	return os.Rename(path, path+".migrated")
}

func hostRow(r portable.AccountRow) AccountRow {
	return AccountRow{ID: r.ID.String(), Email: r.Email, Data: r.Data, PasswordEnc: r.PasswordEnc, OAuthEnc: r.OAuthEnc}
}

func (s *store) load() ([]*MailAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.recs.MailAccounts(context.Background())
	if err != nil {
		return nil, fmt.Errorf("mail: load accounts: %w", err)
	}
	accounts := make([]*MailAccount, 0, len(rows))
	for _, r := range rows {
		a, err := portable.DecodeAccount(s.box, portable.AccountRow{ID: MailAccountID(r.ID), Email: r.Email, Data: r.Data, PasswordEnc: r.PasswordEnc, OAuthEnc: r.OAuthEnc})
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, a)
	}
	return accounts, nil
}

// save replaces every account atomically in Records, encrypting the stored
// secrets again with a fresh nonce. The caller owns the detached snapshot.
func (s *store) save(accounts []*MailAccount) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows := make([]AccountRow, len(accounts))
	for i, a := range accounts {
		r, err := portable.EncodeAccount(s.box, a)
		if err != nil {
			return err
		}
		rows[i] = hostRow(r)
	}
	if err := s.recs.ReplaceMailAccounts(context.Background(), rows); err != nil {
		return fmt.Errorf("mail: save accounts: %w", err)
	}
	return nil
}
