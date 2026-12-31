package codexhierarchy_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkAssociateHerdrSpacesCachedVsUncached(b *testing.B) {
	base := b.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		b.Fatal(err)
	}
	dirs := make([]string, 16)
	spaces := make([]codexhierarchy.HerdrSpace, 0, len(dirs))
	for i := range dirs {
		d := filepath.Join(realBase, "ws-"+string(rune('a'+i)), "sub")
		if err := os.MkdirAll(d, 0o755); err != nil {
			b.Fatal(err)
		}
		dirs[i] = d
		spaces = append(spaces, codexhierarchy.NewHerdrSpace(host.Herdr, "w-"+string(rune('a'+i)), "WS", filepath.Dir(d), "", i+1))
	}
	template := make([]proto.Session, 0, 64)
	for i := range 64 {
		template = append(template, proto.Session{
			SessionID: "s-" + string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/26))),
			Agent:     "codex",
			Status:    proto.StatusWorking,
			Cwd:       dirs[i%len(dirs)],
		})
	}
	b.Run("uncached_evalsymlinks", func(b *testing.B) {
		list := make([]proto.Session, len(template))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			copy(list, template)
			codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, nil)
		}
	})
	b.Run("cached_dir_resolver", func(b *testing.B) {
		cache := map[string]string{}
		resolve := func(p string) string {
			if r, ok := cache[p]; ok {
				return r
			}
			r, err := filepath.EvalSymlinks(p)
			if err != nil {
				r = p
			}
			cache[p] = r
			return r
		}
		warm := make([]proto.Session, len(template))
		copy(warm, template)
		codexhierarchy.AssociateHerdrSpaces(warm, spaces, realBase, resolve, nil)

		list := make([]proto.Session, len(template))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			copy(list, template)
			codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, resolve, nil)
		}
	})
}
