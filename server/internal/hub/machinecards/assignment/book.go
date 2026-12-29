// Package assignment owns the hub.json machine -> carrying manager table stored
// under the "managers.machines" setting, together with the durable reservation a
// dedicated local machine is held under before its entry can reach any manager.
// Moves, manager removal, machine removal and the startup read all go through
// the Book's named operations; the book also keeps whether the table was read and
// whether the read failed, so a failed read withholds dedicated machines instead
// of falling back to the carrier. It depends only on the narrow store and roster
// ports, never on the hub root package.
//
//persona:layer application
package assignment

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Unavailable is not a manager id: a dedicated machine whose owner cannot be
// read must never be sent to the carrier or another manager.
const Unavailable = "!ownership-unavailable"

// machineOwnersKey is the settings key of the machine -> manager table.
const machineOwnersKey = "managers.machines"

// Store persists the ownership table. The hub's manager settings store satisfies it.
type Store interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

// Roster gives the configuration entry and the live manager roster. A failed
// roster lookup is unsure, so the record is kept for the next read.
type Roster interface {
	Configured(mid string) bool
	Has(ctx context.Context, id string) (has, sure bool)
}

// Book is the one owner of the ownership table and its read state. The map is
// replaced wholesale and never handed out: every read returns an independent
// snapshot or id slice.
type Book struct {
	mu     sync.Mutex
	owners map[string]string
	read   bool
	failed bool
}

// Restore reads the table once (a nil store is an empty table read successfully)
// and drops records that no longer apply: missing hub.json entries, empty owners,
// the assistant carrier when no custom carrier is configured, and managers the
// roster is sure no longer exists. Roster-unsure records are kept. A cleanup write
// error is returned as cleanupErr while the filtered table is still published; a
// read error leaves the previous table untouched and marks it failed.
func (b *Book) Restore(ctx context.Context, s Store, customCarrier bool, roster Roster) (cleanupErr, readErr error) {
	var stored map[string]string
	if s != nil {
		if _, err := s.Setting(ctx, machineOwnersKey, &stored); err != nil {
			b.mu.Lock()
			b.read = false
			b.failed = true
			b.mu.Unlock()
			return nil, err
		}
	}
	kept := make(map[string]string)
	for mid, owner := range stored {
		if !roster.Configured(mid) || owner == "" || (!customCarrier && owner == assistantwire.AssistantID) {
			continue
		}
		if has, sure := roster.Has(ctx, owner); sure && !has {
			continue
		}
		kept[mid] = owner
	}
	if s != nil && len(kept) != len(stored) {
		if err := s.PutSetting(ctx, machineOwnersKey, kept); err != nil {
			cleanupErr = err
		}
	}
	b.mu.Lock()
	b.owners = kept
	b.read = true
	b.failed = false
	b.mu.Unlock()
	return cleanupErr, nil
}

// Ready reports whether the table was read (or successfully restored). It is
// false after a failed read until a later restore succeeds.
func (b *Book) Ready() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

// ForEntry resolves an entry that exists in hub.json. required is OwnerRequired.
// A failed read withholds a required machine (Unavailable, not known) even when
// an old table value exists; without a stored owner a required machine is
// unavailable and an ordinary machine falls back to the carrier. A not-yet-read
// book with failed == false is not a read failure.
func (b *Book) ForEntry(mid, carrier string, required bool) (owner string, known bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if required && b.failed {
		return Unavailable, false
	}
	if owner := b.owners[mid]; owner != "" {
		return owner, true
	}
	if required {
		return Unavailable, false
	}
	return carrier, true
}

// Reservation returns the stored owner for mid, or "" when absent. It does not
// consult the read state or machine online state.
func (b *Book) Reservation(mid string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.owners[mid]
}

// MachinesOf returns every machine whose explicit owner is owner.
func (b *Book) MachinesOf(owner string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for mid, o := range b.owners {
		if o == owner {
			out = append(out, mid)
		}
	}
	return out
}

// MachineIDs returns an independent slice of every machine with an explicit owner.
func (b *Book) MachineIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.owners))
	for mid := range b.owners {
		out = append(out, mid)
	}
	return out
}

// Transfer records mid under to (carrier deletes the record), copying the whole
// table first and persisting before the in-memory replacement. Even an unchanged
// value is written, as the previous save did. A persistence error leaves the
// table and read state untouched.
func (b *Book) Transfer(ctx context.Context, s Store, mid, to, carrier string) error {
	// The table is only replaced wholesale and never mutated in place, so the
	// reference is immutable once published; copy it outside the lock.
	b.mu.Lock()
	previous := b.owners
	b.mu.Unlock()
	next := cloneOwners(previous)
	if to == carrier {
		delete(next, mid)
	} else {
		next[mid] = to
	}
	return b.commit(ctx, s, next)
}

// ReserveAndPublish durably reserves mid for owner, then publishes the entry via
// publish once the reservation is in memory. A failed publish rolls the table
// back with a non-cancelled context; if the rollback write also fails the
// reservation is kept in memory and in storage and both errors are joined.
func (b *Book) ReserveAndPublish(ctx context.Context, s Store, mid, owner string, publish func() error) error {
	b.mu.Lock()
	previous := b.owners
	b.mu.Unlock()
	next := cloneOwners(previous)
	next[mid] = owner
	if err := b.commit(ctx, s, next); err != nil {
		return err
	}
	if err := publish(); err != nil {
		if rollbackErr := b.commit(context.WithoutCancel(ctx), s, previous); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("restore machine ownership: %w", rollbackErr))
		}
		return err
	}
	return nil
}

// ReleaseDedicated removes mid even when it is absent, persisting the whole
// table. The caller hands the machine over to Unavailable only after success.
func (b *Book) ReleaseDedicated(ctx context.Context, s Store, mid string) error {
	b.mu.Lock()
	previous := b.owners
	b.mu.Unlock()
	next := cloneOwners(previous)
	delete(next, mid)
	return b.commit(ctx, s, next)
}

// ForgetRemoved drops mid after a hub.json entry removal. An unread book or an
// absent key writes nothing; otherwise mid is excluded from the copied table
// before the whole table is saved.
func (b *Book) ForgetRemoved(ctx context.Context, s Store, mid string) error {
	b.mu.Lock()
	if !b.read {
		b.mu.Unlock()
		return nil
	}
	_, known := b.owners[mid]
	previous := b.owners
	b.mu.Unlock()
	if !known {
		return nil
	}
	next := cloneOwners(previous)
	delete(next, mid)
	return b.commit(ctx, s, next)
}

// HandToKeeper removes exactly the machine ids that moved out of hub.json into
// a keeper's list. A length-unchanged table (none of the ids was recorded) is
// not saved.
func (b *Book) HandToKeeper(ctx context.Context, s Store, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	b.mu.Lock()
	previous := b.owners
	b.mu.Unlock()
	next := cloneOwners(previous)
	for _, mid := range removed {
		delete(next, mid)
	}
	if len(next) == len(previous) {
		return nil
	}
	return b.commit(ctx, s, next)
}

// commit persists next outside the book lock (a nil store only swaps memory),
// then replaces the table wholesale. A failed write leaves the current table.
func (b *Book) commit(ctx context.Context, s Store, next map[string]string) error {
	if s != nil {
		if err := s.PutSetting(ctx, machineOwnersKey, next); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.owners = next
	b.mu.Unlock()
	return nil
}

func cloneOwners(src map[string]string) map[string]string {
	next := make(map[string]string, len(src))
	for k, v := range src {
		next[k] = v
	}
	return next
}
