//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAutoFreshSegmentSettingsAPI(t *testing.T) {
	f := newFakeHub().withMachine()
	store := &memStore{}
	s := newServiceOn(t, f, store)
	request := func(method, body, manager, role string, want int) autoFreshSegmentView {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, manager)
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, body, w.Code, w.Body.String(), want)
		}
		if want != http.StatusOK {
			return autoFreshSegmentView{}
		}
		var view struct {
			Setting *autoFreshSegmentView `json:"auto_fresh_segment"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Setting == nil {
			t.Fatalf("missing setting in %s: %v", w.Body.String(), err)
		}
		return *view.Setting
	}
	get := func() autoFreshSegmentView { return request(http.MethodGet, "", "assistant", "full", http.StatusOK) }
	put := func(body string, status int) autoFreshSegmentView {
		return request(http.MethodPut, body, "assistant", "full", status)
	}
	initial := get()
	if initial.Enabled || initial.IdleMinutes != segmentrotate.DefaultIdleMinutes || initial.MinCompactions != segmentrotate.DefaultMinCompactions ||
		initial.IdleMinutes != initial.IdleMinutesDefault || initial.MinCompactions != initial.MinCompactionsDefault ||
		initial.IdleMinutesMin != segmentrotate.MinIdleMinutes || initial.IdleMinutesMax != segmentrotate.MaxIdleMinutes || initial.MinCompactionsMax != segmentrotate.MaxMinCompactions {
		t.Fatalf("wrong defaults or bounds: %+v", initial)
	}
	for _, body := range []string{
		`null`, `{}`, `{"enabled":"true"}`, `{"idle_minutes":0}`, `{"idle_minutes":10081}`, `{"min_compactions":1.5}`,
		`{"min_compactions":1001}`, `{"session_ids":["private-chat"]}`,
	} {
		put(`{"auto_fresh_segment":`+body+`}`, http.StatusBadRequest)
	}
	enable := `{"auto_fresh_segment":{"enabled":true}}`
	request(http.MethodPut, enable, "assistant", "readonly", http.StatusForbidden)
	request(http.MethodPut, enable, "another", "full", http.StatusForbidden)
	request(http.MethodPut, enable, "", "full", http.StatusBadRequest)
	if got := get(); got != initial {
		t.Fatalf("a rejected write changed the settings: %+v", got)
	}

	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":false,"idle_minutes":45,"min_compactions":7,"max_items":0,"session_ids":["lead-a","lead-b"],"exclude_session_ids":["lead-b"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.repositoryConfig = file
	if got := get(); got.Enabled || got.IdleMinutes != 45 || got.MinCompactions != 7 {
		t.Fatalf("file values were not read: %+v", got)
	}
	put(`{"auto_fresh_segment":{"enabled":true,"min_compactions":0}}`, http.StatusBadRequest)
	if got := put(enable, http.StatusOK); !got.Enabled || got.IdleMinutes != 45 || got.MinCompactions != 7 {
		t.Fatalf("enabling changed unseen thresholds: %+v", got)
	}
	saved := put(`{"auto_fresh_segment":{"idle_minutes":1,"min_compactions":4}}`, http.StatusOK)
	s = newServiceOn(t, f, store)
	s.repositoryConfig = file
	if got := get(); got != saved || !got.Enabled || got.IdleMinutes != 1 || got.MinCompactions != 4 {
		t.Fatalf("settings after manager restart: %+v, save returned %+v", got, saved)
	}
	if p := s.autoFreshSegmentPolicy(); !p.Enabled() || p.IdleMinutes() != 1 || p.MinCompactions() != 4 || p.MaxItems() != 0 ||
		!p.AllowsSession("lead-a", false, false) || p.AllowsSession("lead-b", true, true) {
		t.Fatalf("runtime policy or file filters changed: %+v", p)
	}
	reset := put(`{"auto_fresh_segment":{"idle_minutes":30,"min_compactions":3}}`, http.StatusOK)
	if !reset.Enabled || reset.IdleMinutes != initial.IdleMinutes || reset.MinCompactions != initial.MinCompactions {
		t.Fatalf("restoring thresholds changed the switch or missed defaults: %+v", reset)
	}
	put(`{"auto_fresh_segment":{"enabled":false}}`, http.StatusOK)
	if p := s.autoFreshSegmentPolicy(); p.Enabled() || p.IdleMinutes() != 30 || p.MinCompactions() != 3 {
		t.Fatalf("switch off lost the saved thresholds: %+v", p)
	}
}

func TestAutoFreshSegmentSettingsCatalogAndStaleApproval(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := t.Context()
	o := s.autoFreshSegmentSetting([]string{"get", "set"})
	if o.Key != "assistant.auto_fresh_segment" || o.Title == "" || o.Value == "" {
		t.Fatalf("missing catalog description: %+v", o.Setting)
	}
	if got, err := o.get(ctx); err != nil || got != `{"enabled":false,"idle_minutes":30,"min_compactions":3}` {
		t.Fatalf("get = %q, %v", got, err)
	}
	change, err := o.set(ctx, json.RawMessage(`{"enabled":true,"idle_minutes":60}`))
	if err != nil || change.card("en") == "" || s.autoFreshSegmentPolicy().Enabled() {
		t.Fatalf("preparing an approval changed the policy or failed: %v", err)
	}
	setSettings(t, s, func(v *Settings) { v.AutoFreshSegment = &autoFreshSegmentPatch{IdleMinutes: new(20)} })
	if _, err := change.apply(ctx); err == nil || s.autoFreshSegmentPolicy().Enabled() {
		t.Fatalf("outdated approval was applied: %v", err)
	}
	change, err = o.set(ctx, json.RawMessage(`{"enabled":true,"idle_minutes":60}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if p := s.autoFreshSegmentPolicy(); !p.Enabled() || p.IdleMinutes() != 60 {
		t.Fatalf("approved change did not reach the policy: %+v", p)
	}
}
