package larksync

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// runStore is one binding's part of the hub's tables, for a run. commit writes one run at once, or refuses it.
type runStore struct {
	store  larksyncwire.Store
	key    string
	commit func(ctx context.Context, cursors map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) error
}

func (r runStore) Cursors(ctx context.Context) (map[string]string, error) {
	return r.store.LarkSyncCursors(ctx, r.key)
}

func (r runStore) Index(ctx context.Context, keys []string) (map[string]syncread.IndexRecord, error) {
	got, err := r.store.LarkSyncIndex(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]syncread.IndexRecord, len(got))
	for k, rec := range got {
		out[k] = readerRecord(rec)
	}
	return out, nil
}

func (r runStore) OutboxAfter(ctx context.Context, kind syncrun.Kind, after int64, limit int) ([]syncrun.Row, error) {
	rows, err := r.store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxKind(kind), after, limit)
	return each(rows, func(o larksyncwire.OutboxRow) syncrun.Row {
		return syncrun.Row{Seq: o.Seq, Kind: syncrun.Kind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: syncrun.RowPayload(o.Payload), CreatedAt: o.CreatedAt}
	}), err
}

func (r runStore) Commit(ctx context.Context, cursors map[string]string, recs []syncread.IndexRecord, rows []syncrun.Row) error {
	err := r.commit(ctx, cursors, each(recs, hubRecord), each(rows, func(o syncrun.Row) larksyncwire.OutboxRow {
		return larksyncwire.OutboxRow{Kind: larksyncwire.OutboxKind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: larksyncwire.OutboxPayload(o.Payload)}
	}))
	if errors.Is(err, errNoBinding) || errors.Is(err, capabilitywire.ErrNotOwner) {
		return fmt.Errorf("%w: %w", syncrun.ErrRefused, err)
	}
	return err
}
