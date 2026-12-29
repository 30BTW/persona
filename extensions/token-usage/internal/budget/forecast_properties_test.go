package budget

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
	_ "time/tzdata"
)

type forecastSample struct {
	loc         *time.Location
	span        string
	limit, used int64
	now         time.Time
}

func nextForecastCounts(rng *rand.Rand) (limit, used int64) {
	switch rng.IntN(4) {
	case 0:
		limit = 1 + rng.Int64N(10_000)
		used = rng.Int64N(limit + 1)
	case 1:
		limit = 1 + rng.Int64N(1<<40)
		used = rng.Int64N(limit + 1)
	case 2:
		limit = math.MaxInt64 - rng.Int64N(10_000)
		delta := rng.Int64N(1 << 50)
		if delta > limit {
			delta = 0
		}
		used = limit - delta
		if rng.IntN(5) == 0 {
			used = math.MaxInt64
		}
	default:
		limit = 1 + rng.Int64N(1000)
		switch rng.IntN(6) {
		case 0:
			used = 0
		case 1:
			used = 1
		case 2:
			used = limit - 1
		case 3:
			used = limit
		case 4:
			used = limit + 1
		default:
			used = rng.Int64N(limit + 1)
		}
	}
	return limit, used
}

func nextForecastSample(rng *rand.Rand, locs []*time.Location, baseDays []time.Time) forecastSample {
	loc := locs[rng.IntN(len(locs))]
	span := Daily
	if rng.IntN(2) == 1 {
		span = Weekly
	}
	base := baseDays[rng.IntN(len(baseDays))]
	anchor := time.Date(base.Year(), base.Month(), base.Day(), 12, 0, 0, 0, loc)
	w := periodFor(anchor, loc, span)
	periodLen := w.end.Sub(w.start)
	minWindow := MinObservationDaily
	if span == Weekly {
		minWindow = MinObservationWeekly
	}
	if rng.IntN(6) == 0 {
		// Exercise a MaxInt64 limit whose exact projection exceeds MaxInt64 and saturates in the reported total.
		elapsed := minWindow
		if room := int64(periodLen/4 - minWindow - time.Second); room > 0 && rng.IntN(2) == 0 {
			elapsed = minWindow + time.Duration(rng.Int64N(room))
		}
		return forecastSample{loc: loc, span: span, limit: math.MaxInt64, used: math.MaxInt64 / 2, now: w.start.Add(elapsed)}
	}
	var elapsed time.Duration
	switch rng.IntN(8) {
	case 0:
		elapsed = 0
	case 1:
		elapsed = minWindow - time.Nanosecond
	case 2:
		elapsed = minWindow
	case 3:
		room := int64(periodLen - minWindow - 2*time.Second)
		if room <= 0 {
			elapsed = minWindow
		} else {
			elapsed = minWindow + time.Duration(rng.Int64N(room))
		}
	case 4:
		elapsed = periodLen - time.Second
	case 5:
		elapsed = periodLen - 500*time.Millisecond
	case 6:
		elapsed = periodLen - time.Nanosecond
		// Half the time make the exact projection cross the limit so the final-nanosecond guard is exercised.
		if rng.IntN(2) == 0 {
			used := int64(periodLen) + 2 + rng.Int64N(1<<30)
			limit := used + 1 + rng.Int64N(4)
			return forecastSample{loc: loc, span: span, limit: limit, used: used, now: w.start.Add(elapsed)}
		}
	default:
		elapsed = time.Duration(rng.Int64N(int64(periodLen - 2*time.Second)))
	}
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > periodLen {
		elapsed = periodLen
	}
	limit, used := nextForecastCounts(rng)
	return forecastSample{loc: loc, span: span, limit: limit, used: used, now: w.start.Add(elapsed)}
}

