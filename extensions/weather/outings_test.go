package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func outingInstant(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func outingTestBody(t *testing.T, zone string, from time.Time, n int, edit func(map[string][]any)) []byte {
	t.Helper()
	h := map[string][]any{}
	for i := range n {
		h["time"] = append(h["time"], from.Add(time.Duration(i)*time.Hour).Unix())
		h["temperature_2m"] = append(h["temperature_2m"], 10.0+float64(i%8))
		h["precipitation_probability"] = append(h["precipitation_probability"], 20)
		h["wind_gusts_10m"] = append(h["wind_gusts_10m"], 18)
	}
	if edit != nil {
		edit(h)
	}
	data, err := json.Marshal(map[string]any{
		"timezone": zone, "hourly": h,
		"hourly_units": map[string]string{"time": "unixtime", "precipitation_probability": "%", "temperature_2m": "°C", "wind_gusts_10m": "km/h"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func outingTestReport(t *testing.T, body []byte, args string, now time.Time, cfg Config) outingReport {
	t.Helper()
	series, err := parseOutingSeries(body)
	if err != nil {
		t.Fatal(err)
	}
	q, err := parseOutingRequest(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return series.compare(q, now, cfg)
}

func TestOutingsAlignPrecedingHoursAndPartialBoundaries(t *testing.T) {
	now := outingInstant(t, "2026-03-03T09:00:00Z")
	body := outingTestBody(t, "Europe/London", now, 7, func(h map[string][]any) {
		h["precipitation_probability"] = []any{91, 87, 0, 21, 9, 0, 33}
		h["wind_gusts_10m"] = []any{52, 41, 18, 27, 18, 9, 21}
	})
	r := outingTestReport(t, body, `{"windows":[
        {"start":"2026-03-03T10:00:00Z","end":"2026-03-03T11:00:00Z"},
        {"start":"2026-03-03T10:30:00Z","end":"2026-03-03T11:10:00Z"},
        {"start":"2026-03-03T14:00:00+01:00","end":"2026-03-03T15:00:00+01:00"}
    ]}`, now, Config{TemperatureUnit: "fahrenheit", WindUnit: "ms"})
	if len(r.Windows) != 3 || len(r.Days) != 0 || r.TemperatureUnit != "°F" || r.GustUnit != "m/s" ||
		!slices.Equal(r.Ranking, []int{3, 1, 2}) {
		t.Fatalf("ranking: %+v", r)
	}
	a, b, c := r.Windows[0], r.Windows[1], r.Windows[2]
	if a.Values == nil || a.Values.Precipitation != 0 || a.Values.Gust != 5 ||
		a.Values.Low != 51.8 || a.Values.High != 53.6 || a.Status != "match" || a.Hours != 1 {
		t.Fatalf("included weather before the start or after the finish: %+v", a)
	}
	if b.Values == nil || b.Hours != 2 || b.Values.Precipitation != 21 || b.Values.Gust != 7.5 ||
		b.SampleFrom.Format("15:04") != "10:00" || b.SampleThrough.Format("15:04") != "12:00" {
		t.Fatalf("clipped an hourly bin at a partial boundary: %+v", b)
	}
	if c.Start.Format("15:04") != "13:00" || c.Values.Gust != 2.5 {
		t.Fatal(c)
	}
}

func TestOutingsExcludePastMissingAndUncoveredChoices(t *testing.T) {
	at := outingInstant(t, "2026-07-01T08:00:00Z")
	body := outingTestBody(t, "UTC", at, 8, func(h map[string][]any) {
		h["precipitation_probability"][2] = nil
		h["wind_gusts_10m"][3] = nil
		h["temperature_2m"][4] = nil
		for key, v := range h {
			h[key] = slices.Delete(v, 6, 7)
		}
	})
	var windows []string
	for hour := 8; hour <= 15; hour++ {
		windows = append(windows, fmt.Sprintf(`{"start":"2026-07-01T%02d:00:00Z","end":"2026-07-01T%02d:00:00Z"}`, hour, hour+1))
	}
	r := outingTestReport(t, body, `{"windows":[`+strings.Join(windows, ",")+`]}`, at.Add(time.Minute), Config{})
	if len(r.Ranking) != 0 || len(r.Windows) != 8 {
		t.Fatal(r)
	}
	for i, w := range r.Windows {
		want := "incomplete"
		if i == 0 {
			want = "past"
		}
		if i == 7 {
			want = "outside_forecast"
		}
		if w.Status != want || w.Values != nil || w.Number != i+1 {
			t.Errorf("window %d: %+v", i, w)
		}
	}
	if !slices.Contains(r.Windows[1].Reasons, "precipitation") || !slices.Contains(r.Windows[2].Reasons, "gust") ||
		!slices.Contains(r.Windows[3].Reasons, "temperature") || !slices.Contains(r.Windows[5].Reasons, "hour") {
		t.Fatal("lost the missing field", r)
	}
}

func TestOutingsUseUnroundedPreferencesBeforeDisplayConversion(t *testing.T) {
	now := outingInstant(t, "2026-06-12T10:00:00Z")
	body := outingTestBody(t, "UTC", now, 5, func(h map[string][]any) {
		h["precipitation_probability"] = []any{99, 0, 1, 0, 0}
		h["wind_gusts_10m"] = []any{90, 18.01, 18, 18, 18}
		h["temperature_2m"] = []any{11, 12, 16, 14, 10}
	})
	r := outingTestReport(t, body, `{"min_c":11,"max_c":14,"max_gust_kmh":18,"max_precipitation_percent":0,
      "windows":[{"start":"2026-06-12T10:00:00Z","end":"2026-06-12T11:00:00Z"},
      {"start":"2026-06-12T11:00:00Z","end":"2026-06-12T12:00:00Z"},
      {"start":"2026-06-12T13:00:00Z","end":"2026-06-12T14:00:00Z"}]}`, now, Config{WindUnit: "ms"})
	if len(r.Ranking) > 0 || r.Windows[0].Status != "outside_preferences" || r.Windows[0].Values.Gust != 5 ||
		!slices.Contains(r.Windows[0].Reasons, "gust") || !slices.Contains(r.Windows[1].Reasons, "precipitation") ||
		!slices.Contains(r.Windows[1].Reasons, "too_warm") || !slices.Contains(r.Windows[2].Reasons, "too_cold") {
		t.Fatal(r)
	}
}

func TestOutingsDailySearchUsesElapsedHoursAtClockTransitions(t *testing.T) {
	for _, tc := range []struct {
		start  string
		count  int
		finish string
	}{
		{"2026-03-08T00:00:00-05:00", 3, "03:00-04:00"},
		{"2026-11-01T00:00:00-04:00", 5, "01:00-05:00"},
	} {
		now := outingInstant(t, tc.start)
		body := outingTestBody(t, "America/New_York", now, 30, func(h map[string][]any) {
			h["precipitation_probability"][2] = 0
		})
		r := outingTestReport(t, body, `{"hours":1,"days":1,"start_hour":0,"end_hour":4}`, now, Config{})
		if len(r.Days) != 1 || r.Days[0].Matches != tc.count || r.Days[0].Considered != tc.count || r.Days[0].Best == nil {
			t.Fatal(r)
		}
		best := *r.Days[0].Best
		if best.Start.Format("15:04-07:00") != "01:00"+tc.start[len(tc.start)-6:] || best.End.Format("15:04-07:00") != tc.finish ||
			best.End.Sub(best.Start) != time.Hour || best.Values.Precipitation != 0 {
			t.Fatalf("clock transition: %+v", best)
		}
	}
}

func TestOutingsDailyCoverageSeparatesBlockedAndUnknown(t *testing.T) {
	start := outingInstant(t, "2026-05-31T00:00:00+05:45")
	body := outingTestBody(t, "Asia/Kathmandu", start, 24, func(h map[string][]any) {
		h["precipitation_probability"][11] = nil
		h["precipitation_probability"][12] = 90
	})
	r := outingTestReport(t, body, `{"hours":1,"days":2,"start_hour":9,"end_hour":13,"max_precipitation_percent":25}`, start.Add(9*time.Hour+time.Minute), Config{})
	if len(r.Days) != 2 || r.Days[0].Date != "2026-05-31" || r.Days[1].Date != "2026-06-01" {
		t.Fatal(r)
	}
	d := r.Days[0]
	if r.BestDate != d.Date || d.Missing["precipitation"] != 1 || d.Exclusions["precipitation"] != 1 ||
		d.Considered != 3 || d.Incomplete != 1 || d.Excluded != 1 || d.Matches != 1 || d.Best == nil ||
		d.Best.Start.Format("15:04-07:00") != "12:00+05:45" || r.Days[1].Outside != 4 || r.Days[1].Best != nil {
		t.Fatal("past or missing bins entered the selection", r)
	}
}
