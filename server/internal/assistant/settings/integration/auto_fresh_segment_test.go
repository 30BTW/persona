package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingscatalog"
)

func TestAutoFreshSegmentSettingsAPI(t *testing.T) {
	type setting struct {
		Enabled               bool   `json:"enabled"`
		IdleMinutes           int    `json:"idle_minutes"`
		IdleMinutesDefault    int    `json:"idle_minutes_default"`
		IdleMinutesMin        int    `json:"idle_minutes_min"`
		IdleMinutesMax        int    `json:"idle_minutes_max"`
		MinCompactions        int    `json:"min_compactions"`
		MinCompactionsDefault int    `json:"min_compactions_default"`
		MinCompactionsMax     int    `json:"min_compactions_max"`
		MaxItems              int    `json:"max_items"`
		MaxItemsDefault       int    `json:"max_items_default"`
		MaxItemsMax           int    `json:"max_items_max"`
		MaxTokens             *int64 `json:"max_tokens"`
		MaxTokensDefault      *int64 `json:"max_tokens_default"`
		MaxTokensMax          int64  `json:"max_tokens_max"`
	}
	store := &platformtest.MemStore{}
	hub := newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})
	newService := func(file string) *assistant.Service {
		return assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return store },
			RepositoryConfig: file, Modules: []modapi.Module{}, Logf: t.Logf,
		})
	}
	s := newService("")
	request := func(method, body, manager, role string, want int) setting {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, manager)
		r.Header.Set(assistant.RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, body, w.Code, w.Body.String(), want)
		}
		if want != http.StatusOK {
			return setting{}
		}
		var view struct {
			Setting *setting `json:"auto_fresh_segment"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Setting == nil {
			t.Fatalf("missing setting in %s: %v", w.Body.String(), err)
		}
		return *view.Setting
	}
	get := func() setting { return request(http.MethodGet, "", "assistant", "full", http.StatusOK) }
	put := func(body string, status int) setting {
		return request(http.MethodPut, body, "assistant", "full", status)
	}
	initial := get()
	if initial.Enabled || initial.IdleMinutes != segmentrotate.DefaultIdleMinutes || initial.MinCompactions != segmentrotate.DefaultMinCompactions ||
		initial.IdleMinutes != initial.IdleMinutesDefault || initial.MinCompactions != initial.MinCompactionsDefault ||
		initial.IdleMinutesMin != segmentrotate.MinIdleMinutes || initial.IdleMinutesMax != segmentrotate.MaxIdleMinutes || initial.MinCompactionsMax != segmentrotate.MaxMinCompactions {
		t.Fatalf("wrong defaults or bounds: %+v", initial)
	}
	if initial.MaxItems != 1000 || initial.MaxItemsDefault != 1000 || initial.MaxItemsMax != 100000 ||
		initial.MaxTokens == nil || *initial.MaxTokens != 0 || initial.MaxTokensDefault == nil || *initial.MaxTokensDefault != 0 ||
		initial.MaxTokensMax != 10_000_000_000 {
		t.Errorf("missing or incorrect item/token defaults or bounds: %+v", initial)
	}
	for _, body := range []string{
		`null`, `{}`, `{"enabled":null}`, `{"enabled":"true"}`, `{"idle_minutes":0}`, `{"idle_minutes":10081}`, `{"min_compactions":1.5}`,
		`{"min_compactions":1001}`, `{"session_ids":["private-chat"]}`,
		`{"max_items":-1}`, `{"max_items":100001}`, `{"max_items":1.5}`,
		`{"max_tokens":-1}`, `{"max_tokens":10000000001}`, `{"max_tokens":1.5}`,
	} {
		put(`{"auto_fresh_segment":`+body+`}`, http.StatusBadRequest)
	}
	enable := `{"auto_fresh_segment":{"enabled":true}}`
	request(http.MethodPut, enable, "assistant", "readonly", http.StatusForbidden)
	request(http.MethodPut, enable, "another", "full", http.StatusForbidden)
	request(http.MethodPut, enable, "", "full", http.StatusBadRequest)
	if got := get(); !reflect.DeepEqual(got, initial) {
		t.Fatalf("a rejected write changed the settings: %+v", got)
	}

	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":false,"idle_minutes":45,"min_compactions":7,"max_items":0,"session_ids":["lead-a","lead-b"],"exclude_session_ids":["lead-b"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s = newService(file)
	if got := get(); got.Enabled || got.IdleMinutes != 45 || got.MinCompactions != 7 {
		t.Fatalf("file values were not read: %+v", got)
	}
	put(`{"auto_fresh_segment":{"enabled":true,"min_compactions":0}}`, http.StatusBadRequest)
	if got := put(enable, http.StatusOK); !got.Enabled || got.IdleMinutes != 45 || got.MinCompactions != 7 {
		t.Fatalf("enabling changed unseen thresholds: %+v", got)
	}
	saved := put(`{"auto_fresh_segment":{"idle_minutes":1,"min_compactions":4}}`, http.StatusOK)
	s = newService(file)
	if got := get(); !reflect.DeepEqual(got, saved) || !got.Enabled || got.IdleMinutes != 1 || got.MinCompactions != 4 || got.MaxItems != 0 {
		t.Fatalf("settings after manager restart: %+v, save returned %+v", got, saved)
	}
	custom := put(`{"auto_fresh_segment":{"max_items":100000,"max_tokens":10000000000}}`, http.StatusOK)
	if custom.MaxItems != 100000 || custom.MaxTokens == nil || *custom.MaxTokens != 10_000_000_000 || custom.IdleMinutes != 1 || custom.MinCompactions != 4 {
		t.Fatalf("valid limits did not preserve previous edits: %+v", custom)
	}
	s = newService(file)
	if got := get(); !reflect.DeepEqual(got, custom) {
		t.Fatalf("custom limits did not survive manager restart: %+v", got)
	}
	put(`{"auto_fresh_segment":{"min_compactions":0,"max_items":0,"max_tokens":0}}`, http.StatusBadRequest)
	if got := get(); !reflect.DeepEqual(got, custom) {
		t.Fatalf("rejected limits overwrote the saved settings: %+v", got)
	}
	tokenOnly := put(`{"auto_fresh_segment":{"min_compactions":0,"max_items":0}}`, http.StatusOK)
	if tokenOnly.MaxItems != 0 || tokenOnly.MaxTokens == nil || *tokenOnly.MaxTokens != 10_000_000_000 {
		t.Fatalf("a partial write lost the enabled token check: %+v", tokenOnly)
	}
	reset := put(`{"auto_fresh_segment":{"idle_minutes":30,"min_compactions":3,"max_items":1000,"max_tokens":0}}`, http.StatusOK)
	if !reset.Enabled || reset.IdleMinutes != initial.IdleMinutes || reset.MinCompactions != initial.MinCompactions ||
		reset.MaxItems != initial.MaxItems || reset.MaxTokens == nil || *reset.MaxTokens != 0 {
		t.Fatalf("restoring thresholds changed the switch or missed defaults: %+v", reset)
	}
	off := put(`{"auto_fresh_segment":{"enabled":false}}`, http.StatusOK)
	reset.Enabled = false
	if !reflect.DeepEqual(off, reset) {
		t.Fatalf("switch off lost the restored thresholds: %+v", off)
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s = newService(file)
	if got := get(); !reflect.DeepEqual(got, off) {
		t.Fatalf("saved off did not survive restart with the feature enabled in the file: %+v", got)
	}
	off.IdleMinutes = 60
	if got := put(`{"auto_fresh_segment":{"enabled":null,"idle_minutes":60}}`, http.StatusOK); !reflect.DeepEqual(got, off) {
		t.Fatalf("null should inherit saved off while allowing other edits: %+v", got)
	}
}

type rotationCatalogHub struct {
	*catalogGuardHub
	listErr error
}

func (h *rotationCatalogHub) AppCall(ctx context.Context, p assistant.AppCall) (json.RawMessage, error) {
	if p.AppID == assistantwire.AppSettings && p.Method == assistantwire.SettingsListFiltered && h.listErr != nil {
		return nil, h.listErr
	}
	return h.catalogGuardHub.AppCall(ctx, p)
}

func listPersonaSettings(t *testing.T, s *assistant.Service, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal persona_settings args: %v", err)
	}
	return s.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		Arguments: raw,
		MachineID: "server",
		SessionID: "rotation-catalog-test",
	})
}

func catalogEntryLine(output, key string) (string, bool) {
	prefix := "- " + key + " ["
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line, true
		}
	}
	return "", false
}

func catalogEntryAboutPreview(line string) (string, bool) {
	_, afterTitle, ok := strings.Cut(line, "): ")
	if !ok {
		return "", false
	}
	about, _, ok := strings.Cut(afterTitle, " [get, set]")
	if !ok {
		return "", false
	}
	return about, true
}

func TestRotationSettingsCatalogDiscoveryAndPreviews(t *testing.T) {
	const (
		autoFreshKey  = "assistant.auto_fresh_segment"
		idleRotateKey = "assistant.idle_auto_rotate"
	)
	hub := &rotationCatalogHub{catalogGuardHub: newCatalogGuardHub()}
	store := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	t.Run("common_keywords_discover_both", func(t *testing.T) {
		for _, query := range []string{"rotate", "rotation", "direction rotate", "direction rotation"} {
			res := listPersonaSettings(t, s, map[string]any{"action": "list", "query": query})
			out := toolText(res)
			if res.IsError {
				t.Fatalf("query %q errored: %s", query, out)
			}
			if _, ok := catalogEntryLine(out, autoFreshKey); !ok {
				t.Errorf("query %q missed %s in catalog output:\n%s", query, autoFreshKey, out)
			}
			if _, ok := catalogEntryLine(out, idleRotateKey); !ok {
				t.Errorf("query %q missed %s in catalog output:\n%s", query, idleRotateKey, out)
			}
		}
		// Broad single-word "direction" matches >MaxEntries settings in the real catalog:
		// auto_fresh_segment still appears, and the catalog warns that additional matches were omitted.
		dirRes := listPersonaSettings(t, s, map[string]any{"action": "list", "query": "direction"})
		dirOut := toolText(dirRes)
		if dirRes.IsError {
			t.Fatalf("query %q errored: %s", "direction", dirOut)
		}
		if _, ok := catalogEntryLine(dirOut, autoFreshKey); !ok {
			t.Errorf("query %q missed %s in catalog output:\n%s", "direction", autoFreshKey, dirOut)
		}
		truncatedNotice := i18n.T(i18n.En, "assistant-settings_tool.list_truncated")
		if !strings.Contains(dirOut, truncatedNotice) {
			t.Errorf("broad query %q expected truncation notice %q:\n%s", "direction", truncatedNotice, dirOut)
		}
	})

	t.Run("hundred_rune_preview_preserves_scope_and_session_id", func(t *testing.T) {
		res := listPersonaSettings(t, s, map[string]any{"action": "list", "query": "rotate"})
		out := toolText(res)
		if res.IsError {
			t.Fatalf("query rotate errored: %s", out)
		}
		for _, tc := range []struct {
			key      string
			required []string
		}{
			{
				key: autoFreshKey,
				required: []string{
					"Main and direction leaders",
					"auto-rotate",
					"same session_id",
					"Off by default",
				},
			},
			{
				key: idleRotateKey,
				required: []string{
					"Main only",
					"new session_id",
					"auto_fresh_segment",
					"main+leaders",
					"same session_id",
					"Off by default",
				},
			},
		} {
			line, ok := catalogEntryLine(out, tc.key)
			if !ok {
				t.Fatalf("missing %s in list output:\n%s", tc.key, out)
			}
			about, ok := catalogEntryAboutPreview(line)
			if !ok {
				t.Fatalf("could not parse About preview from %q", line)
			}
			if n := utf8.RuneCountInString(about); n > 101 {
				t.Errorf("%s preview exceeded 100-rune clip (+ellipsis): %d runes (%q)", tc.key, n, about)
			}
			for _, want := range tc.required {
				if !strings.Contains(about, want) {
					t.Errorf("%s clipped preview %q lost required detail %q", tc.key, about, want)
				}
			}
		}
	})

	t.Run("limited_search_terms", func(t *testing.T) {
		for _, tc := range []struct {
			query      string
			wantFresh  bool
			wantIdle   bool
			wantNoHits bool
		}{
			{query: "rotate session_id", wantFresh: true, wantIdle: true},
			{query: "rotate section", wantFresh: true, wantIdle: false},
			{query: "rotate archive", wantFresh: false, wantIdle: true},
			{query: "rollover", wantNoHits: true},
			{query: "rotate nonexistent_scope_token", wantNoHits: true},
		} {
			res := listPersonaSettings(t, s, map[string]any{"action": "list", "query": tc.query})
			out := toolText(res)
			if res.IsError {
				t.Fatalf("query %q errored: %s", tc.query, out)
			}
			_, hasFresh := catalogEntryLine(out, autoFreshKey)
			_, hasIdle := catalogEntryLine(out, idleRotateKey)
			if hasFresh != tc.wantFresh || hasIdle != tc.wantIdle {
				t.Errorf("query %q: auto_fresh_segment=%t (want %t), idle_auto_rotate=%t (want %t)\n%s",
					tc.query, hasFresh, tc.wantFresh, hasIdle, tc.wantIdle, out)
			}
			noMatches := i18n.T(i18n.En, "assistant-settings_tool.list_no_matches")
			if tc.wantNoHits && !strings.Contains(out, noMatches) {
				t.Errorf("query %q expected no-match notice %q, got:\n%s", tc.query, noMatches, out)
			}
		}
	})

	t.Run("incomplete_catalog_notices", func(t *testing.T) {
		truncatedNotice := i18n.T(i18n.En, "assistant-settings_tool.list_truncated")
		res := listPersonaSettings(t, s, map[string]any{"action": "list", "category": "assistant"})
		out := toolText(res)
		if res.IsError {
			t.Fatalf("category list errored: %s", out)
		}
		if rows := strings.Count(out, "\n- "); rows != settingscatalog.MaxEntries {
			t.Errorf("category assistant returned %d rows, want capped %d", rows, settingscatalog.MaxEntries)
		}
		if !strings.Contains(out, truncatedNotice) {
			t.Errorf("truncated assistant catalog missing notice %q:\n%s", truncatedNotice, out)
		}

		hub.listErr = errors.New("hub offline")
		defer func() { hub.listErr = nil }()

		hubUnavailable := i18n.T(i18n.En, "assistant-settings_tool.list_hub_unavailable")
		noMatches := i18n.T(i18n.En, "assistant-settings_tool.list_no_matches")

		partialRes := listPersonaSettings(t, s, map[string]any{"action": "list", "query": "rotate"})
		partialOut := toolText(partialRes)
		if partialRes.IsError {
			t.Fatalf("query rotate with unavailable hub errored: %s", partialOut)
		}
		if _, ok := catalogEntryLine(partialOut, autoFreshKey); !ok {
			t.Errorf("partial catalog missing %s:\n%s", autoFreshKey, partialOut)
		}
		if _, ok := catalogEntryLine(partialOut, idleRotateKey); !ok {
			t.Errorf("partial catalog missing %s:\n%s", idleRotateKey, partialOut)
		}
		if !strings.Contains(partialOut, hubUnavailable) || strings.Contains(partialOut, "hub offline") {
			t.Errorf("partial catalog should show %q without raw error:\n%s", hubUnavailable, partialOut)
		}

		missRes := listPersonaSettings(t, s, map[string]any{"action": "list", "query": "rollover"})
		missOut := toolText(missRes)
		if missRes.IsError {
			t.Fatalf("non-matching query with unavailable hub errored: %s", missOut)
		}
		if !strings.Contains(missOut, noMatches) || !strings.Contains(missOut, hubUnavailable) || strings.Contains(missOut, "hub offline") {
			t.Errorf("no-match on incomplete catalog should include %q and %q without raw error:\n%s", noMatches, hubUnavailable, missOut)
		}
	})
}
