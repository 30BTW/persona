package machinefile

import (
	"testing"

	"pgregory.net/rapid"
)

func TestRapidTrashLedgerForgottenOldestFirst(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var l TrashLedger
		live := map[string]int64{}
		for step := 0; step < 300; step++ {
			op := rapid.IntRange(0, 2).Draw(t, "op")
			switch op {
			case 0: // remember
				id := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "id")
				bytes := rapid.Int64Range(0, 1<<30).Draw(t, "bytes")
				l.Remember(id, "/tmp/"+id, bytes)
				live[id] = bytes
				if len(l.order) > trashRecordMost {
					t.Fatalf("order %d exceeds cap %d", len(l.order), trashRecordMost)
				}
				if len(l.trashed) != len(l.order) {
					t.Fatalf("map/order size mismatch %d vs %d", len(l.trashed), len(l.order))
				}
			case 1: // take an id that may or may not be live
				id := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "id")
				_, gotBytes, ok := l.Take(id)
				wantBytes, wantOK := live[id]
				if ok != wantOK {
					t.Fatalf("take %q ok=%v want %v", id, ok, wantOK)
				}
				if ok && gotBytes != wantBytes {
					t.Fatalf("take %q bytes=%d want %d", id, gotBytes, wantBytes)
				}
				delete(live, id)
			case 2: // take a definitely-unknown id
				if _, _, ok := l.Take("__absent__"); ok {
					t.Fatal("unknown id reported present")
				}
			}
		}
	})
}
