package briefing

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func oraclePlan(f snapshot) plan {
	waiting, accept := f.Waiting, f.Accept
	if waiting < 0 {
		waiting = 0
	}
	if accept < 0 {
		accept = 0
	}
	p := plan{
		FallbackOnly: f.Report,
		Checkpoint:   !f.Report && !f.Truncated,
		WaitingRows:  min(waiting, 30),
		AcceptRows:   min(accept, 30),
	}
	if !f.WaitingUnknown && waiting > 0 {
		p.Summary = append(p.Summary, "waiting")
	}
	for _, section := range []struct {
		name  string
		total int
	}{
		{"failed", f.Failed}, {"done", f.Done}, {"accept", accept},
		{"later", f.Later}, {"topics", f.Topics},
	} {
		if section.total > 0 {
			p.Summary = append(p.Summary, section.name)
		}
	}
	if f.Incomplete || f.Truncated {
		p.Summary = append(p.Summary, "incomplete")
	}
	recentDisable := f.UndatedDisable ||
		(f.DisabledAt != nil && !f.DisabledAt.IsZero() && !f.DisabledAt.Before(f.At.Add(-12*time.Hour)))
	p.Quiet = !f.Report && !f.WaitingUnknown && len(p.Summary) == 0 &&
		f.Progress <= 0 && f.Decisions <= 0 && f.Followups <= 0 && f.Changes <= 0 &&
		f.Captures <= 0 && f.Suggestions <= 0 && f.Contributions <= 0 && !f.Day &&
		!f.Activity && !f.Confirmations && !f.LeaderUpdate && !f.DirectionUpdate && !recentDisable
	if len(p.Summary) == 0 {
		if f.WaitingUnknown {
			p.Summary = []string{"waiting_unknown"}
		} else {
			p.Summary = []string{"none"}
		}
	}
	return p
}

func hostAcceptsPlan(f snapshot, report, truncated bool, p plan) bool {
	if p.FallbackOnly != report || len(p.Summary) == 0 || len(p.Summary) > 7 {
		return false
	}
	if p.WaitingRows < 0 || p.WaitingRows > min(30, f.Waiting) {
		return false
	}
	if p.AcceptRows < 0 || p.AcceptRows > min(30, f.Accept) {
		return false
	}
	if (report || truncated) && (p.Checkpoint || p.Quiet) {
		return false
	}
	if slices.Contains(p.Summary, "incomplete") != (f.Incomplete || truncated) {
		return false
	}
	return true
}

