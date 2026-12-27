package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxBodyBytes = 256 << 10

// httpHandler serves the local Unix Socket API used by macro-radar-api (assistant/gate.json is the first boundary).
func (a *app) httpHandler() http.Handler { return http.HandlerFunc(a.serveAPI) }

func (a *app) serveAPI(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r.Header.Get("Authorization")) {
		writeErr(w, http.StatusUnauthorized, "缺少或无效的本地调用令牌")
		return
	}
	st := a.getStore()
	if st == nil {
		writeErr(w, http.StatusServiceUnavailable, "扩展尚未初始化")
		return
	}

	var body []byte
	if r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		if len(raw) > maxBodyBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "请求体超过 256 KB")
			return
		}
		body = raw
	}

	path := strings.TrimSuffix(r.URL.Path, "/")
	q := r.URL.Query()
	route := r.Method + " " + path
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()

	switch {
	case route == "GET /summary":
		d := st.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"summary": summarizeData(d, cfg, now, loc),
			"config": map[string]any{
				"regions":        cfg.Regions,
				"min_importance": cfg.MinImportance,
				"remind_days":    cfg.RemindDays,
				"watch_themes":   cfg.WatchThemes,
			},
		})

	case route == "GET /events":
		days, ok := intParam(q.Get("days"), 30, 0, 365)
		if !ok {
			writeErr(w, http.StatusBadRequest, "days 必须为 0–365 的整数")
			return
		}
		minImp, ok := intParam(q.Get("min_importance"), 0, 0, 4)
		if !ok {
			writeErr(w, http.StatusBadRequest, "min_importance 必须为 0–4 的整数")
			return
		}
		if !validQueryFilter(q) {
			writeErr(w, http.StatusBadRequest, "筛选参数含非法字符或过长")
			return
		}
		f := EventFilter{
			Days:          days,
			IncludePast:   boolParam(q.Get("include_past")),
			Region:        q.Get("region"),
			Theme:         q.Get("theme"),
			Kind:          q.Get("kind"),
			MinImportance: minImp,
			WatchOnly:     boolParam(q.Get("watch_only")),
			CustomOnly:    boolParam(q.Get("custom_only")),
			Query:         q.Get("q"),
			WithArchived:  boolParam(q.Get("archived")),
		}
		items := queryEvents(st.Snapshot(), cfg, now, loc, f)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": len(items), "events": items})

	case route == "GET /releases":
		days, ok := intParam(q.Get("days"), 7, 1, 30)
		if !ok {
			writeErr(w, http.StatusBadRequest, "days 必须为 1–30 的整数")
			return
		}
		limit, ok := intParam(q.Get("limit"), 30, 1, 200)
		if !ok {
			writeErr(w, http.StatusBadRequest, "limit 必须为 1–200 的整数")
			return
		}
		if !validQueryFilter(q) {
			writeErr(w, http.StatusBadRequest, "筛选参数含非法字符或过长")
			return
		}
		items := queryEvents(st.Snapshot(), cfg, now, loc, EventFilter{
			ReleasesOnly: true,
			PastDays:     days,
			Region:       q.Get("region"),
			Theme:        q.Get("theme"),
		})
		if len(items) > limit {
			items = items[:limit]
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": len(items), "releases": items})

	case route == "GET /recurring":
		d := st.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recurring_rules": d.RecurringRules})

	case route == "GET /impact":
		month := strings.TrimSpace(q.Get("month"))
		if month != "" && !validMonth(month) {
			writeErr(w, http.StatusBadRequest, "month 必须为 YYYY-MM")
			return
		}
		if region := q.Get("region"); region != "" && !validRegionCode(region) {
			writeErr(w, http.StatusBadRequest, "region 含非法字符")
			return
		}
		d := st.Snapshot()
		monthStart := pageState{Month: month}.activeMonth(now, loc)
		evs := eventsInMonth(d, cfg, loc, monthStart, normalizeRegionCode(q.Get("region")), "", false)
		trend := buildImpactTrend(evs, loc)
		overlay := buildMarketOverlay(d.Markets, d.Events, now, loc, 35)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"month":   monthStart.Format("2006-01"),
			"trend":   trend,
			"markets": d.Markets,
			"overlay": overlay,
		})

	case route == "GET /chart":
		market := strings.TrimSpace(q.Get("market"))
		if market == "" {
			market = marketUS10Y
		}
		month := strings.TrimSpace(q.Get("month"))
		if month != "" && !validMonth(month) {
			writeErr(w, http.StatusBadRequest, "month 必须为 YYYY-MM")
			return
		}
		if !validChartMarket(market) {
			writeErr(w, http.StatusBadRequest, "未知的 market 参数")
			return
		}
		pngBytes, err := renderAnnotatedChartPNG(market, month, st.Snapshot(), now, loc)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, a.sanitizeError(err.Error()))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Chart-CJK", strconv.FormatBool(loadFonts().hasCJK))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pngBytes)

	case route == "POST /sync":
		added, updated, stats := a.syncNow(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"added":   added,
			"updated": updated,
			"sources": stats,
		})

	case route == "POST /events":
		var in CustomEventInput
		if err := decodeStrict(body, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		ev, err := st.UpsertEvent(in)
		if err != nil {
			a.writeStoreErr(w, err)
			return
		}
		a.notifyUpdated()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev})

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/events/") && strings.HasSuffix(path, "/archive"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/events/"), "/archive")
		if id == "" || strings.Contains(id, "/") {
			writeErr(w, http.StatusBadRequest, "无效的事件 ID")
			return
		}
		ev, err := st.MutateEvent(id, func(e *Event) { e.Archived = true })
		if err != nil {
			a.writeStoreErr(w, err)
			return
		}
		a.notifyUpdated()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev})

	case route == "POST /recurring":
		var in RecurringRule
		if err := decodeStrict(body, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		rule, err := st.UpsertRecurring(in)
		if err != nil {
			a.writeStoreErr(w, err)
			return
		}
		a.notifyUpdated()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": rule})

	default:
		writeErr(w, http.StatusNotFound, "不支持的接口路径")
	}
}

