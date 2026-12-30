package kb

import (
	"fmt"
	"maps"
	"testing"
)

func TestLocationSnapshots(t *testing.T) {
	first := cloneWhere(locations{}, 0, &indexSeg{docs: []segDoc{{name: "stable"}, {name: "changed", mod: 1}}})
	second := cloneWhere(first, 1, &indexSeg{docs: []segDoc{{name: "changed", mod: 2}, {name: "added"}}})
	third := cloneWhere(second, 2, &indexSeg{docs: []segDoc{{name: "changed", mod: 3}}})
	for i, w := range []locations{first, second, third} {
		if r, ok := w.lookup("changed"); !ok || r.mod != int64(i+1) || r.seg != int32(i) {
			t.Fatalf("snapshot %d returned %+v", i, r)
		}
		if _, ok := w.lookup("added"); ok != (i > 0) {
			t.Fatalf("addition leaked at %d", i)
		}
		all := maps.Collect(w.entries)
		count := 0
		for name, r := range w.entries {
			if got, ok := w.lookup(name); !ok || got != r {
				t.Fatalf("iteration disagrees for %q", name)
			}
			count++
		}
		if count != len(all) || count != min(i+2, 3) || all["stable"].seg != 0 {
			t.Fatalf("snapshot %d enumerated %d entries", i, count)
		}
	}
	if len(third.delta) != 2 || fmt.Sprintf("%p", first.base) != fmt.Sprintf("%p", third.base) {
		t.Fatal("append copied the base or grew the overlay for a replacement")
	}
}

func BenchmarkAppendLocationSnapshot(b *testing.B) {
	base := locations{base: make(map[string]docRef, 100000)}
	for i := range 100000 {
		base.base[fmt.Sprint(i)] = docRef{id: uint32(i)}
	}
	seg := &indexSeg{docs: []segDoc{{name: "new"}}}
	b.ReportAllocs()
	for b.Loop() {
		next := cloneWhere(base, 1, seg)
		if len(next.delta) != 1 {
			b.Fatal("unexpected overlay")
		}
	}
}
