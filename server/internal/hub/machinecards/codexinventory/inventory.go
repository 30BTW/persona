// Package codexinventory owns the hub's kept Codex inventories while node reports are written to settings. Reports
// from a connection can arrive while a Web development snapshot pauses writes; the queue keeps the newest snapshot
// per machine and resumes only records from the same generation. The hub root supplies the settings store, the write
// gate, logging and the machine home fallback.
//
//persona:layer application
package codexinventory

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// InventoryKey is the settings row holding a machine's kept Codex inventory.
func InventoryKey(machine string) string { return "codex_inventory/" + machine }

// BlockedDirsKey is the manager-owned settings row with the machine's blocked Codex home patterns.
func BlockedDirsKey(machine string) string { return "codex_dirs_blocked/" + machine }

// Store is the hub settings rows this queue reads and writes.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// Gate is the hub's writer quiescence admission. BeginOrDefer invokes onPaused while holding the gate lock when writes
// are paused; returning false means the snapshot must stay pending for the resume pass.
type Gate interface {
	BeginOrDefer(onPaused func()) bool
	End()
}

// Save groups one flush's external effects. NewSave builds it; its fields stay unexported so the component adds no
// exported-field record.
type Save = save

type save struct {
	store  Store
	gate   Gate
	logf   func(format string, args ...any)
	homeOf func(machine string) string
}

// NewSave names the settings store and write gate used by a flush. homeOf may return "" when the report already carries
// a home. logf may be nil.
func NewSave(store Store, gate Gate, logf func(format string, args ...any), homeOf func(machine string) string) Save {
	return save{store: store, gate: gate, logf: logf, homeOf: homeOf}
}

// Queue holds the newest pending inventory per machine. Its mutex only exchanges snapshots; disk I/O happens under
// the entry's per-machine write lock, never under the queue mutex.
type Queue struct {
	mu      sync.Mutex
	pending map[string]*entry
}

// entry is one machine's queue and its serializing write lock.
type entry struct {
	writeMu sync.Mutex
	pending bool
	cfg     proto.CodexConfig
	home    string
	gen     uint64
}

func (q *Queue) entryOf(machine string) *entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = map[string]*entry{}
	}
	e := q.pending[machine]
	if e == nil {
		e = &entry{}
		q.pending[machine] = e
	}
	return e
}

// Remember replaces the pending snapshot: a later report always supersedes an earlier one.
func (q *Queue) Remember(machine string, cfg proto.CodexConfig, home string) {
	e := q.entryOf(machine)
	q.mu.Lock()
	e.cfg = cfg
	e.home = home
	e.pending = true
	e.gen++
	q.mu.Unlock()
}

func (q *Queue) take(e *entry) (cfg proto.CodexConfig, home string, gen uint64, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !e.pending {
		return cfg, "", 0, false
	}
	cfg, home, gen = e.cfg, e.home, e.gen
	e.pending = false
	return cfg, home, gen, true
}

func (q *Queue) deferSameGeneration(e *entry, gen uint64) {
	q.mu.Lock()
	if e.gen == gen {
		e.pending = true
	}
	q.mu.Unlock()
}

// Pending returns the machines that still have a snapshot to write. Resume iterates the result without holding the
// queue lock.
func (q *Queue) Pending() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var machines []string
	for machine, e := range q.pending {
		if e.pending {
			machines = append(machines, machine)
		}
	}
	return machines
}

// Flush writes pending snapshots for one machine serially. It returns when no pending report remains or when the
// queue is paused. A blocked-dirs read failure leaves that snapshot unwritten but does not block a newer report that
// arrived meanwhile.
func (q *Queue) Flush(machine string, save Save) {
	if save.store == nil {
		return
	}
	e := q.entryOf(machine)
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	for {
		cfg, home, gen, ok := q.take(e)
		if !ok {
			return
		}
		if !save.gate.BeginOrDefer(func() { q.deferSameGeneration(e, gen) }) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var blocked []string
		if _, err := save.store.Setting(ctx, BlockedDirsKey(machine), &blocked); err != nil {
			if save.logf != nil {
				save.logf("[%s] remember Codex inventory: read blocked dirs: %v", machine, err)
			}
			cancel()
			save.gate.End()
			continue
		}
		if home == "" && save.homeOf != nil {
			home = save.homeOf(machine)
		}
		cfg = proto.PruneCodexConfigForBlocked(cfg, home, proto.CleanCodexDirPatterns(blocked))
		// Updates come from this authenticated node, not public endpoint URLs. The node never reports credentials.
		if err := save.store.PutSetting(ctx, InventoryKey(machine), cfg); err != nil && save.logf != nil {
			save.logf("[%s] remember Codex inventory: %v", machine, err)
		}
		cancel()
		save.gate.End()
	}
}
