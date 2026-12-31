package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

const (
	compatPrefix        = "/__health_compat/v1"
	compatMarker        = "X-Persona-Health-Compat"
	compatMarkerValue   = "1"
	compatItemsPath     = compatPrefix + "/assistant/health/items"
	compatIntakePath    = compatPrefix + "/assistant/health/intake"
	compatChangesPath   = compatIntakePath + "/changes"
	compatUIPath        = compatIntakePath + "/ui"
	compatImportPath    = compatIntakePath + "/import"
	compatReminderPath  = compatPrefix + "/assistant/health/water/reminder"
	compatTellPath      = compatPrefix + "/assistant/health/tell"
	compatWorkoutsPath  = compatPrefix + "/assistant/health/workouts"
	compatWorkoutIDPath = compatWorkoutsPath + "/{id}"
	compatMediaPath     = compatPrefix + "/extensions/-health-intake/-/image/{token}"

	compatConversationPreferencesPath = compatPrefix + "/preferences/conversation"

	compatToolsIntakePath   = compatPrefix + "/tools/intake"
	compatToolsStrengthPath = compatPrefix + "/tools/strength"
	compatCardsActionPath   = compatPrefix + "/cards/action"
	compatTellExecutedPath  = compatPrefix + "/tells/executed"
	compatWorkoutReportPath = compatPrefix + "/workouts/report"
)

var (
	compatUUIDPattern     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	compatClientIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
	compatAllAccess       = healthapi.AccessFunc(func(healthapi.Capability) bool { return true })
)

// compatHTTP is the Manager-only compatibility surface with an exact route
// table. The Manager authenticates the caller and sets the marker before
// forwarding any route-specific verified device headers.
func (svc *service) compatHTTP() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+compatItemsPath, svc.compatGetItems)
	mux.HandleFunc("PUT "+compatItemsPath, svc.compatPutItems)
	mux.HandleFunc("GET "+compatIntakePath, svc.compatGetIntake)
	mux.HandleFunc("POST "+compatIntakePath, svc.compatPostIntake)
	mux.HandleFunc("DELETE "+compatIntakePath+"/{id}", svc.compatDeleteIntake)
	mux.HandleFunc("GET "+compatChangesPath, svc.compatIntakeChanges)
	mux.HandleFunc("POST "+compatUIPath, svc.compatWhenOn("ui", homeUI, svc.compatIntakeUI))
	mux.HandleFunc("POST "+compatImportPath, svc.compatImportWater)
	mux.HandleFunc("POST "+compatReminderPath, svc.compatWaterReminder)
	mux.HandleFunc("POST "+compatTellPath, svc.compatWhenOn("shortcuts", quickTell, svc.compatTell))
	mux.HandleFunc("GET "+compatConversationPreferencesPath, svc.compatGetConversationPreferences)
	mux.HandleFunc("POST "+compatWorkoutsPath, svc.compatWorkout)
	mux.HandleFunc("GET "+compatWorkoutIDPath, svc.compatWorkoutReceipt)
	mux.HandleFunc("GET "+compatMediaPath, svc.compatMedia)
	mux.HandleFunc("POST "+compatToolsIntakePath, svc.compatToolsIntake)
	mux.HandleFunc("POST "+compatToolsStrengthPath, svc.compatToolsStrength)
	mux.HandleFunc("POST "+compatCardsActionPath, svc.compatCardsAction)
	mux.HandleFunc("POST "+compatTellExecutedPath, svc.compatTellExecuted)
	mux.HandleFunc("POST "+compatWorkoutReportPath, svc.compatWorkoutReport)
	svc.registerCompatArchiveRoutes(mux)
	svc.registerCompatOfflineCacheRoutes(mux)

	admitted := svc.admitHTTP(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		marker := r.Header.Values(compatMarker)
		if len(marker) != 1 || marker[0] != compatMarkerValue {
			http.NotFound(w, r)
			return
		}
		admitted.ServeHTTP(w, r)
	})
}

