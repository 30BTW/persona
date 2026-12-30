//persona:layer library
package record

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// RemoteReconcileDeps supplies the store-side operations for one manager reconciliation. The rule owns ordering:
// seed unacknowledged writes, merge the manager copy, then resend only records still missing or divergent.
type remoteReconcileDeps[T any] struct {
	pending    []recordwire.PendingWrite
	epoch      uint64
	merge      func(map[string]T)
	inspect    func(id string) (T, bool, bool)
	isRevoked  func(T) bool
	matches    func(T, T) bool
	clearClean func(id string, version uint64)
	send       func(id string, value T, version, epoch uint64)
}

// NewRemoteReconcileDeps assembles the store operations for reconciliation.
func NewRemoteReconcileDeps[T any](pending []recordwire.PendingWrite, epoch uint64,
	merge func(map[string]T), inspect func(id string) (T, bool, bool), isRevoked func(T) bool,
	matches func(T, T) bool, clearClean func(id string, version uint64),
	send func(id string, value T, version uint64, epoch uint64)) remoteReconcileDeps[T] {
	return remoteReconcileDeps[T]{pending, epoch, merge, inspect, isRevoked, matches, clearClean, send}
}

// ReconcileRemote runs the unconfirmed-write merge and resend order.
func ReconcileRemote[T any](remote map[string]T, deps remoteReconcileDeps[T]) {
	type pendingItem struct {
		write recordwire.PendingWrite
		row   T
	}
	var items []pendingItem
	var seed map[string]T
	for _, write := range deps.pending {
		var row T
		if err := json.Unmarshal(write.Payload, &row); err != nil {
			continue
		}
		if rem, ok := remote[write.Session]; ok && deps.isRevoked(rem) {
			deps.clearClean(write.Session, write.Version)
			continue
		}
		_, exists, revoked := deps.inspect(write.Session)
		items = append(items, pendingItem{write: write, row: row})
		if !exists && !revoked {
			if seed == nil {
				seed = map[string]T{}
			}
			seed[write.Session] = row
		}
	}
	if len(seed) > 0 {
		deps.merge(seed)
	}
	deps.merge(remote)

	for _, item := range items {
		id := item.write.Session
		rem, hasRemote := remote[id]
		if hasRemote && deps.isRevoked(rem) {
			deps.clearClean(id, item.write.Version)
			continue
		}
		current, exists, revoked := deps.inspect(id)
		if revoked {
			if deps.isRevoked(item.row) {
				deps.send(id, item.row, item.write.Version, deps.epoch)
			} else {
				deps.clearClean(id, item.write.Version)
			}
			continue
		}
		if !exists || (hasRemote && deps.matches(current, rem)) {
			deps.clearClean(id, item.write.Version)
			continue
		}
		deps.send(id, current, item.write.Version, deps.epoch)
	}
}
