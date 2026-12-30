package intake

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

func TestIntakeHistoryShowsYesterdaysTotalsAndTrends(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	settings := DefaultSettings()
	settings.Water.Goal, settings.Protein.Goal = 1850, 75
	if err := env.intake.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []AddEntry{
		{Kind: KindWater, Amount: AmountFromTenths(2500), At: now.AddDate(0, 0, -1)},
		{Kind: KindWater, Amount: AmountFromTenths(1505), At: now.AddDate(0, 0, -1)},
		{Kind: KindProtein, Amount: AmountFromTenths(225), At: now.AddDate(0, 0, -1)},
	} {
		if _, _, err := env.intake.Log(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
	req := healthapi.PageRequest{UIRequest: &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 17}}}
	today, err := env.intake.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if charts := intakeCharts(today); len(charts) != 0 {
		t.Fatalf("default today view has %d charts", len(charts))
	}
	for _, window := range []struct {
		value string
		days  int
	}{{"7", 7}, {"30", 30}} {
		t.Run(window.value, func(t *testing.T) {
			view := runIntakeAction(t, env.intake, req, today, wire.Action{ID: "range", Values: map[string]string{"days": window.value}}).View
			row := intakeComponent(view, "day-2026-12-29")
			if row.Action == nil || !strings.Contains(row.Subtitle+row.Value, "400.5 ml") || !strings.Contains(row.Subtitle+row.Value, "22.5 g") {
				t.Fatalf("yesterday's totals or detail action missing: %+v", row)
			}
			charts := intakeCharts(view)
			if len(charts) != 2 {
				t.Fatalf("got %d charts, want water and protein charts", len(charts))
			}
			for i, chart := range charts {
				if len(chart.Series) != 1 || len(chart.Series[0].Points) != window.days {
					t.Fatalf("%s does not cover %d days: %+v", chart.Title, window.days, chart.Series)
				}
				points := chart.Series[0].Points
				wantAmount, wantGoal := []float64{400.5, 22.5}[i], []float64{1850, 75}[i]
				if yesterday, today := points[window.days-2], points[window.days-1]; yesterday.Value != wantAmount || yesterday.Missing || !today.Missing {
					t.Fatalf("%s yesterday=%+v today=%+v", chart.Title, yesterday, today)
				}
				if len(chart.ReferenceLines) != 1 || chart.ReferenceLines[0].Value != wantGoal {
					t.Fatalf("%s goal=%+v, want %v", chart.Title, chart.ReferenceLines, wantGoal)
				}
			}
		})
	}
}

