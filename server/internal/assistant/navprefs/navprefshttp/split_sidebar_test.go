package navprefshttp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func TestSplitSidebarRead(t *testing.T) {
	for _, key := range []string{"todos", "personal-todos"} {
		t.Run(key, func(t *testing.T) {
			store := &platformtest.MemStore{}
			s, events := navigationWithSplit(t, store, true)
			store.SetRaw(Key, []byte(fmt.Sprintf(`{"start":"todos","tabs":["todos","tasks"],"pages":{"order":["tasks","%s","routines"],"shown":["tasks","routines"],"hidden":["%s"],"assign":{"%s":"work"},"more":false}}`, key, key, key)))
			_, got := navigationCall(t, s, "GET", "", roleFull)
			if got["sidebar_enabled"] != nil {
				t.Fatal("a place is not an opt-in")
			}
			store.SetRaw(sidebarEnabledKey, []byte(fmt.Sprintf(`["tasks","%s","routines"]`, key)))
			_, got = navigationCall(t, s, "GET", "", roleFull)
			p := got["pages"].(map[string]any)
			if got["start"] != "todos" || !reflect.DeepEqual(got["tabs"], []any{"todos", "tasks"}) || p["more"] != false ||
				!reflect.DeepEqual(p["order"], []any{"tasks", "personal-todos", "todos", "routines"}) ||
				!reflect.DeepEqual(p["hidden"], []any{"personal-todos", "todos"}) ||
				!reflect.DeepEqual(p["assign"], map[string]any{"todos": "work", "personal-todos": "work"}) ||
				len(got["sidebar_enabled"].([]any)) != 4 {
				t.Fatalf("read %v", got)
			}
			if store.Puts() != 0 || len(events.take()) != 0 {
				t.Fatal("reading migrated the preferences")
			}
			off, _ := navigationService(t, store)
			_, orig := navigationCall(t, off, "GET", "", roleFull)
			if !reflect.DeepEqual(orig["sidebar_enabled"], []any{"tasks", key, "routines"}) || !reflect.DeepEqual(orig["pages"].(map[string]any)["hidden"], []any{key}) {
				t.Fatalf("unavailable page changed legacy layout: %v", orig)
			}
		})
	}
}

func TestSplitSidebarAtomicEdits(t *testing.T) {
	store := &platformtest.MemStore{}
	s, events := navigationWithSplit(t, store, true)
	store.SetRaw(sidebarEnabledKey, []byte(`["tasks","todos","routines"]`))
	store.SetRaw(sidebarOmittedKey, []byte(`["todos"]`))
	_, initial := navigationCall(t, s, "GET", "", roleFull)
	if !reflect.DeepEqual(initial["sidebar_omitted"], []any{"todos", "personal-todos"}) {
		t.Fatalf("lost omission: %v", initial)
	}
	for _, step := range []struct {
		op, key, field string
		want           []any
	}{
		{"restore_page", "personal-todos", "sidebar_omitted", []any{}},
		{"disable_page", "personal-todos", "sidebar_enabled", []any{"tasks", "routines"}},
		{"enable_page", "todos", "sidebar_enabled", []any{"tasks", "routines", "todos", "personal-todos"}},
		{"omit_page", "personal-todos", "sidebar_omitted", []any{"personal-todos", "todos"}},
		{"restore_page", "todos", "sidebar_omitted", []any{}},
		{"disable_page", "todos", "sidebar_enabled", []any{"tasks", "routines"}},
		{"enable_page", "personal-todos", "sidebar_enabled", []any{"tasks", "routines", "personal-todos", "todos"}},
	} {
		body := fmt.Sprintf(`{"op":"%s","page":"%s"}`, step.op, step.key)
		code, got := navigationCall(t, s, "PATCH", body, roleFull)
		_, read := navigationCall(t, s, "GET", "", roleFull)
		sent := events.take()
		if code != 200 || !reflect.DeepEqual(got, map[string]any{step.field: step.want}) || !reflect.DeepEqual(read[step.field], step.want) || len(sent) != 1 || !reflect.DeepEqual(sent[0], got) {
			t.Fatalf("%s: %d response=%v read=%v sent=%v", body, code, got, read, sent)
		}
	}
	_, got := navigationCall(t, s, "PUT", `{"sidebar_enabled":[]}`, roleFull)
	if !reflect.DeepEqual(got["sidebar_enabled"], []any{}) {
		t.Fatalf("reset restored a page %v", got)
	}
}

