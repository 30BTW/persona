package record_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestRowIsTheStoredFormat(t *testing.T) {
	type field struct {
		name, tag string
		of        reflect.Type
	}
	fields := func(of reflect.Type) (out []field) {
		for f := range of.Fields() {
			out = append(out, field{f.Name, string(f.Tag), f.Type})
		}
		return out
	}
	if got, want := fields(reflect.TypeFor[recordtest.Row]()), fields(reflect.TypeFor[record.WireRow]()); !reflect.DeepEqual(got, want) {
		t.Errorf("recordtest.Row does not have the fields a record is stored with:\n%v\nwant\n%v", got, want)
	}
}

// What a test loads is what the node then has and would store, and a second load does not write over it.
func TestLoadedRowsReadBack(t *testing.T) {
	never := func(string) bool { return false }
	s := record.New(never, never)
	row := recordtest.Row{Launcher: "cl", Cwd: "/w", Tasks: []string{"a"}}
	recordtest.Put(s, "s", row)
	recordtest.Load(s, map[string]recordtest.Row{"s": {Launcher: "other", Cwd: "/other"}})
	if got := recordtest.Of(s, "s"); !reflect.DeepEqual(got, row) {
		t.Errorf("read back %+v, want %+v", got, row)
	}
	recordtest.Edit(s, "s", func(v *recordtest.Row) bool { v.Launcher = "third"; return true })
	if got := recordtest.Of(s, "s"); got.Launcher != "third" || got.Cwd != "/w" {
		t.Errorf("edited to %+v", got)
	}
	if view, ok := s.Get("s"); !ok || view.Launcher() != "third" || view.Tasks()[0] != "a" {
		t.Errorf("the node reads %+v", view)
	}
}
