package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	offlineCacheSummaryMaxBytes = 256 << 10
	offlineCacheMaxDays         = 90
)

// The legacy phone_health_summary metric bounds. Only the normalized daily
// values are persisted. Even 90 days of all twelve bounded float64 metrics,
// including the three heart-rate values per day, fit in one 96 KiB record.
var offlineCacheMetricBounds = map[string]struct {
	max      float64
	positive bool
}{
	"steps":              {max: 200000},
	"distance":           {max: 500000},
	"active_energy":      {max: 50000},
	"resting_energy":     {max: 50000},
	"dietary_energy":     {max: 50000},
	"protein":            {max: 10000},
	"carbs":              {max: 10000},
	"fat":                {max: 10000},
	"weight":             {max: 500, positive: true},
	"resting_heart_rate": {max: 300, positive: true},
	"sleep":              {max: 24},
	"heart_rate":         {max: 300, positive: true},
}

type offlineCacheSummaryPayload struct {
	AsOf       string                                `json:"as_of"`
	TimeZone   string                                `json:"time_zone"`
	WindowDays int                                   `json:"window_days"`
	Metrics    []string                              `json:"metrics"`
	Rows       map[string]map[string]json.RawMessage `json:"rows"`
}

func validateOfflineCacheSummary(body []byte, now time.Time) (offlineCacheSummary, error) {
	var payload offlineCacheSummaryPayload
	if err := strictJSONDecode(body, &payload, strictJSONOptions{
		MaxBytes: offlineCacheSummaryMaxBytes, DisallowUnknownFields: true, ExactKeys: true,
	}); err != nil {
		return offlineCacheSummary{}, errors.New("invalid json payload")
	}
	asOf, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(payload.AsOf))
	if err != nil {
		return offlineCacheSummary{}, errors.New("invalid as_of timestamp")
	}
	asOf = asOf.UTC()
	if asOf.After(now.Add(5 * time.Minute)) {
		return offlineCacheSummary{}, errors.New("as_of is in the future")
	}
	if now.Sub(asOf) > offlineCacheTTL {
		return offlineCacheSummary{}, errors.New("snapshot exceeds 48h TTL")
	}
	if payload.WindowDays < 1 || payload.WindowDays > offlineCacheMaxDays {
		return offlineCacheSummary{}, errors.New("window_days out of bounds")
	}
	zone := strings.TrimSpace(payload.TimeZone)
	if len(zone) > 128 {
		return offlineCacheSummary{}, errors.New("time_zone too long")
	}
	location := time.UTC
	if zone != "" {
		location, err = time.LoadLocation(zone)
		if err != nil {
			return offlineCacheSummary{}, errors.New("invalid time_zone")
		}
	}
	if len(payload.Metrics) == 0 || len(payload.Metrics) > len(offlineCacheMetricBounds) {
		return offlineCacheSummary{}, errors.New("invalid metrics list")
	}
	declared := make(map[string]bool, len(payload.Metrics))
	for _, metric := range payload.Metrics {
		if _, known := offlineCacheMetricBounds[metric]; !known || declared[metric] {
			return offlineCacheSummary{}, errors.New("unknown or duplicate metric")
		}
		declared[metric] = true
	}
	rows, err := normalizeOfflineCacheRows(payload.Rows, asOf.In(location).Format(time.DateOnly), declared)
	if err != nil {
		return offlineCacheSummary{}, err
	}
	metrics := slices.Clone(payload.Metrics)
	slices.Sort(metrics)
	canonical, err := json.Marshal(struct {
		TimeZone   string          `json:"time_zone"`
		WindowDays int             `json:"window_days"`
		Metrics    []string        `json:"metrics"`
		Rows       json.RawMessage `json:"rows"`
	}{zone, payload.WindowDays, metrics, rows})
	if err != nil {
		return offlineCacheSummary{}, errors.New("failed to encode normalized rows")
	}
	digest := sha256.Sum256(canonical)
	return offlineCacheSummary{
		AsOf: asOf, ExpiresAt: asOf.Add(offlineCacheTTL), TimeZone: zone, WindowDays: payload.WindowDays,
		Metrics: payload.Metrics, RowsJSON: rows, ContentSHA256: digest[:], PayloadBytes: len(body), UpdatedAt: now,
	}, nil
}

func normalizeOfflineCacheRows(rows map[string]map[string]json.RawMessage, lastDay string, declared map[string]bool) (json.RawMessage, error) {
	if rows == nil {
		return nil, errors.New("rows object is required")
	}
	if len(rows) > offlineCacheMaxDays {
		return nil, errors.New("too many day rows")
	}
	normalized := make(map[string]map[string]any, len(rows))
	for day, row := range rows {
		parsed, err := time.Parse(time.DateOnly, day)
		if err != nil || parsed.Format(time.DateOnly) != day {
			return nil, errors.New("invalid calendar date")
		}
		if day > lastDay {
			return nil, errors.New("row date is after as_of")
		}
		if row == nil {
			return nil, errors.New("invalid row map")
		}
		values := make(map[string]any, len(row))
		for metric, raw := range row {
			if !declared[metric] {
				return nil, errors.New("undeclared metric in rows")
			}
			value, err := offlineCacheMetricValue(metric, raw)
			if err != nil {
				return nil, err
			}
			values[metric] = value
		}
		normalized[day] = values
	}
	return json.Marshal(normalized)
}

func offlineCacheMetricValue(metric string, raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("invalid %s value", metric)
	}
	bound := offlineCacheMetricBounds[metric]
	if metric == "heart_rate" {
		return offlineCacheHeartRate(trimmed, bound.max)
	}
	if strings.ContainsRune(`"{[tf`, rune(trimmed[0])) {
		return nil, fmt.Errorf("invalid %s scalar type", metric)
	}
	var value float64
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return nil, fmt.Errorf("invalid %s number", metric)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("non-finite %s value", metric)
	}
	if value < 0 || value > bound.max || (bound.positive && value == 0) {
		return nil, fmt.Errorf("%s out of range", metric)
	}
	return value, nil
}

func offlineCacheHeartRate(raw []byte, maxBPM float64) (any, error) {
	if raw[0] != '{' {
		return nil, errors.New("heart_rate must be an object")
	}
	var value struct {
		Average *float64 `json:"average"`
		Min     *float64 `json:"min,omitempty"`
		Max     *float64 `json:"max,omitempty"`
	}
	if err := strictJSONDecode(raw, &value, strictJSONOptions{DisallowUnknownFields: true, ExactKeys: true}); err != nil {
		return nil, errors.New("invalid heart_rate object")
	}
	if value.Average == nil {
		return nil, errors.New("heart_rate average is required")
	}
	if *value.Average <= 0 || *value.Average > maxBPM {
		return nil, errors.New("heart_rate average out of range")
	}
	if value.Min != nil && (*value.Min <= 0 || *value.Min > *value.Average) {
		return nil, errors.New("heart_rate min out of range")
	}
	if value.Max != nil && (*value.Max < *value.Average || *value.Max > maxBPM) {
		return nil, errors.New("heart_rate max out of range")
	}
	return value, nil
}
