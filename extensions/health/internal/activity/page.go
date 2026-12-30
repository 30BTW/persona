// Package activity renders the Health extension's read-only activity page.
//
//persona:layer application
package activity

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

const (
	shortRange = 7
	longRange  = 30
	// A page shares one deadline across its daily reads. Returning to Health
	// still uses the separate, shorter home deadline.
	phonePageBudget = 12 * time.Second
	localPageBudget = 3 * time.Second
	actionRange     = "activity.range"
	actionRefresh   = "activity.refresh"
	actionWorkouts  = "activity.workouts"
)

type Activity struct {
	phone    *devices.Devices
	cached   func(context.Context, string, time.Time) (CachedSummary, error)
	clock    healthapi.Clock
	location *time.Location
}

func New(phone *devices.Devices, cached func(context.Context, string, time.Time) (CachedSummary, error), clock healthapi.Clock, loc *time.Location) *Activity {
	return &Activity{phone: phone, cached: cached, clock: clock, location: loc}
}

func (a *Activity) Feature() healthapi.Feature {
	return healthapi.Feature{Area: healthapi.AreaActivity, Status: a, Page: a}
}

type pageState struct {
	Page   healthapi.AreaID `json:"page"`
	Days   int              `json:"days"`
	Offset int              `json:"offset,omitempty"`
}

func parseState(raw string) (pageState, error) {
	state := pageState{Page: healthapi.AreaActivity, Days: shortRange}
	if raw != "" && (len(raw) > healthapi.MaxStateBytes || json.Unmarshal([]byte(raw), &state) != nil) {
		return pageState{}, healthapi.ErrInvalidState
	}
	if state.Page != healthapi.AreaActivity || (state.Days != shortRange && state.Days != longRange) || state.Offset < 0 {
		return pageState{}, healthapi.ErrInvalidState
	}
	return state, nil
}

func (a *Activity) Render(ctx context.Context, req healthapi.PageRequest) (*wire.View, error) {
	state, err := parseState(req.State)
	if err != nil {
		return nil, err
	}
	return a.render(ctx, req, state)
}

func (a *Activity) Action(ctx context.Context, req healthapi.PageRequest) (*wire.ActionResult, error) {
	state, err := parseState(req.State)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case "", actionRefresh:
	case actionRange:
		days, _ := strconv.Atoi(req.Values["days"])
		if days != shortRange && days != longRange {
			return nil, invalidAction(req.Locale)
		}
		state.Days, state.Offset = days, 0
	case actionWorkouts:
		offset, err := strconv.Atoi(req.Values["offset"])
		if err != nil || offset < 0 {
			return nil, invalidAction(req.Locale)
		}
		state.Offset = offset
	default:
		return nil, invalidAction(req.Locale)
	}
	view, err := a.render(ctx, req, state)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: view}, nil
}

func invalidAction(lang string) error {
	return &ext.Error{Code: "invalid_params", Message: tr(lang, "action.invalid")}
}

func (a *Activity) render(ctx context.Context, req healthapi.PageRequest, state pageState) (*wire.View, error) {
	now, lang := a.clock.Now(), req.Locale
	today := calendarDate(now, a.location)
	days := make([]time.Time, state.Days)
	for i := range days {
		days[i] = today.AddDate(0, 0, 1-state.Days+i)
	}

	localCtx, cancelLocal := context.WithTimeout(ctx, localPageBudget)
	workouts, workoutErr := a.workouts(localCtx, days[0].Format(time.DateOnly), today.Format(time.DateOnly))
	cancelLocal()

	phoneCtx, cancelPhone := context.WithTimeout(ctx, phonePageBudget)
	data := a.phoneReadings(phoneCtx, days, now, a.location)
	cancelPhone()

	modern := req.UIVersion == 0 || req.UIVersion >= 17
	local := workoutSection(lang, days, workouts, workoutErr, modern, &state)
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return &wire.View{
		Title:   tr(lang, "title"),
		State:   string(encoded),
		NoCache: true,
		Tabs: &wire.Tabs{
			Name: "days", Value: strconv.Itoa(state.Days), Action: wire.Action{ID: actionRange},
			Items: []wire.Tab{{Value: "7", Title: tr(lang, "range.7")}, {Value: "30", Title: tr(lang, "range.30")}},
		},
		Sections: []wire.Section{a.phoneSection(lang, days, data, modern), local},
	}, nil
}