func (a *app) authorized(header string) bool {
	a.mu.RLock()
	tok := a.token
	a.mu.RUnlock()
	if tok == "" {
		return false
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	return subtle.ConstantTimeCompare([]byte(got), []byte(tok)) == 1
}

func decodeStrict(body []byte, dst any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return errors.New("请求体不能为空")
	}
	// HTTP write endpoints require an object; unlike connector argument
	// envelopes, an explicit null body must not silently become {}.
	if bytes.Equal(trimmed, []byte("null")) {
		return errors.New("请求体必须是 JSON 对象")
	}
	return decodeStrictObject(body, dst)
}

// validQueryFilter validates every free-text/identifier query parameter the
// read routes accept. Empty values are allowed; malformed values are rejected.
func validQueryFilter(q urlValues) bool {
	for _, key := range []string{"region", "theme", "kind", "source", "q"} {
		v := strings.TrimSpace(q.Get(key))
		if v == "" {
			continue
		}
		if key == "region" || key == "kind" || key == "source" {
			if !validRegionCode(v) {
				return false
			}
			continue
		}
		if !validText(v, maxFilterRunes) {
			return false
		}
	}
	return true
}

// urlValues is the small subset of url.Values the validator needs.
type urlValues interface {
	Get(string) string
}

func validChartMarket(market string) bool {
	switch market {
	case marketUSEquity, marketUSBond, marketUS10Y, marketGold, marketHKEquity, marketAShare:
		return true
	default:
		return false
	}
}

func (a *app) writeStoreErr(w http.ResponseWriter, err error) {
	msg := a.sanitizeError(err.Error())
	switch {
	case errors.Is(err, errNotFound):
		writeErr(w, http.StatusNotFound, msg)
	case errors.Is(err, errBadInput):
		writeErr(w, http.StatusBadRequest, msg)
	default:
		writeErr(w, http.StatusInternalServerError, msg)
	}
}

func intParam(raw string, def, minV, maxV int) (int, bool) {
	if strings.TrimSpace(raw) == "" {
		return def, true
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < minV || v > maxV {
		return 0, false
	}
	return v, true
}

func boolParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