func TestBriefingPlanStateMachineSeeded(test *testing.T) {
	prog := Program()
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC-5", -5*3600),
		time.FixedZone("UTC+5:30", 5*3600+1800),
		mustLoadZone(test, "America/New_York"),
		mustLoadZone(test, "Europe/Berlin"),
		mustLoadZone(test, "Australia/Sydney"),
	}
	baseInstants := []time.Time{
		time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 21, 23, 59, 59, 999999999, time.UTC),
		time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC),
		time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC),
	}
	countBounds := []int{0, 1, 2, 29, 30, 31, 32, 45, 100}

	type countField struct {
		name string
		set  func(*snapshot, int)
	}
	countFields := []countField{
		{"Waiting", func(s *snapshot, v int) { s.Waiting = v }},
		{"Failed", func(s *snapshot, v int) { s.Failed = v }},
		{"Done", func(s *snapshot, v int) { s.Done = v }},
		{"Accept", func(s *snapshot, v int) { s.Accept = v }},
		{"Later", func(s *snapshot, v int) { s.Later = v }},
		{"Topics", func(s *snapshot, v int) { s.Topics = v }},
		{"Progress", func(s *snapshot, v int) { s.Progress = v }},
		{"Decisions", func(s *snapshot, v int) { s.Decisions = v }},
		{"Followups", func(s *snapshot, v int) { s.Followups = v }},
		{"Changes", func(s *snapshot, v int) { s.Changes = v }},
		{"Captures", func(s *snapshot, v int) { s.Captures = v }},
		{"Suggestions", func(s *snapshot, v int) { s.Suggestions = v }},
		{"Contributions", func(s *snapshot, v int) { s.Contributions = v }},
	}
	type boolField struct {
		name string
		set  func(*snapshot, bool)
	}
	boolFields := []boolField{
		{"Report", func(s *snapshot, v bool) { s.Report = v }},
		{"Truncated", func(s *snapshot, v bool) { s.Truncated = v }},
		{"WaitingUnknown", func(s *snapshot, v bool) { s.WaitingUnknown = v }},
		{"Incomplete", func(s *snapshot, v bool) { s.Incomplete = v }},
		{"Day", func(s *snapshot, v bool) { s.Day = v }},
		{"Activity", func(s *snapshot, v bool) { s.Activity = v }},
		{"Confirmations", func(s *snapshot, v bool) { s.Confirmations = v }},
		{"LeaderUpdate", func(s *snapshot, v bool) { s.LeaderUpdate = v }},
		{"DirectionUpdate", func(s *snapshot, v bool) { s.DirectionUpdate = v }},
		{"UndatedDisable", func(s *snapshot, v bool) { s.UndatedDisable = v }},
	}
	mutationNames := []string{"At", "DisabledAt"}
	for _, field := range countFields {
		mutationNames = append(mutationNames, field.name)
	}
	for _, field := range boolFields {
		mutationNames = append(mutationNames, field.name)
	}

	invalidBodies := []struct {
		name  string
		build func(valid string) string
	}{
		{"negative", func(string) string { return `{"At":"2026-12-01T00:00:00Z","Waiting":-1}` }},
		{"unknown", func(string) string { return `{"At":"2026-12-01T00:00:00Z","Unknown":1}` }},
		{"null", func(string) string { return `{"At":"2026-12-01T00:00:00Z","Report":null}` }},
		{"duplicate", func(string) string { return `{"At":"2026-12-01T00:00:00Z","Waiting":1,"Waiting":2}` }},
		{"float", func(string) string { return `{"At":"2026-12-01T00:00:00Z","Waiting":1.5}` }},
		{"casefolded", func(string) string { return `{"At":"2026-12-01T00:00:00Z","waiting":1}` }},
		{"oversized", func(valid string) string {
			trimmed := strings.TrimSpace(valid)
			if len(trimmed) > maxPrepareBodyBytes {
				return trimmed
			}
			return trimmed + strings.Repeat(" ", maxPrepareBodyBytes+1-len(trimmed))
		}},
		{"truncated", func(string) string { return `{"At":"2026-12-01T00:00:00Z"` }},
		{"top_array", func(string) string { return `[]` }},
	}

	const seeds = 16
	const stepsPerSeed = 160
	coverage := struct {
		steps                              int
		quiet, nonquiet                    int
		checkpointTrue, checkpointFalse    int
		fallbackTrue, fallbackFalse        int
		quietToActive, activeToQuiet       int
		reportSeen, truncatedSeen          int
		waitingUnknownSeen, incompleteSeen int
		rowCapSeen, exactCapSeen           int
		negativeClamped                    int
		httpOK, httpBad, decodeRoundTrips  int
		exactBoundary, beforeBoundary      int
		afterBoundary, staleBoundary       int
		futureBoundary, nilBoundary        int
		undatedBoundary                    int
	}{}
	summarySeen := map[string]int{}
	invalidSeen := map[string]int{}
	mutationSeen := map[string]int{}
	zoneShiftSeen := 0

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, 0xB21EF1A7))
		state := snapshot{At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

		// Deterministic boundary sweep per seed guarantees each window edge is observed.
		for _, edge := range []struct {
			name    string
			disable func(time.Time) *time.Time
			undated bool
		}{
			{"nil", func(time.Time) *time.Time { return nil }, false},
			{"undated", func(time.Time) *time.Time { return nil }, true},
			{"exact", func(at time.Time) *time.Time { t := at.Add(-12 * time.Hour); return &t }, false},
			{"before", func(at time.Time) *time.Time { t := at.Add(-12*time.Hour - time.Nanosecond); return &t }, false},
			{"after", func(at time.Time) *time.Time { t := at.Add(-12*time.Hour + time.Nanosecond); return &t }, false},
			{"stale", func(at time.Time) *time.Time { t := at.Add(-13 * time.Hour); return &t }, false},
			{"future", func(at time.Time) *time.Time { t := at.Add(time.Hour); return &t }, false},
		} {
			at := baseInstants[rng.IntN(len(baseInstants))].In(zones[rng.IntN(len(zones))])
			facts := snapshot{At: at, DisabledAt: edge.disable(at), UndatedDisable: edge.undated}
			got := prepare(facts)
			if want := oraclePlan(facts); !planEqual(got, want) {
				test.Fatalf("seed %d boundary %s: got %+v want %+v", seed, edge.name, got, want)
			}
			if !hostAcceptsPlan(facts, false, false, got) {
				test.Fatalf("seed %d boundary %s: host rejected plan %+v", seed, edge.name, got)
			}
			switch edge.name {
			case "nil":
				coverage.nilBoundary++
			case "undated":
				coverage.undatedBoundary++
			case "exact":
				coverage.exactBoundary++
			case "before":
				coverage.beforeBoundary++
			case "after":
				coverage.afterBoundary++
			case "stale":
				coverage.staleBoundary++
			case "future":
				coverage.futureBoundary++
			}
			if got.Quiet {
				coverage.quiet++
			} else {
				coverage.nonquiet++
			}
		}

		// Deterministic quiet/active cycles guarantee both transition directions are exercised.
		cycleAt := baseInstants[rng.IntN(len(baseInstants))].In(zones[rng.IntN(len(zones))])
		quietBase := snapshot{At: cycleAt}
		checkCycle := func(label string, active snapshot) {
			before := prepare(quietBase)
			if !before.Quiet || !planEqual(before, oraclePlan(quietBase)) || !hostAcceptsPlan(quietBase, false, false, before) {
				test.Fatalf("seed %d cycle %s: base not quiet: %+v", seed, label, before)
			}
			got := prepare(active)
			if got.Quiet || !planEqual(got, oraclePlan(active)) || !hostAcceptsPlan(active, active.Report, active.Truncated, got) {
				test.Fatalf("seed %d cycle %s: active not reported: %+v", seed, label, got)
			}
			after := prepare(quietBase)
			if !after.Quiet || !planEqual(after, oraclePlan(quietBase)) {
				test.Fatalf("seed %d cycle %s: did not return to quiet: %+v", seed, label, after)
			}
			coverage.quietToActive++
			coverage.activeToQuiet++
			coverage.quiet++
			coverage.nonquiet++
			for _, section := range got.Summary {
				summarySeen[section]++
			}
		}
		for _, field := range countFields {
			active := quietBase
			field.set(&active, 1)
			checkCycle(field.name, active)
		}
		for _, field := range boolFields {
			active := quietBase
			field.set(&active, true)
			checkCycle(field.name, active)
		}
		active := quietBase
		edgeAt := cycleAt.Add(-12 * time.Hour)
		active.DisabledAt = &edgeAt
		checkCycle("DisabledAt", active)

		previousQuiet := false
		havePrevious := false
		for step := range stepsPerSeed {
			coverage.steps++
			for range 2 + rng.IntN(3) {
				switch choice := rng.IntN(len(mutationNames)); {
				case choice == 0:
					at := baseInstants[rng.IntN(len(baseInstants))].In(zones[rng.IntN(len(zones))])
					state.At = at
					mutationSeen["At"]++
				case choice == 1:
					switch rng.IntN(8) {
					case 0:
						state.DisabledAt = nil
					case 1:
						t := state.At.Add(-12 * time.Hour)
						state.DisabledAt = &t
					case 2:
						t := state.At.Add(-12*time.Hour - time.Nanosecond)
						state.DisabledAt = &t
					case 3:
						t := state.At.Add(-12*time.Hour + time.Nanosecond)
						state.DisabledAt = &t
					case 4:
						t := state.At.Add(-time.Hour)
						state.DisabledAt = &t
					case 5:
						t := state.At.Add(-24 * time.Hour)
						state.DisabledAt = &t
					case 6:
						t := state.At.Add(time.Nanosecond)
						state.DisabledAt = &t
					default:
						t := state.At.Add(time.Duration(1+rng.IntN(48)) * time.Hour)
						state.DisabledAt = &t
					}
					mutationSeen["DisabledAt"]++
				case choice >= 2 && choice < 2+len(countFields):
					field := countFields[choice-2]
					field.set(&state, countBounds[rng.IntN(len(countBounds))])
					mutationSeen[field.name]++
				default:
					field := boolFields[choice-(2+len(countFields))]
					field.set(&state, rng.IntN(2) == 0)
					mutationSeen[field.name]++
				}
			}

			facts := state
			got := prepare(facts)
			want := oraclePlan(facts)
			if !planEqual(got, want) {
				test.Fatalf("seed %d step %d: plan %+v != oracle %+v (facts %+v)", seed, step, got, want, facts)
			}
			if !hostAcceptsPlan(facts, facts.Report, facts.Truncated, got) {
				test.Fatalf("seed %d step %d: host would reject plan %+v (facts %+v)", seed, step, got, facts)
			}

			// JSON round-trip through decodeSnapshot and HTTP must agree with the direct plan.
			raw, err := json.Marshal(facts)
			if err != nil {
				test.Fatalf("seed %d step %d marshal: %v", seed, step, err)
			}
			decoded, err := decodeSnapshot(bytes.NewReader(raw))
			if err != nil {
				test.Fatalf("seed %d step %d decodeSnapshot: %v (%s)", seed, step, err, raw)
			}
			if !decoded.At.Equal(facts.At) || (decoded.DisabledAt == nil) != (facts.DisabledAt == nil) ||
				(decoded.DisabledAt != nil && !decoded.DisabledAt.Equal(*facts.DisabledAt)) {
				test.Fatalf("seed %d step %d timestamp round-trip mismatch", seed, step)
			}
			if !planEqual(prepare(decoded), got) {
				test.Fatalf("seed %d step %d decoded plan mismatch", seed, step)
			}
			coverage.decodeRoundTrips++

			rec := newPrepareRecorder()
			prog.HTTP.ServeHTTP(rec, prepareRequest(string(raw)))
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				test.Fatalf("seed %d step %d HTTP status=%d body=%q", seed, step, rec.Code, rec.Body.String())
			}
			var httpPlan plan
			if err := json.Unmarshal(rec.Body.Bytes(), &httpPlan); err != nil {
				test.Fatalf("seed %d step %d HTTP decode: %v", seed, step, err)
			}
			if !planEqual(httpPlan, got) {
				test.Fatalf("seed %d step %d HTTP plan %+v != direct %+v", seed, step, httpPlan, got)
			}
			coverage.httpOK++

			// Coverage is recorded from observed return values, not from inputs.
			if got.Quiet {
				coverage.quiet++
			} else {
				coverage.nonquiet++
			}
			if got.Checkpoint {
				coverage.checkpointTrue++
			} else {
				coverage.checkpointFalse++
			}
			if got.FallbackOnly {
				coverage.fallbackTrue++
			} else {
				coverage.fallbackFalse++
			}
			if havePrevious {
				if previousQuiet && !got.Quiet {
					coverage.quietToActive++
				}
				if !previousQuiet && got.Quiet {
					coverage.activeToQuiet++
				}
			}
			previousQuiet, havePrevious = got.Quiet, true
			for _, section := range got.Summary {
				summarySeen[section]++
			}
			if facts.Report {
				coverage.reportSeen++
			}
			if facts.Truncated {
				coverage.truncatedSeen++
			}
			if facts.WaitingUnknown {
				coverage.waitingUnknownSeen++
			}
			if facts.Incomplete {
				coverage.incompleteSeen++
			}
			if facts.Waiting > 30 || facts.Accept > 30 {
				coverage.rowCapSeen++
			}
			if facts.Waiting == 30 || facts.Accept == 30 {
				coverage.exactCapSeen++
			}
			if facts.DisabledAt != nil && !facts.DisabledAt.IsZero() {
				start := facts.At.Add(-12 * time.Hour)
				shift := (facts.At.In(zones[4]).Hour() - start.In(zones[4]).Hour() + 24) % 24
				if shift != 12 {
					zoneShiftSeen++
				}
			}

			if step%5 == 0 {
				bad := invalidBodies[(step/5+int(seed))%len(invalidBodies)]
				badRec := newPrepareRecorder()
				prog.HTTP.ServeHTTP(badRec, prepareRequest(bad.build(string(raw))))
				if badRec.Code != http.StatusBadRequest || badRec.Body.Len() != 0 {
					test.Fatalf("seed %d step %d invalid %s accepted or leaked: status=%d body=%q", seed, step, bad.name, badRec.Code, badRec.Body.String())
				}
				invalidSeen[bad.name]++
				coverage.httpBad++
			}
			if step%7 == 0 {
				negative := facts
				switch step % 3 {
				case 0:
					negative.Waiting = -1 - rng.IntN(10)
				case 1:
					negative.Accept = -1 - rng.IntN(10)
				default:
					negative.Failed = -1 - rng.IntN(10)
				}
				clamped := prepare(negative)
				if clamped.WaitingRows < 0 || clamped.WaitingRows > 30 || clamped.AcceptRows < 0 || clamped.AcceptRows > 30 {
					test.Fatalf("seed %d step %d negative clamp failed: %+v", seed, step, clamped)
				}
				if !planEqual(clamped, oraclePlan(negative)) {
					test.Fatalf("seed %d step %d negative oracle mismatch: %+v", seed, step, clamped)
				}
				coverage.negativeClamped++
			}
		}
	}

	// Anti-vacuity gates: every state, section, boundary, and rejection class must be observed.
	for name, count := range map[string]int{
		"quiet":            coverage.quiet,
		"nonquiet":         coverage.nonquiet,
		"checkpoint_true":  coverage.checkpointTrue,
		"checkpoint_false": coverage.checkpointFalse,
		"fallback_true":    coverage.fallbackTrue,
		"fallback_false":   coverage.fallbackFalse,
		"quiet_to_active":  coverage.quietToActive,
		"active_to_quiet":  coverage.activeToQuiet,
		"report":           coverage.reportSeen,
		"truncated":        coverage.truncatedSeen,
		"waiting_unknown":  coverage.waitingUnknownSeen,
		"incomplete":       coverage.incompleteSeen,
		"row_cap":          coverage.rowCapSeen,
		"exact_cap":        coverage.exactCapSeen,
		"negative_clamped": coverage.negativeClamped,
		"decode_roundtrip": coverage.decodeRoundTrips,
		"http_ok":          coverage.httpOK,
		"http_bad":         coverage.httpBad,
		"exact_boundary":   coverage.exactBoundary,
		"before_boundary":  coverage.beforeBoundary,
		"after_boundary":   coverage.afterBoundary,
		"stale_boundary":   coverage.staleBoundary,
		"future_boundary":  coverage.futureBoundary,
		"nil_boundary":     coverage.nilBoundary,
		"undated_boundary": coverage.undatedBoundary,
	} {
		if count < 16 {
			test.Fatalf("anti-vacuity gate failed: %s observed %d times, want at least 16", name, count)
		}
	}
	if coverage.steps != seeds*stepsPerSeed {
		test.Fatalf("steps = %d, want %d", coverage.steps, seeds*stepsPerSeed)
	}
	if zoneShiftSeen < 16 {
		test.Fatalf("anti-vacuity: DST wall-clock shift observed %d times", zoneShiftSeen)
	}
	for _, section := range []string{"waiting", "failed", "done", "accept", "later", "topics", "incomplete", "none", "waiting_unknown"} {
		if summarySeen[section] < 16 {
			test.Fatalf("anti-vacuity: summary section %q observed %d times", section, summarySeen[section])
		}
	}
	for _, bad := range invalidBodies {
		if invalidSeen[bad.name] < 16 {
			test.Fatalf("anti-vacuity: invalid class %q observed %d times", bad.name, invalidSeen[bad.name])
		}
	}
	for _, name := range mutationNames {
		if mutationSeen[name] == 0 {
			test.Fatalf("anti-vacuity: mutation %q was never applied", name)
		}
	}
}

func planEqual(a, b plan) bool {
	return a.Quiet == b.Quiet && a.Checkpoint == b.Checkpoint && a.FallbackOnly == b.FallbackOnly &&
		a.WaitingRows == b.WaitingRows && a.AcceptRows == b.AcceptRows && slices.Equal(a.Summary, b.Summary)
}
