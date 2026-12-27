// Package syncstore keeps the extension's sync in the host's structured records (storage.records): each account's
// cursors, the index of everything read and the outbox the knowledge base reads. It is to the extension what the
// lark_sync_* tables are to the hub's built-in sync, and holds the same values.
//
//	cursors    <binding>|<resource>/<part>  {b,r,v,t} as JSON, cut into parts
//	index      <canonical key>              {kind,rev,hash,sources,t}
//	chat, doc  <sequence>/<part>            {seq,key,t,p} as JSON, cut into parts
//	state      state                        the last sequence, and whether a journal is waiting
//	state      pushed                       the last document row the knowledge base has taken
//	accounts   <binding>                    whose content to read, and how: the host writes these (Account)
//	runs       <binding>                    how the account's runs went (Run)
//	journal    <number>                     one change of a run too large for one commit
//
// A run is one commit. One over the host's limits is written to the journal first, in as many commits as it takes. Nothing
// reads the journal until the commit that says it is complete, which is the moment the run counts. Its changes are then
// put in place, and again from the start if the process ends midway, before anything else is read or written.
//
//persona:layer application
package syncstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
)

// Collections are what the manifest's storage permission names.
var Collections = []string{cursorsColl, indexColl, string(syncrun.Chat), string(syncrun.Doc), stateColl, journalColl, accountsColl, runsColl}

const (
	cursorsColl = "cursors"
	indexColl   = "index"
	stateColl   = "state"
	journalColl = "journal"
	stateKey    = "state"
	pushedKey   = "pushed"

	accountsColl = "accounts"
	runsColl     = "runs"

	partBytes = 70 << 10 // a value's part; two fit one of the SDK's frames
)

// Records is the part of the host the store uses (*ext.Hub).
type Records interface {
	StorageRequest(ctx context.Context) (wire.StorageRequestResult, error)
	RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error)
	RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error)
}

// Store is every account's sync state. One per process: the host lets only the current process write.
type Store struct {
	hub Records
	now func() time.Time
	// The most one commit carries, below the host's limits (32,768 operations, 64 MiB).
	mostOps, mostBytes int

	mu      sync.Mutex // one commit at a time, and no read between a journal's commit and its application
	settled bool       // the journal is known to be empty
}

func New(hub Records, now func() time.Time) *Store {
	return &Store{hub: hub, now: now, mostOps: 30000, mostBytes: 48 << 20}
}

// state is the one record every commit replaces, so two commits can never both succeed from the same reading.
type state struct {
	Seq     int64 `json:"seq"`               // the last outbox sequence handed out
	Journal int   `json:"journal,omitempty"` // complete journal entries not in place yet
}

type cursorDoc struct {
	Binding  string    `json:"b"`
	Resource string    `json:"r"`
	Value    string    `json:"v"`
	At       time.Time `json:"t"`
}

type indexDoc struct {
	Kind     syncread.RecordKind  `json:"kind"`
	Revision int64                `json:"rev"`
	BodyHash string               `json:"hash"`
	Sources  []syncread.SourceRef `json:"sources"`
	At       time.Time            `json:"t"`
}

type rowDoc struct {
	Seq     int64           `json:"seq"`
	Key     string          `json:"key"`
	At      time.Time       `json:"t"`
	Payload json.RawMessage `json:"p"`
}

// change is one record to write, or to remove when Remove is set. rev is the revision it replaces.
type change struct {
	coll, key string
	data      []byte
	remove    bool
	rev       int64
}

func (c change) size() int { return len(c.data) + 2*len(c.key) + 64 }

func (c change) op() (wire.RecordOperation, error) {
	if c.remove {
		return ext.RecordRemove(c.coll, c.key, c.rev), nil
	}
	op, err := ext.RecordPut(c.coll, c.key, c.rev, []byte(c.key), c.data)
	if err != nil || len(c.key) > ext.RecordKeyBytes {
		return op, fmt.Errorf("record %s of %d bytes under a key of %d: %w", c.coll, len(c.data), len(c.key), ext.ErrRecordInvalid)
	}
	return op, nil
}

func cut(coll, base string, doc []byte) []change {
	var out []change
	for i := 0; len(doc) > 0; i++ {
		n := min(len(doc), partBytes)
		out = append(out, change{coll: coll, key: fmt.Sprintf("%s/%04d", base, i), data: doc[:n]})
		doc = doc[n:]
	}
	return out
}

