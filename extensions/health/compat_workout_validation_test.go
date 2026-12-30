package main

import (
	"math"
	"testing"
	"time"
)

// sampleCompatWorkout is a valid report of an hour's run that ended now.
func sampleCompatWorkout() compatWorkoutReport {
	now := time.Now().UTC().Truncate(time.Second)
	return compatWorkoutReport{ID: "12345678-1234-1234-1234-123456789abc", Title: "Workout report", Activity: "Running", EnabledAt: now.Add(-2 * time.Hour), Start: now.Add(-time.Hour), End: now, Duration: 3600}
}

func TestCompatWorkoutValidation(t *testing.T) {
	v := sampleCompatWorkout()
	if !compatValidateWorkout(v, time.Now()) {
		t.Fatal("refused a valid workout")
	}
	for name, change := range map[string]func(*compatWorkoutReport){
		"invalid UUID":      func(v *compatWorkoutReport) { v.ID = "12345678-1234-1234-1234-123456789abz" },
		"short UUID":        func(v *compatWorkoutReport) { v.ID = "12345678-1234-1234-1234-123456789ab" },
		"before consent":    func(v *compatWorkoutReport) { v.EnabledAt = v.Start.Add(time.Second) },
		"short":             func(v *compatWorkoutReport) { v.Duration = 599 },
		"duration overflow": func(v *compatWorkoutReport) { v.Duration = 3602 },
		"not finite":        func(v *compatWorkoutReport) { v.Duration = math.NaN() },
		"duplicate minute":  func(v *compatWorkoutReport) { v.HeartRate = []compatWorkoutHR{{1, 100}, {1, 120}} },
		"negative minute":   func(v *compatWorkoutReport) { v.HeartRate = []compatWorkoutHR{{-1, 100}} },
		"outside workout":   func(v *compatWorkoutReport) { v.HeartRate = []compatWorkoutHR{{61, 100}} },
		"future":            func(v *compatWorkoutReport) { v.End = time.Now().Add(24*time.Hour + time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := v
			change(&bad)
			if compatValidateWorkout(bad, time.Now()) {
				t.Fatal("accepted invalid workout")
			}
		})
	}
}

// Splits, elevation and the heart rate's average and maximum (#2526) are checked like the other measurements; an
// older phone's report, without them, stays valid.
func TestCompatWorkoutValidationSplitsElevationAndHeartRate(t *testing.T) {
	f := func(x float64) *float64 { return &x }
	v := sampleCompatWorkout()
	v.ElevationGain, v.HeartRateAvg, v.HeartRateMax = f(42), f(141), f(178)
	v.Splits = []compatWorkoutSplit{{1, 330}, {2, 318.5}, {3, 341}}
	if !compatValidateWorkout(v, time.Now()) {
		t.Fatal("refused a valid workout")
	}
	for name, change := range map[string]func(*compatWorkoutReport){
		"negative elevation":  func(v *compatWorkoutReport) { v.ElevationGain = f(-1) },
		"elevation too high":  func(v *compatWorkoutReport) { v.ElevationGain = f(20001) },
		"zero average":        func(v *compatWorkoutReport) { v.HeartRateAvg = f(0) },
		"maximum over 300":    func(v *compatWorkoutReport) { v.HeartRateMax = f(301) },
		"average over max":    func(v *compatWorkoutReport) { v.HeartRateAvg = f(180) },
		"splits skip a km":    func(v *compatWorkoutReport) { v.Splits = []compatWorkoutSplit{{1, 330}, {3, 330}} },
		"splits from zero":    func(v *compatWorkoutReport) { v.Splits = []compatWorkoutSplit{{0, 330}} },
		"empty split":         func(v *compatWorkoutReport) { v.Splits = []compatWorkoutSplit{{1, 0}} },
		"split not finite":    func(v *compatWorkoutReport) { v.Splits = []compatWorkoutSplit{{1, math.Inf(1)}} },
		"splits past the end": func(v *compatWorkoutReport) { v.Splits = []compatWorkoutSplit{{1, 1800}, {2, 1802}} },
		"too many splits": func(v *compatWorkoutReport) {
			v.Splits = make([]compatWorkoutSplit, compatWorkoutMaxSplit+1)
			for i := range v.Splits {
				v.Splits[i] = compatWorkoutSplit{i + 1, 1}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := v
			change(&bad)
			if compatValidateWorkout(bad, time.Now()) {
				t.Fatal("accepted invalid workout")
			}
		})
	}
}

// A phone clock running ahead of the hub's must not turn a finished workout into a permanent rejection.
func TestCompatWorkoutValidationToleratesClockDrift(t *testing.T) {
	v := sampleCompatWorkout()
	for _, ahead := range []time.Duration{time.Minute + time.Second, 10 * time.Minute, 6 * time.Hour} {
		if !compatValidateWorkout(v, time.Now().Add(-ahead)) {
			t.Fatalf("phone %v ahead: refused", ahead)
		}
	}
}
