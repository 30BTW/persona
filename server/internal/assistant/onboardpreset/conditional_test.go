package onboardpreset_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const conditionalPath = "/api/v1/assistant/onboard-presets/conditional-apply"

type conditionalRouteStore struct {
	*memoryStore
	checks, edits int
}

func (s *conditionalRouteStore) CheckConditional(context.Context) error {
	s.checks++
	return nil
}

func (s *conditionalRouteStore) EditConditional(context.Context, []assistantwire.OnboardPresetKey,
	func(map[assistantwire.OnboardPresetKey]assistantwire.OnboardPresetValue) []assistantwire.OnboardPresetSetting) (bool, error) {
	s.edits++
	return false, nil
}

func TestConditionalRoutesRequireOwnFullDevice(t *testing.T) {
	store := &conditionalRouteStore{memoryStore: newMemoryStore(true)}
	mux := routeMux(store)
	for _, headers := range []map[string]string{
		{assistantwire.RoleHeader: "answer", assistantwire.DeviceIDHeader: "watch"},
		{assistantwire.RoleHeader: "full"},
		{assistantwire.RoleHeader: "full", assistantwire.DeviceIDHeader: "device", assistantwire.ExtensionHeader: "extension"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			response := serve(mux, method, conditionalPath, []byte(`{"changes":[]}`), headers)
			if response.Code != http.StatusForbidden {
				t.Fatalf("%s %v: status %d", method, headers, response.Code)
			}
		}
	}
	if store.checks != 0 || store.edits != 0 || store.writeCount() != 0 {
		t.Fatal("a forbidden request reached the store")
	}
}

func TestConditionalRoutesRequireAtomicStore(t *testing.T) {
	store := newMemoryStore(true)
	mux := routeMux(store)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if response := serve(mux, method, conditionalPath, []byte(`{"changes":[]}`), nil); response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, want 503", method, response.Code)
		}
	}
	if store.writeCount() != 0 {
		t.Fatal("conditional apply fell back to Put")
	}
	if response := serve(mux, http.MethodPost, applyPath, []byte(`{"preset":"daily"}`), nil); response.Code != http.StatusOK || store.writeCount() != 1 {
		t.Fatalf("old apply no longer works: %d %s", response.Code, response.Body)
	}
}

func TestConditionalRequestRequiresTypedUniqueChanges(t *testing.T) {
	const key = `"key":"assistant.autopull_idle_directions"`
	const unset = `{"kind":"unset"}`
	const on = `{"kind":"boolean","boolean":true}`
	const change = `{` + key + `,"before":` + unset + `,"after":` + on + `}`
	batch := func(changes string) string { return `{"changes":[` + changes + `]}` }
	store := &conditionalRouteStore{memoryStore: newMemoryStore(true)}
	mux := routeMux(store)
	for _, tc := range []struct{ name, body string }{
		{"missing changes", `{}`},
		{"null changes", `{"changes":null}`},
		{"null change", batch(`null`)},
		{"unknown key", batch(strings.Replace(change, "assistant.autopull_idle_directions", "modules", 1))},
		{"duplicate key", batch(change + `,` + change)},
		{"missing before", batch(`{` + key + `,"after":` + on + `}`)},
		{"missing after", batch(`{` + key + `,"before":` + unset + `}`)},
		{"null before", batch(strings.Replace(change, unset, "null", 1))},
		{"untyped boolean", batch(strings.Replace(change, on, "true", 1))},
		{"wrong kind for key", batch(strings.Replace(change, on, `{"kind":"text","text":"off"}`, 1))},
		{"unknown kind", batch(strings.Replace(change, on, `{"kind":"future"}`, 1))},
		{"unset with payload", batch(strings.Replace(change, unset, `{"kind":"unset","boolean":false}`, 1))},
		{"null boolean payload", batch(strings.Replace(change, on, `{"kind":"boolean","boolean":null}`, 1))},
		{"unknown member", batch(strings.Replace(change, on, `{"kind":"boolean","value":true}`, 1))},
		{"duplicate member", batch(strings.Replace(change, key, key+`,`+key, 1))},
		{"trailing body", batch(change) + `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if response := serve(mux, http.MethodPost, conditionalPath, []byte(tc.body), nil); response.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", response.Code, response.Body)
			}
		})
	}
	if response := serve(mux, http.MethodPost, conditionalPath, []byte(batch(change)+strings.Repeat(" ", 16<<10)), nil); response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: %d %s", response.Code, response.Body)
	}
	if store.edits != 0 || store.writeCount() != 0 {
		t.Fatal("invalid requests reached the edit path")
	}
}
