package weeklyreview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRoleHeaderRejectsMultiValueAndMalformedHeaders(t *testing.T) {
	s, port, _ := meetingWeek(t)

	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.WeeklyReviewsRoute, s.listRoute)
	mux.HandleFunc(assistantwire.WeeklyReviewRoute, s.getRoute)
	mux.HandleFunc(assistantwire.WeeklyReviewStartRoute, s.startRoute)
	mux.HandleFunc(assistantwire.WeeklyReviewMeetingRoute, s.meetingRoute)
	mux.HandleFunc(assistantwire.WeeklyReviewSettingsRoute, s.settingsRoute)
	mux.HandleFunc(assistantwire.WeeklyReviewSettingsPutRoute, s.putSettingsRoute)

	send := func(method, path, body string, roles []string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for _, v := range roles {
			req.Header.Add(assistantwire.RoleHeader, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rejectedHeaders := []struct {
		name  string
		roles []string
	}{
		{"empty_then_watch", []string{"", "watch"}},
		{"empty_then_readonly", []string{"", "readonly"}},
		{"empty_then_assistant", []string{"", "assistant"}},
		{"full_then_watch", []string{"full", "watch"}},
		{"full_then_readonly", []string{"full", "readonly"}},
		{"full_then_assistant", []string{"full", "assistant"}},
		{"watch_then_full", []string{"watch", "full"}},
		{"readonly_then_full", []string{"readonly", "full"}},
		{"assistant_then_full", []string{"assistant", "full"}},
		{"duplicate_full", []string{"full", "full"}},
		{"duplicate_empty", []string{"", ""}},
		{"single_empty", []string{""}},
		{"single_whitespace", []string{"   "}},
		{"comma_joined", []string{"full, readonly"}},
		{"comma_joined_full", []string{"full,full"}},
		{"uppercase_full", []string{"FULL"}},
		{"mixed_case_full", []string{"Full"}},
		{"restricted_watch", []string{"watch"}},
		{"restricted_readonly", []string{"readonly"}},
		{"restricted_answer", []string{"answer"}},
		{"restricted_extension", []string{"extension"}},
	}

	writeRoutes := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"start", http.MethodPost, "/api/v1/weekly-reviews", ""},
		{"put_settings", http.MethodPut, "/api/v1/weekly-review/settings", `{"enabled":true,"weekday":1,"time":"09:00","sources":{"todos":true}}`},
		{"meeting", http.MethodPost, "/api/v1/weekly-reviews/2026-W49/meeting", `{"choice":"skip"}`},
	}

	for _, rt := range writeRoutes {
		for _, tc := range rejectedHeaders {
			t.Run(rt.name+"/reject/"+tc.name, func(t *testing.T) {
				rec := send(rt.method, rt.path, rt.body, tc.roles)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s %s roles=%q: status=%d body=%s, want 403", rt.method, rt.path, tc.roles, rec.Code, rec.Body.String())
				}
				var errBody struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody.Error == "" {
					t.Fatalf("%s %s roles=%q: unexpected error payload %q", rt.method, rt.path, tc.roles, rec.Body.String())
				}
			})
		}
	}

	if port.setting != nil {
		t.Fatalf("rejected PUT settings mutated stored setting: %s", port.setting)
	}

	// Valid single-value ("full", whitespace-trimmed " full ") and missing header remain allowed.
	allowedHeaders := []struct {
		name  string
		roles []string
	}{
		{"missing_header", nil},
		{"single_full", []string{"full"}},
		{"trimmed_full", []string{"  full\t"}},
	}
	for _, tc := range allowedHeaders {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			allowSvc, _, _ := meetingWeek(t)
			allowMux := http.NewServeMux()
			allowMux.HandleFunc(assistantwire.WeeklyReviewStartRoute, allowSvc.startRoute)
			allowMux.HandleFunc(assistantwire.WeeklyReviewMeetingRoute, allowSvc.meetingRoute)
			allowMux.HandleFunc(assistantwire.WeeklyReviewSettingsPutRoute, allowSvc.putSettingsRoute)

			doAllow := func(method, path, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				for _, v := range tc.roles {
					req.Header.Add(assistantwire.RoleHeader, v)
				}
				rec := httptest.NewRecorder()
				allowMux.ServeHTTP(rec, req)
				return rec
			}

			rec := doAllow(http.MethodPut, "/api/v1/weekly-review/settings", `{"enabled":true,"weekday":1,"time":"09:00","sources":{"todos":true}}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT settings roles=%q: status=%d body=%s, want 200", tc.roles, rec.Code, rec.Body.String())
			}
			rec = doAllow(http.MethodPost, "/api/v1/weekly-reviews/2026-W49/meeting", `{"choice":"skip"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST meeting roles=%q: status=%d body=%s, want 200", tc.roles, rec.Code, rec.Body.String())
			}
			rec = doAllow(http.MethodPost, "/api/v1/weekly-reviews", "")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("POST start roles=%q: status=%d body=%s, want 202", tc.roles, rec.Code, rec.Body.String())
			}
		})
	}
}
