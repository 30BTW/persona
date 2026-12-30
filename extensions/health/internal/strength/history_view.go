package strength

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func countRow(key, title string, value int) wire.Component {
	return wire.Component{Type: "row", Key: key, Title: title, Value: strconv.Itoa(value)}
}

func pageButtons(lang string, offset, size int, more bool) []wire.Component {
	var buttons []wire.Component
	if offset > 0 {
		buttons = append(buttons, navButtonWithValues(tr(lang, "history.newer"), "history.page", map[string]string{"offset": strconv.Itoa(max(0, offset-size))}))
	}
	if more {
		buttons = append(buttons, navButtonWithValues(tr(lang, "history.older"), "history.page", map[string]string{"offset": strconv.Itoa(offset + size)}))
	}
	return buttons
}

func (s *Strength) historySection(lang string, h exerciseHistory, offset int) wire.Section {
	items := []wire.Component{}
	for i, row := range h.page {
		value := formatSet(row)
		if row.Warmup {
			value += " · " + tr(lang, "set.warmup")
		}
		items = append(items, wire.Component{Type: "row", Key: "exercise-set-" + strconv.Itoa(i), Title: formatTime(row.At, s.location), Value: value})
	}
	items = append(items, pageButtons(lang, offset, historyPageSize, offset < h.total-len(h.page))...)
	return wire.Section{Key: "recent", Title: tr(lang, "exercise.recent"), Items: items}
}

func performanceDetail(lang string, p performance) string {
	return tr(lang, "report.exercise_detail", "weight", formatKg(p.weight), "e1rm", formatKg(p.oneRM))
}

func performanceSection(lang, name string, h exerciseHistory) wire.Section {
	section := wire.Section{Key: "performance", Title: tr(lang, "history.last", "name", name)}
	if len(h.days) == 0 {
		section.Items = []wire.Component{{Type: "text", Key: "history-empty", Text: tr(lang, "history.empty"), Style: "secondary"}}
		return section
	}
	sets := make([]string, 0, len(h.lastSets))
	for _, set := range h.lastSets {
		sets = append(sets, formatSet(set))
	}
	section.Items = []wire.Component{
		{Type: "row", Key: "history-last", Title: h.last.day, Subtitle: performanceDetail(lang, h.last)},
		{Type: "text", Key: "history-working", Text: strings.Join(sets, " · ")},
	}
	if n := len(h.days); n > 1 {
		prior := h.days[n-2]
		section.Items = append(section.Items, wire.Component{Type: "row", Key: "history-prior", Title: tr(lang, "history.prior", "day", prior.day), Subtitle: performanceDetail(lang, prior)})
	}
	weight := wire.ChartSeries{Name: tr(lang, "history.weight")}
	estimate := wire.ChartSeries{Name: tr(lang, "history.estimate")}
	for _, day := range h.days {
		weight.Points = append(weight.Points, wire.ChartPoint{Label: day.day, Value: round1(day.weight)})
		estimate.Points = append(estimate.Points, wire.ChartPoint{Label: day.day, Value: round1(day.oneRM)})
	}
	kind := "line"
	if len(h.days) == 1 {
		kind = "bar"
	}
	section.Items = append(section.Items, wire.Component{Type: "chart", Key: "history-trend", Kind: kind, Unit: "kg",
		Title: tr(lang, "history.trend"), Series: []wire.ChartSeries{weight, estimate}})
	return section
}

// Show one comparison at a time. The selected ID must be on the workout or
// draft being viewed. A saved workout never compares against itself or later sets.
func (s *Strength) comparison(ctx context.Context, lang string, state pageState, ids []ExerciseID, exercises map[ExerciseID]Exercise, workout *Workout) wire.Section {
	q := historyQuery{id: ids[0], location: s.location, before: s.clock.Now().Add(time.Nanosecond)}
	if workout != nil {
		q.before = workout.Start
		q.exclude = workout.ID
	}
	for _, id := range ids {
		if string(id) == state.Compare {
			q.id = id
			break
		}
	}
	h, err := s.store.ExerciseHistory(ctx, q)
	name := exercises[q.id].Name
	if name == "" {
		name = tr(lang, "report.unknown_exercise")
	}
	if err != nil {
		return wire.Section{Key: "performance", Items: []wire.Component{{Type: "text", Text: tr(lang, "unavailable")}}}
	}
	return performanceSection(lang, name, h)
}
