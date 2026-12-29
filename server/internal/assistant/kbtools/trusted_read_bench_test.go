package kbtools

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

var (
	benchTrustedIndexSink   *memoryapp.RecallTodoIndex
	benchTrustedEntriesSink []memoryapp.Entry
	benchTrustedOKSink      bool
)

func benchSceneCollisionReads(perSource int) []extmgr.MemorySourceRead {
	entriesA := make([]wire.MemoryEntry, 0, perSource)
	entriesB := make([]wire.MemoryEntry, 0, perSource)
	for i := range perSource {
		id := fmt.Sprintf("scene-entry-%04d", i)
		eA := wire.MemoryEntry{ID: id, Text: "scene source a note", Status: "active"}
		eB := wire.MemoryEntry{ID: id, Text: "scene source b note", Status: "active"}
		switch i % 10 {
		case 0:
			eA.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}
			eB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}
		case 1:
			eB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}
		}
		entriesA = append(entriesA, eA)
		entriesB = append(entriesB, eB)
	}
	return []extmgr.MemorySourceRead{
		{Extension: "ext-a", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: entriesA}}},
		{Extension: "ext-b", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: entriesB}}},
	}
}

func BenchmarkReadTrustedIndexWarmCache(b *testing.B) {
	reads := benchSceneCollisionReads(100)
	warmIdx := MergeProviderReads(reads).RecallTodoIndex()
	prov := &fakeSceneTrustedProvider{configured: false}
	scene := memoryapp.NewScene("", "general", nil, "").WithQuery("warehouse rollout")
	ctx := b.Context()
	loadWarm := func(context.Context) (*memoryapp.RecallTodoIndex, bool) {
		return warmIdx, true
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		benchTrustedIndexSink, benchTrustedOKSink = ReadTrustedIndex(ctx, prov, scene, loadWarm)
	}
}

func BenchmarkReadTrustedIndexSceneRead(b *testing.B) {
	prov := &fakeSceneTrustedProvider{
		configured: true,
		gen:        1,
		reads:      benchSceneCollisionReads(100),
	}
	scene := memoryapp.NewScene("", "general", nil, "").WithQuery("warehouse rollout")
	ctx := b.Context()

	b.Run("ReadTrustedIndex", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchTrustedIndexSink, benchTrustedOKSink = ReadTrustedIndex(ctx, prov, scene, nil)
		}
	})
	b.Run("ReadTrustedEntries", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			benchTrustedEntriesSink, benchTrustedOKSink = ReadTrustedEntries(ctx, prov, scene, nil)
		}
	})
}