func TestIntakeHistoryOpensAndDeletesWithinTheLocalDay(t *testing.T) {
	at := time.Date(2026, 3, 9, 3, 59, 0, 0, time.UTC) // March 8, 23:59 after New York's DST change.
	env := newTestEnv(t, at, time.UTC)
	req := healthapi.PageRequest{
		UIRequest: &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", TZ: "America/New_York", UIVersion: 17}},
		Access:    importAccess(),
	}
	today, err := env.intake.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	runIntakeAction(t, env.intake, req, today, wire.Action{ID: "log", Values: map[string]string{"amount": "250", "note": "With dinner"}})
	protein, _, err := env.intake.Log(t.Context(), AddEntry{Kind: KindProtein, Amount: AmountFromTenths(160), At: at.Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	env.clock.Set(at.Add(time.Minute))
	midnight, _, err := env.intake.Log(t.Context(), AddEntry{Kind: KindWater, Amount: AmountFromTenths(3000)})
	if err != nil {
		t.Fatal(err)
	}
	history := runIntakeAction(t, env.intake, req, today, wire.Action{ID: "range", Values: map[string]string{"days": "7"}}).View
	day := intakeComponent(history, "day-2026-03-08")
	if day.Action == nil || day.Subtitle != "Water 250 ml · Protein 16 g" {
		t.Fatalf("March 8 summary = %q, action = %v", day.Subtitle, day.Action)
	}
	detail := runIntakeAction(t, env.intake, req, history, *day.Action).View
	var water wire.Component
	for _, section := range detail.Sections {
		for _, item := range section.Items {
			if item.Subtitle == "With dinner" {
				water = item
			}
		}
	}
	if !strings.Contains(water.Value, "23:59") || !strings.Contains(water.Value, "Manual") || len(water.Actions) != 1 {
		t.Fatalf("record's time, source or delete is missing: %q, %v", water.Value, water.Actions)
	}
	if other := intakeComponent(detail, string(protein.ID)); !strings.Contains(other.Value, "Unknown source") {
		t.Fatalf("historic protein's source or row is missing: %q", other.Value)
	}
	if other := intakeComponent(detail, string(midnight.ID)); other.Type != "" {
		t.Fatal("entry at the next local midnight appeared in March 8")
	}
	wrongDay := runIntakeAction(t, env.intake, req, detail, wire.Action{ID: "undo", Values: map[string]string{"id": string(midnight.ID)}})
	if wrongDay.Toast != "That entry is no longer available." {
		t.Fatalf("delete outside selected day: %q", wrongDay.Toast)
	}
	readOnly := req
	readOnly.Access = healthapi.NoAccess
	readOnlyDetail := runIntakeAction(t, env.intake, readOnly, history, *day.Action).View
	if len(intakeComponent(readOnlyDetail, water.Key).Actions) != 0 {
		t.Fatal("read-only history offered deletion")
	}
	deleted := runIntakeAction(t, env.intake, req, detail, water.Actions[0].Action).View
	if intakeComponent(deleted, water.Key).Type != "" || intakeComponent(deleted, string(protein.ID)).Type != "row" {
		t.Fatal("deletion did not update the selected day in place")
	}
	refreshed := runIntakeAction(t, env.intake, req, deleted, wire.Action{ID: "back"}).View
	if got := intakeComponent(refreshed, "day-2026-03-08").Subtitle; got != "Water No record · Protein 16 g" {
		t.Fatalf("March 8 summary after deletion = %q", got)
	}
	if got := intakeComponent(refreshed, "day-2026-03-09").Subtitle; got != "Water 300 ml · Protein No record" {
		t.Fatalf("next day's record changed: %q", got)
	}
}

func TestIntakeHistoryPagesBackAndDistinguishesZeroFromNoRecord(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	req := healthapi.PageRequest{UIRequest: &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 17}}}
	// A restored record can contain zero even though the log form requires a positive amount.
	zero, _, err := env.store.AddEntry(t.Context(), AddEntry{ID: "stored-zero", Kind: KindWater, At: now.AddDate(0, 0, -7)})
	if err != nil {
		t.Fatal(err)
	}
	today, err := env.intake.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	history := runIntakeAction(t, env.intake, req, today, wire.Action{ID: "range", Values: map[string]string{"days": "7"}}).View
	if len(intakeCharts(history)) != 0 || !viewContainsIntakeText(history, "No intake records in this period.") {
		t.Fatal("the empty period should have an empty state and no chart")
	}
	older := runIntakeAction(t, env.intake, req, history, wire.Action{ID: "older"}).View
	day := intakeComponent(older, "day-2026-12-23")
	if day.Action == nil || day.Subtitle != "Water 0 ml · Protein No record" {
		t.Fatalf("older period's final day = %q, action=%v", day.Subtitle, day.Action)
	}
	if got := intakeComponent(older, "day-2026-12-22").Subtitle; got != "Water No record · Protein No record" {
		t.Fatalf("day without entries = %q", got)
	}
	charts := intakeCharts(older)
	if len(charts) != 1 {
		t.Fatalf("older period has %d charts, want water only", len(charts))
	}
	points := charts[0].Series[0].Points
	if len(points) != 7 || !points[5].Missing || points[6].Missing || points[6].Value != 0 {
		t.Fatalf("zero and absent points = %+v", points)
	}
	detail := runIntakeAction(t, env.intake, req, older, *day.Action).View
	if got := intakeComponent(detail, string(zero.ID)).Title; got != "0 ml" {
		t.Fatalf("stored zero detail = %q", got)
	}
	back := runIntakeAction(t, env.intake, req, detail, wire.Action{ID: "back"}).View
	if intakeComponent(back, "day-2026-12-23").Action == nil {
		t.Fatal("back lost the older period")
	}
	latest := runIntakeAction(t, env.intake, req, back, wire.Action{ID: "latest"}).View
	if !viewContainsIntakeText(latest, "No intake records in this period.") {
		t.Fatal("Latest failed to return to the current period")
	}

	for _, date := range []string{"", "2027-01-01", "2026-12-23", "2026-12-31T00:00:00Z"} {
		bad := healthapi.PageRequest{UIRequest: &ext.UIRequest{UIParams: wire.UIParams{
			State: latest.State, Action: "day", Values: map[string]string{"date": date},
		}}}
		var rpcErr *ext.Error
		if _, err := env.intake.Action(t.Context(), bad); !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_params" {
			t.Fatalf("opening %q returned %v, want invalid_params", date, err)
		}
	}
}

