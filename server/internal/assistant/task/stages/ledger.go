// Package stages owns how far each task's work went: its stage and kind, its PRs with their observed facts, its
// delivery, deployment watch and acceptance check, and the runtime its Agent reported. It holds the rules of those
// changes, their order, and their load, save and what stays in memory after a failed save. The assistant observes the
// forge and the hub, and shows on its to-dos what the book tells it.
//
//persona:layer application
package stages

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// Key is the settings key the stages are stored under where the store keeps no row per task.
const Key = db.TodoStagesKey

// Store reads and writes the stages. A store with a row per task (records.WindowStore) is written one task at a time.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Host is what the book asks of the assistant.
type Host interface {
	StageStore() Store // nil without a store; asked for on every use
	Logf(format string, args ...any)
	// Write runs write through the gate of task supervision's writes: none runs once tasks stopped for good.
	Write(ctx context.Context, write func(context.Context) error) error
}

// Book is every task's stage, by to-do id. stageWriting serializes a stage or delivery change through its publication on
// the to-do; mu guards the map alone and is taken inside it. A caller that also holds the to-do writer locks takes
// them first.
type Book struct {
	host             Host
	loading          records.InventoryLoad
	stageWriting     sync.Mutex
	mu               sync.Mutex
	stages           map[string]TodoStage
	slimCloseoutSkip map[[2]string]struct{}
	loaded           bool
}

const slimCloseoutSkipMost = 512

// NoteSlimCloseoutSkip marks an in-flight slim supervised start (machine, session)
// whose SessionStart hook may arrive before the session is linked to its to-do.
func (b *Book) NoteSlimCloseoutSkip(machine, session string) {
	if machine == "" || session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.slimCloseoutSkip == nil || len(b.slimCloseoutSkip) >= slimCloseoutSkipMost {
		b.slimCloseoutSkip = map[[2]string]struct{}{}
	}
	b.slimCloseoutSkip[[2]string{machine, session}] = struct{}{}
}

// ClearSlimCloseoutSkip removes an in-flight slim closeout skip marker once the
// start finishes or fails.
func (b *Book) ClearSlimCloseoutSkip(machine, session string) {
	if machine == "" || session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.slimCloseoutSkip, [2]string{machine, session})
}

// HasSlimCloseoutSkip reports whether (machine, session) has an active in-flight
// slim closeout skip marker.
func (b *Book) HasSlimCloseoutSkip(machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.slimCloseoutSkip[[2]string{machine, session}]
	return ok
}

// New is the book over host's store, read on first use.
func New(host Host) *Book { return &Book{host: host} }

// loadLocked reads the stages once and reports whether they are in memory; b.mu is held. A failed read leaves them
// unloaded (the next look tries again): writing the book after it would put one task's stage over every other's.
func (b *Book) loadLocked(ctx context.Context) bool {
	return b.loaded || records.LoadStagesLocked(ctx, &b.loading, &b.mu, &b.loaded, &b.stages, b.host.StageStore(), b.host.Logf)
}

func (b *Book) save(ctx context.Context, id string, stages map[string]TodoStage, extra map[string]any) error {
	st := b.host.StageStore()
	if st == nil {
		return nil
	}
	return b.host.Write(ctx, func(ctx context.Context) error { return records.SaveStage(ctx, st, id, stages, extra) })
}

// keepLocked saves st as task id's stage and only then has it in memory; extra are the settings saved with it.
func (b *Book) keepLocked(ctx context.Context, id string, st TodoStage, extra map[string]any) error {
	next := maps.Clone(b.stages)
	next[id] = st
	if err := b.save(ctx, id, next, extra); err != nil {
		return fmt.Errorf("save task stage: %w", err)
	}
	b.stages = next
	return nil
}

// All are copies of the kept stages; nil while they cannot be read.
func (b *Book) All(ctx context.Context) map[string]TodoStage {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return nil
	}
	all := make(map[string]TodoStage, len(b.stages))
	for id, st := range b.stages {
		all[id] = st.Clone()
	}
	return all
}

// Of is a copy of task id's stage; read is false while the stages cannot be read.
func (b *Book) Of(ctx context.Context, id string) (st TodoStage, read bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false
	}
	return b.stages[id].Clone(), true
}

// CreationRun is the attempt that sent task id's creation ID to its node; read is false while it cannot be told.
func (b *Book) CreationRun(id string) (run *db.TodoRun, read bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, read := b.Of(ctx, id)
	return st.CreationRun, read
}

// PR is the PR task id's stage holds now, as far as the stages are in memory ("" when none).
func (b *Book) PR(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stages[id].PR
}

// Follows reports whether task id's stage still follows the PR at url: its current PR or an earlier one.
func (b *Book) Follows(id, url string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.stages[id]
	return taskapp.PRAmong(append([]string{st.PR}, st.PRs...), url) != ""
}

// Return puts the stages of to-dos back that left the memory with SweepSection.Forget, as publish puts the to-dos
// back. It never waits: false, with nothing changed, while the book is busy or publish declines.
func (b *Book) Return(stages map[string]TodoStage, publish func() bool) bool {
	if !b.mu.TryLock() {
		return false
	}
	defer b.mu.Unlock()
	if !publish() {
		return false
	}
	if b.stages != nil {
		maps.Copy(b.stages, stages)
	}
	return true
}

// SweepSection is the book's state lock as the to-do history's sweep holds it for one batch, last of its locks.
type SweepSection struct{ b *Book }

// SweepSection returns the section a sweep passes in its lock list.
func (b *Book) SweepSection() SweepSection { return SweepSection{b} }

// TryLock takes the state lock unless another holds it.
func (s SweepSection) TryLock() bool { return s.b.mu.TryLock() }

// Unlock ends the section.
func (s SweepSection) Unlock() { s.b.mu.Unlock() }

// Forget drops task id's stage from memory alone, inside the section: its row stays.
func (s SweepSection) Forget(id string) { delete(s.b.stages, id) }