func cursorChanges(binding, resource, value string, at time.Time) ([]change, error) {
	raw, err := encode(cursorDoc{binding, resource, value, at})
	return cut(cursorsColl, binding+"|"+resource, raw), err
}

func indexChange(r syncread.IndexRecord) (change, error) {
	if r.Sources == nil {
		r.Sources = []syncread.SourceRef{}
	}
	raw, err := encodeClean(indexDoc{r.Kind, r.Revision, r.BodyHash, r.Sources, r.Updated})
	return change{coll: indexColl, key: r.Key, data: raw}, err
}

func rowChanges(r syncrun.Row) ([]change, error) {
	raw, err := encodeClean(rowDoc{r.Seq, r.CanonicalKey, r.CreatedAt, json.RawMessage(r.Payload)})
	return cut(string(r.Kind), seqKey(r.Seq), raw), err
}

func baseOf(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[:i]
	}
	return key
}

func seqKey(n int64) string { return fmt.Sprintf("%020d", n) }

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// record is a stored record as read.
type record struct {
	key  string
	rev  int64
	data []byte
}

func decode(r wire.StorageRecord) (record, error) {
	rev, err := strconv.ParseInt(r.Revision, 10, 64)
	if err != nil {
		return record{}, err
	}
	data, err := base64.StdEncoding.DecodeString(r.DataB64)
	return record{r.Key, rev, data}, err
}

// scan gives the records with lower <= key < upper in key order, until fn says stop. Each page is a query of its own that
// starts after the last key: the host follows a page cursor by reading everything before it again, which a collection of
// tens of thousands of records does not stand. The host also reads as many records as it is asked for, however few fit in
// its answer, so a page asks for about what the last one brought. Nothing else writes meanwhile (mu).
func (s *Store) scan(ctx context.Context, coll, lower, upper string, fn func(record) (more bool, err error)) error {
	for limit := ext.RecordScanLimit; ; {
		page, err := s.hub.RecordsScan(ctx, wire.RecordsScanParams{Collection: coll, Order: "sort_asc", Limit: limit,
			LowerB64: base64.StdEncoding.EncodeToString([]byte(lower)), UpperB64: base64.StdEncoding.EncodeToString([]byte(upper))})
		if err != nil {
			return err
		}
		for _, r := range page.Records {
			rec, err := decode(r)
			if err != nil {
				return err
			}
			if more, err := fn(rec); err != nil || !more {
				return err
			}
			lower = rec.key + "\x00" // the next key there can be
		}
		if !page.HasMore {
			return nil
		}
		if len(page.Records) == 0 {
			return errors.New("storage.records.scan answered nothing")
		}
		limit = min(2*len(page.Records), ext.RecordScanLimit)
	}
}

func (s *Store) get(ctx context.Context, coll string, keys []string) (map[string]record, error) {
	out := make(map[string]record, len(keys))
	for len(keys) > 0 {
		res, err := s.hub.RecordsGet(ctx, wire.RecordsGetParams{Collection: coll, Keys: keys[:min(len(keys), ext.RecordGetKeys)]})
		if err != nil {
			return nil, err
		}
		if res.Consumed < 1 {
			return nil, errors.New("storage.records.get answered nothing")
		}
		for _, l := range res.Results {
			if l.Found {
				if out[l.Key], err = decode(*l.Record); err != nil {
					return nil, err
				}
			}
		}
		keys = keys[res.Consumed:]
	}
	return out, nil
}

func (s *Store) state(ctx context.Context) (state, int64, error) {
	got, err := s.get(ctx, stateColl, []string{stateKey})
	if err != nil || len(got) == 0 {
		return state{}, 0, err
	}
	var st state
	err = json.Unmarshal(got[stateKey].data, &st)
	return st, got[stateKey].rev, err
}

func (st state) change(rev int64) (change, error) {
	raw, err := encode(st)
	return change{coll: stateColl, key: stateKey, data: raw, rev: rev}, err
}

func (s *Store) fits(changes []change) bool {
	n := 0
	for _, c := range changes {
		n += c.size()
	}
	return len(changes) <= s.mostOps && n <= s.mostBytes
}

// commit writes changes at once. After an error they may be stored or not: whoever goes on reads the state again.
func (s *Store) commit(ctx context.Context, changes []change) error {
	if len(changes) == 0 {
		return nil
	}
	ops := make([]wire.RecordOperation, len(changes))
	for i, c := range changes {
		var err error
		if ops[i], err = c.op(); err != nil {
			return err
		}
	}
	id, err := s.hub.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.hub.RecordsCommit(ctx, ext.RecordBatch{RequestID: id.RequestID, Ops: ops})
	return err
}