// compatWhenOn serves an older entry only while the contribution that does the same is on.
func (svc *service) compatWhenOn(point, id string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !svc.offers(point, id) {
			compatWriteError(w, http.StatusServiceUnavailable, "unavailable", compatMessage(svc.compatLanguage(r), "compat.error.unavailable"))
			return
		}
		next(w, r)
	}
}

func compatWriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func compatWriteError(w http.ResponseWriter, status int, code, message string) {
	body := map[string]any{"error": message, "code": code}
	if code == "bad_request" || code == "not_found" || code == "forbidden" {
		body["retryable"] = false
	}
	compatWriteJSON(w, status, body)
}

func (svc *service) compatLanguage(r *http.Request) string {
	if lang := matchLocale(r.Header.Get("Accept-Language")); lang != "" {
		return lang
	}
	if lang := matchLocale(svc.hubLanguage()); lang != "" {
		return lang
	}
	return "zh-Hans"
}

func compatMessage(lang, key string) string { return text(lang, key) }

func (svc *service) compatGetConversationPreferences(w http.ResponseWriter, r *http.Request) {
	// The standard GET mux pattern also matches HEAD.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if store := svc.currentConversationPreferences(); store != nil {
		prefs, _, err := store.load(r.Context())
		if err == nil {
			compatWriteJSON(w, http.StatusOK, prefs)
			return
		}
	}
	compatWriteError(w, http.StatusServiceUnavailable, "unavailable", compatMessage(svc.compatLanguage(r), "compat.error.unavailable"))
}

func compatDecodeJSON(r *http.Request, w http.ResponseWriter, limit int64, dst any, disallowUnknown, requireEOF bool) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	opts := strictJSONOptions{
		MaxBytes:              int(limit),
		DisallowUnknownFields: disallowUnknown,
		// Exact spelling matters on the strict endpoints; legacy lenient
		// endpoints keep accepting their historical case-insensitive keys.
		ExactKeys: disallowUnknown,
	}
	if requireEOF {
		return strictJSONDecode(body, dst, opts)
	}
	// The legacy tell endpoint intentionally reads only the first JSON value.
	return strictJSONDecodeFirst(body, dst, opts)
}

type compatCatalogItem struct {
	ID     string `json:"id"`
	Source string `json:"source"`
}

type compatItemsState struct {
	Items    []string            `json:"items"`
	Revision int64               `json:"revision"`
	Catalog  []compatCatalogItem `json:"catalog"`
	Saved    bool                `json:"saved"`
}

func compatItemsDTO(state intake.ItemState) compatItemsState {
	items := make([]string, 0, len(state.Items))
	for _, id := range state.Items {
		items = append(items, string(id))
	}
	catalog := make([]compatCatalogItem, 0, len(intake.Catalog))
	for _, item := range intake.Catalog {
		catalog = append(catalog, compatCatalogItem{ID: string(item.ID), Source: item.Source})
	}
	return compatItemsState{Items: items, Revision: state.Revision, Catalog: catalog, Saved: state.Saved}
}

func (svc *service) compatGetItems(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	state, err := in.Items(r.Context())
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	compatWriteJSON(w, http.StatusOK, compatItemsDTO(state))
}

