package larkfamily

import (
	"context"
	"errors"
)

// SessionStore is the assistant_always subset the two-scope decision needs.
type SessionStore interface {
	AlwaysAllowed(ctx context.Context, session string, keys []string) (bool, error)
	AllowAlways(ctx context.Context, session, tool string, keys []string) error
}

// FamilyStore is the global assistant_command_families subset.
type FamilyStore interface {
	CommandFamiliesAllowed(ctx context.Context, families []string) (bool, error)
	AllowCommandFamilies(ctx context.Context, tool string, families []string) error
}

// ErrUnavailable reports that a store does not keep the family table (a partial test store or an older database).
var ErrUnavailable = errors.New("the store does not keep command families")

// guardedFamily wraps a FamilyStore whose methods may be promoted from a nil embedded interface on a partial test
// store; the call then panics and is reported as the store being unavailable, mirroring the root guardedStore.
type guardedFamily struct{ st FamilyStore }

func (g guardedFamily) AllowCommandFamilies(ctx context.Context, tool string, families []string) (err error) {
	defer guardPanic(&err)
	return g.st.AllowCommandFamilies(ctx, tool, families)
}

func (g guardedFamily) CommandFamiliesAllowed(ctx context.Context, families []string) (ok bool, err error) {
	defer guardPanic(&err)
	return g.st.CommandFamiliesAllowed(ctx, families)
}

func guardPanic(err *error) {
	if recover() != nil {
		*err = ErrUnavailable
	}
}

// FamilyStoreOf asserts store implements FamilyStore and wraps it guarded. A store without the table yields nil, which
// callers treat as "no family scope".
func FamilyStoreOf(store any) FamilyStore {
	if fs, ok := store.(FamilyStore); ok {
		return guardedFamily{st: fs}
	}
	return nil
}
