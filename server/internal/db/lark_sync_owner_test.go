package db

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// changeLarkSyncOwner gives the sync to another owner in tx, under the next generation: the row's lock is what every
// write to the built-in's tables waits for.
func changeLarkSyncOwner(ctx context.Context, tx pgx.Tx, to capabilitywire.Owner) error {
	_, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, 2)
		ON CONFLICT (capability) DO UPDATE SET owner = EXCLUDED.owner, generation = capability_owners.generation + 1`,
		larksyncwire.CapabilitySync, string(to))
	return err
}

func (d *DB) larkSyncOwnerIs(t rapid.TB, ctx context.Context, to capabilitywire.Owner) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error { return changeLarkSyncOwner(ctx, tx, to) }); err != nil {
		t.Fatal(err)
	}
}

// Whatever order changes of owner, runs that began earlier, removals and prunes come in, a write lands exactly when the
// built-in has the sync under the tenure the write began with, and a refused one changes nothing.
func TestLarkSyncWritesNeedTheirTenure(t *testing.T) {
	d, ctx := openSyncTables(t), context.Background()
	rapid.Check(t, func(t *rapid.T) {
		if _, err := d.pool.Exec(ctx, `TRUNCATE capability_owners, lark_sync_cursors, lark_sync_index, lark_sync_outbox`); err != nil {
			t.Fatal(err)
		}
		// The model: every tenure there has been (the last one is now), and what the tables hold.
		tenures := []capabilitywire.Tenure{{Owner: "builtin", Generation: 1}}
		cursors, keys, rows := map[string]string{}, map[string]bool{}, 0
		n := 0
		verdict := func(held capabilitywire.Tenure, err error) bool {
			t.Helper()
			now := tenures[len(tenures)-1]
			lands := held == now && now.Owner == "builtin"
			if lands && err != nil || !lands && !errors.Is(err, capabilitywire.ErrNotOwner) {
				t.Fatalf("write under %+v while %+v has the sync: %v", held, now, err)
			}
			return lands
		}
		held := func(t *rapid.T) capabilitywire.Tenure { return rapid.SampledFrom(tenures).Draw(t, "held") }
		t.Repeat(map[string]func(*rapid.T){
			"change owner": func(t *rapid.T) {
				to := rapid.SampledFrom([]capabilitywire.Owner{"builtin", "extension"}).Draw(t, "to")
				d.larkSyncOwnerIs(t, ctx, to)
				tenures = append(tenures, capabilitywire.Tenure{Owner: to, Generation: int64(len(tenures) + 1)})
			},
			"commit": func(t *rapid.T) {
				n++
				h, res, key := held(t), rapid.SampledFrom([]string{"drive", "im:a"}).Draw(t, "resource"), fmt.Sprintf("feishu_doc:%d", n)
				err := d.CommitLarkSyncRun(ctx, h, "b", map[string]string{res: fmt.Sprint(n)}, []larksyncwire.IndexRecord{{Key: key, Kind: "doc"}},
					[]LarkSyncOutbox{{Kind: LarkSyncDoc, CanonicalKey: key, Payload: larksyncwire.OutboxPayload(`{}`)}})
				if verdict(h, err) {
					cursors[res], keys[key], rows = fmt.Sprint(n), true, rows+1
				}
			},
			"remove binding": func(t *rapid.T) {
				if h := held(t); verdict(h, d.DeleteLarkSyncCursors(ctx, h, "b")) {
					clear(cursors)
				}
			},
			"prune": func(t *rapid.T) {
				h := held(t)
				pruned, err := d.PruneLarkSyncOutbox(ctx, h, time.Now().Add(time.Hour))
				want := 0
				if verdict(h, err) {
					want, rows = rows, 0
				}
				if pruned != int64(want) {
					t.Fatalf("pruned %d rows, want %d", pruned, want)
				}
			},
			"": func(t *rapid.T) {
				if now, err := d.LarkSyncTenure(ctx); err != nil || now != tenures[len(tenures)-1] {
					t.Fatalf("tenure %+v %v, want %+v", now, err, tenures[len(tenures)-1])
				}
				got, err := d.LarkSyncCursors(ctx, "b")
				if err != nil || !maps.Equal(got, cursors) {
					t.Fatalf("cursors %v %v, want %v", got, err, cursors)
				}
				var index, outbox int
				if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM lark_sync_index), (SELECT count(*) FROM lark_sync_outbox)`).
					Scan(&index, &outbox); err != nil || index != len(keys) || outbox != rows {
					t.Fatalf("%d index and %d outbox rows (%v), want %d and %d", index, outbox, err, len(keys), rows)
				}
			},
		})
	})
}