func (svc *service) compatPutItems(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req struct {
		Items    []string `json:"items"`
		Revision *int64   `json:"revision"`
	}
	if err := compatDecodeJSON(r, w, 64<<10, &req, true, true); err != nil || req.Revision == nil || *req.Revision < 0 {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_items", compatMessage(lang, "compat.error.items"))
		return
	}
	if req.Items == nil || len(req.Items) > len(intake.Catalog) {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_items", compatMessage(lang, "compat.error.items"))
		return
	}
	seen := make(map[string]bool, len(req.Items))
	ids := make([]intake.ItemID, 0, len(req.Items))
	for _, raw := range req.Items {
		id := intake.ItemID(raw)
		if seen[raw] || !intake.KnownItem(id) {
			compatWriteError(w, http.StatusBadRequest, "invalid_health_items", compatMessage(lang, "compat.error.items"))
			return
		}
		seen[raw] = true
		ids = append(ids, id)
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	state, err := in.SaveItems(r.Context(), *req.Revision, ids)
	if err != nil {
		var conflict *intake.RevisionConflict
		if errors.As(err, &conflict) {
			compatWriteJSON(w, http.StatusConflict, compatItemsDTO(conflict.Current))
			return
		}
		if errors.Is(err, intake.ErrInvalidItems) {
			compatWriteError(w, http.StatusBadRequest, "invalid_health_items", compatMessage(lang, "compat.error.items"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	svc.invalidateHome()
	compatWriteJSON(w, http.StatusOK, compatItemsDTO(state))
}

type compatIntakeRow struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Amount    float64    `json:"amount"`
	At        time.Time  `json:"at"`
	Note      string     `json:"note"`
	Seq       int64      `json:"seq"`
	CreatedAt time.Time  `json:"created_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

func compatRow(entry intake.Entry) compatIntakeRow {
	return compatIntakeRow{
		ID: string(entry.ID), Kind: string(entry.Kind), Amount: entry.Amount.Float64(), At: entry.At,
		Note: entry.Note, Seq: entry.Seq, CreatedAt: entry.CreatedAt, DeletedAt: entry.DeletedAt,
	}
}

type compatIntakeKind struct {
	Today   float64           `json:"today"`
	Goal    int               `json:"goal"`
	Entries []compatIntakeRow `json:"entries"`
}

type compatIntakeDay struct {
	Date    string  `json:"date"`
	Water   float64 `json:"water"`
	Protein float64 `json:"protein"`
}

type compatIntakeView struct {
	Items          []string          `json:"items"`
	Water          compatIntakeKind  `json:"water"`
	Protein        compatIntakeKind  `json:"protein"`
	Days           []compatIntakeDay `json:"days"`
	Zone           string            `json:"zone"`
	WaterExtension string            `json:"water_extension,omitempty"`
}

type compatIntakeTotals struct {
	Water   float64 `json:"water"`
	Protein float64 `json:"protein"`
}

type compatIntakeMutation struct {
	Entry *compatIntakeRow   `json:"entry,omitempty"`
	Today compatIntakeTotals `json:"today"`
	Zone  string             `json:"zone"`
}

func compatKindSummary(summary intake.KindSummary) compatIntakeKind {
	entries := make([]compatIntakeRow, 0, len(summary.Entries))
	for _, entry := range summary.Entries {
		entries = append(entries, compatRow(entry))
	}
	// The legacy endpoint orders equal timestamps by UUID ascending.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].At.Equal(entries[j].At) {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].At.After(entries[j].At)
	})
	return compatIntakeKind{Today: summary.Today.Float64(), Goal: summary.Goal, Entries: entries}
}

func compatIntakeViewDTO(state intake.ItemState, dashboard intake.Dashboard) compatIntakeView {
	items := make([]string, 0, len(state.Items))
	for _, id := range state.Items {
		items = append(items, string(id))
	}
	days := make([]compatIntakeDay, 0, len(dashboard.Days))
	for _, day := range dashboard.Days {
		days = append(days, compatIntakeDay{Date: day.Date, Water: day.Water.Float64(), Protein: day.Protein.Float64()})
	}
	return compatIntakeView{
		Items: items, Water: compatKindSummary(dashboard.Water), Protein: compatKindSummary(dashboard.Protein),
		Days: days, Zone: dashboard.Zone,
	}
}

func compatQueryInt(r *http.Request, name string, fallback, minimum, maximum int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value >= minimum && value <= maximum
}

func (svc *service) compatGetIntake(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	days, ok := compatQueryInt(r, "days", 7, 1, 366)
	if !ok {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.intake_query"))
		return
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	items, err := in.Items(r.Context())
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	dashboard, err := in.Dashboard(r.Context(), int(days))
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	view := compatIntakeViewDTO(items, dashboard)
	installed := r.Header.Get("X-Health-Water-Installed") == "1"
	enabled := r.Header.Get("X-Health-Water-Enabled") == "1"
	pending, err := in.WaterMigrationPending(r.Context(), installed, enabled)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if pending {
		view.WaterExtension = "pending"
	}
	compatWriteJSON(w, http.StatusOK, view)
}

type compatIntakeRequest struct {
	ID     string     `json:"id"`
	Kind   string     `json:"kind"`
	Amount *float64   `json:"amount"`
	At     *time.Time `json:"at"`
	Note   string     `json:"note"`
}

func compatValidAmount(kind string, amount float64) (int64, bool) {
	if math.IsNaN(amount) || math.IsInf(amount, 0) {
		return 0, false
	}
	scaled := amount * 10
	rounded := math.Round(scaled)
	if math.Abs(scaled-rounded) > 1e-7 {
		return 0, false
	}
	switch kind {
	case string(intake.KindWater):
		if amount < 1 || amount > 3000 || rounded <= 0 {
			return 0, false
		}
	case string(intake.KindProtein):
		if amount < 0.1 || amount > 200 || rounded <= 0 {
			return 0, false
		}
	default:
		return 0, false
	}
	return int64(rounded), true
}

func (svc *service) compatPostIntake(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req compatIntakeRequest
	if err := compatDecodeJSON(r, w, 64<<10, &req, false, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	settings, err := in.Settings(r.Context())
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if !compatUUIDPattern.MatchString(req.ID) || len(req.Note) > 4096 || strings.ContainsRune(req.Note, '\x00') {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	amount := 0.0
	if req.Amount != nil {
		amount = *req.Amount
	} else if req.Kind == string(intake.KindWater) {
		amount = float64(settings.Water.Cup)
	}
	tenths, ok := compatValidAmount(req.Kind, amount)
	if !ok {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	at := svc.clock.Now().UTC()
	if req.At != nil {
		at = req.At.UTC()
	}
	saved, changed, err := in.Log(r.Context(), intake.AddEntry{
		ID: intake.EntryID(strings.ToLower(req.ID)), Kind: intake.Kind(req.Kind),
		Amount: intake.AmountFromTenths(tenths), At: at, Note: req.Note,
	})
	if err != nil {
		if errors.Is(err, intake.ErrInvalidEntry) || errors.Is(err, intake.ErrOperationConflict) {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	dashboard, err := in.Dashboard(r.Context(), 1)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if changed {
		svc.invalidateHome()
	}
	row := compatRow(saved)
	compatWriteJSON(w, http.StatusOK, compatIntakeMutation{
		Entry: &row, Today: compatIntakeTotals{Water: dashboard.Water.Today.Float64(), Protein: dashboard.Protein.Today.Float64()}, Zone: dashboard.Zone,
	})
}

func (svc *service) compatDeleteIntake(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	id := r.PathValue("id")
	if !compatUUIDPattern.MatchString(id) {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	saved, changed, err := in.Undo(r.Context(), intake.EntryID(strings.ToLower(id)))
	if err != nil {
		if errors.Is(err, intake.ErrInvalidEntry) {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if saved == nil {
		compatWriteError(w, http.StatusNotFound, "not_found", compatMessage(lang, "compat.error.not_found"))
		return
	}
	dashboard, err := in.Dashboard(r.Context(), 1)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if changed {
		svc.invalidateHome()
	}
	compatWriteJSON(w, http.StatusOK, compatIntakeMutation{
		Today: compatIntakeTotals{Water: dashboard.Water.Today.Float64(), Protein: dashboard.Protein.Today.Float64()}, Zone: dashboard.Zone,
	})
}

func (svc *service) compatIntakeChanges(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	after, ok := compatQueryInt(r, "after", 0, 0, math.MaxInt64)
	limit, limitOK := compatQueryInt(r, "limit", 100, 1, 1000)
	if !ok || !limitOK {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.intake_query"))
		return
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	page, err := in.Changes(r.Context(), after, int(limit))
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	rows := make([]compatIntakeRow, 0, len(page.Changes))
	for _, entry := range page.Changes {
		rows = append(rows, compatRow(entry))
	}
	compatWriteJSON(w, http.StatusOK, struct {
		Changes []compatIntakeRow `json:"changes"`
		Next    int64             `json:"next"`
		HasMore bool              `json:"has_more"`
	}{rows, page.Next, page.HasMore})
}

func (svc *service) compatWaterReminder(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req struct {
		Reminder string `json:"reminder"`
		Action   string `json:"action"`
		Amount   string `json:"amount,omitempty"`
	}
	if err := compatDecodeJSON(r, w, 64<<10, &req, false, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	if req.Reminder == "" || len(req.Reminder) > 128 || strings.TrimSpace(req.Reminder) != req.Reminder ||
		strings.ContainsAny(req.Reminder, "\x00\r\n") ||
		req.Action != string(intake.ReminderDrink) && req.Action != string(intake.ReminderLog) && req.Action != string(intake.ReminderSnooze) {
		compatWriteError(w, http.StatusBadRequest, "invalid_reminder", compatMessage(lang, "compat.error.reminder"))
		return
	}
	if !svc.offers("shortcuts", "reminder_"+req.Action) {
		compatWriteError(w, http.StatusServiceUnavailable, "unavailable", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	amount := req.Amount
	if req.Action == string(intake.ReminderLog) {
		ml, ok := compatLegacyWaterML(amount)
		if !ok {
			compatWriteError(w, http.StatusBadRequest, "invalid_amount", compatMessage(lang, "compat.error.amount"))
			return
		}
		amount = strconv.Itoa(ml)
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	result, err := in.CompatLegacyReminder(r.Context(), intake.ReminderResponse{
		ReminderID: req.Reminder, Action: intake.ReminderAction(req.Action), Amount: amount,
	})
	if err != nil {
		if errors.Is(err, intake.ErrReminderRefresh) {
			compatWriteJSON(w, http.StatusConflict, map[string]any{
				"code": "occurrence_refresh", "refresh": true,
				"message": compatMessage(lang, "compat.error.reminder"),
			})
			return
		}
		if errors.Is(err, intake.ErrInvalidEntry) {
			compatWriteError(w, http.StatusBadRequest, "invalid_reminder", compatMessage(lang, "compat.error.reminder"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	toast := ""
	switch req.Action {
	case string(intake.ReminderSnooze):
		toast = compatMessage(lang, "compat.toast.snooze")
	case string(intake.ReminderDrink), string(intake.ReminderLog):
		if result.Entry.DeletedAt != nil {
			toast = compatMessage(lang, "compat.toast.undone")
			break
		}
		settings, err := in.Settings(r.Context())
		if err != nil {
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
			return
		}
		if result.Today.Float64() >= float64(result.Goal) {
			if settings.Water.StopWhenDone {
				toast = compatMessage(lang, "compat.toast.goal_stop")
			} else {
				toast = compatMessage(lang, "compat.toast.goal")
			}
		} else {
			toast = compatFormat(compatMessage(lang, "compat.toast.logged"),
				"amount", result.Entry.Amount.String(), "today", result.Today.String(), "goal", result.Goal)
		}
		if result.Changed {
			svc.invalidateHome()
		}
	}
	compatWriteJSON(w, http.StatusOK, map[string]string{"toast": toast})
}

func compatLegacyWaterML(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	switch {
	case strings.HasSuffix(s, "\u6beb\u5347"): // i18n-ignore: legacy unit input
		s = strings.TrimSpace(strings.TrimSuffix(s, "\u6beb\u5347"))
	case len(s) >= 2 && strings.EqualFold(s[len(s)-2:], "ml"):
		s = strings.TrimSpace(s[:len(s)-2])
	}
	if s == "" {
		return 0, false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 3000
}

func compatFormat(value string, args ...any) string {
	for i := 0; i+1 < len(args); i += 2 {
		key, ok := args[i].(string)
		if !ok {
			continue
		}
		value = strings.ReplaceAll(value, "{"+key+"}", fmtSprint(args[i+1]))
	}
	return value
}

func fmtSprint(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case int:
		return strconv.Itoa(v)
	default:
		return ""
	}
}

func (svc *service) compatTell(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req struct {
		ClientID string `json:"client_id"`
		Text     string `json:"text"`
	}
	// The legacy tell endpoint ignores unknown fields and trailing values and
	// decodes only the first JSON value.
	if err := compatDecodeJSON(r, w, 16<<10, &req, false, false); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.tell"))
		return
	}
	if !utf8.ValidString(req.Text) || !compatClientIDPattern.MatchString(req.ClientID) ||
		!validFreeText(req.Text, true) {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.tell"))
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" || len(req.Text) > 8<<10 {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.tell"))
		return
	}
	d := svc.currentDevices()
	if d == nil || d.TellInbox() == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	receipt, err := d.TellInbox().ReceiveCompatManager(r.Context(), devices.TellRequest{ClientID: req.ClientID, Text: req.Text})
	if err != nil {
		compatWriteError(w, http.StatusInternalServerError, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	status := http.StatusOK
	if !receipt.Duplicate {
		status = http.StatusAccepted
	}
	compatWriteJSON(w, status, struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		Duplicate bool   `json:"duplicate,omitempty"`
	}{ID: receipt.Tell.ID, Status: string(receipt.Tell.State), Duplicate: receipt.Duplicate})
}

// compatWaterImportMaxBody bounds the legacy Water state envelope. The payload
// is one JSON object carrying the full stored history, which stays well below
// this budget for ordinary use while keeping an oversized request bounded.
const compatWaterImportMaxBody = 8 << 20

func (svc *service) compatImportWater(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	defer r.Body.Close()
	key := strings.TrimSpace(r.Header.Get("X-Health-Water-Storage-Key"))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, compatWaterImportMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			compatWriteError(w, http.StatusRequestEntityTooLarge, "water_import_failed", compatMessage(lang, "compat.error.import"))
			return
		}
		compatWriteError(w, http.StatusBadRequest, "water_import_failed", compatMessage(lang, "compat.error.import"))
		return
	}
	if key == "" || len(key) > 512 {
		compatWriteError(w, http.StatusBadRequest, "water_import_failed", compatMessage(lang, "compat.error.import"))
		return
	}
	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "water_import_failed", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	snapshot := intake.LegacyWaterSnapshot{StorageKey: key, State: body}
	withConfig := false
	validateOnly := false
	var fields map[string]json.RawMessage
	if err := strictJSONDecode(body, &fields, strictJSONOptions{MaxBytes: compatWaterImportMaxBody}); err != nil {
		compatWriteError(w, http.StatusBadRequest, "water_import_failed", compatMessage(lang, "compat.error.import"))
		return
	}
	_, hasState := fields["state"]
	_, hasTopLevelRecords := fields["records"]
	if hasState && !hasTopLevelRecords {
		var envelope struct {
			State        json.RawMessage `json:"state"`
			Config       json.RawMessage `json:"config"`
			Version      string          `json:"version"`
			Enabled      *bool           `json:"enabled"`
			ValidateOnly bool            `json:"validate_only"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			compatWriteError(w, http.StatusBadRequest, "water_import_failed", compatMessage(lang, "compat.error.import"))
			return
		}
		snapshot.State = envelope.State
		snapshot.Config = envelope.Config
		snapshot.Version = envelope.Version
		// The standard Manager bridge has already stopped the extension and
		// does not send its prior enabled bit. A present enabled field is
		// honored; otherwise legacy configured reminders remain eligible.
		snapshot.Enabled = true
		if envelope.Enabled != nil {
			snapshot.Enabled = *envelope.Enabled
		}
		withConfig = true
		validateOnly = envelope.ValidateOnly
	}
	var result intake.ImportResult
	if validateOnly {
		result, err = in.ValidateStoppedWaterSnapshot(r.Context(), snapshot, withConfig)
	} else {
		result, err = in.ImportStoppedWaterSnapshot(r.Context(), snapshot, withConfig)
	}
	if err != nil {
		var detail *intake.ImportError
		if errors.As(err, &detail) && detail.Conflicts {
			compatWriteError(w, http.StatusConflict, "water_import_failed", compatMessage(lang, "compat.error.import_conflict"))
			return
		}
		if errors.Is(err, intake.ErrUnavailable) {
			compatWriteError(w, http.StatusServiceUnavailable, "water_import_failed", compatMessage(lang, "compat.error.unavailable"))
			return
		}
		compatWriteError(w, http.StatusBadRequest, "water_import_failed", compatMessage(lang, "compat.error.import"))
		return
	}
	svc.invalidateHome()
	compatWriteJSON(w, http.StatusOK, struct {
		Imported          int             `json:"imported"`
		ExtensionDisabled bool            `json:"extension_disabled"`
		Settings          intake.Settings `json:"settings"`
	}{Imported: result.Imported, ExtensionDisabled: !validateOnly, Settings: result.Settings})
}

func compatUIParams(req *wire.UIRequest, lang string) *ext.UIRequest {
	params := wire.UIParams{
		Contribution: homeUI, Placement: "nav_page", State: req.State, Action: req.Action,
		Values: req.Values, Locale: lang, UIVersion: 18,
	}
	if req.Context != nil {
		params.Size = req.Context.Size
		params.UIVersion = req.Context.UIVersion
		if params.UIVersion <= 0 {
			params.UIVersion = 18
		} else {
			params.UIVersion = min(params.UIVersion, 18)
		}
		params.Platform = req.Context.Platform
		// The legacy intake page deliberately uses the hub's stored timezone,
		// not the client-supplied context.tz.
	}
	return &ext.UIRequest{UIParams: params}
}

func compatLegacyIntakeState(raw string) error {
	if len(raw) > healthapi.MaxStateBytes {
		return healthapi.ErrInvalidState
	}
	var route struct {
		Page string `json:"page"`
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &route); err != nil {
			return healthapi.ErrInvalidState
		}
	}
	if route.Page == "strength" || strings.HasPrefix(route.Page, "strength.") {
		return nil
	}
	var state struct {
		Kind *string `json:"kind"`
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return healthapi.ErrInvalidState
		}
	}
	kind := string(intake.KindWater)
	if state.Kind != nil {
		kind = *state.Kind
	}
	if kind != string(intake.KindWater) && kind != string(intake.KindProtein) {
		return healthapi.ErrInvalidState
	}
	return nil
}

