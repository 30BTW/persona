package todolist_test

import (
	"context"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A projection keeps the four lists read last, by query and language, and lets go of all of them at the first read after
// a write, whichever list that read is of.
func TestProjectionKeepsTheListsReadLast(t *testing.T) {
	type list struct{ rows [1 << 16]byte }
	version, writes := projectionVersion("1"), uint64(1)
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(writes, 1, 1, "") })
	var projection todolist.Projection[*list]
	var built []string
	kept := map[string]weak.Pointer[list]{}
	read := func(lang i18n.Lang, queries ...string) {
		t.Helper()
		for _, query := range queries {
			if _, err := projection.Read(i18n.With(t.Context(), lang), source, query, func(context.Context) (*list, error) {
				built = append(built, string(lang)+" "+query)
				value := new(list)
				kept[string(lang)+" "+query] = weak.Make(value)
				return value, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	alive := func() (names []string) {
		runtime.GC()
		for name, pointer := range kept {
			if pointer.Value() != nil {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	for _, step := range []struct {
		what         string
		do           func()
		built, alive []string
	}{
		{"four lists in turn, twice", func() { read(i18n.En, "a", "b", "c", "d", "a", "b", "c", "d") }, []string{"en a", "en b", "en c", "en d"}, []string{"en a", "en b", "en c", "en d"}},
		{"a fifth takes the place of the one unread for longest", func() { read(i18n.En, "a", "e", "a", "c") }, []string{"en e"}, []string{"en a", "en c", "en d", "en e"}},
		{"another language is another list", func() { read(i18n.ZhHans, "a", "a"); read(i18n.En, "a") }, []string{"zh-Hans a"}, []string{"en a", "en c", "en e", "zh-Hans a"}},
		{"another program's write is found by each list's own read", func() { version = "2"; read(i18n.En, "a", "a") }, []string{"en a"}, []string{"en a", "en c", "en e", "zh-Hans a"}},
		{"a write of this process lets go of all", func() { writes++; read(i18n.En, "f", "f") }, []string{"en f"}, []string{"en f"}},
	} {
		built = nil
		step.do()
		if !slices.Equal(built, step.built) {
			t.Errorf("%s: built %q, want %q", step.what, built, step.built)
		}
		if got := alive(); !slices.Equal(got, step.alive) {
			t.Errorf("%s: keeps %q, want %q", step.what, got, step.alive)
		}
	}
	runtime.KeepAlive(&projection)
}
