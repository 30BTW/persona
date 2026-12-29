package memoryapp

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

var (
	benchRecallAllowSink   bool
	benchRecallIndexSink   *RecallTodoIndex
	benchRecallEntriesSink []Entry
	benchRecallOutcomeSink memrecall.UnifiedRecallOutcome
)

func buildBenchCollisionSources(perSource int) []SourceRead {
	entriesA := make([]wire.MemoryEntry, 0, perSource)
	entriesB := make([]wire.MemoryEntry, 0, perSource)
	for i := range perSource {
		id := fmt.Sprintf("entry-%04d", i)
		eA := wire.MemoryEntry{ID: id, Text: "source a memory rule", Domain: "work", Status: "active"}
		eB := wire.MemoryEntry{ID: id, Text: "source b memory rule", Domain: "work", Status: "active"}
		switch i % 10 {
		case 0:
			eA.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}
			eB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}
		case 1:
			eB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}
		case 2:
			eB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-missing"}}
		}
		entriesA = append(entriesA, eA)
		entriesB = append(entriesB, eB)
	}
	return []SourceRead{
		ReadSource("ext-a", "", "", "Ext A", []wire.MemoryEntriesResult{{Tagged: true, Entries: entriesA}}, nil, true, false),
		ReadSource("ext-b", "", "", "Ext B", []wire.MemoryEntriesResult{{Tagged: true, Entries: entriesB}}, nil, true, false),
	}
}

func benchTodoState(ref string) int {
	switch ref {
	case "todo-open":
		return TodoStateOpen
	case "todo-closed":
		return TodoStateClosed
	default:
		return TodoStateUnknown
	}
}

func BenchmarkRecallTodoIndexLookup(b *testing.B) {
	merged := MergeSources(buildBenchCollisionSources(250))
	idx := merged.RecallTodoIndex()
	plainOnly := NewRecallTodoIndex([]Entry{{record: wire.MemoryEntry{ID: "plain-1", Status: "active"}}})

	b.Run("NoTodoEntriesFastPath", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallAllowSink = plainOnly.Allows("ext-b", "plain-1", benchTodoState)
		}
	})
	b.Run("PlainHit", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallAllowSink = idx.Allows("ext-b", "entry-0005", benchTodoState)
		}
	})
	b.Run("CollidingTodoOpen", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallAllowSink = idx.Allows("ext-a", "entry-0000", benchTodoState)
		}
	})
	b.Run("CollidingTodoClosedReject", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallAllowSink = idx.Allows("ext-b", "entry-0000", benchTodoState)
		}
	})
	b.Run("PrefixedIDLookup", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallAllowSink = idx.Allows("ext-b", ExtensionEntryIDPrefix+"entry-0001", benchTodoState)
		}
	})
}

func BenchmarkRecallTodoGuardPaths(b *testing.B) {
	reads := buildBenchCollisionSources(250)
	merged := MergeSources(reads)
	warmIdx := merged.RecallTodoIndex()
	trustedEntries := merged.TrustedEntries()
	items := []wire.MemoryRecallItemID{
		"entry-0000", "entry-0001", "entry-0002", "entry-0003",
		"entry-0010", "entry-0011", "entry-0012", "entry-0015",
	}
	ctx := b.Context()
	todoLookup := func(_ context.Context, ref string) int { return benchTodoState(ref) }

	b.Run("WarmCachePreIndexed", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			guard := RecallTodoIndexGuard(func(context.Context) (*RecallTodoIndex, bool) {
				return warmIdx, true
			}, todoLookup)
			ok := true
			for _, id := range items {
				ok = guard(ctx, "ext-b", id) && ok
			}
			benchRecallAllowSink = ok
		}
	})
	b.Run("BuildIndexFromEntries", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			guard := RecallTodoGuard(func(context.Context) ([]Entry, bool) {
				return trustedEntries, true
			}, todoLookup)
			ok := true
			for _, id := range items {
				ok = guard(ctx, "ext-b", id) && ok
			}
			benchRecallAllowSink = ok
		}
	})
}

func BenchmarkMergeTrustedCollisionSources(b *testing.B) {
	reads := buildBenchCollisionSources(100)
	b.Run("MergeTrustedIndex", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallIndexSink = MergeTrustedIndex(reads)
		}
	})
	b.Run("MergeTrustedSources", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallEntriesSink = MergeTrustedSources(reads)
		}
	})
}

func BenchmarkUnifiedRecallTodoHotPath(b *testing.B) {
	merged := MergeSources(buildBenchCollisionSources(250))
	warmIdx := merged.RecallTodoIndex()
	caller := fakeUnifiedProviderCaller{
		extID: "ext-b",
		items: []wire.MemoryRecallItem{
			{ID: "entry-0000", Text: "blocked colliding closed todo", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "entry-0001", Text: "allowed open todo", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "entry-0002", Text: "blocked unknown todo", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "entry-0005", Text: "allowed plain note", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
		},
	}
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	scene := NewScene("", "general", nil, "")
	ctx := b.Context()
	queryAllowed := func(string, string) bool { return true }
	loadWarm := func(context.Context, Scene) (*RecallTodoIndex, bool) { return warmIdx, true }
	todoLookup := func(_ context.Context, ref string) int { return benchTodoState(ref) }

	b.Run("CheckEnabledWarmCache", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallOutcomeSink = UnifiedRecall(
				ctx, true, caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
				scene, "sess-bench", "check rollout plan", "", own, queryAllowed,
				true, loadWarm, todoLookup, nil, nil,
			)
		}
	})
	b.Run("CheckDisabledRollback", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchRecallOutcomeSink = UnifiedRecall(
				ctx, true, caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
				scene, "sess-bench", "check rollout plan", "", own, queryAllowed,
				false, loadWarm, todoLookup, nil, nil,
			)
		}
	})
}