func TestForecastPropertiesAcrossDeterministicSeeds(t *testing.T) {
	locs := []*time.Location{
		time.UTC,
		mustLoadLocation(t, "Asia/Shanghai"),
		mustLoadLocation(t, "America/New_York"),
	}
	baseDays := []time.Time{
		time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC),  // spring-forward in New York
		time.Date(2024, 11, 3, 0, 0, 0, 0, time.UTC),  // fall-back in New York
		time.Date(2024, 3, 4, 0, 0, 0, 0, time.UTC),   // week crossing spring-forward
		time.Date(2024, 10, 28, 0, 0, 0, 0, time.UTC), // week crossing fall-back
		time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC), // ordinary date
	}
	const seeds = 24
	const iterations = 160

	counts := map[string]int{}
	locSeen := map[string]bool{}
	spanSeen := map[string]bool{}
	var checked, dstPeriods, exhaustionChecks, usedMonotonicChecks, elapsedMonotonicChecks, lateInsufficient, saturatedAtRisk int

	for seed := 0; seed < seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(0xC0FFEE+seed), uint64(0x9E3779B97F4A7C15)^uint64(seed)))
		for i := 0; i < iterations; i++ {
			sample := nextForecastSample(rng, locs, baseDays)
			w := periodFor(sample.now, sample.loc, sample.span)
			periodLen := w.end.Sub(w.start)
			elapsed := sample.now.Sub(w.start)
			minWindow := MinObservationDaily
			if sample.span == Weekly {
				minWindow = MinObservationWeekly
			}
			date := sample.now.In(sample.loc).Format(time.DateOnly)
			b := Budget{Span: sample.span, Limit: sample.limit}
			s := b.status(usageState(date, sample.used), sample.now, sample.loc)
			checked++
			counts[s.PaceStatus]++
			locSeen[sample.loc.String()] = true
			spanSeen[sample.span] = true
			if periodLen != 24*time.Hour && periodLen != 168*time.Hour {
				dstPeriods++
			}

			if s.Used != sample.used {
				t.Fatalf("seed %d iter %d: used = %d, want %d", seed, i, s.Used, sample.used)
			}
			if s.Balance == nil {
				t.Fatalf("seed %d iter %d: missing balance for %+v", seed, i, sample)
			}
			if s.PeriodElapsedRatio == nil {
				t.Fatalf("seed %d iter %d: missing period_elapsed_ratio for %+v", seed, i, sample)
			}
			wantRatio := float64(elapsed) / float64(periodLen)
			if got := *s.PeriodElapsedRatio; got < 0 || got > 1 || math.Abs(got-wantRatio) > 1e-12 {
				t.Fatalf("seed %d iter %d: period_elapsed_ratio = %v, want %v", seed, i, got, wantRatio)
			}
			// The same local instant must land in the same calendar period.
			if again := periodFor(sample.now, sample.loc, sample.span); !again.start.Equal(w.start) || !again.end.Equal(w.end) {
				t.Fatalf("seed %d iter %d: periodFor not stable: %+v vs %+v", seed, i, again, w)
			}

			switch s.PaceStatus {
			case PaceExceeded:
				if sample.used < sample.limit {
					t.Fatalf("seed %d iter %d: exceeded with used %d < limit %d", seed, i, sample.used, sample.limit)
				}
				if s.TokensPerHour != nil || s.ProjectedTotal != nil || s.ProjectedExhaustionAt != "" {
					t.Fatalf("seed %d iter %d: exceeded kept forecast fields: %+v", seed, i, s)
				}
			case PaceInsufficientData:
				if elapsed >= minWindow {
					if w.end.Sub(sample.now) > time.Nanosecond {
						t.Fatalf("seed %d iter %d: insufficient_data after window (%v >= %v) with %v left", seed, i, elapsed, minWindow, w.end.Sub(sample.now))
					}
					lateInsufficient++
				}
				if sample.used >= sample.limit {
					t.Fatalf("seed %d iter %d: insufficient_data while exceeded", seed, i)
				}
				if s.TokensPerHour != nil || s.ProjectedTotal != nil || s.ProjectedExhaustionAt != "" {
					t.Fatalf("seed %d iter %d: insufficient_data kept forecast fields: %+v", seed, i, s)
				}
			case PaceOnTrack:
				if s.ProjectedTotal == nil || s.TokensPerHour == nil {
					t.Fatalf("seed %d iter %d: on_track missing numbers: %+v", seed, i, s)
				}
				if *s.ProjectedTotal > sample.limit {
					t.Fatalf("seed %d iter %d: on_track projected %d > limit %d", seed, i, *s.ProjectedTotal, sample.limit)
				}
				if *s.ProjectedTotal < s.Used {
					t.Fatalf("seed %d iter %d: projected %d < used %d", seed, i, *s.ProjectedTotal, s.Used)
				}
				if s.ProjectedExhaustionAt != "" {
					t.Fatalf("seed %d iter %d: on_track has exhaustion %q", seed, i, s.ProjectedExhaustionAt)
				}
				if sample.used == 0 {
					if *s.ProjectedTotal != 0 || *s.TokensPerHour != 0 {
						t.Fatalf("seed %d iter %d: zero usage forecast = %d / %d", seed, i, *s.ProjectedTotal, *s.TokensPerHour)
					}
				} else if *s.TokensPerHour < 1 || elapsed < minWindow {
					t.Fatalf("seed %d iter %d: on_track tph %d elapsed %v", seed, i, *s.TokensPerHour, elapsed)
				}
			case PaceAtRisk:
				exhaustionChecks++
				if s.ProjectedTotal == nil || s.TokensPerHour == nil {
					t.Fatalf("seed %d iter %d: at_risk missing numbers: %+v", seed, i, s)
				}
				if *s.ProjectedTotal <= sample.limit {
					if *s.ProjectedTotal != math.MaxInt64 || sample.limit != math.MaxInt64 {
						t.Fatalf("seed %d iter %d: at_risk projected %d <= limit %d without MaxInt64 saturation", seed, i, *s.ProjectedTotal, sample.limit)
					}
					saturatedAtRisk++
				}
				if *s.ProjectedTotal < s.Used || *s.TokensPerHour < 1 {
					t.Fatalf("seed %d iter %d: at_risk numbers %d / %d", seed, i, *s.ProjectedTotal, *s.TokensPerHour)
				}
				if sample.used >= sample.limit || sample.used <= 0 || elapsed < minWindow {
					t.Fatalf("seed %d iter %d: at_risk precondition failed: used %d limit %d elapsed %v", seed, i, sample.used, sample.limit, elapsed)
				}
				at := parseExhaustion(t, s)
				if !at.After(sample.now) {
					t.Fatalf("seed %d iter %d: exhaustion %v not after now %v", seed, i, at, sample.now)
				}
				if !at.Before(w.end) {
					t.Fatalf("seed %d iter %d: exhaustion %v not before period end %v", seed, i, at, w.end)
				}
				if roundTrip := at.In(sample.loc).Format(time.RFC3339Nano); roundTrip != s.ProjectedExhaustionAt {
					t.Fatalf("seed %d iter %d: exhaustion %q not formatted in %s (%q)", seed, i, s.ProjectedExhaustionAt, sample.loc, roundTrip)
				}
			default:
				t.Fatalf("seed %d iter %d: unknown pace_status %q", seed, i, s.PaceStatus)
			}

			// Monotonicity: more usage at the same time never lowers the projection or hourly rate.
			if sample.limit >= 2 && elapsed >= minWindow {
				a := rng.Int64N(sample.limit - 1)
				bUsed := a + 1 + rng.Int64N(sample.limit-1-a)
				low := b.status(usageState(date, a), sample.now, sample.loc)
				high := b.status(usageState(date, bUsed), sample.now, sample.loc)
				if low.ProjectedTotal == nil || high.ProjectedTotal == nil || low.TokensPerHour == nil || high.TokensPerHour == nil {
					t.Fatalf("seed %d iter %d: monotonic usage sample missing forecast: %+v %+v", seed, i, low, high)
				}
				if *high.ProjectedTotal < *low.ProjectedTotal || *high.TokensPerHour < *low.TokensPerHour {
					t.Fatalf("seed %d iter %d: forecast decreased with usage: %d->%d proj, %d->%d tph", seed, i, a, bUsed, *low.ProjectedTotal, *high.ProjectedTotal)
				}
				usedMonotonicChecks++
			}

			// Monotonicity: later in the same period with the same usage never raises the projection or hourly rate.
			if sample.limit >= 2 {
				u := 1 + rng.Int64N(sample.limit-1)
				minE := int64(minWindow)
				maxE := int64(periodLen - 2*time.Nanosecond)
				if maxE-minE > 1 {
					eA := minE + rng.Int64N(maxE-minE-1)
					eB := eA + 1 + rng.Int64N(maxE-eA)
					early := b.status(usageState(w.from, u), w.start.Add(time.Duration(eA)), sample.loc)
					late := b.status(usageState(w.from, u), w.start.Add(time.Duration(eB)), sample.loc)
					if early.ProjectedTotal == nil || late.ProjectedTotal == nil || early.TokensPerHour == nil || late.TokensPerHour == nil {
						t.Fatalf("seed %d iter %d: monotonic elapsed sample missing forecast: %+v %+v", seed, i, early, late)
					}
					if *late.ProjectedTotal > *early.ProjectedTotal || *late.TokensPerHour > *early.TokensPerHour {
						t.Fatalf("seed %d iter %d: forecast rose with elapsed time: proj %d->%d tph %d->%d", seed, i, *early.ProjectedTotal, *late.ProjectedTotal, *early.TokensPerHour, *late.TokensPerHour)
					}
					elapsedMonotonicChecks++
				}
			}
		}
	}

	// Anti-vacuous coverage: every branch and invariant must actually have been exercised.
	if checked != seeds*iterations {
		t.Fatalf("checked %d cases, want %d", checked, seeds*iterations)
	}
	for _, status := range []string{PaceOnTrack, PaceAtRisk, PaceExceeded, PaceInsufficientData} {
		if counts[status] < 50 {
			t.Errorf("status %s seen %d times, want at least 50 (counts %v)", status, counts[status], counts)
		}
	}
	if exhaustionChecks < 50 {
		t.Errorf("exhaustion checks = %d, want at least 50", exhaustionChecks)
	}
	if lateInsufficient < 10 {
		t.Errorf("final-nanosecond insufficient_data checks = %d, want at least 10", lateInsufficient)
	}
	if saturatedAtRisk < 50 {
		t.Errorf("saturated at_risk checks = %d, want at least 50", saturatedAtRisk)
	}
	if dstPeriods < 50 {
		t.Errorf("DST period checks = %d, want at least 50", dstPeriods)
	}
	if usedMonotonicChecks < 500 {
		t.Errorf("used monotonic checks = %d, want at least 500", usedMonotonicChecks)
	}
	if elapsedMonotonicChecks < 500 {
		t.Errorf("elapsed monotonic checks = %d, want at least 500", elapsedMonotonicChecks)
	}
	if len(locSeen) != 3 || len(spanSeen) != 2 {
		t.Errorf("locations %v spans %v, want 3 locations and both spans", locSeen, spanSeen)
	}
	t.Logf("checked=%d counts=%v exhaustion=%d late_insufficient=%d saturated_at_risk=%d dst=%d used_mono=%d elapsed_mono=%d",
		checked, counts, exhaustionChecks, lateInsufficient, saturatedAtRisk, dstPeriods, usedMonotonicChecks, elapsedMonotonicChecks)
}

