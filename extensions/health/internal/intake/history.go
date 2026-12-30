package intake

import (
	"context"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

func parseHistoryDate(value string) time.Time {
	date, _ := time.Parse(time.DateOnly, value)
	if date.Year() < 1 || date.Format(time.DateOnly) != value {
		return time.Time{}
	}
	return date
}

func (state pageState) historyEnd(today time.Time) time.Time {
	if end := parseHistoryDate(state.HistoryEnd); !end.IsZero() && end.Before(today) {
		return end
	}
	return today
}

func (state pageState) includesHistoryDay(end time.Time, value string) bool {
	date := parseHistoryDate(value)
	return !date.IsZero() && date.After(end.AddDate(0, 0, -state.Days)) && !date.After(end)
}

func rangeButtons(lang string) []wire.Component {
	return []wire.Component{
		{Type: "button", Title: tr(lang, "range.7"), Action: &wire.Action{ID: "range", Values: map[string]string{"days": "7"}}},
		{Type: "button", Title: tr(lang, "range.30"), Action: &wire.Action{ID: "range", Values: map[string]string{"days": "30"}}},
	}
}

func (in *Intake) renderHistory(ctx context.Context, req healthapi.PageRequest, state pageState, lang string, today time.Time, loc *time.Location) (*wire.View, error) {
	end := state.historyEnd(today)
	if state.includesHistoryDay(end, state.Day) {
		return in.renderHistoryDay(ctx, req, state, lang, loc)
	}
	state.Day, state.Offset = "", 0
	encoded, err := encodePageState(state)
	if err != nil {
		return nil, err
	}
	dashboard, err := in.dashboardEndingOn(ctx, end, loc, state.Days)
	if err != nil {
		return in.unavailableView(lang, encoded), nil
	}
	start := dashboard.Days[0].Date
	last := dashboard.Days[len(dashboard.Days)-1].Date
	navigation := append(rangeButtons(lang), wire.Component{Type: "button", Title: tr(lang, "today"), Action: &wire.Action{ID: "close"}})
	sections := []wire.Section{{Key: "navigation", Items: navigation}}
	items := historyDays(lang, dashboard.Days)
	if len(items) != 0 {
		modernChart := req.UIVersion == 0 || req.UIVersion >= 17
		sections = append(sections, wire.Section{Key: "trends", Items: []wire.Component{
			historyChart(lang, KindWater, dashboard.Days, dashboard.Water.Goal, modernChart),
			historyChart(lang, KindProtein, dashboard.Days, dashboard.Protein.Goal, modernChart),
		}})
	} else {
		items = []wire.Component{{Type: "text", Text: tr(lang, "history.empty"), Style: "secondary"}}
	}
	sections = append(sections, wire.Section{Key: "days", Title: tr(lang, "history.range", "start", start, "end", last), Items: items})
	var paging []wire.Component
	if end.AddDate(0, 0, -state.Days).Year() >= 1 {
		paging = append(paging, wire.Component{Type: "button", Title: tr(lang, "older"), Action: &wire.Action{ID: "older"}})
	}
	if end.Before(today) {
		paging = append(paging, wire.Component{Type: "button", Title: tr(lang, "latest"), Action: &wire.Action{ID: "latest"}})
	}
	if len(paging) != 0 {
		sections = append(sections, wire.Section{Key: "paging", Items: paging})
	}
	return &wire.View{Title: tr(lang, "area.title"), State: encoded, NoCache: true, Sections: sections}, nil
}

func (in *Intake) renderHistoryDay(ctx context.Context, req healthapi.PageRequest, state pageState, lang string, loc *time.Location) (*wire.View, error) {
	entries, readErr := in.entriesOnDay(ctx, parseHistoryDate(state.Day), loc)
	if state.Offset >= len(entries) {
		state.Offset = lastEntryPageStart(len(entries))
	}
	encoded, err := encodePageState(state)
	if err != nil {
		return nil, err
	}
	if readErr != nil {
		return in.unavailableView(lang, encoded), nil
	}
	items := entryRows(lang, state, entries, loc, req.Can(healthapi.CapabilityIntakeWrite))
	if req.UIVersion > 0 && req.UIVersion < 6 {
		for i := range items {
			if len(items[i].Actions) > 0 {
				items[i].Action = &items[i].Actions[0].Action
				items[i].Actions = nil
			}
		}
	}
	navigation := []wire.Component{{Type: "button", Title: tr(lang, "history.back"), Action: &wire.Action{ID: "back"}}}
	sections := []wire.Section{
		{Key: "navigation", Items: navigation},
		{Key: "entries", Title: state.Day, Items: items},
	}
	var paging []wire.Component
	if state.Offset+entryPageSize < len(entries) {
		paging = append(paging, wire.Component{Type: "button", Title: tr(lang, "older"), Action: &wire.Action{ID: "older"}})
	}
	if state.Offset != 0 {
		paging = append(paging, wire.Component{Type: "button", Title: tr(lang, "latest"), Action: &wire.Action{ID: "latest"}})
	}
	if len(paging) != 0 {
		sections = append(sections, wire.Section{Key: "paging", Items: paging})
	}
	return &wire.View{Title: tr(lang, "area.title"), State: encoded, NoCache: true, Sections: sections}, nil
}

func (in *Intake) entriesOnDay(ctx context.Context, day time.Time, loc *time.Location) ([]Entry, error) {
	from, until := rangeEndingOn(day, loc, 1)
	if !until.After(from) {
		// Some time-zone changes have skipped an entire calendar date.
		return nil, nil
	}
	entries, err := in.ListEntries(ctx, from, until)
	if err != nil {
		return nil, err
	}
	date := day.Format(time.DateOnly)
	kept := entries[:0]
	for _, entry := range entries {
		if entry.At.In(loc).Format(time.DateOnly) == date {
			kept = append(kept, entry)
		}
	}
	sortEntriesNewestFirst(kept)
	return kept, nil
}

func historyDays(lang string, days []DayTotal) []wire.Component {
	items := make([]wire.Component, 0, len(days))
	hasRecords := false
	for i := len(days) - 1; i >= 0; i-- {
		day := days[i]
		hasRecords = hasRecords || day.WaterRecorded || day.ProteinRecorded
		items = append(items, wire.Component{
			Type: "row", Key: "day-" + day.Date, Title: day.Date,
			Subtitle: tr(lang, "history.amounts", "water", dayAmount(lang, KindWater, day), "protein", dayAmount(lang, KindProtein, day)),
			Action:   &wire.Action{ID: "day", Values: map[string]string{"date": day.Date}},
		})
	}
	if !hasRecords {
		return nil
	}
	return items
}

func dayAmount(lang string, kind Kind, day DayTotal) string {
	amount, recorded := totalForKind(day, kind)
	if !recorded {
		return tr(lang, "history.no_record")
	}
	return amount.String() + " " + intakeUnit(kind)
}

func totalForKind(day DayTotal, kind Kind) (Amount, bool) {
	if kind == KindProtein {
		return day.Protein, day.ProteinRecorded
	}
	return day.Water, day.WaterRecorded
}

func intakeUnit(kind Kind) string {
	if kind == KindProtein {
		return "g"
	}
	return "ml"
}

func historyChart(lang string, kind Kind, days []DayTotal, goal int, modern bool) wire.Component {
	title, unit := tr(lang, string(kind)), intakeUnit(kind)
	points := make([]wire.ChartPoint, 0, len(days))
	hasRecords := false
	for _, day := range days {
		amount, recorded := totalForKind(day, kind)
		hasRecords = hasRecords || recorded
		if recorded || modern {
			points = append(points, wire.ChartPoint{Label: day.Date[5:], Value: amount.Float64(), Missing: !recorded})
		}
	}
	key := "trend-" + string(kind)
	if !hasRecords {
		return wire.Component{Type: "text", Key: key, Text: title + " · " + tr(lang, "history.no_record"), Style: "secondary"}
	}
	goalLabel := tr(lang, "history.goal", "amount", strconv.Itoa(goal)+" "+unit)
	chart := wire.Component{
		Type: "chart", Key: key, Kind: "bar", Title: title, Unit: unit,
		Series: []wire.ChartSeries{{Points: points}},
	}
	if modern {
		chart.ReferenceLines = []wire.ChartReferenceLine{{Value: float64(goal), Label: goalLabel}}
	} else {
		chart.Detail = goalLabel
	}
	return chart
}
