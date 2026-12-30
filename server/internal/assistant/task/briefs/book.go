// Book holds the state and operations of the task brief book.
package briefs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// Book holds the briefs and each to-do's link to one. Its lock is never held across a call into the to-dos.
//
// Locks, outermost first: writeMu serializes one complete brief state transition including its durable write; mu
// protects the maps and is the cond lock for pending writes. The to-do window takes both in their place among its other
// locks: its sweep through SweepSection, its publish through TryPromoteCold. The root has no other way to hold them.
type Book struct {
	writeMu sync.Mutex // one complete brief state transition, including its durable write, at a time
	mu      sync.Mutex
	cond    *sync.Cond // signalled when a brief's pending durable writes settle; uses mu
	briefs  map[string]*Entry
	history *records.BriefHistory[Entry]
	links   map[string]TaskBriefLink // by to-do id
	// digestAt: when a briefing last told the briefs, without a store (task_brief_digest.go).
	digestAt time.Time
}

// New is an empty book. Nothing is read until Load.
func New() *Book { return &Book{} }

func (b *Book) init() {
	if b.briefs == nil {
		b.briefs, b.links = map[string]*Entry{}, map[string]TaskBriefLink{}
	}
}

// Load reads the briefs with the to-dos (loadTodosLocked); a store that keeps none has none.
func (b *Book) Load(ctx context.Context, h Host) error {
	st := h.BriefStore()
	if st == nil {
		return nil
	}
	hot, history, links, err := records.LoadBriefs(ctx, st, DecodeRow)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.briefs, b.history, b.links = hot, history, records.LinkRows(links, history, hot, LinkFromRow)
	return nil
}

// LinkFromRow converts a stored link row to the book's link value.
func LinkFromRow(l db.TaskBriefTodoRow) TaskBriefLink {
	return TaskBriefLink{Brief: l.BriefID, Continues: l.Continues, Reason: l.Reason, At: l.LinkedAt}
}

// DecodeRow decodes one stored brief row into its mutable entry. A row that cannot decode is skipped, as before.
func DecodeRow(r db.TaskBriefRow) *Entry {
	tb := &Entry{history: r.History}
	if json.Unmarshal(r.Brief, &tb.rec) != nil {
		return nil
	}
	_ = json.Unmarshal(r.State, &tb.st)
	tb.rec.ID = r.ID
	return tb
}

// DecodeStored decodes the brief and state columns the way the delivery guard reads them: the brief column is
// optional; when it is empty the state is not decoded and a zero entry is returned, otherwise both are decoded and
// their errors returned.
func DecodeStored(briefRaw, stateRaw []byte) (*Entry, error) {
	tb := &Entry{}
	if len(briefRaw) == 0 {
		return tb, nil
	}
	if err := json.Unmarshal(briefRaw, &tb.rec); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(stateRaw, &tb.st); err != nil {
		return nil, err
	}
	return tb, nil
}

// ---- reading ----

// ContinuationTodos is the to-do and its actual continues ancestors, oldest first. Only the parent pointer is
// followed: another to-do on the same brief is not thereby an ancestor. A missing, cross-brief or already visited
// parent stops the walk, so a damaged link cannot import unrelated work or loop.
func (b *Book) ContinuationTodos(id string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return records.Continuations(id, b.links, func(l TaskBriefLink) (string, string) { return l.Brief, l.Continues })
}

// Snapshot returns a committed brief and its process-local revision in one read. A change whose durable write is
// still pending is not a stable rollback base: it may yet revert, so wait for that outcome.
func (b *Book) Snapshot(h Host, id string) (TaskBrief, uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tb := b.readLocked(h, id, nil)
	if tb == nil {
		return TaskBrief{}, 0, false
	}
	for tb.pending > 0 {
		if b.cond == nil {
			b.cond = sync.NewCond(&b.mu)
		}
		b.cond.Wait()
	}
	return tb.View(), tb.revision, true
}

// OfTodo is the brief to-do id works for, false when it has none.
func (b *Book) OfTodo(h Host, id string) (TaskBrief, bool) {
	return b.From(h, id, nil)
}

// From is OfTodo with a batch of cold entries already read for a list.
func (b *Book) From(h Host, id string, batch map[string]*Entry) (TaskBrief, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := b.links[id].Brief
	tb := b.readLocked(h, key, batch)
	if tb == nil || b.links[id].Brief != key {
		return TaskBrief{}, false
	}
	return tb.View(), true
}

func (b *Book) readLocked(h Host, id string, batch map[string]*Entry) *Entry {
	if batch != nil {
		return firstNonNil(b.briefs[id], batch[id])
	}
	tb, err := b.history.ReadLocked(context.Background(), &b.mu, b.briefs, id)
	if err != nil && h != nil {
		h.BriefLogf("read task brief: %v", err)
	}
	return tb
}

func firstNonNil(a, c *Entry) *Entry {
	if a != nil {
		return a
	}
	return c
}