func TestForecastPropertySequenceIsDeterministic(t *testing.T) {
	locs := []*time.Location{time.UTC, mustLoadLocation(t, "Asia/Shanghai"), mustLoadLocation(t, "America/New_York")}
	baseDays := []time.Time{
		time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC),
		time.Date(2024, 11, 3, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC),
	}
	optInt := func(v *int64) string {
		if v == nil {
			return "nil"
		}
		return fmt.Sprintf("%d", *v)
	}
	optFloat := func(v *float64) string {
		if v == nil {
			return "nil"
		}
		return fmt.Sprintf("%.17g", *v)
	}
	run := func() []string {
		rng := rand.New(rand.NewPCG(20261229, 0x5EED))
		out := make([]string, 0, 64)
		for i := 0; i < 64; i++ {
			sample := nextForecastSample(rng, locs, baseDays)
			date := sample.now.In(sample.loc).Format(time.DateOnly)
			s := Budget{Span: sample.span, Limit: sample.limit}.status(usageState(date, sample.used), sample.now, sample.loc)
			out = append(out, fmt.Sprintf("%s|%s|%d|%d|%s|%s|%s|%s|%s", sample.loc, sample.span, sample.limit, sample.used,
				s.PaceStatus, optInt(s.TokensPerHour), optInt(s.ProjectedTotal), optFloat(s.PeriodElapsedRatio), s.ProjectedExhaustionAt))
		}
		return out
	}
	first, second := run(), run()
	if len(first) != 64 || len(second) != 64 {
		t.Fatalf("sample lengths %d / %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("sample %d differs between identical seeds:\n%s\n%s", i, first[i], second[i])
		}
	}
}
