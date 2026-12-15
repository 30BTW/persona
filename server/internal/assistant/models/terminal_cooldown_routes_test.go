package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The terminal cooldown term is readable and configurable through the model-config route, bounded to [1m, 2h].
func TestTerminalCooldownRouteGetPutValidation(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newMemStoreL3()) // ModelConfigRoutes registers the cooldown routes too

	rec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/model-config/terminal-cooldown", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Cooldown        string `json:"cooldown"`
		CooldownSeconds int64  `json:"cooldown_seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Cooldown != ModelTerminalCooldownDefault.String() || got.CooldownSeconds != int64(ModelTerminalCooldownDefault/time.Second) {
		t.Fatalf("default = %+v, want 15m0s / 900", got)
	}

	put := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/model-config/terminal-cooldown", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.host.(*serviceHost).ServeHTTP(rec, r)
		return rec
	}
	if rec := put(`{"cooldown":"30m"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 30m = %d %s", rec.Code, rec.Body.String())
	}
	if d := s.terminalCooldownDuration(t.Context()); d != 30*time.Minute {
		t.Fatalf("resolved term = %s, want 30m", d)
	}
	if s.terminalCooldown.Cooldown != 30*time.Minute {
		t.Fatalf("book term = %s, want 30m", s.terminalCooldown.Cooldown)
	}
	for _, bad := range []string{`{"cooldown":"nope"}`, `{"cooldown":"10s"}`, `{"cooldown":"3h"}`, `{"cooldown":42}`} {
		if rec := put(bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d, want 400", bad, rec.Code)
		}
	}
}
