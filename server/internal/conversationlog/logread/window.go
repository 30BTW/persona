package logread

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// maxBatchRows bounds the raw payloads one database snapshot holds.
	maxBatchRows = 256
	// firstTurnBatchRows is the first batch of a read that ends at a turn: most recent turns fit in it, and the
	// batches double from there up to maxBatchRows.
	firstTurnBatchRows = 64
)

type turnWindowKey struct{}

// WithTurnWindow tells a newest-first ReadBatches below ctx that its reader keeps only the last turns page prompts and
// what follows them, so the read may end once those are loaded instead of filling its row limit. It is a hint: a store
// that ignores it returns more older rows, and the reader cuts both answers at the same line.
func WithTurnWindow(ctx context.Context, turns int) context.Context {
	return context.WithValue(ctx, turnWindowKey{}, turns)
}

// ReadBatches reads up to limit rows of (after, through] with read, in batches of whole source lines from the newest or
// the oldest end, and returns them in source order. read returns at least n rows in source order, widened to whole
// lines, or fewer when the range has no more. How the rows are split into batches never changes which rows come back.
func ReadBatches(ctx context.Context, after, through, limit int, newest bool, read func(after, through, n int) ([]logwire.Item, error)) ([]logwire.Item, error) {
	turns, _ := ctx.Value(turnWindowKey{}).(int)
	size, loaded := maxBatchRows, func([]logwire.Item) bool { return false }
	if newest && turns > 0 {
		size, loaded = firstTurnBatchRows, turnsLoaded(turns)
	}
	var batches [][]logwire.Item
	for total := 0; total < limit; size = min(2*size, maxBatchRows) {
		n := min(size, limit-total)
		batch, err := read(after, through, n)
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
		total += len(batch)
		if len(batch) < n || loaded(batch) {
			break
		}
		if newest {
			through = batch[0].Item.Seq - 1
		} else {
			after = batch[len(batch)-1].Item.Seq
		}
		if through <= after {
			break
		}
	}
	if len(batches) == 1 {
		return batches[0], nil
	}
	if newest {
		slices.Reverse(batches)
	}
	return slices.Concat(batches...), ctx.Err()
}

// turnsLoaded counts page prompts over batches that each hold older lines than the one before. It reports true once
// the turns-th prompt from the end and a line older than it are both loaded: the older line is what proves to the
// reader that its window does not start at the beginning of the conversation.
func turnsLoaded(turns int) func([]logwire.Item) bool {
	seen, first := 0, 0
	return func(batch []logwire.Item) bool {
		for _, row := range slices.Backward(batch) {
			switch {
			case seen >= turns && row.Item.Seq < first:
				return true
			case seen < turns && transcript.IsPagePrompt(row.Item):
				seen, first = seen+1, row.Item.Seq
			}
		}
		return false
	}
}
