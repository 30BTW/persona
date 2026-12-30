package recordio

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Existing sort keys are opaque IDs, and imports and edits can arrive out of
// time order. A sort-key range or an early stop on sequence would lose records.
// Build the time index once per store in bounded pages, then request only
// revisions after the last complete round. Use only for append-only collections
// or collections retaining tombstones. Never advance the watermark on a failed page.
type Timeline[T any] struct {
	High    int64
	byKey   map[string]*T
	Ordered []*T
}

// A cold history index may span many host pages. Limit the number of
// changed records indexed in a tool call. A retry resumes after the last
// processed sequence, without ever exposing an incomplete history.
var ErrHistoryPending = errors.New("health history is still loading")

// Refresh returns the first position that changed. Normal logging only sorts
// the new tail. An undo or a backfill rebuilds the derived order from memory.
func (idx *Timeline[T]) Refresh(ctx context.Context, remaining *int, hub *ext.Hub, collection string, decode func(Record) (*T, error), compare func(*T, *T) int) (int, error) {
	changes := map[string]*T{}
	last := idx.High
	var pending error
	high, err := ScanEach(ctx, hub, wire.RecordsScanParams{
		Collection: collection, Order: "seq_asc", AfterSeq: ext.RecordSequence(idx.High), Limit: ext.RecordScanLimit,
	}, nil, func(r Record) (bool, error) {
		if remaining != nil {
			if *remaining == 0 {
				pending = ErrHistoryPending
				return false, nil
			}
			*remaining--
			last = r.Seq
		}
		row, err := decode(r)
		if row != nil {
			changes[r.Key] = row
		}
		return true, err
	})
	if err != nil {
		return 0, err
	}
	if high < idx.High {
		var fresh Timeline[T]
		_, err := fresh.Refresh(ctx, remaining, hub, collection, decode, compare)
		if err != nil && err != ErrHistoryPending {
			return 0, err
		}
		*idx = fresh
		return 0, err
	}
	if pending != nil {
		high = last
	}
	idx.High = high
	start := len(idx.Ordered)
	if len(changes) == 0 {
		return start, pending
	}
	if idx.byKey == nil {
		idx.byKey = changes
	} else {
		for key, row := range changes {
			if idx.byKey[key] != nil || start > 0 && compare(row, idx.Ordered[start-1]) < 0 {
				start = 0
			}
			idx.byKey[key] = row
		}
	}
	if start == 0 {
		changes = idx.byKey
		idx.Ordered = idx.Ordered[:0]
	}
	for _, row := range changes {
		idx.Ordered = append(idx.Ordered, row)
	}
	slices.SortFunc(idx.Ordered[start:], compare)
	return start, pending
}