func TestSplitSidebarPlacementRoundTrip(t *testing.T) {
	store := &platformtest.MemStore{}
	s, events := navigationWithSplit(t, store, true)
	for _, step := range []struct {
		body               string
		order, shown, more []any
		group              string
	}{
		{`{"pages":{"order":["tasks","todos","routines"],"shown":["todos"],"hidden":[],"assign":{"todos":"work"}},"sidebar_enabled":["todos"]}`, []any{"tasks", "personal-todos", "todos", "routines"}, []any{"personal-todos", "todos"}, []any{}, "work"},
		// Web dragged the current key under More, retaining the old Android slot.
		{`{"pages":{"order":["routines","tasks","todos","personal-todos"],"shown":["todos"],"hidden":["personal-todos"],"assign":{"todos":"work"}}}`, []any{"routines", "tasks", "personal-todos", "todos"}, []any{}, []any{"personal-todos", "todos"}, ""},
		// An older phone then moves the old key to the top of its own group.
		{`{"pages":{"order":["todos","routines","personal-todos","tasks"],"shown":["todos"],"hidden":["personal-todos"],"assign":{"todos":"team"}}}`, []any{"personal-todos", "todos", "routines", "tasks"}, []any{"personal-todos", "todos"}, []any{}, "team"},
	} {
		code, got := navigationCall(t, s, "PUT", step.body, roleFull)
		sent := events.take()
		_, read := navigationCall(t, s, "GET", "", roleFull)
		p := got["pages"].(map[string]any)
		if code != 200 || !reflect.DeepEqual(read, got) || len(sent) != 1 || !reflect.DeepEqual(sent[0]["pages"], p) ||
			!reflect.DeepEqual(p["order"], step.order) || !reflect.DeepEqual(p["shown"], step.shown) || !reflect.DeepEqual(p["hidden"], step.more) ||
			!reflect.DeepEqual(got["sidebar_enabled"], []any{"todos", "personal-todos"}) {
			t.Fatalf("%s: %d got=%v read=%v events=%v", step.body, code, got, read, sent)
		}
		if step.group == "" && p["assign"] != nil || step.group != "" && !reflect.DeepEqual(p["assign"], map[string]any{"personal-todos": step.group, "todos": step.group}) {
			t.Errorf("bad group %v", p)
		}
	}
}

func TestSplitSidebarRefusesPartialEdit(t *testing.T) {
	store := &platformtest.MemStore{}
	s, events := navigationWithSplit(t, store, true)
	keys := make([]string, navprefs.PagesMost-1)
	for i := range keys {
		keys[i] = fmt.Sprintf("page%d", i)
	}
	data, _ := json.Marshal(keys)
	store.SetRaw(sidebarEnabledKey, data)
	for _, role := range []string{roleAnswer, roleFull} {
		want := http.StatusBadRequest
		if role == roleAnswer {
			want = http.StatusForbidden
		}
		code, _ := navigationCall(t, s, "PATCH", `{"op":"enable_page","page":"todos"}`, role)
		if code != want || store.Puts() != 0 || len(events.take()) != 0 {
			t.Fatalf("partial edit: %s %d", role, code)
		}
	}
}

func TestSplitSidebarSingleSpellingReplacement(t *testing.T) {
	store := &platformtest.MemStore{}
	s, events := navigationWithSplit(t, store, true)
	for _, key := range []string{"personal-todos", "todos", "personal-todos"} {
		body := fmt.Sprintf(`{"pages":{"order":["%s","tasks"],"shown":["%s"],"hidden":[]}}`, key, key)
		code, got := navigationCall(t, s, "PUT", body, roleFull)
		p := got["pages"].(map[string]any)
		if code != 200 || !reflect.DeepEqual(p["shown"], []any{"personal-todos", "todos"}) ||
			got["sidebar_enabled"] != nil || len(events.take()) != 1 {
			t.Fatalf("single spelling %s: %d %v", key, code, got)
		}
	}
}
