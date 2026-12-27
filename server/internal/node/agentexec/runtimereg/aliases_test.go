package runtimereg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestForkLineCacheAndAliasesOf(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	valid := func(id string) bool { return id != "" && id != "bad id" }

	rootPath := write("root", `{"type":"user"}`+"\n")
	midPath := write("mid", `{"type":"user","forkedFrom":{"sessionId":"root"}}`+"\n")
	nowPath := write("now", `{"type":"user","forkedFrom":{"sessionId":"mid"}}`+"\n")
	partialPath := write("partial", `{"type":"user","forkedFrom":{"sessionId":"root"}}`) // no newline yet
	cycleAPath := write("cycleA", `{"type":"user","forkedFrom":{"sessionId":"cycleB"}}`+"\n")
	cycleBPath := write("cycleB", `{"type":"user","forkedFrom":{"sessionId":"cycleA"}}`+"\n")
	invalidPath := write("invalid", `{"type":"user","forkedFrom":{"sessionId":"bad id"}}`+"\n")

	paths := map[string]string{
		"root":    rootPath,
		"mid":     midPath,
		"now":     nowPath,
		"partial": partialPath,
		"cycleA":  cycleAPath,
		"cycleB":  cycleBPath,
		"invalid": invalidPath,
	}
	ownPath := func(id string) string { return paths[id] }

	cache := NewForkLineCache(2)
	// Nil cache and empty path return nil safely.
	if got := (*ForkLineCache)(nil).Line(nowPath, ownPath, valid); got != nil {
		t.Fatalf("nil cache returned %v", got)
	}
	if got := cache.Line("", ownPath, valid); got != nil {
		t.Fatalf("empty path returned %v", got)
	}

	// Follows newest-first fork chain and caches it.
	if got := cache.Line(nowPath, ownPath, valid); !slices.Equal(got, []string{"mid", "root"}) {
		t.Fatalf("fork line = %v, want [mid root]", got)
	}
	// Partial first line (no trailing newline) is not cached, so once finished it is read.
	if got := cache.Line(partialPath, ownPath, valid); len(got) != 0 {
		t.Fatalf("partial line = %v, want empty", got)
	}
	write("partial", `{"type":"user","forkedFrom":{"sessionId":"root"}}`+"\n")
	if got := cache.Line(partialPath, ownPath, valid); !slices.Equal(got, []string{"root"}) {
		t.Fatalf("completed partial line = %v, want [root]", got)
	}

	// Cycles terminate without infinite recursion.
	if got := cache.Line(cycleAPath, ownPath, valid); !slices.Equal(got, []string{"cycleB", "cycleA"}) {
		t.Fatalf("cycle line = %v, want [cycleB cycleA]", got)
	}
	// Invalid forkedFrom ID stops cleanly.
	if got := cache.Line(invalidPath, ownPath, valid); len(got) != 0 {
		t.Fatalf("invalid id line = %v, want empty", got)
	}

	// AliasesOf stops at own id or another listed row, then appends unique unlisted earlier IDs.
	listed := func(id string) bool { return id == "other" }
	got := AliasesOf("root", "now", []string{"before1", "other", "now", "root", "before2", "before1"}, listed, []string{"mid", "root", "ancient"})
	want := []string{"now", "mid", "before1", "before2"}
	if !slices.Equal(got, want) {
		t.Fatalf("AliasesOf = %v, want %v", got, want)
	}
	gotListed := AliasesOf("paseo-1", "mine", nil, listed, []string{"other", "behind"})
	if !slices.Equal(gotListed, []string{"mine"}) {
		t.Fatalf("AliasesOf stopped at listed row = %v, want [mine]", gotListed)
	}
}