func (a *Activity) phoneSection(lang string, days []time.Time, data readings, modern bool) wire.Section {
	items := []wire.Component{}
	if status := readingStatus(lang, data, a.location); status != "" {
		items = append(items, secondary("phone-status", status))
	}
	if a.phone != nil {
		items = append(items, wire.Component{
			Type: "button", Title: tr(lang, "action.phone_sync"),
			Action: &wire.Action{ID: "open:devices", Push: &wire.Push{
				State: healthapi.StateForArea(healthapi.AreaDevices),
				Title: tr(lang, "action.phone_sync"),
			}},
		})
		items = append(items, wire.Component{Type: "button", Title: tr(lang, "action.refresh"), Action: &wire.Action{ID: actionRefresh}})
	}
	if data.state.Ready() || !data.asOf.IsZero() {
		for _, kind := range phoneMetrics {
			items = append(items, phoneTrend(lang, days, data, kind, modern))
		}
	}
	return wire.Section{Key: "phone-trends", Title: tr(lang, "phone.title"), Items: items}
}

func readingStatus(lang string, data readings, loc *time.Location) string {
	if !data.asOf.IsZero() {
		key := "state.cached"
		if data.state == devices.AvailabilityUnpaired {
			key = "state.cached_unreachable"
		}
		return tr(lang, key, "as_of", data.asOf.In(loc).Format("2006-01-02 15:04 MST"))
	}
	if data.incomplete {
		return tr(lang, "state.partial")
	}
	if data.slow {
		return tr(lang, "state.slow")
	}
	if data.state.Ready() {
		return ""
	}
	return tr(lang, "state."+string(data.state))
}

func phoneTrend(lang string, days []time.Time, data readings, kind devices.DataType, modern bool) wire.Component {
	values := make(map[string]float64)
	for day, readings := range data.values {
		if value, ok := readings[kind]; ok {
			values[day] = value
		}
	}
	title := tr(lang, "metric."+string(kind))
	key := "trend-" + string(kind)
	chartKind := wire.ChartKindBar
	if kind == devices.TypeHeartRate && modern {
		chartKind = wire.ChartKindLine
	}
	if chart, ok := trend(lang, days, key, title, kind.Unit(), chartKind, values, modern); ok {
		return chart
	}
	empty := "metric.empty"
	switch {
	case data.blocked[kind]:
		empty = "metric.permission"
	case !data.asOf.IsZero():
		empty = "metric.cached_empty"
	case data.incomplete:
		empty = "metric.unknown"
	}
	return secondary(key, title+" · "+tr(lang, empty))
}

func trend(lang string, days []time.Time, key, title, unit, kind string, values map[string]float64, modern bool) (wire.Component, bool) {
	points := make([]wire.ChartPoint, 0, len(days))
	recorded := false
	for _, day := range days {
		value, ok := values[day.Format(time.DateOnly)]
		recorded = recorded || ok
		if ok || modern {
			points = append(points, wire.ChartPoint{Label: day.Format("01-02"), Value: value, Missing: !ok})
		}
	}
	if !recorded {
		return wire.Component{}, false
	}
	return wire.Component{
		Type: "chart", Key: key, Kind: kind, Title: title, Unit: tr(lang, "unit."+unit),
		Series: []wire.ChartSeries{{Points: points}},
	}, true
}

func secondary(key, value string) wire.Component {
	return wire.Component{Type: "text", Key: key, Text: value, Style: "secondary"}
}

func measurement(lang string, value float64, unit string) string {
	number := strings.TrimSuffix(strconv.FormatFloat(value, 'f', 1, 64), ".0")
	if value > 0 && number == "0" {
		number = "<0.1"
	}
	return tr(lang, "measurement", "value", number, "unit", tr(lang, "unit."+unit))
}
