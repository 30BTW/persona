package navprefshttp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func TestSidebarOmittedSurvivesLegacyWrites(t *testing.T) {
	store := &platformtest.MemStore{}
	service, events := navigationService(t, store)
	const pages = `{"order":["home","inbox","kb"],"shown":["home","inbox"],"hidden":["kb"],"assign":{"inbox":"work"}}`
	code, got := navigationCall(t, service, "PUT", `{"pages":`+pages+`,"sidebar_omitted":["inbox","knowledge","kb","schedules","p:example/items"]}`, roleFull)
	want := []any{"inbox", "kb", "routines", "p:example/items"}
	var original map[string]any
	if err := json.Unmarshal([]byte(pages), &original); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusOK || !reflect.DeepEqual(got["sidebar_omitted"], want) || !reflect.DeepEqual(got["pages"], original) {
		t.Fatalf("combined write: %d %v", code, got)
	}
	if sent := events.take(); len(sent) != 1 || !reflect.DeepEqual(sent[0], map[string]any{"pages": got["pages"], "sidebar_omitted": want}) {
		t.Fatalf("combined event: %v", sent)
	}
	var legacy map[string]any
	if found, err := store.Setting(t.Context(), Key, &legacy); err != nil || !found || len(legacy) != 1 || !reflect.DeepEqual(legacy["pages"], original) {
		t.Fatalf("legacy row: %v, %v", legacy, err)
	}
	before := store.Puts()
	code, got = navigationCall(t, service, "PUT", `{"pages":{"order":["tasks","home"],"shown":["tasks"],"hidden":[]}}`, roleFull)
	if code != http.StatusOK || !reflect.DeepEqual(got["sidebar_omitted"], want) || store.Puts() != before+1 {
		t.Fatalf("legacy write: %d %v, %d writes", code, got, store.Puts()-before)
	}
	updated := got["pages"].(map[string]any)
	if !reflect.DeepEqual(updated["order"], []any{"tasks", "inbox", "kb", "home"}) ||
		!reflect.DeepEqual(updated["shown"], []any{"tasks", "inbox"}) || !reflect.DeepEqual(updated["hidden"], original["hidden"]) ||
		!reflect.DeepEqual(updated["assign"], original["assign"]) {
		t.Fatalf("lost the places of pages missing from a legacy reorder: %v", updated)
	}
	if sent := events.take(); len(sent) != 1 || len(sent[0]) != 1 || !reflect.DeepEqual(sent[0]["pages"], got["pages"]) {
		t.Fatalf("legacy event: %v", sent)
	}
	if err := store.PutSetting(t.Context(), Key, map[string]string{"start": "inbox"}); err != nil {
		t.Fatal(err)
	}
	again, events := navigationService(t, store)
	if code, got = navigationCall(t, again, "GET", "", roleAnswer); code != http.StatusOK || got["start"] != "inbox" || !reflect.DeepEqual(got["sidebar_omitted"], want) {
		t.Fatalf("after older Manager replaced navigation: %d %v", code, got)
	}
	before = store.Puts()
	code, got = navigationCall(t, again, "PUT", `{"sidebar_omitted":[]}`, roleFull)
	if code != http.StatusOK || !reflect.DeepEqual(got["sidebar_omitted"], []any{}) || store.Puts() != before+1 {
		t.Fatalf("clear: %d %v", code, got)
	}
	if sent := events.take(); len(sent) != 1 || !reflect.DeepEqual(sent[0], map[string]any{"sidebar_omitted": []any{}}) {
		t.Fatalf("clear event: %v", sent)
	}
	if _, got = navigationCall(t, again, "GET", "", roleFull); !reflect.DeepEqual(got["sidebar_omitted"], []any{}) || got["start"] != "inbox" {
		t.Fatalf("read cleared mask: %v", got)
	}
}