func TestForkLineCacheEdgeCases(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// UTF-8 BOM on the first JSONL record must still resolve forkedFrom.sessionId,
	// and nil validID must accept any non-empty session ID without panicking.
	bomPath := write("bom", "\xef\xbb\xbf"+`{"type":"user","forkedFrom":{"sessionId":"parent-bom"}}`+"\n")
	if got, whole := ForkedFrom(bomPath, nil); !whole || got != "parent-bom" {
		t.Fatalf("ForkedFrom(bom, nil) = (%q, %v), want (\"parent-bom\", true)", got, whole)
	}

	// Zero-value ForkLineCache must initialize lazily, retain entries up to the default bound,
	// and handle nil ownPath/validID safely without panicking.
	var zeroCache ForkLineCache
	if got := zeroCache.Line(bomPath, nil, nil); !slices.Equal(got, []string{"parent-bom"}) {
		t.Fatalf("zeroCache.Line(bomPath, nil, nil) = %v, want [parent-bom]", got)
	}
	// Mutating the returned slice must not corrupt cached lineage.
	got := zeroCache.Line(bomPath, nil, nil)
	got[0] = "mutated"
	if again := zeroCache.Line(bomPath, nil, nil); !slices.Equal(again, []string{"parent-bom"}) {
		t.Fatalf("cached slice was mutated: got %v, want [parent-bom]", again)
	}
	if len(zeroCache.of) != 1 {
		t.Fatalf("zeroCache retained %d entries, want 1", len(zeroCache.of))
	}

	// Path-level cycle and path/ID collision: an ID whose string matches the starting path
	// must still be recorded, while revisiting the same file path terminates immediately.
	rootPath := write("same", `{"type":"user"}`+"\n")
	alias1Path := write("alias1", `{"type":"user","forkedFrom":{"sessionId":"id1"}}`+"\n")
	alias2Path := write("alias2", `{"type":"user","forkedFrom":{"sessionId":"id2"}}`+"\n")
	paths := map[string]string{
		"id1": alias2Path,
		"id2": alias1Path,
	}
	collisionPath := filepath.Join(dir, "collision.jsonl")
	rawID, err := json.Marshal(collisionPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(collisionPath, []byte(`{"type":"user","forkedFrom":{"sessionId":`+string(rawID)+`}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := NewForkLineCache(16)
	if got := cache.Line(collisionPath, func(id string) string {
		if id == collisionPath {
			return rootPath
		}
		return ""
	}, nil); !slices.Equal(got, []string{collisionPath}) {
		t.Fatalf("collision line = %v, want [%s]", got, collisionPath)
	}
	// Two distinct IDs mapping back to an already-read path terminate without re-reading.
	reads := 0
	if got := cache.Line(alias1Path, func(id string) string {
		reads++
		return paths[id]
	}, nil); !slices.Equal(got, []string{"id1", "id2"}) || reads != 2 {
		t.Fatalf("path-cycle line = %v (reads=%d), want [id1 id2] (reads=2)", got, reads)
	}

	// AliasesOf with nil listed callback must not panic.
	if got := AliasesOf("id", "t", []string{"e1", "id", "e1"}, nil, []string{"f1", "id", "f2"}); !slices.Equal(got, []string{"t", "f1", "e1"}) {
		t.Fatalf("AliasesOf with nil listed = %v, want [t f1 e1]", got)
	}
}

func TestForkLineCacheRapidProperties(t *testing.T) {
	baseDir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "nodes")
		dir, err := os.MkdirTemp(baseDir, "case-*")
		if err != nil {
			rt.Fatal(err)
		}
		ids := make([]string, n)
		paths := make(map[string]string, n)
		parentIdx := make([]int, n)
		for i := range n {
			ids[i] = "s" + string(rune('a'+i))
			parentIdx[i] = rapid.IntRange(-1, n-1).Draw(rt, "parent")
		}
		for i := range n {
			bom := ""
			if rapid.Bool().Draw(rt, "bom") {
				bom = "\xef\xbb\xbf"
			}
			body := `{"type":"user"}` + "\n"
			if parentIdx[i] >= 0 {
				body = `{"type":"user","forkedFrom":{"sessionId":"` + ids[parentIdx[i]] + `"}}` + "\n"
			}
			p := filepath.Join(dir, ids[i]+".jsonl")
			if err := os.WriteFile(p, []byte(bom+body), 0o600); err != nil {
				rt.Fatal(err)
			}
			paths[ids[i]] = p
		}
		maxCap := rapid.IntRange(0, 4).Draw(rt, "maxCap")
		var cache ForkLineCache
		cache.max = maxCap
		start := rapid.IntRange(0, n-1).Draw(rt, "start")
		got := cache.Line(paths[ids[start]], func(id string) string { return paths[id] }, nil)
		if len(got) > forkLineMost {
			rt.Fatalf("line exceeded forkLineMost: %d", len(got))
		}
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] {
				rt.Fatalf("duplicate session id %q in fork line %v", id, got)
			}
			seen[id] = true
		}
		// Cached lookup must match and respect cache capacity bound.
		got2 := cache.Line(paths[ids[start]], func(id string) string { return paths[id] }, nil)
		if !slices.Equal(got, got2) {
			rt.Fatalf("cached mismatch: %v vs %v", got, got2)
		}
		bound := maxCap
		if bound <= 0 {
			bound = 4000
		}
		if len(cache.of) > bound {
			rt.Fatalf("cache size %d exceeded bound %d", len(cache.of), bound)
		}
	})
}