// commitInParts writes changes in as many commits as the limits need, in order.
func (s *Store) commitInParts(ctx context.Context, changes []change) error {
	for len(changes) > 0 {
		n, size := 0, 0
		for n < len(changes) && n < s.mostOps && (n == 0 || size+changes[n].size() <= s.mostBytes) {
			size += changes[n].size()
			n++
		}
		if err := s.commit(ctx, changes[:n]); err != nil {
			return err
		}
		changes = changes[n:]
	}
	return nil
}

// apply makes changes and the new state one step: a single commit, or the journal when they are too large for one.
func (s *Store) apply(ctx context.Context, changes []change, next state, stateRev int64) error {
	last, err := next.change(stateRev)
	if err != nil {
		return err
	}
	if all := append(slices.Clone(changes), last); s.fits(all) {
		return s.commit(ctx, all)
	}
	s.settled = false
	entries := make([]change, len(changes))
	for i, c := range changes {
		op := "put"
		if c.remove {
			op = "remove"
		}
		// Collections and keys hold no line break: the data starts after the third.
		entries[i] = change{coll: journalColl, key: seqKey(int64(i)), data: append([]byte(op+"\n"+c.coll+"\n"+c.key+"\n"), c.data...)}
	}
	if err := s.commitInParts(ctx, entries); err != nil {
		return err
	}
	next.Journal = len(entries)
	if last, err = next.change(stateRev); err != nil {
		return err
	}
	if err := s.commit(ctx, []change{last}); err != nil {
		return err
	}
	// The run counts from here on. An interruption now is not its failure: whoever uses the store next goes on with it.
	_ = s.settle(ctx)
	return nil
}

// settle puts a complete journal in place and clears what is left of one (mu held).
func (s *Store) settle(ctx context.Context) error {
	if s.settled {
		return nil
	}
	st, rev, err := s.state(ctx)
	if err != nil {
		return err
	}
	if st.Journal > 0 {
		var part []change
		size, seen := 0, 0
		flush := func() error {
			if err := s.revisions(ctx, part); err != nil {
				return err
			}
			// A removal whose record is gone was made before the interruption.
			part = slices.DeleteFunc(part, func(c change) bool { return c.remove && c.rev == 0 })
			err := s.commit(ctx, part)
			part, size = nil, 0
			return err
		}
		if err := s.scan(ctx, journalColl, "", "~", func(r record) (bool, error) {
			f := bytes.SplitN(r.data, []byte("\n"), 4)
			if len(f) != 4 {
				return false, fmt.Errorf("journal entry %s cannot be read", r.key)
			}
			c := change{coll: string(f[1]), key: string(f[2]), data: f[3], remove: string(f[0]) == "remove"}
			if len(part) > 0 && (len(part) == s.mostOps || size+c.size() > s.mostBytes) {
				if err := flush(); err != nil {
					return false, err
				}
			}
			part, size, seen = append(part, c), size+c.size(), seen+1
			return true, nil
		}); err != nil {
			return err
		}
		if seen != st.Journal {
			return fmt.Errorf("the journal has %d entries of %d", seen, st.Journal)
		}
		if err := flush(); err != nil {
			return err
		}
		st.Journal = 0
		done, err := st.change(rev)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []change{done}); err != nil {
			return err
		}
	}
	if err := s.removeAll(ctx, journalColl, "", "~", func(string) bool { return true }); err != nil {
		return err
	}
	s.settled = true
	return nil
}

// revisions fills in what each change replaces now.
func (s *Store) revisions(ctx context.Context, changes []change) error {
	byColl := map[string][]string{}
	for _, c := range changes {
		byColl[c.coll] = append(byColl[c.coll], c.key)
	}
	for coll, keys := range byColl {
		have, err := s.get(ctx, coll, keys)
		if err != nil {
			return err
		}
		for i := range changes {
			if changes[i].coll == coll {
				changes[i].rev = have[changes[i].key].rev
			}
		}
	}
	return nil
}

func (s *Store) removeAll(ctx context.Context, coll, lower, upper string, which func(key string) bool) error {
	var gone []change
	if err := s.scan(ctx, coll, lower, upper, func(r record) (bool, error) {
		if which(r.key) {
			gone = append(gone, change{coll: coll, key: r.key, remove: true, rev: r.rev})
		}
		return true, nil
	}); err != nil {
		return err
	}
	return s.commitInParts(ctx, gone)
}