// CommittedOfTodo waits for a pending write before a consumer acts on the contract.
func (b *Book) CommittedOfTodo(h Host, id string) (TaskBrief, bool) {
	b.mu.Lock()
	briefID := b.links[id].Brief
	b.mu.Unlock()
	brief, _, ok := b.Snapshot(h, briefID)
	return brief, ok
}

// EffectiveOfTodo returns the committed brief linked to todo id, falling back to fallback when none is committed.
func (b *Book) EffectiveOfTodo(h Host, id string, fallback *TaskBrief) TaskBrief {
	if id != "" {
		if brief, ok := b.CommittedOfTodo(h, id); ok {
			return brief
		}
	}
	if fallback != nil {
		return *fallback
	}
	return TaskBrief{}
}

// Todos are the to-dos on brief id, in the order they joined it.
func (b *Book) Todos(id string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := slices.Collect(maps.Keys(records.BriefMembers(id, b.links, func(l TaskBriefLink) string { return l.Brief })))
	SortTodos(out, b.links)
	return out
}

// SortTodos orders to-dos by when they joined, then id.
func SortTodos(ids []string, links map[string]TaskBriefLink) {
	slices.SortFunc(ids, func(x, y string) int {
		return cmp.Or(links[x].At.Compare(links[y].At), strings.Compare(x, y))
	})
}

// IsLinked reports whether a to-do already has a brief link.
func (b *Book) IsLinked(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.links[id]
	return ok
}

// MembersOfTodo returns the links on id's brief (nil when it has none), as a fresh snapshot map.
func (b *Book) MembersOfTodo(id string) map[string]TaskBriefLink {
	b.mu.Lock()
	defer b.mu.Unlock()
	brief := b.links[id].Brief
	if brief == "" {
		return nil
	}
	return records.BriefMembers(brief, b.links, func(l TaskBriefLink) string { return l.Brief })
}

// ContinuationMap maps a predecessor to the to-dos that continue it, for the current-task walk.
func (b *Book) ContinuationMap() map[string][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := map[string][]string{}
	for todo, l := range b.links {
		if l.Continues != "" {
			next[l.Continues] = append(next[l.Continues], todo)
		}
	}
	return next
}

// LinkGroups groups to-dos by brief, each group sorted by join time.
func (b *Book) LinkGroups() map[string][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	todos := map[string][]string{}
	for todo, l := range b.links {
		todos[l.Brief] = append(todos[l.Brief], todo)
	}
	for _, list := range todos {
		SortTodos(list, b.links)
	}
	return todos
}

// DigestAt is the in-memory last digest mark for a storeless service.
func (b *Book) DigestAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.digestAt
}

// SetDigestAt records the digest mark for a storeless service.
func (b *Book) SetDigestAt(at time.Time) {
	b.mu.Lock()
	b.digestAt = at.UTC()
	b.mu.Unlock()
}

// ---- making and linking ----

// Create stores a new brief (its id and time filled in when empty) and puts to-do todoID on it.
func (b *Book) Create(ctx context.Context, h Host, rec BriefRecord, todoID string) (TaskBrief, error) {
	if rec.ID == "" {
		rec.ID = "brief_" + randomHex(8)
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	rec.Goal = clip(oneLine(rec.Goal), 300)
	rec.Reason = clip(oneLine(rec.Reason), 300)
	rec.DoneWhen = taskapp.CleanDoneWhen(rec.DoneWhen)
	rec.OutOfBounds = taskapp.CleanDoneWhen(rec.OutOfBounds)
	if len(rec.OutOfBounds) == 0 {
		rec.OutOfBounds = nil
	}
	if norm, err := rec.BoundaryConstraints.Normalize(); err == nil {
		rec.BoundaryConstraints = norm
	}
	if rec.StartedBy == "" {
		rec.StartedBy = ByUnknown
	}
	if st := h.BriefStore(); st != nil {
		raw, err := json.Marshal(rec)
		if err != nil {
			return TaskBrief{}, err
		}
		if _, err := st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: rec.ID, Brief: raw, CreatedAt: rec.CreatedAt, UpdatedAt: rec.CreatedAt}); err != nil {
			return TaskBrief{}, err
		}
	}
	tb := &Entry{rec: rec}
	b.mu.Lock()
	b.init()
	cur, err := b.history.ReadLocked(ctx, &b.mu, b.briefs, rec.ID)
	if err != nil {
		b.mu.Unlock()
		return TaskBrief{}, err
	}
	if cur != nil {
		tb = cur // written once: one already there stays as it is
	} else {
		b.briefs[rec.ID] = tb
	}
	v := tb.View()
	b.mu.Unlock()
	if todoID != "" {
		if err := b.Link(ctx, h, rec.ID, todoID, "", ""); err != nil {
			return v, err
		}
	}
	return v, nil
}