func TestSidebarOmittedProjectionAndReadFailure(t *testing.T) {
	store := &platformtest.MemStore{}
	store.SetRaw(sidebarOmittedKey, []byte(`["settings","schedules","routines","p:example/settings"]`))
	service, events := navigationService(t, store)
	for _, method := range []string{"GET", "PUT"} {
		code, got := navigationCall(t, service, method, `{"start":"home"}`, roleFull)
		if code != http.StatusOK || !reflect.DeepEqual(got["sidebar_omitted"], []any{"settings", "routines", "p:example/settings"}) {
			t.Fatalf("%s returned %d %v", method, code, got)
		}
	}
	events.take()
	store.FailKey(sidebarOmittedKey, errors.New("read failed"))
	for _, method := range []string{"GET", "PUT"} {
		if code, _ := navigationCall(t, service, method, `{"start":"tasks"}`, roleFull); code != http.StatusServiceUnavailable {
			t.Fatalf("%s with unreadable mask: %d", method, code)
		}
	}
	if store.Puts() != 1 || len(events.take()) != 0 {
		t.Fatal("a failed read changed navigation")
	}
}

func TestSidebarOmittedRefusedWritesAreAtomic(t *testing.T) {
	store := &platformtest.MemStore{}
	service, events := navigationService(t, store)
	for _, bad := range []string{
		`{"pages":{"order":["home"]},"sidebar_omitted":[""]}`,
		`{"sidebar_omitted":["p:bad"]}`,
		`{"sidebar_enabled":["p:bad"]}`,
		`{"sidebar_omitted":["inbox"],"pages":{"hidden":[""]}}`,
	} {
		if code, got := navigationCall(t, service, "PUT", bad, roleFull); code != http.StatusBadRequest {
			t.Fatalf("invalid %s: %d %v", bad, code, got)
		}
	}
	const body = `{"start":"home","sidebar_omitted":["inbox"]}`
	if code, _ := navigationCall(t, service, "PUT", body, roleAnswer); code != http.StatusForbidden {
		t.Fatalf("answer-only write: %d", code)
	}
	store.FailPuts(errors.New("write failed"))
	if code, _ := navigationCall(t, service, "PUT", body, roleFull); code != http.StatusServiceUnavailable {
		t.Fatalf("failed write: %d", code)
	}
	if store.Puts() != 0 || len(events.take()) != 0 {
		t.Fatal("a failed write persisted or published a partial update")
	}
}

