// DeltaOrder serializes session.delta delivery order.
//
//persona:layer library
package transcriptindex

import "sync"

// DeltaOrder is the node-local gate for live text delta sends. Its zero value is ready to use.
type DeltaOrder struct {
	mu sync.Mutex
}

// Lock acquires the delta-order gate.
func (d *DeltaOrder) Lock() { d.mu.Lock() }

// Unlock releases the delta-order gate.
func (d *DeltaOrder) Unlock() { d.mu.Unlock() }