func compatUIKind(raw string) string {
	var state struct {
		Kind *string `json:"kind"`
	}
	_ = json.Unmarshal([]byte(raw), &state)
	if state.Kind == nil {
		return string(intake.KindWater)
	}
	return *state.Kind
}

// compatValidateIntakeUIAction applies the few legacy HTTP UI rules that the
// newer intake page intentionally generalizes (decimal water entries, UUID
// undo IDs and a 15-minute minimum reminder interval).
func compatValidateIntakeUIAction(req *wire.UIRequest) string {
	if strings.HasPrefix(req.Action, "undo:") {
		if req.Values == nil {
			req.Values = map[string]string{}
		}
		req.Values["id"] = strings.TrimPrefix(req.Action, "undo:")
		req.Action = "undo"
	}
	kind := compatUIKind(req.State)
	switch req.Action {
	case "drink":
		if kind == string(intake.KindProtein) {
			return "compat.error.page"
		}
	case "log":
		if kind == string(intake.KindWater) {
			if _, ok := compatLegacyWaterML(req.Values["amount"]); !ok {
				return "compat.error.amount"
			}
		}
	case "undo":
		if !compatUUIDPattern.MatchString(req.Values["id"]) {
			return "compat.error.entry"
		}
	case "save", "settings.save":
		if raw, present := req.Values["interval_minutes"]; present {
			minutes, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil || minutes < 15 || minutes > 240 {
				return "compat.error.settings"
			}
		}
	}
	return ""
}

