package httpauth

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	webBootErrorMaxBytes    = 8 << 10 // 8 KiB cap for unauthenticated boot diagnostics
	webBootErrorWindow      = time.Minute
	webBootErrorMaxPerWin   = 10
	webBootErrorMaxSources  = 512
	webBootErrorMaxMsgRunes = 256
	webBootErrorMaxPathLen  = 200
	webBootErrorMaxMetaLen  = 64
	webBootErrorMaxNavIDLen = 64
)

type webBootErrorPayload struct {
	Reason          string `json:"reason"`
	Phase           string `json:"phase"`
	NavID           string `json:"nav_id"`
	Message         string `json:"message"`
	AssetPath       string `json:"asset_path"`
	PagePath        string `json:"page_path"`
	SWState         string `json:"sw_state"`
	AppVersion      string `json:"app_version"`
	ReloadAttempted bool   `json:"reload_attempted"`
	SafeUI          bool   `json:"safe_ui"`
}

type webBootRateBucket struct {
	count int
	until time.Time
}

type webBootLimiter struct {
	mu      sync.Mutex
	buckets map[string]webBootRateBucket
	now     func() time.Time
}

func newWebBootLimiter(now func() time.Time) *webBootLimiter {
	if now == nil {
		now = time.Now
	}
	return &webBootLimiter{buckets: make(map[string]webBootRateBucket), now: now}
}

func (l *webBootLimiter) allow(key string) bool {
	if key == "" {
		key = "unknown"
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if b, ok := l.buckets[key]; ok {
		if !now.Before(b.until) {
			l.buckets[key] = webBootRateBucket{count: 1, until: now.Add(webBootErrorWindow)}
			return true
		}
		if b.count >= webBootErrorMaxPerWin {
			return false
		}
		b.count++
		l.buckets[key] = b
		return true
	}
	if len(l.buckets) >= webBootErrorMaxSources {
		for k, b := range l.buckets {
			if !now.Before(b.until) {
				delete(l.buckets, k)
			}
		}
	}
	if len(l.buckets) >= webBootErrorMaxSources {
		var victim string
		var earliest time.Time
		for k, b := range l.buckets {
			if victim == "" || b.until.Before(earliest) {
				victim, earliest = k, b.until
			}
		}
		if victim != "" {
			delete(l.buckets, victim)
		}
	}
	l.buckets[key] = webBootRateBucket{count: 1, until: now.Add(webBootErrorWindow)}
	return true
}

// NewWebBootErrorHandler builds the unauthenticated, rate- and size-limited web boot diagnostic
// logging handler so white-screen / missing-chunk startup failures reach hub logs even before
// the JS bundle loads or authenticates.
func NewWebBootErrorHandler(
	sourceKey func(*http.Request) string,
	maskedSource func(*http.Request) string,
	logf func(format string, args ...any),
) http.Handler {
	return newWebBootErrorHandler(sourceKey, maskedSource, logf, time.Now)
}

func isWebBootErrorsDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PERSONA_WEB_BOOT_ERRORS_DISABLED"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func newWebBootErrorHandler(
	sourceKey func(*http.Request) string,
	maskedSource func(*http.Request) string,
	logf func(format string, args ...any),
	now func() time.Time,
) http.Handler {
	lim := newWebBootLimiter(now)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if isWebBootErrorsDisabled() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !sameOriginBootReport(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if !allowedBootReportContentType(r.Header.Get("Content-Type")) {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		key := "unknown"
		if sourceKey != nil {
			key = sourceKey(r)
		}
		if !lim.allow(key) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, webBootErrorMaxBytes)
		var payload webBootErrorPayload
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&payload); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		// Reject trailing garbage after the first JSON object.
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		src := "unknown"
		if maskedSource != nil {
			if s := scrubBootMeta(maskedSource(r), webBootErrorMaxMetaLen); s != "" {
				src = s
			}
		}
		reason := normalizeBootReason(payload.Reason)
		phase := normalizeBootPhase(payload.Phase)
		navID := normalizeBootNavID(payload.NavID)
		pagePath := scrubBootPath(payload.PagePath, webBootErrorMaxPathLen)
		assetPath := scrubBootPath(payload.AssetPath, webBootErrorMaxPathLen)
		swState := scrubBootMeta(payload.SWState, webBootErrorMaxMetaLen)
		appVer := scrubBootMeta(payload.AppVersion, webBootErrorMaxMetaLen)
		msg := scrubBootMessage(payload.Message, webBootErrorMaxMsgRunes)

		if logf != nil {
			logf("web-boot-error source=%s reason=%s phase=%s nav=%q page=%q asset=%q sw=%q ver=%q reload=%t safe_ui=%t msg=%q",
				src, reason, phase, navID, pagePath, assetPath, swState, appVer, payload.ReloadAttempted, payload.SafeUI, msg)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func sameOriginBootReport(r *http.Request) bool {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return site == "same-origin"
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func allowedBootReportContentType(raw string) bool {
	ct := strings.TrimSpace(raw)
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	switch strings.ToLower(ct) {
	case "application/json", "text/plain":
		return true
	default:
		return false
	}
}

func normalizeBootReason(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "boot_timeout_10s", "boot_error", "chunk_error", "resource_error", "unhandled_rejection", "manual_reset", "first_screen_stall":
		return strings.TrimSpace(strings.ToLower(raw))
	default:
		return "unknown"
	}
}

func normalizeBootPhase(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "lazy_route", "ws_not_open", "ws_open_no_hello", "initial_data_pending":
		return strings.TrimSpace(strings.ToLower(raw))
	default:
		return "unknown"
	}
}

// normalizeBootNavID accepts only the anonymous per-navigation token generated by the web client.
// Anything else is dropped rather than logged, so a report cannot smuggle a URL or free-form text.
func normalizeBootNavID(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || len(s) > webBootErrorMaxNavIDLen {
		return ""
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return ""
		}
	}
	return s
}

