package main

import (
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

func TestStillHoldsRejectsNonFiniteNumericValues(t *testing.T) {
	above := 10.0
	below := 30.0
	rules := []struct {
		name string
		rule Rule
	}{
		{name: "above", rule: Rule{ID: "r-above", Entity: "sensor.temp", Above: &above}},
		{name: "below", rule: Rule{ID: "r-below", Entity: "sensor.temp", Below: &below}},
		{name: "range", rule: Rule{ID: "r-range", Entity: "sensor.temp", Above: &above, Below: &below}},
		{name: "attr-above", rule: Rule{ID: "r-attr", Entity: "sensor.temp", Attribute: "temperature", Above: &above}},
		{name: "attr-below", rule: Rule{ID: "r-attr-below", Entity: "sensor.temp", Attribute: "temperature", Below: &below}},
	}
	nonFinite := []string{"NaN", "nan", "+NaN", "-NaN", "Inf", "+Inf", "-Inf", "Infinity", "-Infinity"}

	for _, tc := range rules {
		for _, raw := range nonFinite {
			var current *State
			if tc.rule.Attribute != "" {
				current = st("sensor.temp", "on", map[string]any{tc.rule.Attribute: raw})
			} else {
				current = st("sensor.temp", raw, nil)
			}
			if stillHolds(tc.rule, current) {
				t.Errorf("rule %s falsely held for non-finite value %q", tc.name, raw)
			}
		}
	}
}

func TestWatchNonFiniteSensorStateDoesNotFire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const entity = "sensor.outdoor_temp"
		w := newApp(t.Logf).watch
		w.setSettings([]string{entity + " >5 <50"})

		w.change(entity, st(entity, "2", nil), *st(entity, "NaN", nil))
		w.change(entity, st(entity, "NaN", nil), *st(entity, "+Inf", nil))
		w.change(entity, st(entity, "+Inf", nil), *st(entity, "-Inf", nil))
		synctest.Wait()

		w.mu.Lock()
		got := len(w.queue) + len(w.log) + len(w.sent)
		w.mu.Unlock()
		if got != 0 {
			t.Fatalf("non-finite states fired %d notifications, want 0", got)
		}
	})
}

func TestWatchHoldCanceledWhenEntityLeavesTargetFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const entity = "binary_sensor.front_door"
		w := newApp(t.Logf).watch
		w.setSettings([]string{"binary_sensor.* class=door =on for=1m"})
		key := w.rules()[0].ID + "|" + entity

		doorOn := func() State {
			return *st(entity, "on", map[string]any{"device_class": "door"})
		}
		doorOff := func() State {
			return *st(entity, "off", map[string]any{"device_class": "door"})
		}
		unavailableNoAttr := func() State {
			return *st(entity, "unavailable", nil)
		}

		// Trigger initial hold at t=0.
		off := doorOff()
		w.change(entity, &off, doorOn())
		w.mu.Lock()
		if w.timers[key] == nil {
			w.mu.Unlock()
			t.Fatal("expected hold timer to start")
		}
		w.mu.Unlock()

		// At t=30s, entity drops to unavailable without device_class (no longer targeted).
		time.Sleep(30 * time.Second)
		prevOn := doorOn()
		w.change(entity, &prevOn, unavailableNoAttr())
		w.mu.Lock()
		staleTimer := w.timers[key]
		w.mu.Unlock()
		if staleTimer != nil {
			t.Fatal("hold timer remained active after entity stopped matching target filter")
		}

		// At t=50s, entity comes back on with device_class=door. A fresh 1m hold must start,
		// so at t=60s (original deadline) nothing may fire.
		time.Sleep(20 * time.Second)
		prevUnavail := unavailableNoAttr()
		w.change(entity, &prevUnavail, doorOn())
		time.Sleep(15 * time.Second)
		synctest.Wait()

		w.mu.Lock()
		earlyCount := len(w.queue) + len(w.log) + len(w.sent)
		w.mu.Unlock()
		if earlyCount != 0 {
			t.Fatalf("stale hold fired prematurely after re-entry: got %d firing records, want 0", earlyCount)
		}

		// Full 60s from re-entry (t=50s -> t=110s) must fire once.
		time.Sleep(45 * time.Second)
		synctest.Wait()
		w.mu.Lock()
		finalCount := len(w.queue) + len(w.log)
		_, hasSent := w.sent[key]
		w.mu.Unlock()
		if finalCount != 1 || !hasSent {
			t.Fatalf("expected 1 firing after fresh hold elapsed, got count=%d hasSent=%v", finalCount, hasSent)
		}
	})
}

func TestWatchHoldCallbackRechecksTargetFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const entity = "binary_sensor.kitchen_door"
		w := newApp(t.Logf).watch
		w.setSettings([]string{"binary_sensor@kitchen =on for=1m"})
		hmKitchen := &home{
			Areas:  []Area{{ID: "kitchen", Name: "kitchen"}, {ID: "hallway", Name: "hallway"}},
			Hidden: map[string]bool{},
		}
		hmKitchen.AreaOf = map[string]*Area{entity: &hmKitchen.Areas[0]}
		w.mu.Lock()
		w.hm = hmKitchen
		w.hmAt = time.Now()
		w.mu.Unlock()

		w.change(entity, st(entity, "off", nil), *st(entity, "on", nil))
		w.mu.Lock()
		started := len(w.timers)
		w.mu.Unlock()
		if started != 1 {
			t.Fatalf("expected 1 active hold timer, got %d", started)
		}
		time.Sleep(30 * time.Second)

		// Registry refresh reassigns the entity out of kitchen before the hold expires.
		hmHallway := &home{
			Areas:  []Area{{ID: "kitchen", Name: "kitchen"}, {ID: "hallway", Name: "hallway"}},
			Hidden: map[string]bool{},
		}
		hmHallway.AreaOf = map[string]*Area{entity: &hmHallway.Areas[1]}
		w.mu.Lock()
		w.hm = hmHallway
		w.hmAt = time.Now()
		w.mu.Unlock()

		time.Sleep(35 * time.Second)
		synctest.Wait()
		w.mu.Lock()
		got := len(w.queue) + len(w.log) + len(w.sent)
		w.mu.Unlock()
		if got != 0 {
			t.Fatalf("hold callback fired after entity left target area: got %d, want 0", got)
		}
	})
}

func TestWatchBoundsAndHoldCancellationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useAbove := rapid.Bool().Draw(rt, "useAbove")
		useBelow := rapid.Bool().Draw(rt, "useBelow")
		if !useAbove && !useBelow {
			useAbove = true
		}
		var abovePtr, belowPtr *float64
		if useAbove {
			v := float64(rapid.IntRange(-100, 100).Draw(rt, "above"))
			abovePtr = &v
		}
		if useBelow {
			v := float64(rapid.IntRange(-100, 100).Draw(rt, "below"))
			belowPtr = &v
		}
		rule := Rule{
			ID:          "prop-rule",
			Entity:      "sensor.prop",
			DeviceClass: "temperature",
			Above:       abovePtr,
			Below:       belowPtr,
			For:         60,
		}

		type stepInput struct {
			advance  time.Duration
			kind     int
			raw      string
			hasClass bool
		}
		stepCount := rapid.IntRange(2, 16).Draw(rt, "steps")
		inputs := make([]stepInput, stepCount)
		for i := 0; i < stepCount; i++ {
			advance := time.Duration(rapid.IntRange(1, 25).Draw(rt, fmt.Sprintf("dt_%d", i))) * time.Second
			kind := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("kind_%d", i))
			var raw string
			switch kind {
			case 0:
				raw = "NaN"
			case 1:
				raw = "+Inf"
			case 2:
				raw = "-Inf"
			case 3:
				raw = "unavailable"
			default:
				raw = fmt.Sprintf("%.1f", float64(rapid.IntRange(-150, 150).Draw(rt, fmt.Sprintf("val_%d", i))))
			}
			hasClass := rapid.Bool().Draw(rt, fmt.Sprintf("hasClass_%d", i))
			inputs[i] = stepInput{advance: advance, kind: kind, raw: raw, hasClass: hasClass}
		}

		var failMsg string
		synctest.Test(t, func(stT *testing.T) {
			w := newApp(stT.Logf).watch
			w.mu.Lock()
			w.settings = []Rule{rule}
			w.mu.Unlock()
			key := rule.ID + "|" + rule.Entity

			var prev *State
			var activeSince time.Time
			var firstFireAt time.Time
			hasActive := false
			hasFired := false

			checkFiring := func(step int, phase string, checkElapsed bool) bool {
				w.mu.Lock()
				queueCopy := append([]firing(nil), w.queue...)
				logCopy := append([]fired(nil), w.log...)
				sentAt, hasSent := w.sent[key]
				w.mu.Unlock()

				observed := len(queueCopy) > 0 || len(logCopy) > 0 || hasSent
				if !observed {
					if checkElapsed && hasActive && !hasFired && !time.Now().Before(activeSince.Add(time.Minute)) {
						failMsg = fmt.Sprintf("step %d (%s): hold reached +%s without firing", step, phase, time.Since(activeSince))
						return false
					}
					return true
				}
				if hasFired {
					if !hasSent || !sentAt.Equal(firstFireAt) || len(queueCopy)+len(logCopy) > 1 {
						failMsg = fmt.Sprintf("step %d (%s): unexpected duplicate firing during cooldown (queue=%d log=%d)", step, phase, len(queueCopy), len(logCopy))
						return false
					}
					return true
				}
				if !hasActive {
					failMsg = fmt.Sprintf("step %d (%s): unexpected firing with no active hold (queue=%d log=%d hasSent=%v)", step, phase, len(queueCopy), len(logCopy), hasSent)
					return false
				}
				deadline := activeSince.Add(time.Minute)
				if !hasSent {
					failMsg = fmt.Sprintf("step %d (%s): firing recorded without sent timestamp (queue=%d log=%d)", step, phase, len(queueCopy), len(logCopy))
					return false
				}
				if sentAt.Before(deadline) {
					failMsg = fmt.Sprintf("step %d (%s): premature firing at +%s before 60s hold deadline (sent)", step, phase, sentAt.Sub(activeSince))
					return false
				}
				for _, q := range queueCopy {
					if q.At.Before(deadline) {
						failMsg = fmt.Sprintf("step %d (%s): premature firing at +%s before 60s hold deadline (queue)", step, phase, q.At.Sub(activeSince))
						return false
					}
				}
				for _, l := range logCopy {
					if l.At.Before(deadline) {
						failMsg = fmt.Sprintf("step %d (%s): premature firing at +%s before 60s hold deadline (log)", step, phase, l.At.Sub(activeSince))
						return false
					}
				}
				if time.Now().Before(deadline) {
					failMsg = fmt.Sprintf("step %d (%s): premature firing observed at +%s before 60s hold deadline", step, phase, time.Since(activeSince))
					return false
				}
				firstFireAt = sentAt
				hasFired = true
				hasActive = false
				return true
			}

			for i, in := range inputs {
				time.Sleep(in.advance)
				synctest.Wait()

				// Record and validate any firing timestamp before updating latch state.
				if !checkFiring(i, "after-sleep", true) {
					return
				}

				var attrs map[string]any
				if in.hasClass {
					attrs = map[string]any{"device_class": "temperature"}
				}
				cur := *st(rule.Entity, in.raw, attrs)

				// Property 1: non-finite values never satisfy stillHolds.
				if in.kind <= 2 && stillHolds(rule, &cur) {
					failMsg = fmt.Sprintf("non-finite value %q satisfied stillHolds", in.raw)
					return
				}

				w.change(rule.Entity, prev, cur)

				expectedMatch := in.hasClass && in.kind == 4 && func() bool {
					v := 0.0
					_, _ = fmt.Sscanf(in.raw, "%f", &v)
					if math.IsNaN(v) || math.IsInf(v, 0) {
						return false
					}
					if abovePtr != nil && v <= *abovePtr {
						return false
					}
					if belowPtr != nil && v >= *belowPtr {
						return false
					}
					return true
				}()

				w.mu.Lock()
				timerNow := w.timers[key]
				w.mu.Unlock()

				// Property 2: whenever the current state is untargeted or fails numeric bounds,
				// no hold timer may remain active.
				if !expectedMatch && timerNow != nil {
					failMsg = fmt.Sprintf("step %d: timer still active after non-matching state raw=%q hasClass=%v", i, in.raw, in.hasClass)
					return
				}
				if expectedMatch && !hasActive && !hasFired {
					if timerNow != nil {
						hasActive = true
						activeSince = time.Now()
					}
				} else if !expectedMatch {
					hasActive = false
				}
				// Property 3: a 60s hold rule must never fire synchronously on change or before its deadline.
				if !checkFiring(i, "after-change", false) {
					return
				}

				copyCur := cur
				prev = &copyCur
			}
			// Clean up pending timers before synctest bubble exits.
			w.mu.Lock()
			w.stopTimersLocked()
			w.mu.Unlock()
			w.wg.Wait()
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