// TaskBriefLink puts to-do todoID on brief id, continuing to-do continues for reason (a take-over); a to-do already on a
// brief stays on it.
func (b *Book) Link(ctx context.Context, h Host, id, todoID, continues, reason string) error {
	l := TaskBriefLink{Brief: id, Continues: continues, Reason: clip(oneLine(reason), 300), At: time.Now().UTC()}
	b.mu.Lock()
	_, linked := b.links[todoID]
	_, cold := b.history.Header(id)
	known := cold || b.briefs[id] != nil
	b.mu.Unlock()
	if linked || !known {
		return nil
	}
	if st := h.BriefStore(); st != nil {
		if _, err := st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: todoID, BriefID: id, Continues: continues, Reason: l.Reason, LinkedAt: l.At}); err != nil {
			return err
		}
	}
	b.mu.Lock()
	if _, linked := b.links[todoID]; !linked {
		b.links[todoID] = l
		h.BriefChanged()
	}
	b.mu.Unlock()
	return nil
}

// Unlink takes back a continuation whose adoption failed, including only its uniquely marked scope or estimate
// event. Durable writes go first: a failure leaves memory matching what a restart would read rather than hiding stale
// lineage or criteria only until then. Scope and link removal are separate steps; the caller restores ledgers from
// the brief that actually remains after both attempts.
func (b *Book) Unlink(ctx context.Context, h Host, todoID, eventID string) error {
	b.mu.Lock()
	link, linked := b.links[todoID]
	b.mu.Unlock()
	if linked && link.Brief != "" && eventID != "" {
		if _, _, err := b.change(ctx, h, link.Brief, func(tb *Entry) bool {
			kept := make([]BriefEvent, 0, len(tb.st.Log))
			removed := false
			for _, ev := range tb.st.Log {
				if (ev.Kind == EventScope || ev.Kind == EventEstimate) && ev.Todo == todoID && ev.eventID == eventID {
					removed = true
					continue
				}
				kept = append(kept, ev)
			}
			if removed {
				tb.st.Log = kept
			}
			return removed
		}); err != nil {
			return err
		}
	}
	if st := h.BriefStore(); st != nil {
		if err := st.UnlinkTaskBriefTodo(ctx, todoID); err != nil {
			return err
		}
	}
	b.mu.Lock()
	if _, linked := b.links[todoID]; linked {
		delete(b.links, todoID)
		h.BriefChanged()
	}
	b.mu.Unlock()
	return nil
}

// ---- the ordered transition ----

// Change changes brief id's state with mutate (which says whether it changed anything) and writes it; the brief as
// it is then. The record itself is never touched. The whole read-before / mutate / durable-write transition is
// serialized so an older writer cannot finish after and overwrite a newer state.
func (b *Book) change(ctx context.Context, h Host, id string, mutate func(tb *Entry) bool) (TaskBrief, bool, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return b.changeLocked(ctx, h, id, mutate)
}

func (b *Book) changeLocked(ctx context.Context, h Host, id string, mutate func(tb *Entry) bool) (TaskBrief, bool, error) {
	b.mu.Lock()
	tb, readErr := b.history.ReadLocked(ctx, &b.mu, b.briefs, id)
	if tb == nil {
		b.mu.Unlock()
		if readErr != nil {
			return TaskBrief{}, false, readErr
		}
		return TaskBrief{}, false, fmt.Errorf("no brief %q", id)
	}
	before := tb.st
	before.Log = slices.Clone(tb.st.Log)
	if !mutate(tb) {
		v := tb.View()
		b.mu.Unlock()
		return v, false, nil
	}
	b.briefs[id] = tb // Pin before unlocking so eviction cannot split a pending write or rollback.
	tb.revision++
	h.BriefChanged() // briefs and lineage are in the full to-do list too
	tb.pending++
	raw, err := json.Marshal(tb.st)
	v := tb.View()
	b.mu.Unlock()
	if err == nil {
		v.Log, err = records.SaveBrief(ctx, h.BriefStore(), id, raw, v.Log, &v.history)
	}
	b.mu.Lock()
	tb.pending--
	if err == nil {
		tb.st.Log, tb.history = slices.Clone(v.Log), v.history
	}
	if err != nil {
		tb.st = before
		tb.revision++
		h.BriefChanged()
	}
	if tb.pending == 0 && b.cond != nil {
		b.cond.Broadcast()
	}
	b.mu.Unlock()
	if records.RoundRecorded(err) {
		return TaskBrief{}, false, nil
	}
	if err != nil {
		return TaskBrief{}, false, err
	}
	return v, true, nil
}

// Batch reads selected cold briefs in one query for a full list, using the book lock only for the live lookup.
func (b *Book) Batch(ctx context.Context, h Host, of map[string]string, selected map[string]bool) (map[string]*Entry, error) {
	b.mu.Lock()
	history := b.history
	hot := b.briefs
	b.mu.Unlock()
	return history.Batch(ctx, &b.mu, hot, of, selected)
}