func TestIntakeHistoryFitsLegacyChartsAndKeepsDeletionReachable(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	entry, _, err := env.intake.Log(t.Context(), AddEntry{Kind: KindProtein, Amount: AmountFromTenths(200), At: now.AddDate(0, 0, -1)})
	if err != nil {
		t.Fatal(err)
	}
	req := healthapi.PageRequest{
		UIRequest: &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 5}},
		Access:    importAccess(),
	}
	today, err := env.intake.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	history := runIntakeAction(t, env.intake, req, today, wire.Action{ID: "range", Values: map[string]string{"days": "30"}}).View
	charts := intakeCharts(history)
	if len(charts) != 1 || wire.ChartUsesV17(&charts[0]) || charts[0].Detail != "Daily goal 60 g" || len(charts[0].Series[0].Points) != 1 {
		t.Fatalf("legacy charts should show one recorded point and a text goal, got %d chart(s)", len(charts))
	}
	day := intakeComponent(history, "day-2026-12-29")
	if day.Action == nil {
		t.Fatal("older client cannot open yesterday")
	}
	detail := runIntakeAction(t, env.intake, req, history, *day.Action).View
	row := intakeComponent(detail, string(entry.ID))
	if row.Action == nil || row.Action.ID != "undo" || row.Action.Confirm == "" || len(row.Actions) != 0 {
		t.Fatalf("older client requires a confirmation on the delete row: %v", row.Action)
	}
}

func TestIntakeLocaleKeysAreComplete(t *testing.T) {
	en := translations["en"]
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			messages := translations[locale]
			if len(messages) != len(en) {
				t.Errorf("found %d keys, want %d", len(messages), len(en))
			}
			for key := range en {
				if strings.TrimSpace(messages[key]) == "" {
					t.Errorf("missing %q", key)
				}
			}
		})
	}
}

func runIntakeAction(t *testing.T, in *Intake, req healthapi.PageRequest, view *wire.View, action wire.Action) *wire.ActionResult {
	t.Helper()
	ui := *req.UIRequest
	ui.State, ui.Action, ui.Values = view.State, action.ID, action.Values
	req.UIRequest = &ui
	result, err := in.Action(t.Context(), req)
	if err != nil || result == nil || result.View == nil {
		t.Fatalf("%s: result=%v err=%v", action.ID, result, err)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatalf("%s: invalid view: %v", action.ID, err)
	}
	return result
}

func intakeComponent(view *wire.View, key string) wire.Component {
	for _, section := range view.Sections {
		for _, component := range section.Items {
			if component.Key == key {
				return component
			}
		}
	}
	return wire.Component{}
}

func intakeCharts(view *wire.View) []wire.Component {
	var charts []wire.Component
	for _, section := range view.Sections {
		for _, component := range section.Items {
			if component.Type == "chart" {
				charts = append(charts, component)
			}
		}
	}
	return charts
}

func viewContainsIntakeText(view *wire.View, value string) bool {
	for _, section := range view.Sections {
		for _, component := range section.Items {
			if component.Text == value {
				return true
			}
		}
	}
	return false
}
