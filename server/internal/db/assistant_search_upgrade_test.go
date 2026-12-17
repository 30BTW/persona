package db

import (
	"bytes"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Rows predating the role check can be read but are not legal UPDATE targets.
// Test a mixed conversation, a rewound cursor and another machine with the same session.
func TestSearchUpgradeWithHistoricalRoles(t *testing.T) {
	ctx := t.Context()
	before := buildOf(t, func(v int64) bool { return v < 20261128153654 }, nil)
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `
 INSERT INTO assistant_search_items (machine_id,session_id,seq,item_id,role,body,folded) VALUES
 ('a','s',1,'one','user','First','first'),
 ('a','s',2,'two','system','Old','old'),
 ('a','s',3,'three','assistant','Final','final'),
 ('a','s',3,'zz','user','Again','again'),
 ('b','s',1,'one','assistant','Other','other'),
 ('b','old',1,'old','other','Legacy','legacy');
 INSERT INTO assistant_search_cursors(machine_id,session_id,after_seq) VALUES
 ('a','s',2),('b','s',1),('b','old',1);`); err != nil {
		t.Fatal(err)
	}
	// Embedded SQL may come from a checkout with CRLF line endings.
	windows := buildOf(t, func(v int64) bool { return v <= 20261216101009 }, nil)
	f := windows["migrations/manager/20261216101009_assistant_search_incremental.sql"]
	f.Data = bytes.ReplaceAll(bytes.ReplaceAll(f.Data, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
	if err := d.migrateFrom(ctx, windows); err != nil {
		t.Fatal(err)
	}
	var prev string
	for _, r := range []struct {
		machine, session       string
		seq                    int
		id, role, body, folded string
	}{
		{"a", "s", 1, "one", "user", "First", "first"},
		{"a", "s", 2, "two", "system", "Old", "old"},
		{"a", "s", 3, "three", "assistant", "Final", "final"},
		{"a", "s", 3, "zz", "user", "Again", "again"},
		{"b", "s", 1, "one", "assistant", "Other", "other"},
		{"b", "old", 1, "old", "other", "Legacy", "legacy"},
	} {
		if r.seq == 1 {
			prev = ""
		}
		var role, body, folded, checksum, prefix string
		err := d.pool.QueryRow(ctx, `SELECT role,body,folded,checksum,prefix_hash FROM assistant_search_items
    WHERE machine_id=$1 AND session_id=$2 AND seq=$3 AND item_id=$4`, r.machine, r.session, r.seq, r.id).Scan(&role, &body, &folded, &checksum, &prefix)
		if err != nil || role != r.role || body != r.body || folded != r.folded {
			t.Fatalf("row %s changed: %v", r.id, err)
		}
		wantSum, wantPrefix := "", ""
		if r.role == "user" || r.role == "assistant" {
			wantSum = SearchRowChecksum(r.seq, r.id, r.role, r.body, r.folded)
			prev = SearchPrefixHash(prev, wantSum)
			wantPrefix = prev
		}
		if checksum != wantSum || prefix != wantPrefix {
			t.Fatalf("wrong fingerprint at %s/%s/%s", r.machine, r.session, r.id)
		}
		if r.seq == 1 {
			var cursor string
			if err := d.pool.QueryRow(ctx, `SELECT prefix_hash FROM assistant_search_cursors WHERE machine_id=$1 AND session_id=$2`, r.machine, r.session).Scan(&cursor); err != nil || cursor != wantPrefix {
				t.Errorf("incorrect cursor on %s/%s: %v", r.machine, r.session, err)
			}
		}
	}
	// A later frozen migration resets stored cursor hashes from the last raw
	// row. The reader must derive the chain from eligible rows on reopen.
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	// The rewound cursor points at an old role. Continue the chain from the
	// previous indexed row, even when reading the cursor after a restart.
	cursors, err := d.SearchCursors(ctx)
	if err != nil || len(cursors) != 3 {
		t.Fatalf("read cursors: count=%d err=%v", len(cursors), err)
	}
	want := SearchPrefixHash("", SearchRowChecksum(1, "one", "user", "First", "first"))
	for _, c := range cursors {
		if c.MachineID == "a" && (c.AfterSeq != 2 || c.PrefixHash != want) {
			t.Error("historical role reset the hash chain on resume")
		}
	}
	rows, err := d.SearchIndexRowsAfter(ctx, "a", "s", 0, "", 10)
	if err != nil || len(rows) != 3 || rows[1].ItemID != "three" {
		t.Fatalf("unexpected verification stream: count=%d err=%v", len(rows), err)
	}
	hits, err := d.SearchAssistantItems(ctx, []string{"a"}, []string{"s"}, []string{"old"}, 10)
	if err != nil || len(hits) != 0 {
		t.Errorf("historical row surfaced as an indexed message: count=%d err=%v", len(hits), err)
	}
	// A normal incremental write should persist the recovered chain.
	if err := d.PutSearchPage(ctx, "a", "s", "history", 3, rows[2].PrefixHash, rows[1:]); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := d.pool.QueryRow(ctx, `SELECT prefix_hash FROM assistant_search_cursors WHERE machine_id='a' AND session_id='s'`).Scan(&stored); err != nil || stored != rows[2].PrefixHash {
		t.Fatalf("incremental cursor was not persisted: %v", err)
	}
	_, err = d.pool.Exec(ctx, `UPDATE assistant_search_items SET body='changed' WHERE role='system'`)
	requireStorageCheckViolation(t, err, "assistant_search_items_role_check")
}

func TestSearchUpgradeRollsBackOtherViolations(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "original"
		if legacy {
			name = "fallback"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			d, err := Attach(ctx, freshDatabase(t), ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Close)
			if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < 20261128153654 }, nil)); err != nil {
				t.Fatal(err)
			}
			if legacy {
				// The historical row is first in the original pass. Retrying the
				// remaining fingerprints must still surface the independent failure.
				if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_search_items(machine_id,session_id,seq,item_id,role,body,folded)
  VALUES ('a','s',0,'old','system','Old','old')`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_search_items(machine_id,session_id,seq,item_id,role,body,folded)
  VALUES ('a','s',1,'one','user','First','first');
  ALTER TABLE assistant_search_items ADD CONSTRAINT test_search_body CHECK (body <> 'First') NOT VALID`); err != nil {
				t.Fatal(err)
			}
			err = d.migrate(ctx)
			var detail *pgconn.PgError
			if !errors.As(err, &detail) || detail.ConstraintName != "test_search_body" {
				t.Fatalf("unrelated failure was lost: %v", err)
			}
			var applied bool
			if err := d.pool.QueryRow(ctx, `SELECT to_regclass('assistant_search_stage_items') IS NOT NULL`).Scan(&applied); err != nil || applied {
				t.Fatalf("partial upgrade: %v", err)
			}
			if _, err := d.pool.Exec(ctx, `ALTER TABLE assistant_search_items DROP CONSTRAINT test_search_body`); err != nil {
				t.Fatal(err)
			}
			if err := d.migrate(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
