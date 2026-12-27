package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOutingToolKeepsTheScheduleLocalAndReusesOneForecast(t *testing.T) {
	f := newFakeSite(t)
	at := outingInstant(t, "2026-06-14T00:00:00Z")
	f.serve("/v1/forecast", string(outingTestBody(t, "Europe/Berlin", at, 54, nil)))
	a := testApp(t, f, `{"cities":["Example 52.52,13.41"],"temperature_unit":"fahrenheit","wind_unit":"ms"}`)
	now := at.Add(4 * time.Hour)
	calls := 0
	clock := func() time.Time { calls++; return now }
	args := json.RawMessage(`{"city":"Example","windows":[
        {"start":"2026-06-14T10:15:00+02:00","end":"2026-06-14T12:45:00+02:00"},
        {"start":"2026-06-14T13:30:00+02:00","end":"2026-06-14T14:15:00+02:00"}
    ],"min_c":-1.5,"max_gust_kmh":39.3}`)
	text, err := a.toolOutings(t.Context(), args, clock)
	if err != nil {
		t.Fatal(err)
	}
	var first outingReport
	if err := json.Unmarshal([]byte(text), &first); err != nil {
		t.Fatal(err)
	}
	if first.City != "Example" || first.Source != "Open-Meteo" || first.Zone != "Europe/Berlin" ||
		first.TemperatureUnit != "°F" || first.GustUnit != "m/s" || first.ReadAt.IsZero() ||
		!first.AsOf.Equal(now) || len(first.Windows) != 2 || first.Windows[0].Hours != 3 || calls != 1 {
		t.Fatal(text)
	}
	// The cached response can still be current while an outing has started.
	now = at.Add(9 * time.Hour)
	text, err = a.toolOutings(t.Context(), args, clock)
	if err != nil {
		t.Fatal(err)
	}
	var second outingReport
	if err := json.Unmarshal([]byte(text), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Ranking) != 1 || second.Ranking[0] != 2 || !second.ReadAt.Equal(first.ReadAt) ||
		second.Windows[0].Status != "past" || calls != 2 {
		t.Fatal(text)
	}
	if _, err := a.toolOutings(t.Context(), json.RawMessage(`{"hours":2,"days":2}`), clock); err != nil {
		t.Fatal(err)
	}
	if f.hit("/v1/forecast") != 1 || f.hit("/v1/search") != 0 || f.hit("/v1/air-quality") != 0 {
		t.Fatal("unexpected requests")
	}
	a.client.mu.Lock()
	defer a.client.mu.Unlock()
	if len(a.client.cache) != 1 {
		t.Fatal("times or thresholds varied the cache key")
	}
	for key := range a.client.cache {
		u, err := url.Parse(key)
		if err != nil {
			t.Fatal(err)
		}
		want := url.Values{
			"latitude": {"52.5200"}, "longitude": {"13.4100"}, "timezone": {"auto"}, "timeformat": {"unixtime"},
			"forecast_days": {"8"}, "hourly": {"temperature_2m,precipitation_probability,wind_gusts_10m"},
			"temperature_unit": {"celsius"}, "wind_speed_unit": {"kmh"},
		}
		if u.Path != "/v1/forecast" || !reflect.DeepEqual(u.Query(), want) {
			t.Fatal("unexpected forecast query", u.Query())
		}
	}
}

func TestOutingToolMalformedSeriesCannotPoisonTheCacheOrClaimSync(t *testing.T) {
	f := newFakeSite(t)
	at := outingInstant(t, "2026-06-14T00:00:00Z")
	good := outingTestBody(t, "UTC", at, 50, nil)
	f.serve("/v1/forecast", strings.Replace(string(good), "unixtime", "private unit", 1))
	a := testApp(t, f, "")
	args := json.RawMessage(`{"hours":2,"days":1}`)
	clock := func() time.Time { return at }
	text, err := a.toolOutings(t.Context(), args, clock)
	if !errors.Is(err, errOutingForecast) || text != "" || strings.Contains(err.Error(), "private") {
		t.Fatal(text, err)
	}
	if status := a.status(); status.State != "error" || status.LastSync != nil || strings.Contains(status.Error, "private") {
		t.Fatal(status)
	}
	f.serve("/v1/forecast", string(good))
	text, err = a.toolOutings(t.Context(), args, clock)
	if err != nil || f.hit("/v1/forecast") != 2 || a.status().State != "ok" || !strings.Contains(text, "best") {
		t.Fatal(text, err)
	}
	path := outingURL(defaultCity)
	a.rejectOutingRead(path, reading{body: []byte("old"), at: at})
	if _, err := a.toolOutings(t.Context(), args, clock); err != nil || f.hit("/v1/forecast") != 2 {
		t.Fatal("unrelated cache entry evicted")
	}
}