// A change of owner and a commit that meet are one after the other, also while the sync never changed hands and its
// owner has no row yet: the change waits for a commit under way, and a commit waits for the change and is refused.
func TestLarkSyncOwnerChangeMeetsCommit(t *testing.T) {
	first := capabilitywire.FirstTenure()
	commit := func(ctx context.Context, d *DB) error {
		return d.CommitLarkSyncRun(ctx, first, "b", map[string]string{"drive": "1"}, nil, nil)
	}
	for _, stored := range []bool{false, true} {
		setup := func(t *testing.T) (*DB, context.Context) {
			d := openSyncTables(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(cancel)
			if stored {
				if err := d.CommitLarkSyncRun(ctx, first, "other", nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			return d, ctx
		}
		blocked := func(t *testing.T, ctx context.Context, d *DB, by uint32, done <-chan error) {
			t.Helper()
			for waiting := false; !waiting; {
				select {
				case err := <-done:
					t.Fatalf("it did not wait: %v", err)
				case <-time.After(5 * time.Millisecond):
				}
				if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`,
					int32(by)).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Run(fmt.Sprintf("change first, row stored %v", stored), func(t *testing.T) {
			d, ctx := setup(t)
			tx, err := d.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if err := changeLarkSyncOwner(ctx, tx, capabilitywire.OwnerExtension); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- commit(ctx, d) }()
			blocked(t, ctx, d, tx.Conn().PgConn().PID(), done)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, capabilitywire.ErrNotOwner) {
				t.Fatalf("the late commit: %v", err)
			}
			if cur, err := d.LarkSyncCursors(ctx, "b"); err != nil || len(cur) != 0 {
				t.Fatalf("the late commit wrote %v (%v)", cur, err)
			}
		})
		t.Run(fmt.Sprintf("commit first, row stored %v", stored), func(t *testing.T) {
			d, ctx := setup(t)
			inside, held, done, changed := make(chan uint32, 1), make(chan struct{}), make(chan error, 1), make(chan error, 1)
			release := sync.OnceFunc(func() { close(held) })
			defer release()
			go func() {
				done <- d.asLarkSyncOwner(ctx, first, func(tx pgx.Tx) error {
					inside <- tx.Conn().PgConn().PID()
					<-held
					_, err := tx.Exec(ctx, `INSERT INTO lark_sync_cursors (binding_key, resource, cursor) VALUES ('b', 'drive', '1')`)
					return err
				})
			}()
			var pid uint32
			select {
			case pid = <-inside:
			case err := <-done:
				t.Fatalf("the write did not begin: %v", err)
			}
			var seen int // the cursors the change finds once it has the lock
			go func() {
				changed <- pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
					if err := changeLarkSyncOwner(ctx, tx, capabilitywire.OwnerExtension); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `SELECT count(*) FROM lark_sync_cursors`).Scan(&seen)
				})
			}()
			blocked(t, ctx, d, pid, changed)
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := <-changed; err != nil || seen != 1 {
				t.Fatalf("the change saw %d cursors (%v), want the committed one", seen, err)
			}
		})
	}
}
