package httpauth

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebBootErrorsLogsScrubbedPayload(t *testing.T) {
	var logs []string
	now := time.Date(2026, 12, 27, 14, 20, 0, 0, time.UTC)
	h := newWebBootErrorHandler(
		func(*http.Request) string { return "198.51.100.10" },
		func(*http.Request) string { return "198.51.100.0/24" },
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		func() time.Time { return now },
	)

	body := `{
		"reason": "chunk_error",
		"message": "Failed loading https://hub.example.test/assets/index-abc.js?token=jd_secret123456\nBearer jd_anothersecret999",
		"asset_path": "https://hub.example.test/assets/index-abc.js?token=secret#frag",
		"page_path": "/persona/c1?token=should_strip#hash",
		"sw_state": "controlled",
		"app_version": "index-abc.js",
		"reload_attempted": true,
		"safe_ui": true
	}`
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/web-boot-errors", strings.NewReader(body))
	req.Host = "hub.example.test"
	req.Header.Set("Origin", "https://hub.example.test")
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%q", rec.Code, rec.Body.String())
	}
	if len(logs) != 1 {
		t.Fatalf("logs len = %d, want 1", len(logs))
	}
	got := logs[0]
	for _, want := range []string{
		"web-boot-error",
		"source=198.51.100.0/24",
		"reason=chunk_error",
		`page="/persona/c1"`,
		`asset="/assets/index-abc.js"`,
		`sw="controlled"`,
		`ver="index-abc.js"`,
		"reload=true",
		"safe_ui=true",
		"[redacted]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q missing %q", got, want)
		}
	}
	for _, forbidden := range []string{"jd_secret123456", "jd_anothersecret999", "should_strip", "#hash", "#frag", "\n"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("log %q leaked %q", got, forbidden)
		}
	}
}

func TestWebBootErrorsGuardsSizeOriginAndRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 20, 0, 0, time.UTC)
	var count int
	h := newWebBootErrorHandler(
		func(r *http.Request) string { return r.RemoteAddr },
		func(*http.Request) string { return "198.51.100.0/24" },
		func(string, ...any) { count++ },
		func() time.Time { return now },
	)

	// Cross-site and same-site requests refused.
	cross := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	cross.Host = "hub.example.test"
	cross.Header.Set("Origin", "https://evil.example.test")
	cross.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, cross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", rec.Code)
	}

	secCross := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	secCross.Header.Set("Sec-Fetch-Site", "cross-site")
	secCross.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, secCross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("sec-fetch cross-site status = %d, want 403", rec.Code)
	}

	secSameSite := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	secSameSite.Host = "hub.example.test"
	secSameSite.Header.Set("Origin", "https://hub.example.test")
	secSameSite.Header.Set("Sec-Fetch-Site", "same-site")
	secSameSite.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, secSameSite)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("sec-fetch same-site status = %d, want 403", rec.Code)
	}

	// Missing Origin without Sec-Fetch-Site: same-origin refused.
	noOrigin := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	noOrigin.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, noOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing origin status = %d, want 403", rec.Code)
	}

	// Missing Origin with Sec-Fetch-Site: same-origin allowed.
	sameOriginNoHeader := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	sameOriginNoHeader.RemoteAddr = "198.51.100.1:1234"
	sameOriginNoHeader.Header.Set("Sec-Fetch-Site", "same-origin")
	sameOriginNoHeader.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, sameOriginNoHeader)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("same-origin without Origin header status = %d, want 204", rec.Code)
	}

	// Disallowed Content-Type refused with 415.
	badCT := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	badCT.Host = "hub.example.test"
	badCT.Header.Set("Origin", "https://hub.example.test")
	badCT.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badCT)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("bad content-type status = %d, want 415", rec.Code)
	}

	// Oversized payload refused with 413.
	big := append([]byte(`{"reason":"boot_error","message":"`), bytes.Repeat([]byte("a"), webBootErrorMaxBytes)...)
	big = append(big, []byte(`"}`)...)
	over := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", bytes.NewReader(big))
	over.Host = "hub.example.test"
	over.Header.Set("Origin", "https://hub.example.test")
	over.Header.Set("Content-Type", "application/json")
	over.RemoteAddr = "198.51.100.2:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, over)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", rec.Code)
	}

	// Malformed JSON refused with 400.
	bad := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader("{bad"))
	bad.Host = "hub.example.test"
	bad.Header.Set("Origin", "https://hub.example.test")
	bad.Header.Set("Content-Type", "application/json")
	bad.RemoteAddr = "198.51.100.3:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed status = %d, want 400", rec.Code)
	}

	// Rate limit allows webBootErrorMaxPerWin requests per window, then returns 429.
	for i := range webBootErrorMaxPerWin {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_timeout_10s"}`))
		req.Host = "hub.example.test"
		req.Header.Set("Origin", "https://hub.example.test")
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.4:1234"
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("req %d status = %d, want 204", i, rec.Code)
		}
	}
	throttled := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_timeout_10s"}`))
	throttled.Host = "hub.example.test"
	throttled.Header.Set("Origin", "https://hub.example.test")
	throttled.Header.Set("Content-Type", "application/json")
	throttled.RemoteAddr = "198.51.100.4:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, throttled)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled status = %d, want 429", rec.Code)
	}

	// Window expiry restores quota.
	now = now.Add(webBootErrorWindow + time.Second)
	after := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_timeout_10s"}`))
	after.Host = "hub.example.test"
	after.Header.Set("Origin", "https://hub.example.test")
	after.Header.Set("Content-Type", "application/json")
	after.RemoteAddr = "198.51.100.4:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, after)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("after window status = %d, want 204", rec.Code)
	}
	if count != webBootErrorMaxPerWin+2 {
		t.Fatalf("logged count = %d, want %d", count, webBootErrorMaxPerWin+2)
	}
}