func scrubBootPath(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "//") {
		if u, err := url.Parse(s); err == nil {
			s = u.Path
		}
	}
	s = stripControlAndSpaces(s)
	return truncateRunes(s, maxRunes)
}

func scrubBootMeta(raw string, maxRunes int) string {
	s := stripControlAndSpaces(strings.TrimSpace(raw))
	return truncateRunes(s, maxRunes)
}

func scrubBootMessage(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, raw)
	fields := strings.Fields(cleaned)
	if len(fields) == 0 {
		return ""
	}
	out := make([]string, 0, len(fields))
	redactNext := false
	for _, tok := range fields {
		if redactNext {
			out = append(out, "[redacted]")
			redactNext = false
			continue
		}
		lower := strings.ToLower(tok)
		if lower == "bearer" || lower == "authorization:" {
			out = append(out, tok)
			redactNext = true
			continue
		}
		if looksSensitiveToken(tok, lower) {
			out = append(out, "[redacted]")
			continue
		}
		if idx := strings.IndexAny(tok, "?#"); idx >= 0 && (strings.Contains(lower, "://") || strings.HasPrefix(tok, "/")) {
			tok = tok[:idx]
		}
		out = append(out, tok)
	}
	return truncateRunes(strings.Join(out, " "), maxRunes)
}

func looksSensitiveToken(tok, lower string) bool {
	trimmed := strings.Trim(tok, `"'()[]{}<>,.;:`)
	tLower := strings.ToLower(trimmed)
	for _, prefix := range []string{"jd_", "jp_", "sk_", "ghp_", "eyj"} {
		if strings.HasPrefix(tLower, prefix) && len(trimmed) >= 8 {
			return true
		}
	}
	for _, marker := range []string{"token=", "secret=", "password=", "apikey=", "api_key=", "authorization="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func stripControlAndSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}
