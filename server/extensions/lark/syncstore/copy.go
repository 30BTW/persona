package syncstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
)

// Saved takes everything a sync keeps, one value at a time.
type Saved = wire.Saved

// DocsWindow is how far back the documents the knowledge base is offered go. It has seen the older ones.
const DocsWindow = 7 * 24 * time.Hour

const (
	spaceBytes = 1 << 30 // what the host stores for one extension
	// spareBytes stay free, so that a first run of the largest size, written ahead to the journal, still fits.
	spareBytes = 2 * ext.RecordBatchBytes
)

// ErrTooLarge refuses a sync that would not fit into the extension's storage.
var ErrTooLarge = errors.New("the sync does not fit into the extension's storage")

// Size is a Saved that measures what the records of a sync would take, by the encoding Fill uses. Nothing is written.
type Size struct{ bytes int64 }

func (z *Size) add(changes ...change) error {
	for _, c := range changes {
		if _, err := c.op(); err != nil {
			return errors.Join(ErrTooLarge, err)
		}
		z.bytes += int64(2*len(c.key) + len(c.data))
	}
	return nil
}

func (z *Size) Cursor(binding, resource, value string, at time.Time) error {
	parts, err := cursorChanges(binding, resource, value, at)
	return errors.Join(err, z.add(parts...))
}

func (z *Size) Index(rec syncread.IndexRecord) error {
	c, err := indexChange(rec)
	return errors.Join(err, z.add(c))
}

func (z *Size) Row(r syncrun.Row) error {
	parts, err := rowChanges(r)
	return errors.Join(err, z.add(parts...))
}

func (z *Size) Seq(int64) error { return nil }

// Fits is nil when all of it can be stored with room to go on.
func (z *Size) Fits() error {
	if z.bytes > spaceBytes-spareBytes {
		return fmt.Errorf("%w: %d MiB of %d", ErrTooLarge, z.bytes>>20, (spaceBytes-spareBytes)>>20)
	}
	return nil
}

// Digest is a Saved that tells whether two storages hold the same: every value with its sequence and time, whatever the
// order they come in and however their JSON is written.
type Digest struct {
	cursors, indexed, rows int
	last                   int64
	sum                    [sha256.Size]byte
}

func (d *Digest) add(kind string, values ...any) error {
	raw, err := json.Marshal(append([]any{kind}, values...))
	for i, b := range sha256.Sum256(raw) {
		d.sum[i] ^= b // no value comes twice: each has a key of its own
	}
	return err
}

func (d *Digest) Cursor(binding, resource, value string, at time.Time) error {
	d.cursors++
	return d.add("cursor", binding, resource, value, at.UnixMicro())
}

func (d *Digest) Index(r syncread.IndexRecord) error {
	d.indexed++
	if len(r.Sources) == 0 {
		r.Sources = nil
	}
	raw, err := encodeClean(r.Sources)
	return errors.Join(err, d.add("index", r.Key, r.Kind, r.Revision, r.BodyHash, r.Updated.UnixMicro(), json.RawMessage(raw)))
}

func (d *Digest) Row(r syncrun.Row) error {
	d.rows++
	dec := json.NewDecoder(bytes.NewReader(r.Payload))
	dec.UseNumber()
	var payload any
	if err := dec.Decode(&payload); err != nil {
		return err
	}
	return d.add("row", r.Seq, r.Kind, r.CanonicalKey, r.CreatedAt.UnixMicro(), payload)
}

func (d *Digest) Seq(last int64) error {
	d.last = last
	return nil
}

// Holds says whether d has all that want has. Its sequence may be further on, never behind.
func (d *Digest) Holds(want *Digest) bool {
	return d.sum == want.sum && d.cursors == want.cursors && d.indexed == want.indexed && d.rows == want.rows && d.last >= want.last
}

func (d *Digest) String() string {
	return fmt.Sprintf("%d cursors, %d index records, %d rows to %d, %x", d.cursors, d.indexed, d.rows, d.last, d.sum[:6])
}

// Fill replaces everything in the store with what read gives. The accounts go first, so nothing runs on a store that is
// being filled, and none is there afterwards. It can start over after an interruption.
func (s *Store) Fill(ctx context.Context, read func(Saved) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled = false
	for _, coll := range append([]string{accountsColl}, slices.DeleteFunc(slices.Clone(Collections), func(c string) bool { return c == accountsColl })...) {
		if err := s.removeAll(ctx, coll, "", "~", func(string) bool { return true }); err != nil {
			return err
		}
	}
	s.settled = true
	f := &filler{s: s, ctx: ctx, offered: s.now().Add(-DocsWindow)}
	if err := read(f); err != nil {
		return err
	}
	return f.flush()
}