func TestOutingConnectorAndCancellation(t *testing.T) {
	f := newFakeSite(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	f.serve("/v1/forecast", string(outingTestBody(t, "UTC", today, 76, nil)))
	a := testApp(t, f, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, "weather_outings", json.RawMessage(`{"hours":1}`)); !errors.Is(err, context.Canceled) || f.hit("/v1/forecast") != 0 {
		t.Fatal("cancelled tool made a request", err)
	}
	out, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"weather","name":"weather_outings","args":{"hours":1,"days":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	var r outingReport
	if err := json.Unmarshal([]byte(out.(map[string]any)["text"].(string)), &r); err != nil || len(r.Days) != 2 || r.Days[1].Best == nil {
		t.Fatal(err, out)
	}
}

func TestOutingArgumentsFailBeforeResolvingACity(t *testing.T) {
	a := testApp(t, newFakeSite(t), "")
	slot := `{"start":"2026-09-01T08:00:00Z","end":"2026-09-01T09:00:00Z"}`
	for _, raw := range []string{
		"", "null", "{}", `{"hours":0}`, `{"days":2}`, `{"hours":13}`, `{"hours":1,"days":8}`,
		`{"hours":1,"start_hour":10,"end_hour":8}`, `{"hours":1,"start_hour":-1}`, `{"hours":1,"end_hour":25}`,
		`{"hours":1,"min_c":3,"max_c":2}`, `{"hours":1,"max_gust_kmh":-0.5}`,
		`{"hours":1,"max_precipitation_percent":101}`, `{"hours":1,"min_c":null}`,
		`{"hours":1,"city":"private/path"}`, `{"hours":1,"City":"private"}`,
		`{"hours":1,"hours":2}`, `{"hours":2} true`, `{"windows":[]}`,
		`{"windows":[` + slot + `],"days":1}`, `{"windows":[` + slot + `],"hours":1}`,
		`{"windows":[` + strings.TrimSuffix(strings.Repeat(slot+",", 13), ",") + `]}`,
		`{"windows":[{"start":"2026-09-01T08:00:00","end":"2026-09-01T09:00:00Z"}]}`,
		`{"windows":[{"start":"2026-09-01T08:00:00Z","end":"2026-09-01T08:00:00Z"}]}`,
		`{"windows":[{"start":"2026-09-01T08:00:01Z","end":"2026-09-01T09:00:00Z"}]}`,
		`{"windows":[{"start":"2026-09-01T00:00:00Z","end":"2026-09-01T13:00:00Z"}]}`,
		`{"windows":[{"start":"a","start":"2026-09-01T08:00:00Z","end":"2026-09-01T09:00:00Z"}]}`,
	} {
		text, err := callTool(t, a, "weather_outings", raw)
		if text != "" || !errors.Is(err, errOutingInput) || strings.Contains(err.Error(), "private") {
			t.Fatalf("invalid arguments: %q %s %v", raw, text, err)
		}
	}
	if a.status().LastSync != nil {
		t.Fatal("invalid input caused a request")
	}
}

func TestOutingParserRejectsBrokenUnitsTimeAndColumns(t *testing.T) {
	start := outingInstant(t, "2026-06-14T00:00:00Z")
	for _, edit := range []func(map[string][]any){
		func(h map[string][]any) { h["time"][2] = h["time"][1] },
		func(h map[string][]any) { h["time"][1] = start.Unix() + 90 },
		func(h map[string][]any) { h["time"][0] = nil },
		func(h map[string][]any) { h["precipitation_probability"][2] = 101 },
		func(h map[string][]any) { h["temperature_2m"] = h["temperature_2m"][:2] },
		func(h map[string][]any) { h["wind_gusts_10m"][1] = -1 },
	} {
		if _, err := parseOutingSeries(outingTestBody(t, "UTC", start, 3, edit)); !errors.Is(err, errOutingForecast) {
			t.Fatal(err)
		}
	}
	valid := string(outingTestBody(t, "UTC", start, 3, nil))
	for _, bad := range []string{
		strings.Replace(valid, "UTC", "Local", 1), strings.Replace(valid, "UTC", "Missing/City", 1),
		strings.Replace(valid, "km/h", "mph", 1), strings.Replace(valid, "°C", "°F", 1),
		strings.Replace(valid, `"timezone"`, `"timezone":"UTC","timezone"`, 1),
		strings.Replace(valid, `"time":`, `"time":[],"time":`, 1), valid + "{}",
		fmt.Sprintf(`{"hourly":%s}`, valid),
	} {
		if _, err := parseOutingSeries([]byte(bad)); !errors.Is(err, errOutingForecast) {
			t.Fatal("bad series accepted", err)
		}
	}
}
