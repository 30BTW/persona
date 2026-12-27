// Package ledgertest opens a ledger to a test that sets it up or reads it with nothing else running.
//
//persona:layer testkit
package ledgertest

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/internal/door"
)

// Look is b without its lock.
func Look(b *ledger.Book) ledger.Look { return b.Look(door.Key{}) }
