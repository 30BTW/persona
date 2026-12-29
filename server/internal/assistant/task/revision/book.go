package revision

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todopush"
)

// Book is the pushed read's cheap write validator (#13804): the write number, the category counter, the serialized
// publication lock and the per-process ETag instance. Its zero value is ready.
type Book struct {
	publish    sync.Mutex // Serialize a write revision change with committing the views it invalidates.
	writes     todopush.Writes
	categories atomic.Uint64
	once       sync.Once
	instance   string
}

// Revision is the write and category numbers a list fingerprint is made from. It is a value snapshot.
type Revision struct {
	rows       uint64
	categories uint64
}

// Rows is the number of to-do writes so far.
func (r Revision) Rows() uint64 { return r.rows }

// Categories is the number of category-setting changes so far.
func (r Revision) Categories() uint64 { return r.categories }

// Changed advances the write revision under the publication lock, attributing the call to the list invalidation
// paths. The root performs the cache invalidation and push around it.
func (b *Book) Changed() {
	b.publish.Lock()
	defer b.publish.Unlock()
	b.writes.Up("Changed", "todoRevisionChanged", "todosChanged", "todosChangedImmediate", "BriefChanged", "briefs")
}

// LogWriters logs where the writes since the last report came from, on the interval todopush.Writes owns. It is a
// separate call from Changed so the publication lock is not held across the writer map's own lock.
func (b *Book) LogWriters(now time.Time, logf func(string, ...any)) {
	b.writes.LogWriters(now, logf)
}

// CategoriesChanged advances the category revision.
func (b *Book) CategoriesChanged() {
	b.categories.Add(1)
}

// Writes is the current write number.
func (b *Book) Writes() uint64 { return b.writes.Load() }

// ListRevision snapshots the write and category numbers together.
func (b *Book) ListRevision() Revision {
	return Revision{rows: b.writes.Load(), categories: b.categories.Load()}
}

// Instance is the per-process random token mixed into every ETag, so a restarted manager never reuses a token.
func (b *Book) Instance() string {
	b.once.Do(func() { b.instance = randomHex(16) })
	return b.instance
}

// CommitView runs commit while holding the publication lock, telling it whether the write number still equals
// writes. A view commit and a write revision change are serialized so a snapshot can only be committed at the
// revision it was read at.
func (b *Book) CommitView(writes uint64, commit func(unchanged bool)) {
	b.publish.Lock()
	defer b.publish.Unlock()
	commit(writes == b.writes.Load())
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
