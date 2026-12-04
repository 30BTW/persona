package assistant

import (
	"crypto/rand"
	"encoding/hex"
	"hash/maphash"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GET /api/v1/inbox?since=<cursor> (#4740, docs/protocol/protocol.md "Inbox delta"): the items added or changed since
// the list the cursor names, and the ids gone from it, instead of the whole list. On a busy hub the list held about
// 1,650 items (3.4 MB, nearly all of them done ones kept for undo) while it changed about twice a minute, one or two
// items at a time, and every app fetched all of it on each {"type":"inbox"}.
//
// The manager keeps the last lists it answered with a cursor: per item, a sum of the bytes it was listed with. A delta
// is the list now against the list then: an item whose bytes differ, or that is new, is in `items`; an id the list no
// longer has is in `removed`, whatever took it out (filed long enough ago or
// past the newest inboxListDone done, forgotten, dropped, a rollback). A list
// answered again with the same items gets the cursor it had (inboxSnapshots.note), so repeated reads by several apps
// keep the few kept lists apart. A cursor this run did not hand out, one dropped (more than inboxSnapshotsMax newer
// lists) or left unused for inboxSnapshotTTL, and one for a list of another shape (`sources`, `chain`), get the whole
// list again with a new cursor: costly once, never wrong. So does a `since` that names no list on purpose: the apps send "0" before they hold
// a cursor (an empty query value is not sent).

const (
	inboxSnapshotsMax = 16
	inboxSnapshotTTL  = time.Hour
)

// inboxShape is what a list holds besides its items' state: the connectors' items too (sources=all), and done items'
// chains cut to their newest entry (chain=last, #4742). A cursor follows only a list of its own shape.
type inboxShape struct{ all, lean, owner bool }

// inboxSnapshot is a list a cursor names: each item's sum by id, and a sum of the whole (ids and sums in order).
type inboxSnapshot struct {
	n     uint64
	shape inboxShape
	whole uint64
	items map[string]uint64
	used  time.Time
}

// inboxSnapshots are the lists kept for `since`, newest last.
type inboxSnapshots struct {
	mu    sync.Mutex
	once  sync.Once
	seed  maphash.Seed
	epoch string // this run's: a cursor of another run names nothing here
	next  uint64
	kept  []*inboxSnapshot
}

func (k *inboxSnapshots) start() {
	k.once.Do(func() {
		k.seed = maphash.MakeSeed()
		var b [6]byte
		_, _ = rand.Read(b[:])
		k.epoch = hex.EncodeToString(b[:])
	})
}

func (k *inboxSnapshots) cursor(sn *inboxSnapshot) string {
	return k.epoch + "." + strconv.FormatUint(sn.n, 10)
}

// find is the kept list cursor names for this shape, nil when none is (another run, dropped, unused too long).
func (k *inboxSnapshots) find(cursor string, shape inboxShape, now time.Time) *inboxSnapshot {
	k.start()
	epoch, num, ok := strings.Cut(cursor, ".")
	if !ok || epoch != k.epoch {
		return nil
	}
	n, err := strconv.ParseUint(num, 10, 64)
	if err != nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.expire(now)
	for _, sn := range k.kept {
		if sn.n == n && sn.shape == shape {
			return sn
		}
	}
	return nil
}

// note keeps the list answered now (ids and their bytes, in order) and returns its snapshot: one kept already with the
// same items, used again, else a new one, the oldest going past inboxSnapshotsMax.
func (k *inboxSnapshots) note(shape inboxShape, ids []string, raw [][]byte, now time.Time) *inboxSnapshot {
	k.start()
	items := make(map[string]uint64, len(ids))
	var whole maphash.Hash
	whole.SetSeed(k.seed)
	var num [8]byte
	for i, id := range ids {
		sum := maphash.Bytes(k.seed, raw[i])
		items[id] = sum
		_, _ = whole.WriteString(id)
		_ = whole.WriteByte(0)
		_, _ = whole.Write(strconv.AppendUint(num[:0], sum, 16))
		_ = whole.WriteByte(0)
	}
	sum := whole.Sum64()
	k.mu.Lock()
	defer k.mu.Unlock()
	k.expire(now)
	for _, sn := range k.kept {
		if sn.shape == shape && sn.whole == sum && len(sn.items) == len(items) {
			sn.used = now
			return sn
		}
	}
	k.next++
	sn := &inboxSnapshot{n: k.next, shape: shape, whole: sum, items: items, used: now}
	k.kept = append(k.kept, sn)
	if len(k.kept) > inboxSnapshotsMax {
		k.kept = k.kept[len(k.kept)-inboxSnapshotsMax:]
	}
	return sn
}

// expire drops the lists unused for inboxSnapshotTTL, under mu.
func (k *inboxSnapshots) expire(now time.Time) {
	keep := k.kept[:0]
	for _, sn := range k.kept {
		if now.Sub(sn.used) < inboxSnapshotTTL {
			keep = append(keep, sn)
		}
	}
	clear(k.kept[len(keep):])
	k.kept = keep
}

// writeInboxSince answers GET /api/v1/inbox?since=: the delta from the list since names, or the whole list, either with
// the cursor of the list now. Without the memo's bytes it answers the whole list as before, with no cursor (and every
// chain whole).
func (s *Service) writeInboxSince(w http.ResponseWriter, r *http.Request, shape inboxShape, since string) {
	shape.owner = fullRole(r)
	var hints inboxview.Hints
	raws, ids, asOf, ok := s.inboxListBytes(shape, true, &hints)
	if !inboxListMemoOn || !ok {
		s.writeInboxList(w, r, shape.all)
		return
	}
	if !s.projectInboxBytes(w, r, ids, hints, raws) {
		return
	}
	stored, known := s.inboxStoredSources(r.Context())
	var presence *assistantwire.InboxStoredSources
	if known {
		presence = &stored
	}
	k := &s.inbox.snapshots
	old := k.find(since, shape, asOf)
	now := k.note(shape, ids, raws, asOf)
	cursor := k.cursor(now)
	if old == nil {
		inboxview.WriteSince(w, raws, nil, cursor, false, asOf, s.inboxTriageJSON(), presence)
		return
	}
	changed, removed := inboxview.Difference(old.items, now.items, ids, raws)
	inboxview.WriteSince(w, changed, removed, cursor, true, asOf, s.inboxTriageJSON(), presence)
}
