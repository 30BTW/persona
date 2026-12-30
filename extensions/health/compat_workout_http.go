package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

const (
	compatWorkoutMaxBody  = 1 << 20
	compatWorkoutMaxHR    = 10080
	compatWorkoutMaxSplit = 1000
)

type compatWorkoutReport struct {
	ID            string               `json:"id"`
	Title         string               `json:"title"`
	Activity      string               `json:"activity"`
	Source        string               `json:"source"`
	Start         time.Time            `json:"start"`
	End           time.Time            `json:"end"`
	EnabledAt     time.Time            `json:"enabled_at"`
	Duration      float64              `json:"duration"`
	Distance      *float64             `json:"distance,omitempty"`
	Energy        *float64             `json:"energy,omitempty"`
	HeartRate     []compatWorkoutHR    `json:"heart_rate,omitempty"`
	ElevationGain *float64             `json:"elevation_gain,omitempty"`
	HeartRateAvg  *float64             `json:"heart_rate_avg,omitempty"`
	HeartRateMax  *float64             `json:"heart_rate_max,omitempty"`
	Splits        []compatWorkoutSplit `json:"splits,omitempty"`
}

type compatWorkoutHR struct {
	Minute int     `json:"minute"`
	BPM    float64 `json:"bpm"`
}

type compatWorkoutSplit struct {
	KM      int     `json:"km"`
	Seconds float64 `json:"seconds"`
}

func compatValidateWorkout(v compatWorkoutReport, now time.Time) bool {
	if !compatUUIDPattern.MatchString(v.ID) || v.EnabledAt.IsZero() || v.Start.Before(v.EnabledAt) ||
		!v.End.After(v.Start) || v.End.After(now.Add(24*time.Hour)) ||
		v.Duration < 600 || v.Duration > v.End.Sub(v.Start).Seconds()+1 ||
		v.End.Sub(v.Start) > 7*24*time.Hour ||
		len(v.Title) > 200 || len(v.Source) > 256 || len(v.Activity) > 80 || len(v.HeartRate) > compatWorkoutMaxHR {
		return false
	}
	for _, value := range []*float64{&v.Duration, v.Distance, v.Energy, v.ElevationGain} {
		if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0) {
			return false
		}
	}
	if v.ElevationGain != nil && *v.ElevationGain > 20000 {
		return false
	}
	for _, value := range []*float64{v.HeartRateAvg, v.HeartRateMax} {
		if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value <= 0 || *value > 300) {
			return false
		}
	}
	if v.HeartRateAvg != nil && v.HeartRateMax != nil && *v.HeartRateAvg > *v.HeartRateMax {
		return false
	}
	if len(v.Splits) > compatWorkoutMaxSplit {
		return false
	}
	var splitTotal float64
	for i, split := range v.Splits {
		if split.KM != i+1 || math.IsNaN(split.Seconds) || math.IsInf(split.Seconds, 0) || split.Seconds <= 0 {
			return false
		}
		splitTotal += split.Seconds
	}
	if splitTotal > v.End.Sub(v.Start).Seconds()+1 {
		return false
	}
	lastMinute := -1
	for _, point := range v.HeartRate {
		if point.Minute <= lastMinute || point.Minute > int(v.End.Sub(v.Start).Minutes()) ||
			point.BPM <= 0 || point.BPM > 300 || math.IsNaN(point.BPM) || math.IsInf(point.BPM, 0) {
			return false
		}
		lastMinute = point.Minute
	}
	return true
}

func (svc *service) compatWorkout(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	// The phone drops a report for good on 400. Only one that arrived whole and is wrong, or is too large, gets it.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, compatWorkoutMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		} else {
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		}
		return
	}
	var report compatWorkoutReport
	var firstJSON json.RawMessage
	// As in the legacy handler, only the first JSON value is decoded and unknown
	// fields are ignored. Retain exactly that value: the receipt DTO stores it as
	// JSON, so a second value or trailing garbage must not be included.
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&firstJSON); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		return
	}
	if err := strictJSONValidateObject(firstJSON, compatWorkoutMaxBody); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		return
	}
	if err := json.Unmarshal(firstJSON, &report); err != nil {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		return
	}
	if !compatValidateWorkout(report, svc.clock.Now()) {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		return
	}
	report.ID = strings.ToLower(report.ID)
	// Only a Manager up to v0.29 names a task: it saved it and waits for the receipt (SubmitScheduled). Goes when
	// v0.29 leaves the support window.
	taskID := r.Header.Get("X-Health-Workout-Task")
	if taskID != "" && taskID != devices.TaskID(report.ID) {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.workout_task"))
		return
	}
	d := svc.currentDevices()
	if d == nil || d.WorkoutReceipts() == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	typed := devices.WorkoutReport{
		ID: report.ID, Title: report.Title, Activity: report.Activity, Source: report.Source,
		Start: report.Start, End: report.End, Duration: report.Duration, Distance: report.Distance,
		Energy: report.Energy, ElevationGain: report.ElevationGain,
		HeartRateAvg: report.HeartRateAvg, HeartRateMax: report.HeartRateMax,
	}
	var result devices.WorkoutResult
	if taskID != "" {
		result, err = d.WorkoutReceipts().SubmitScheduled(r.Context(), typed, firstJSON, taskID)
	} else {
		result, err = d.WorkoutReceipts().SubmitRaw(r.Context(), typed, firstJSON)
	}
	if err != nil {
		if errors.Is(err, devices.ErrInvalidQuery) {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if result.Duplicate {
		// A Manager up to v0.29 rolls back the task it just saved when another upload won the race.
		w.Header().Set("X-Health-Workout-Duplicate", "1")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"accepted":true}`))
}

// compatWorkoutReceipt reports whether the durable plugin receipt already exists. It never creates a task or receipt.
// Only a Manager up to v0.29 asks; it goes with the task header above.
func (svc *service) compatWorkoutReceipt(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	workoutID := r.PathValue("id")
	if !compatUUIDPattern.MatchString(workoutID) {
		compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
		return
	}
	d := svc.currentDevices()
	if d == nil || d.WorkoutReceipts() == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	_, found, err := d.WorkoutReceipts().Reconcile(r.Context(), workoutID)
	if err != nil {
		if errors.Is(err, devices.ErrInvalidQuery) {
			compatWriteError(w, http.StatusBadRequest, "bad_request", compatMessage(lang, "compat.error.workout"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	compatWriteJSON(w, http.StatusOK, map[string]bool{"found": found})
}