type filler struct {
	s       *Store
	ctx     context.Context
	offered time.Time
	pushed  int64
	changes []change
	size    int
}

func (f *filler) add(changes ...change) error {
	for _, c := range changes {
		if len(f.changes) == f.s.mostOps || f.size+c.size() > f.s.mostBytes {
			if err := f.flush(); err != nil {
				return err
			}
		}
		f.changes, f.size = append(f.changes, c), f.size+c.size()
	}
	return nil
}

func (f *filler) flush() error {
	err := f.s.commitInParts(f.ctx, f.changes)
	f.changes, f.size = nil, 0
	return err
}

func (f *filler) Cursor(binding, resource, value string, at time.Time) error {
	parts, err := cursorChanges(binding, resource, value, at)
	return errors.Join(err, f.add(parts...))
}

func (f *filler) Index(rec syncread.IndexRecord) error {
	c, err := indexChange(rec)
	return errors.Join(err, f.add(c))
}

func (f *filler) Row(r syncrun.Row) error {
	if r.Kind == syncrun.Doc && r.CreatedAt.Before(f.offered) {
		f.pushed = r.Seq
	}
	parts, err := rowChanges(r)
	return errors.Join(err, f.add(parts...))
}

func (f *filler) Seq(last int64) error {
	st, err1 := state{Seq: last}.change(0)
	raw, err2 := encode(f.pushed)
	return errors.Join(err1, err2, f.add(st, change{coll: stateColl, key: pushedKey, data: raw}))
}

// Read gives to everything the runs have stored, a complete run that was not in place yet included.
func (s *Store) Read(ctx context.Context, to Saved) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return err
	}
	if err := s.docs(ctx, cursorsColl, "", "~", func(raw []byte) (bool, error) {
		var c cursorDoc
		if err := json.Unmarshal(raw, &c); err != nil {
			return false, err
		}
		return true, to.Cursor(c.Binding, c.Resource, c.Value, c.At)
	}); err != nil {
		return err
	}
	if err := s.scan(ctx, indexColl, "", "~", func(r record) (bool, error) {
		var d indexDoc
		if err := json.Unmarshal(r.data, &d); err != nil {
			return false, err
		}
		return true, to.Index(syncread.IndexRecord{Key: r.key, Kind: d.Kind, Revision: d.Revision, BodyHash: d.BodyHash, Sources: d.Sources, Updated: d.At})
	}); err != nil {
		return err
	}
	for _, kind := range []syncrun.Kind{syncrun.Chat, syncrun.Doc} {
		if err := s.docs(ctx, string(kind), "", "~", func(raw []byte) (bool, error) {
			var d rowDoc
			if err := json.Unmarshal(raw, &d); err != nil {
				return false, err
			}
			return true, to.Row(syncrun.Row{Seq: d.Seq, Kind: kind, CanonicalKey: d.Key, Payload: syncrun.RowPayload(d.Payload), CreatedAt: d.At})
		}); err != nil {
			return err
		}
	}
	st, _, err := s.state(ctx)
	if err != nil {
		return err
	}
	return to.Seq(st.Seq)
}

// SetAccounts makes accounts the ones to read. runs says how their runs went on the other side, for those that have not
// run here yet, so asking again changes nothing.
// An account that is not named any more is gone at once; Removed is for one whose cursors are to go too.
func (s *Store) SetAccounts(ctx context.Context, accounts []Account, runs map[string]Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return err
	}
	have := map[string]record{}
	if err := s.scan(ctx, accountsColl, "", "~", func(r record) (bool, error) {
		have[r.key] = r
		return true, nil
	}); err != nil {
		return err
	}
	ran, err := s.get(ctx, runsColl, slices.Collect(maps.Keys(runs)))
	if err != nil {
		return err
	}
	var changes []change
	for _, a := range accounts {
		raw, err := encodeClean(a)
		if err != nil {
			return err
		}
		if old, ok := have[a.Key]; !ok || !bytes.Equal(old.data, raw) {
			changes = append(changes, change{coll: accountsColl, key: a.Key, data: raw, rev: old.rev})
		}
		delete(have, a.Key)
		if run, ok := runs[a.Key]; ok && ran[a.Key].rev == 0 {
			raw, err := encodeClean(run)
			if err != nil {
				return err
			}
			changes = append(changes, change{coll: runsColl, key: a.Key, data: raw})
		}
	}
	for key, r := range have {
		changes = append(changes, change{coll: accountsColl, key: key, remove: true, rev: r.rev})
	}
	return s.commit(ctx, changes)
}