// docs joins the parts of each document between lower and upper, in key order, until fn says stop.
func (s *Store) docs(ctx context.Context, coll, lower, upper string, fn func(raw []byte) (more bool, err error)) error {
	base, doc, stopped := "", []byte(nil), false
	flush := func() error {
		if base == "" || stopped {
			return nil
		}
		more, err := fn(doc)
		stopped = !more
		return err
	}
	if err := s.scan(ctx, coll, lower, upper, func(r record) (bool, error) {
		if b := baseOf(r.key); b != base {
			if err := flush(); err != nil || stopped {
				return false, err
			}
			base, doc = b, nil
		}
		doc = append(doc, r.data...)
		return true, nil
	}); err != nil {
		return err
	}
	return flush()
}

// For is one account's part of the store, for its runs. ctx of a run that may not go on is cancelled by its owner.
func (s *Store) For(binding string) syncrun.Store { return account{s, binding} }

type account struct {
	s       *Store
	binding string
}

// The cursors of a binding sort between "<binding>|" and "<binding>}".
func (a account) bounds() (string, string) { return a.binding + "|", a.binding + "}" }

func (a account) Cursors(ctx context.Context) (map[string]string, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if err := a.s.settle(ctx); err != nil {
		return nil, err
	}
	out := map[string]string{}
	lower, upper := a.bounds()
	err := a.s.docs(ctx, cursorsColl, lower, upper, func(raw []byte) (bool, error) {
		var c cursorDoc
		err := json.Unmarshal(raw, &c)
		out[c.Resource] = c.Value
		return true, err
	})
	return out, err
}

func (a account) Index(ctx context.Context, keys []string) (map[string]syncread.IndexRecord, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if err := a.s.settle(ctx); err != nil {
		return nil, err
	}
	out, _, err := a.s.index(ctx, keys)
	return out, err
}

func (s *Store) index(ctx context.Context, keys []string) (map[string]syncread.IndexRecord, map[string]int64, error) {
	got, err := s.get(ctx, indexColl, keys)
	if err != nil {
		return nil, nil, err
	}
	out, revs := make(map[string]syncread.IndexRecord, len(got)), make(map[string]int64, len(got))
	for k, r := range got {
		var d indexDoc
		if err := json.Unmarshal(r.data, &d); err != nil {
			return nil, nil, err
		}
		out[k] = syncread.IndexRecord{Key: k, Kind: d.Kind, Revision: d.Revision, BodyHash: d.BodyHash, Sources: d.Sources, Updated: d.At}
		revs[k] = r.rev
	}
	return out, revs, nil
}

func (a account) OutboxAfter(ctx context.Context, kind syncrun.Kind, after int64, limit int) ([]syncrun.Row, error) {
	return a.s.OutboxAfter(ctx, kind, after, limit)
}

// OutboxAfter are the rows of kind after a sequence, oldest first, at most limit.
func (s *Store) OutboxAfter(ctx context.Context, kind syncrun.Kind, after int64, limit int) ([]syncrun.Row, error) {
	rows, _, err := s.Page(ctx, kind, after, limit, math.MaxInt)
	return rows, err
}

// Page is OutboxAfter for an answer that must not grow past size bytes by more than its last row. more: there are others.
func (s *Store) Page(ctx context.Context, kind syncrun.Kind, after int64, limit, size int) (rows []syncrun.Row, more bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return nil, false, err
	}
	err = s.docs(ctx, string(kind), seqKey(after+1), "~", func(raw []byte) (bool, error) {
		if len(rows) == limit || size <= 0 {
			more = true
			return false, nil
		}
		var d rowDoc
		if err := json.Unmarshal(raw, &d); err != nil {
			return false, err
		}
		rows = append(rows, syncrun.Row{Seq: d.Seq, Kind: kind, CanonicalKey: d.Key, Payload: syncrun.RowPayload(d.Payload), CreatedAt: d.At})
		size -= len(d.Payload)
		return true, nil
	})
	return rows, more, err
}

// merge is the record to keep when add arrives for a key stored as have, as the hub's tables merge it.
func merge(have syncread.IndexRecord, ok bool, add syncread.IndexRecord) syncread.IndexRecord {
	if !ok {
		return add
	}
	out := have
	switch syncread.Decide(have, true, add.Revision, add.BodyHash) {
	case syncread.DecideNewer:
		out.Revision, out.BodyHash = add.Revision, add.BodyHash
	case syncread.DecideSame:
		if out.BodyHash == "" {
			out.BodyHash = add.BodyHash
		}
	}
	if out.Kind == "" {
		out.Kind = add.Kind
	}
	out.Sources = syncread.MergeSources(have.Sources, add.Sources)
	return out
}