func TestWebBootErrorsKillSwitch(t *testing.T) {
	t.Setenv("PERSONA_WEB_BOOT_ERRORS_DISABLED", "1")
	var count int
	h := newWebBootErrorHandler(
		func(*http.Request) string { return "198.51.100.9" },
		func(*http.Request) string { return "198.51.100.0/24" },
		func(string, ...any) { count++ },
		time.Now,
	)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/web-boot-errors", strings.NewReader(`{"reason":"boot_error"}`))
	req.Host = "hub.example.test"
	req.Header.Set("Origin", "https://hub.example.test")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("disabled status = %d, want 204", rec.Code)
	}
	if count != 0 {
		t.Fatalf("disabled logged count = %d, want 0", count)
	}
}

func TestWebBootLimiterEvictsBoundedSources(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 20, 0, 0, time.UTC)
	lim := newWebBootLimiter(func() time.Time { return now })
	for i := range webBootErrorMaxSources + 25 {
		if !lim.allow(fmt.Sprintf("src-%d", i)) {
			t.Fatalf("source %d unexpectedly denied", i)
		}
	}
	if len(lim.buckets) > webBootErrorMaxSources {
		t.Fatalf("buckets len = %d, exceeds cap %d", len(lim.buckets), webBootErrorMaxSources)
	}
}

func TestWebBootErrorsAcceptFirstScreenStall(t *testing.T) {
	var logs []string
	h := newWebBootErrorHandler(
		func(*http.Request) string { return "198.51.100.11" },
		func(*http.Request) string { return "198.51.100.0/24" },
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		time.Now,
	)
	body := `{"reason":"first_screen_stall","phase":"ws_open_no_hello","nav_id":"nav-0123456789abcdef"}`
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/web-boot-errors", strings.NewReader(body))
	req.Host = "hub.example.test"
	req.Header.Set("Origin", "https://hub.example.test")
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%q", rec.Code, rec.Body.String())
	}
	if len(logs) != 1 {
		t.Fatalf("logs len = %d, want 1", len(logs))
	}
	for _, want := range []string{
		"reason=first_screen_stall",
		"phase=ws_open_no_hello",
		`nav="nav-0123456789abcdef"`,
	} {
		if !strings.Contains(logs[0], want) {
			t.Errorf("log %q missing %q", logs[0], want)
		}
	}
}

func TestFirstScreenStallPhaseAllowlist(t *testing.T) {
	for _, phase := range []string{"lazy_route", "ws_not_open", "ws_open_no_hello", "initial_data_pending"} {
		if got := normalizeBootPhase(phase); got != phase {
			t.Errorf("normalizeBootPhase(%q) = %q, want %q", phase, got, phase)
		}
	}
	if got := normalizeBootPhase(" WS_NOT_OPEN "); got != "ws_not_open" {
		t.Errorf("uppercase phase = %q, want ws_not_open", got)
	}
	for _, invalid := range []string{"", "ready", "ws_open", "../lazy_route", "lazy_route?token=secret"} {
		if got := normalizeBootPhase(invalid); got != "unknown" {
			t.Errorf("normalizeBootPhase(%q) = %q, want unknown", invalid, got)
		}
	}
	if got := normalizeBootReason(" FIRST_SCREEN_STALL "); got != "first_screen_stall" {
		t.Errorf("normalizeBootReason(first_screen_stall) = %q", got)
	}
}

func TestFirstScreenStallNavIDBoundary(t *testing.T) {
	valid := strings.Repeat("a", webBootErrorMaxNavIDLen)
	if got := normalizeBootNavID(valid); got != valid {
		t.Errorf("exactly %d characters rejected", webBootErrorMaxNavIDLen)
	}
	for _, invalid := range []string{
		strings.Repeat("a", webBootErrorMaxNavIDLen+1),
		"/persona/session-1",
		"nav?token=secret",
		"nav id",
		"nav\nid",
		"",
	} {
		if got := normalizeBootNavID(invalid); got != "" {
			t.Errorf("normalizeBootNavID(%q) = %q, want empty", invalid, got)
		}
	}
	if got := normalizeBootNavID("NAV-0123_abc"); got != "nav-0123_abc" {
		t.Errorf("normalized navigation id = %q", got)
	}
}
