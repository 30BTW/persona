package archiveread

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"unsafe"

	"github.com/nwverse/persona/server/internal/proto"
)

// fleetArchive is a synthetic archive spread over several machines: one record set, and the sorted tail keys each
// machine's whole list appends (TailKeys), as the assistant manager publishes them.
type fleetArchive struct {
	records map[string]archiveRecord
	tails   [][]string
}

func newFleetArchive(machines, perMachine int) fleetArchive {
	f := fleetArchive{records: make(map[string]archiveRecord, machines*perMachine), tails: make([][]string, machines)}
	for m := range machines {
		keys := make([]string, perMachine)
		for i := range keys {
			keys[i] = RuntimeListID(fmt.Sprintf("machine-%02d", m), fmt.Sprintf("session-%05d", i))
			f.records[keys[i]] = archiveRecord{title: keys[i]}
		}
		f.tails[m] = keys
	}
	return f
}

// generation is the record set the archive publishes after a write: a new map with the same members.
func (f fleetArchive) generation() map[string]archiveRecord {
	next := make(map[string]archiveRecord, len(f.records))
	for key, rec := range f.records {
		next[key] = rec
	}
	return next
}

func fleetRow(record archiveRecord) proto.Session {
	row := proto.Session{SessionID: record.title, Title: record.title, Archived: true, State: proto.StateUnread}
	row.SetArchiveSource(&proto.ArchiveSource{Kind: proto.ArchiveSourceUser, Action: proto.ArchiveActionArchive})
	Settle(&row)
	return row
}

// cachedRowCount is how many projections the cache keeps for snapshot: zero unless it is the cached set.
func cachedRowCount(snapshot any) int {
	rowCache.RLock()
	defer rowCache.RUnlock()
	if rowCache.snapshot != snapshot {
		return 0
	}
	return len(rowCache.rows)
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// The projection cache keeps at most one record set's rows: published generations the archive has replaced, and their
// record maps, are not held alive by it. Before, eight generations of every machine's rows (plus a cloned tail) stayed
// on the heap, which pinned about a hundred MiB on a large fleet.
func TestAppendArchiveRowsRetainsOneGeneration(t *testing.T) {
	const machines, perMachine, generations = 4, 1500, 10
	fleet := newFleetArchive(machines, perMachine)
	before := liveHeap()
	var last *map[string]archiveRecord
	for range generations {
		current := fleet.generation() // a new identity per generation, as each archive write publishes
		last = &current
		for m := range machines {
			got := AppendArchiveRows(nil, &current, current, fleet.tails[m], fleetRow)
			if len(got) != perMachine || got[0].Title != fleet.tails[m][0] {
				t.Fatalf("machine %d rows = %d, first %q", m, len(got), got[0].Title)
			}
		}
	}
	retained := int64(liveHeap()) - int64(before)
	oneSet := int64(machines * perMachine * int(unsafe.Sizeof(proto.Session{})))
	t.Logf("retained %d bytes after %d generations (%.2f row sets)", retained, generations, float64(retained)/float64(oneSet))
	// One generation of rows, its map and the current record map the test holds fit well under three row sets; the
	// retained eight generations measured at more than eight.
	if retained > 3*oneSet {
		t.Fatalf("retained %d bytes after %d generations; one row set is %d bytes", retained, generations, oneSet)
	}
	runtime.KeepAlive(last)
}

// Machines that take turns reading the same record set share its projections: a call that finds every row cached
// allocates only the caller's own slice. Before, each machine's turn replaced the other's cached tail and cloned its
// keys and rows again, three allocations and two copies of the tail per read.
func TestAppendArchiveRowsAlternatingMachinesAllocateOnlyTheResult(t *testing.T) {
	const machines, perMachine = 4, maxCachedRows / 4
	fleet := newFleetArchive(machines, perMachine)
	records := fleet.generation()
	for m := range machines {
		AppendArchiveRows(nil, &records, records, fleet.tails[m], fleetRow)
	}
	turn := 0
	read := func() {
		got := AppendArchiveRows(nil, &records, records, fleet.tails[turn%machines], fleetRow)
		if len(got) != perMachine {
			t.Fatalf("rows = %d", len(got))
		}
		turn++
	}
	if allocs := testing.AllocsPerRun(40, read); allocs > 1 {
		t.Fatalf("allocations per cached read = %v, want 1 (the result)", allocs)
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	start := stats.TotalAlloc
	const reads = 40
	for range reads {
		read()
	}
	runtime.ReadMemStats(&stats)
	perRead := (stats.TotalAlloc - start) / reads
	result := uint64(perMachine) * uint64(unsafe.Sizeof(proto.Session{}))
	if perRead > result+result/4 {
		t.Fatalf("bytes per cached read = %d, result alone is %d", perRead, result)
	}
}

// A large record set beyond the cache budget is still projected whole and in order; only the cache stops growing.
func TestAppendArchiveRowsBeyondTheBudgetStaysExact(t *testing.T) {
	fleet := newFleetArchive(1, maxCachedRows+500)
	records := fleet.generation()
	listed := []proto.Session{{SessionID: "listed"}}
	for range 2 {
		got := AppendArchiveRows(listed, &records, records, fleet.tails[0], fleetRow)
		if len(got) != len(fleet.tails[0])+1 || got[0].SessionID != "listed" {
			t.Fatalf("rows = %d, first %q", len(got), got[0].SessionID)
		}
		for i, key := range fleet.tails[0] {
			if got[i+1].Title != key || !got[i+1].Archived || got[i+1].State == proto.StateUnread {
				t.Fatalf("row %d = %q archived=%v state=%v", i, got[i+1].Title, got[i+1].Archived, got[i+1].State)
			}
		}
		if cached := cachedRowCount(&records); cached != 2048 {
			t.Fatalf("cached %d rows, budget %d", cached, maxCachedRows)
		}
	}
}

// Concurrent readers of interleaved generations always get their own generation's rows.
func TestAppendArchiveRowsConcurrentGenerations(t *testing.T) {
	const machines, perMachine = 3, 200
	fleet := newFleetArchive(machines, perMachine)
	type gen struct {
		records map[string]archiveRecord
		tag     string
	}
	gens := make([]*gen, 4)
	for g := range gens {
		records := make(map[string]archiveRecord, len(fleet.records))
		tag := fmt.Sprintf("/g%d", g)
		for key := range fleet.records {
			records[key] = archiveRecord{title: key + tag}
		}
		gens[g] = &gen{records: records, tag: tag}
	}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 60 {
				g := gens[(w+i)%len(gens)]
				m := (w + i) % machines
				got := AppendArchiveRows(nil, &g.records, g.records, fleet.tails[m], fleetRow)
				for j, key := range fleet.tails[m] {
					if got[j].Title != key+g.tag {
						t.Errorf("row %d = %q, want %q", j, got[j].Title, key+g.tag)
						return
					}
				}
				got[0].Title = "caller edit" // the caller owns its rows
			}
		})
	}
	wg.Wait()
}

func BenchmarkAppendAlternatingMachines(b *testing.B) {
	const machines, perMachine = 4, 2500
	fleet := newFleetArchive(machines, perMachine)
	records := fleet.generation()
	for m := range machines {
		AppendArchiveRows(nil, &records, records, fleet.tails[m], fleetRow)
	}
	b.ReportAllocs()
	b.ResetTimer()
	turn := 0
	for b.Loop() {
		got := AppendArchiveRows(nil, &records, records, fleet.tails[turn%machines], fleetRow)
		if len(got) != perMachine {
			b.Fatal(len(got))
		}
		turn++
	}
}