func (a account) Commit(ctx context.Context, cursors map[string]string, recs []syncread.IndexRecord, rows []syncrun.Row) error {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return err
	}
	st, stateRev, err := s.state(ctx)
	if err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Microsecond) // what the hub's tables keep of a time
	var changes []change

	// A cursor that got shorter leaves parts behind: they go in the same commit.
	stored := map[string]map[string]int64{}
	lower, upper := a.bounds()
	if len(cursors) > 0 {
		if err := s.scan(ctx, cursorsColl, lower, upper, func(r record) (bool, error) {
			b := baseOf(r.key)
			if stored[b] == nil {
				stored[b] = map[string]int64{}
			}
			stored[b][r.key] = r.rev
			return true, nil
		}); err != nil {
			return err
		}
	}
	for resource, value := range cursors {
		parts, err := cursorChanges(a.binding, resource, value, now)
		if err != nil {
			return err
		}
		left := stored[lower+resource]
		for _, c := range parts {
			c.rev = left[c.key]
			delete(left, c.key)
			changes = append(changes, c)
		}
		for key, rev := range left {
			changes = append(changes, change{coll: cursorsColl, key: key, remove: true, rev: rev})
		}
	}

	merged := map[string]syncread.IndexRecord{}
	var keys []string
	for _, r := range recs {
		if r.Key == "" {
			continue
		}
		have, ok := merged[r.Key]
		if !ok {
			keys = append(keys, r.Key)
		}
		merged[r.Key] = merge(have, ok, r)
	}
	old, revs, err := s.index(ctx, keys)
	if err != nil {
		return err
	}
	for _, k := range keys {
		have, ok := old[k]
		m := merge(have, ok, merged[k])
		m.Key, m.Updated = k, now
		c, err := indexChange(m)
		if err != nil {
			return err
		}
		c.rev = revs[k]
		changes = append(changes, c)
	}

	for _, row := range rows {
		if row.Kind != syncrun.Chat && row.Kind != syncrun.Doc {
			return errors.New("outbox: unknown kind " + string(row.Kind))
		}
		st.Seq++
		row.Seq, row.CreatedAt = st.Seq, now
		parts, err := rowChanges(row)
		if err != nil {
			return err
		}
		changes = append(changes, parts...)
	}
	return s.apply(ctx, changes, st, stateRev)
}

// Forget drops a removed account's cursors and how its runs went. What it read stays.
func (s *Store) Forget(ctx context.Context, binding string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return err
	}
	lower, upper := account{s, binding}.bounds()
	every := func(string) bool { return true }
	return errors.Join(s.removeAll(ctx, cursorsColl, lower, upper, every), s.removeAll(ctx, runsColl, binding, binding+"\x00", every))
}

// Prune removes the rows written before a time and says how many there were. Rows are in time order, so it stops at the
// first newer one.
func (s *Store) Prune(ctx context.Context, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(ctx); err != nil {
		return 0, err
	}
	n := 0
	for _, kind := range []syncrun.Kind{syncrun.Chat, syncrun.Doc} {
		var upto int64
		if err := s.docs(ctx, string(kind), "", "~", func(raw []byte) (bool, error) {
			var d struct {
				Seq int64     `json:"seq"`
				At  time.Time `json:"t"`
			}
			if err := json.Unmarshal(raw, &d); err != nil || !d.At.Before(before) {
				return false, err
			}
			upto = d.Seq
			n++
			return true, nil
		}); err != nil {
			return 0, err
		}
		if upto > 0 {
			if err := s.removeAll(ctx, string(kind), "", seqKey(upto+1), func(string) bool { return true }); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// encodeClean is encode without U+0000 in any string. The hub's tables cannot hold one (jsonb refuses it), so content
// kept with it could never go back.
func encodeClean(v any) ([]byte, error) {
	raw, err := encode(v)
	if err != nil || !bytes.Contains(raw, []byte(`\u0000`)) {
		return raw, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return nil, err
	}
	return encode(clean(tree))
}

func clean(v any) any {
	switch v := v.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "")
	case []any:
		for i := range v {
			v[i] = clean(v[i])
		}
	case map[string]any:
		for k, e := range v {
			delete(v, k)
			v[strings.ReplaceAll(k, "\x00", "")] = clean(e)
		}
	}
	return v
}