func TestAtomicSidebarEdit(t *testing.T) {
	store := &platformtest.MemStore{}
	store.SetRaw(Key, []byte(`{"pages":{"order":["inbox"],"shown":["inbox"],"hidden":[]}}`))
	store.SetRaw(sidebarOmittedKey, []byte(`["settings","knowledge","inbox"]`))
	service, events := navigationService(t, store)
	for _, step := range []struct {
		body string
		want []any
	}{
		{`{"op":"omit_page","page":"kb"}`, []any{"settings", "kb", "inbox"}},
		{`{"op":"restore_page","page":"knowledge"}`, []any{"settings", "inbox"}},
		{`{"op":"restore_page","page":"settings"}`, []any{"inbox"}},
		{`{"op":"restore_page","page":"inbox"}`, []any{}},
		{`{"op":"omit_page","page":"settings"}`, []any{"settings"}},
	} {
		code, got := navigationCall(t, service, "PATCH", step.body, roleFull)
		if code != http.StatusOK || !reflect.DeepEqual(got, map[string]any{"sidebar_omitted": step.want}) {
			t.Fatalf("%s: %d %v", step.body, code, got)
		}
		if sent := events.take(); len(sent) != 1 || !reflect.DeepEqual(sent[0], got) {
			t.Fatalf("%s event: %v", step.body, sent)
		}
	}
	before := store.Puts()
	for _, bad := range []string{`{"op":"omit_page","page":"p:bad"}`, `{"op":"restore_page","page":""}`, `{"op":"enable_page","page":""}`, `{"op":"delete","page":"inbox"}`} {
		if code, _ := navigationCall(t, service, "PATCH", bad, roleFull); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	const edit = `{"op":"omit_page","page":"home"}`
	if code, _ := navigationCall(t, service, "PATCH", edit, roleAnswer); code != http.StatusForbidden {
		t.Fatalf("answer-only edit: %d", code)
	}
	store.FailPuts(errors.New("write failed"))
	if code, _ := navigationCall(t, service, "PATCH", edit, roleFull); code != http.StatusServiceUnavailable {
		t.Fatalf("failed edit: %d", code)
	}
	if store.Puts() != before || len(events.take()) != 0 {
		t.Fatal("rejected edit persisted or published a change")
	}
}

// Built-in pages are shown by default on fresh and upgraded accounts. A list written while they were hidden by default
// only adds to the default; hiding a page, down to the last one, is kept; an empty PUT restores the default.
func TestSidebarEnabledDefaultLifecycle(t *testing.T) {
	defaults := []any{"home", "inbox", "todos", "tasks", "personal-todos", "kb", "machines", "routines", "settings"}
	for name, optedIn := range map[string]string{"fresh": "", "opted in to one": `["kb"]`, "opted in to another": `["starred","kb"]`, "reset while hidden": `[]`} {
		t.Run(name, func(t *testing.T) {
			store := &platformtest.MemStore{}
			store.SetRaw(Key, []byte(`{"start":"inbox","pages":{"order":["home","inbox","settings"],"shown":["home","inbox"],"hidden":[]}}`))
			want := defaults
			if optedIn != "" {
				store.SetRaw(sidebarOptInKey, []byte(optedIn))
			}
			if name == "opted in to another" {
				want = append(slices.Clone(defaults), "starred")
			}
			service, events := navigationService(t, store)
			code, got := navigationCall(t, service, "GET", "", roleFull)
			if code != http.StatusOK || !reflect.DeepEqual(got["sidebar_enabled"], want) || got["start"] != "inbox" {
				t.Fatalf("GET: %d %v", code, got)
			}
			left := slices.Clone(want)
			for len(left) > 0 {
				page := left[0].(string)
				left = left[1:]
				code, got = navigationCall(t, service, "PATCH", `{"op":"disable_page","page":"`+page+`"}`, roleFull)
				if code != http.StatusOK || !reflect.DeepEqual(got, map[string]any{"sidebar_enabled": left}) {
					t.Fatalf("hide %s: %d %v", page, code, got)
				}
				if sent := events.take(); len(sent) != 1 || !reflect.DeepEqual(sent[0], got) {
					t.Fatalf("hide %s event: %v", page, sent)
				}
			}
			if _, got = navigationCall(t, service, "GET", "", roleFull); !reflect.DeepEqual(got["sidebar_enabled"], []any{}) {
				t.Fatalf("all hidden: %v", got)
			}
			if _, got = navigationCall(t, service, "PATCH", `{"op":"enable_page","page":"knowledge"}`, roleFull); !reflect.DeepEqual(got["sidebar_enabled"], []any{"kb"}) {
				t.Fatalf("show one again: %v", got)
			}
			// a legacy PUT of pages changes no visibility
			events.take()
			_, got = navigationCall(t, service, "PUT", `{"pages":{"order":["home"],"shown":["home"],"hidden":[]}}`, roleFull)
			if sent := events.take(); !reflect.DeepEqual(got["sidebar_enabled"], []any{"kb"}) || len(sent) != 1 || sent[0]["sidebar_enabled"] != nil {
				t.Fatalf("legacy PUT: %v, sent %v", got, sent)
			}
			_, got = navigationCall(t, service, "PUT", `{"sidebar_enabled":[]}`, roleFull)
			if sent := events.take(); !reflect.DeepEqual(got["sidebar_enabled"], defaults) || len(sent) != 1 || !reflect.DeepEqual(sent[0], map[string]any{"sidebar_enabled": defaults}) {
				t.Fatalf("reset: %v, sent %v", got, sent)
			}
		})
	}
}

func TestConcurrentSidebarEdits(t *testing.T) {
	store := &platformtest.MemStore{}
	var writes sync.WaitGroup
	for index := range 12 {
		service, _ := navigationService(t, store)
		writes.Go(func() {
			edit := fmt.Sprintf(`{"op":"omit_page","page":"page%d"}`, index)
			if code, _ := navigationCall(t, service, "PATCH", edit, roleFull); code != http.StatusOK {
				t.Errorf("%s: %d", edit, code)
			}
		})
	}
	writes.Wait()
	service, _ := navigationService(t, store)
	_, got := navigationCall(t, service, "GET", "", roleFull)
	if keys, _ := got["sidebar_omitted"].([]any); len(keys) != 12 || got["pages"] != nil {
		t.Fatalf("concurrent edits: %v", got)
	}
}
