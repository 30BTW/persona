package todolist_test

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A projection keeps the sixteen lists read last, by query and language, and lets go of all of them at the first read
// after a write, whichever list that read is of.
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
	sixteen := make([]string, 16)
	sixteenEn := make([]string, 16)
	for i := range sixteen {
		sixteen[i] = fmt.Sprintf("q%02d", i)
		sixteenEn[i] = "en " + sixteen[i]
	}
	afterSeventeenth := append(append([]string(nil), "en q00"), sixteenEn[2:]...)
	afterSeventeenth = append(afterSeventeenth, "en q16")
	slices.Sort(afterSeventeenth)

	afterZh := make([]string, 0, 16)
	for _, name := range afterSeventeenth {
		if name == "en q03" {
			continue
		}
		afterZh = append(afterZh, name)
	}
	afterZh = append(afterZh, "zh-Hans q00")
	slices.Sort(afterZh)

	for _, step := range []struct {
		what         string
		do           func()
		built, alive []string
	}{
		{"sixteen lists in turn, twice (no thrashing past four)", func() { read(i18n.En, sixteen...); read(i18n.En, sixteen...) }, sixteenEn, sixteenEn},
		{"a seventeenth takes the place of the one unread for longest", func() { read(i18n.En, "q00", "q16", "q00", "q02") }, []string{"en q16"}, afterSeventeenth},
		{"another language is another list", func() { read(i18n.ZhHans, "q00", "q00"); read(i18n.En, "q00") }, []string{"zh-Hans q00"}, afterZh},
		{"another program's write is found by each list's own read", func() { version = "2"; read(i18n.En, "q00", "q00") }, []string{"en q00"}, afterZh},
		{"a write of this process lets go of all", func() { writes++; read(i18n.En, "fresh", "fresh") }, []string{"en fresh"}, []string{"en fresh"}},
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
