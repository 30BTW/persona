package lifecycle

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// importLinks are the links between imported items and their to-dos: in the store when there is one, otherwise in
// memory (tests, an assistant without a database). It has no lock of its own; the Importer serializes the batch.
type importLinks struct {
	store  db.PersonalTodoStore
	memory map[[2]string]db.TodoImport
}

// newImportLinks keeps the links in store, or in memory when store is nil.
func newImportLinks(store db.PersonalTodoStore, memory map[[2]string]db.TodoImport) importLinks {
	return importLinks{store: store, memory: memory}
}

// get returns the link of an item; false when it was never imported.
func (l importLinks) get(ctx context.Context, source, id string) (db.TodoImport, bool, error) {
	if l.store != nil {
		return l.store.GetTodoImport(ctx, source, id)
	}
	in, ok := l.memory[[2]string{source, id}]
	return in, ok, nil
}

// insert records a new link; false when the item already has one.
func (l importLinks) insert(ctx context.Context, in db.TodoImport, at time.Time) (bool, error) {
	if l.store != nil {
		return l.store.InsertTodoImport(ctx, in, at)
	}
	k := [2]string{in.Source, in.ExternalID}
	if _, ok := l.memory[k]; ok {
		return false, nil
	}
	l.memory[k] = in
	return true, nil
}

// setFingerprint records what was last taken from the item.
func (l importLinks) setFingerprint(ctx context.Context, source, id, fingerprint string, at time.Time) error {
	if l.store != nil {
		return l.store.SetTodoImportFingerprint(ctx, source, id, fingerprint, at)
	}
	k := [2]string{source, id}
	in := l.memory[k]
	in.Fingerprint = fingerprint
	l.memory[k] = in
	return nil
}
