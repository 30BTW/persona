package transcriptindex

import (
	"testing"
	"time"
)

type metaCacheValue struct {
	name string
}

func TestMetaCacheSnapshotsAreIndependent(t *testing.T) {
	var cache MetaCache[metaCacheValue, *int]
	cache.Metas().Put("a", metaCacheValue{name: "old"})
	cache.GoneDirs().Put("/work", time.Unix(1, 0))
	cache.Scans().Put("a", new(int))

	metas := cache.Metas().Snapshot()
	metas["b"] = metaCacheValue{name: "other"}
	dirs := cache.GoneDirs().Snapshot()
	dirs["/other"] = time.Unix(2, 0)
	scans := cache.Scans().Snapshot()
	scans["b"] = new(int)

	if cache.Metas().Len() != 1 || cache.Scans().Len() != 1 {
		t.Fatal("snapshot mutation changed the cache")
	}
	if len(cache.GoneDirs().Snapshot()) != 1 {
		t.Fatalf("gone-dir snapshot mutation changed the cache: %v", cache.GoneDirs().Snapshot())
	}
}

func TestGoneDirBookKeepsNewest(t *testing.T) {
	var dirs GoneDirBook
	old := time.Unix(10, 0)
	newer := time.Unix(20, 0)
	dirs.Put("/work", old)
	dirs.Put("/work", newer)
	dirs.Put("/work", old)
	got := dirs.Snapshot()["/work"]
	if !got.Equal(newer) {
		t.Fatalf("time = %v, want %v", got, newer)
	}
}

func TestScanBookDeleteIfMergeAndDrain(t *testing.T) {
	var scans ScanBook[*int]
	first, second := 1, 2
	scans.Put("a", &first)
	scans.Put("b", &second)

	other := new(int)
	*other = first
	if scans.DeleteIf("a", other) {
		t.Fatal("a different pointer was deleted")
	}
	if !scans.DeleteIf("a", scans.Value("a")) {
		t.Fatal("the current pointer was not deleted")
	}
	scans.MergeMissing(map[string]*int{"b": &first, "c": &second})
	if scans.Len() != 2 {
		t.Fatalf("len = %d, want 2 (existing b wins, c added)", scans.Len())
	}
	if got := scans.Value("b"); got == &first || *got != second {
		t.Fatalf("existing scan was overwritten: %+v", got)
	}
	drained := scans.Drain()
	if len(drained) != 2 || scans.Len() != 0 {
		t.Fatalf("drain returned %d and left %d", len(drained), scans.Len())
	}
	drained["d"] = &first
	if scans.Len() != 0 {
		t.Fatal("mutating the drained map changed the cache")
	}
}

func TestClearMetaAndScansLeavesGoneDirs(t *testing.T) {
	var cache MetaCache[metaCacheValue, *int]
	cache.Metas().Put("a", metaCacheValue{})
	cache.Scans().Put("a", new(int))
	cache.GoneDirs().Put("/work", time.Now())
	cache.ClearMetaAndScans()
	if cache.Metas().Len() != 0 || cache.Scans().Len() != 0 {
		t.Fatal("metas or scans remained after clear")
	}
	if len(cache.GoneDirs().Snapshot()) != 1 {
		t.Fatal("gone-directory times were cleared")
	}
}
