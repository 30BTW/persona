package archiveread

import (
	"reflect"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// maxCachedRows bounds the projections kept for the current record set. Rows past it are projected on every read
// instead of being kept: the cache never holds more than one bounded row set.
const maxCachedRows = 1 << 15

// rowCache holds the row projections of one record set only: the archive replaces its published set on every write,
// and a replaced set is never read again but by a reader racing that write. Keeping older sets (eight once) held each
// one's record map and a copy of every machine's rows alive, about a hundred MiB on a large fleet. Rows are keyed by
// record key, so machines taking turns on one set share it instead of replacing each other's cached tail.
var rowCache struct {
	sync.RWMutex
	snapshot any
	rows     map[string]proto.Session
}

// AppendArchiveRows appends the immutable archive snapshot's retained rows to listed. snapshot is
// a stable comparable identity replaced whenever records change. Row projections are reused only
// within that identity; the returned top-level slice and its row values belong to the caller.
func AppendArchiveRows[T any](listed []proto.Session, snapshot any, records map[string]T, keys []string, makeRow func(T) proto.Session) []proto.Session {
	if len(keys) == 0 {
		return listed
	}
	out := grow(listed, len(keys))
	if v := reflect.ValueOf(snapshot); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		// no stable identity (a nil pointer would be shared by unrelated record sets): never cached
		for _, key := range keys {
			out = append(out, makeRow(records[key]))
		}
		return out
	}
	start := len(out)
	var missing []int // positions in keys whose rows are not cached
	rowCache.RLock()
	current := rowCache.snapshot == snapshot
	for i, key := range keys {
		row, ok := rowCache.rows[key]
		if !current || !ok {
			row = proto.Session{}
			missing = append(missing, i)
		}
		out = append(out, row)
	}
	rowCache.RUnlock()
	if len(missing) == 0 {
		return out
	}
	for _, i := range missing {
		out[start+i] = makeRow(records[keys[i]])
	}
	rememberRows(snapshot, keys, missing, out[start:])
	return out
}

// grow is listed with room for n more rows, in one allocation of exactly that size when it has to move: slices.Grow
// rounds the capacity up, and under the race detector allocates the added room a second time.
func grow(listed []proto.Session, n int) []proto.Session {
	if cap(listed)-len(listed) >= n {
		return listed
	}
	out := make([]proto.Session, len(listed), len(listed)+n)
	copy(out, listed)
	return out
}

// rememberRows caches rows[i] under keys[i] for each missing i, starting over when snapshot is not the cached set and
// adding nothing past the budget.
func rememberRows(snapshot any, keys []string, missing []int, rows []proto.Session) {
	rowCache.Lock()
	defer rowCache.Unlock()
	if rowCache.snapshot != snapshot || rowCache.rows == nil {
		rowCache.snapshot, rowCache.rows = snapshot, make(map[string]proto.Session, min(len(missing), maxCachedRows))
	}
	for _, i := range missing {
		if len(rowCache.rows) >= maxCachedRows {
			return
		}
		rowCache.rows[keys[i]] = rows[i]
	}
}
