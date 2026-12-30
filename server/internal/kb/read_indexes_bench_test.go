package kb

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Both sides use the same files and warm metadata LRU. The linear cases
// include the full enumeration the two consumers previously requested.
func BenchmarkReadIndexes(b *testing.B) {
	s, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	for i := range 256 {
		id := fmt.Sprintf("sample-%03d", i)
		p := Project{Slug: id, Name: id, Aliases: []string{"Alias"}, Goal: strings.Repeat("notes ", 128)}
		c := Chat{ID: id, Name: id, Source: "sample", Kind: "dm", People: []string{"person"}}
		if err := writeJSON(s.path(KindProject, id, "meta.json"), p); err != nil {
			b.Fatal(err)
		}
		if err := writeJSON(s.path(KindChat, id, "meta.json"), c); err != nil {
			b.Fatal(err)
		}
	}
	settleListing(b, filepath.Join(s.Dir, KindProject))
	settleListing(b, filepath.Join(s.Dir, KindChat))
	RecallProjects(s, catalogRow)
	s.ChatByName("sample", "sample-255", "dm", sameKind)
	for _, tc := range []struct {
		name string
		run  func() int
	}{
		{"projects/linear", func() int { return len(s.Projects()) }},
		{"projects/index", func() int { return len(RecallProjects(s, catalogRow)) }},
		{"chats/linear", func() int { return len(s.Chats()) }},
		{"chats/index", func() int {
			c, _ := s.ChatByName("sample", "sample-255", "dm", sameKind)
			if c == nil {
				return 0
			}
			return 1
		}},
		{"ids/linear", func() int { ids, _ := s.scanIDs(KindChat); return len(ids) }},
		{"ids/index", func() int { return len(s.IDs(KindChat)) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if tc.run() == 0 {
					b.Fatal("empty result")
				}
			}
		})
	}
}