func (svc *service) compatIntakeUI(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req wire.UIRequest
	if err := compatDecodeJSON(r, w, 64<<10, &req, false, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.entry"))
		return
	}
	if req.Context != nil {
		if contextLang := matchLocale(req.Context.Locale); contextLang != "" {
			lang = contextLang
		}
	}
	if err := compatLegacyIntakeState(req.State); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.page"))
		return
	}
	area := healthapi.AreaIntake
	var route struct {
		Page string `json:"page"`
	}
	_ = json.Unmarshal([]byte(req.State), &route)
	if route.Page == "strength" || strings.HasPrefix(route.Page, "strength.") {
		area = healthapi.AreaStrength
	}
	popAfterRender := false
	if area == healthapi.AreaIntake {
		if messageKey := compatValidateIntakeUIAction(&req); messageKey != "" {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, messageKey))
			return
		}
	} else {
		if err := compatValidateStrengthUIState(req.State); err != nil {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.page"))
			return
		}
		popAfterRender = compatAdaptStrengthUIAction(&req)
		if req.Action == "compat.unsupported" {
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
			return
		}
	}
	if svc.registry == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	feature, ok := svc.registry.Feature(area)
	if !ok || feature.Page == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	extReq := compatUIParams(&req, lang)
	pageReq := healthapi.PageRequest{UIRequest: extReq, Access: compatAllAccess}
	result, err := feature.Page.Action(r.Context(), pageReq)
	if err != nil {
		code := ""
		var coded *ext.Error
		if errors.As(err, &coded) {
			code = coded.Code
		}
		invalid := code == "invalid_params" || errors.Is(err, healthapi.ErrInvalidState) ||
			errors.Is(err, intake.ErrInvalidState) || errors.Is(err, intake.ErrInvalidEntry) ||
			errors.Is(err, intake.ErrInvalidSettings) || errors.Is(err, intake.ErrInvalidItems)
		if invalid {
			message := compatMessage(lang, "compat.error.entry")
			switch req.Action {
			case "save", "settings.save":
				message = compatMessage(lang, "compat.error.settings")
			case "":
				message = compatMessage(lang, "compat.error.page")
			case "log":
				if compatUIKind(req.State) == string(intake.KindWater) {
					message = compatMessage(lang, "compat.error.amount")
				}
			}
			compatWriteError(w, http.StatusBadRequest, "bad_request", message)
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if writer, ok := feature.Page.(healthapi.WritePage); ok {
		if _, write := writer.WriteCapability(req.Action); write {
			svc.invalidateHome()
		}
	}
	if result == nil {
		view, renderErr := feature.Page.Render(r.Context(), pageReq)
		if renderErr != nil {
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
			return
		}
		result = &wire.ActionResult{View: view}
	}
	if result.View != nil {
		result.View, err = finalizeView(result.View, req.State)
		if err != nil {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.page"))
			return
		}
	}
	if popAfterRender {
		result.Pop = true
	}
	if result.Push != nil && len(result.Push.State) > healthapi.MaxStateBytes {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.page"))
		return
	}
	compatWriteJSON(w, http.StatusOK, result)
}

// compatMedia cannot validate legacy AES-GCM capability tokens: those keys are
// process-local to the old Manager catalog. The route stays closed and never
// maps a token to a path; valid token shape gets an explicit 503 until the
// Manager keeps serving this read-only route.
func (svc *service) compatMedia(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" || len(token) > 512 {
		http.NotFound(w, r)
		return
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(token); err != nil {
		http.NotFound(w, r)
		return
	}
	compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(svc.compatLanguage(r), "compat.error.unavailable"))
}
