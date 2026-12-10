package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestAssistantProfileETag(t *testing.T) {
	store := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{
		Hub:     assistant.NewBusHub(assistant.BusOptions{}),
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	const path = "/api/v1/assistant"
	request := func(method, query, validator, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+query, strings.NewReader(body)).WithContext(t.Context())
		if validator != "" {
			r.Header.Set("If-None-Match", validator)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	first := request(http.MethodGet, "", "", "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || !json.Valid(first.Body.Bytes()) || !strings.HasPrefix(tag, `W/"a1-`) {
		t.Fatalf("first read: status %d, ETag %q, body %s", first.Code, tag, first.Body)
	}
	for _, query := range []string{"", "?manager=assistant"} {
		repeat := request(http.MethodGet, query, tag, "")
		if repeat.Code != http.StatusNotModified || repeat.Body.Len() != 0 || repeat.Header().Get("ETag") != tag ||
			repeat.Header().Get("Content-Length") != "" {
			t.Fatalf("repeat %q: status %d, headers %v, body %q", query, repeat.Code, repeat.Header(), repeat.Body)
		}
	}
	save := request(http.MethodPut, "", tag, `{"notes":"Updated notes"}`)
	if save.Code != http.StatusOK || save.Header().Get("ETag") != "" {
		t.Fatalf("settings save: status %d, headers %v, body %s", save.Code, save.Header(), save.Body)
	}
	changed := request(http.MethodGet, "", tag, "")
	newTag := changed.Header().Get("ETag")
	var profile struct {
		Notes string `json:"notes"`
	}
	if err := json.Unmarshal(changed.Body.Bytes(), &profile); changed.Code != http.StatusOK ||
		!strings.HasPrefix(newTag, `W/"a1-`) || newTag == tag || err != nil || profile.Notes != "Updated notes" {
		t.Fatalf("after settings save: status %d, ETag %q (was %q), body %s", changed.Code, newTag, tag, changed.Body)
	}
	for _, query := range []string{"?view=main-runtime", "?archived=1", "?space=", "?space=health", "?tag=example", "?manager=assistant&archived=true"} {
		t.Run(query, func(t *testing.T) {
			w := request(http.MethodGet, query, "*", "")
			if w.Code != http.StatusOK || w.Header().Get("ETag") != "" || !json.Valid(w.Body.Bytes()) {
				t.Fatalf("view %s: status %d, headers %v, body %s", query, w.Code, w.Header(), w.Body)
			}
		})
	}
}
