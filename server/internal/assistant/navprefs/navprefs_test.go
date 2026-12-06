package navprefs_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
)

// KeepSections on its own: where the cards of a list that names no section go among the stored sections.
func TestKeepSections(t *testing.T) {
	card := func(id string) navprefs.OverviewPlace { return navprefs.OverviewPlace{Extension: "example", ID: id} }
	section := func(id string) navprefs.OverviewPlace { return navprefs.OverviewPlace{Section: id} }
	show := func(l []navprefs.OverviewPlace) string {
		var out []string
		for _, c := range l {
			out = append(out, c.Section+c.ID)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		stored, list []navprefs.OverviewPlace
		want         string
	}{
		{nil, []navprefs.OverviewPlace{card("a")}, "a"},
		{[]navprefs.OverviewPlace{card("a"), card("b")}, []navprefs.OverviewPlace{card("b"), card("a")}, "b a"},
		{[]navprefs.OverviewPlace{section("s"), card("a"), section("t"), card("b")}, []navprefs.OverviewPlace{card("b"), card("a"), card("c")}, "s b t a c"},
		{[]navprefs.OverviewPlace{section("s"), section("t")}, []navprefs.OverviewPlace{card("a")}, "s t a"},
		{[]navprefs.OverviewPlace{card("a"), section("s"), card("b")}, []navprefs.OverviewPlace{card("c")}, "c s"},
		{[]navprefs.OverviewPlace{section("s")}, nil, ""},
		{[]navprefs.OverviewPlace{section("s"), card("a")}, []navprefs.OverviewPlace{section("t"), card("a")}, "t a"},
	} {
		if got := show(navprefs.KeepSections(c.stored, c.list)); got != c.want {
			t.Errorf("navprefs.KeepSections(%s, %s) = %q, want %q", show(c.stored), show(c.list), got, c.want)
		}
	}
}
