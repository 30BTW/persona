package budget

import (
	"math"
	"math/big"
	"time"
)

// PaceStatus values reported in Status.PaceStatus.
const (
	PaceOnTrack          = "on_track"
	PaceAtRisk           = "at_risk"
	PaceExceeded         = "exceeded"
	PaceInsufficientData = "insufficient_data"
)

// MinObservationDaily and MinObservationWeekly are the least elapsed time in a period before a pace forecast is made,
// so usage in the first minutes after midnight or on Monday is not extrapolated into a misleading number. A budget
// already at or over its limit reports exceeded even inside this window.
const (
	MinObservationDaily  = 30 * time.Minute
	MinObservationWeekly = 6 * time.Hour
)

// periodWindow is the local calendar period [start, end) that contains now, with its record dates.
type periodWindow struct {
	start, end  time.Time // real instants of the local calendar boundaries
	from, today string    // inclusive record dates in loc
	resetsOn    string    // first date of the next period
}

// DaysSinceMonday counts calendar days since the weekly reset in date's time zone.
func DaysSinceMonday(date time.Time) int {
	return (int(date.Weekday()) + 6) % 7
}

func periodFor(now time.Time, loc *time.Location, span string) periodWindow {
	y, m, d := now.In(loc).Date()
	date := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	start, days := date, 1
	if span == Weekly {
		start, days = date.AddDate(0, 0, -DaysSinceMonday(date)), 7
	}
	end := start.AddDate(0, 0, days)
	startInstant := localDateStart(start.Year(), start.Month(), start.Day(), loc)
	endInstant := localDateStart(end.Year(), end.Month(), end.Day(), loc)
	return periodWindow{
		start:    startInstant,
		end:      endInstant,
		from:     startInstant.In(loc).Format(time.DateOnly),
		today:    date.Format(time.DateOnly),
		resetsOn: endInstant.In(loc).Format(time.DateOnly),
	}
}

// localDateStart returns the first instant whose local date is at or after y-m-d in loc. Local midnight can be
// skipped or repeated when a zone changes its clocks at midnight, and a whole local date can be skipped across a
// date-line change, so the exact boundary is searched when the direct value is not the first instant of that date.
// The result is the real calendar length: a one-hour spring-forward day is 23 hours, a fall-back day is 25 hours, a
// week crossing one of them is 167 or 169 hours, and zones with other shifts get their own exact length.
func localDateStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	target := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	dayOf := func(u time.Time) time.Time {
		uy, um, ud := u.In(loc).Date()
		return time.Date(uy, um, ud, 0, 0, 0, 0, time.UTC)
	}
	atOrAfter := func(u time.Time) bool { return !dayOf(u).Before(target) }
	if start := time.Date(y, m, d, 0, 0, 0, 0, loc); atOrAfter(start) && !atOrAfter(start.Add(-time.Nanosecond)) {
		return start
	}
	hi := time.Date(y, m, d, 12, 0, 0, 0, loc)
	for i := 0; i < 3 && !atOrAfter(hi); i++ {
		hi = hi.Add(24 * time.Hour)
	}
	if !atOrAfter(hi) {
		return time.Date(y, m, d, 0, 0, 0, 0, loc)
	}
	lo := hi.Add(-48 * time.Hour)
	for i := 0; i < 3 && atOrAfter(lo); i++ {
		lo = lo.Add(-24 * time.Hour)
	}
	for hi.Sub(lo) > 1 {
		mid := lo.Add(hi.Sub(lo) / 2)
		if atOrAfter(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}

// applyForecast fills the pace fields of s from the real length of the calendar period and the time elapsed in it.
// It leaves them empty for invalid limits or unreliable usage sums.
func (s *Status) applyForecast(w periodWindow, now time.Time, loc *time.Location, valid bool) {
	b := s.Budget
	if !valid || b.Limit <= 0 {
		return
	}
	periodLen := w.end.Sub(w.start)
	if periodLen <= 0 {
		return
	}
	elapsed := now.Sub(w.start)
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > periodLen {
		elapsed = periodLen
	}
	ratio := float64(elapsed) / float64(periodLen)
	if math.IsNaN(ratio) || ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	s.PeriodElapsedRatio = &ratio

	minWindow := MinObservationDaily
	if b.Span == Weekly {
		minWindow = MinObservationWeekly
	}

	switch {
	case s.Used >= b.Limit:
		s.PaceStatus = PaceExceeded
		return
	case s.Used <= 0:
		if elapsed < minWindow {
			s.PaceStatus = PaceInsufficientData
			return
		}
		tokensPerHour, projected := int64(0), int64(0)
		s.PaceStatus = PaceOnTrack
		s.TokensPerHour = &tokensPerHour
		s.ProjectedTotal = &projected
		return
	case elapsed < minWindow:
		s.PaceStatus = PaceInsufficientData
		return
	}

	elapsedNs := int64(elapsed)
	periodNs := int64(periodLen)
	used := big.NewInt(s.Used)
	rate := ceilDiv(new(big.Int).Mul(used, big.NewInt(int64(time.Hour))), elapsedNs)
	projectedExact := ceilDiv(new(big.Int).Mul(used, big.NewInt(periodNs)), elapsedNs)
	tokensPerHour := saturateInt64(rate)
	projected := saturateInt64(projectedExact)
	s.TokensPerHour = &tokensPerHour
	s.ProjectedTotal = &projected
	// Compare the exact projection before saturation, so a MaxInt64 limit still reports at_risk when the true
	// projection exceeds it; the reported projected_total saturates at MaxInt64.
	if projectedExact.Cmp(big.NewInt(b.Limit)) > 0 {
		at := exhaustionAt(w, elapsedNs, s.Used, b.Limit, now, loc)
		if at == "" {
			// The period ends within the next nanosecond, so no instant lies strictly inside (now, end).
			// Omit the projection rather than reporting at_risk without an exhaustion time.
			s.TokensPerHour = nil
			s.ProjectedTotal = nil
			s.PaceStatus = PaceInsufficientData
			return
		}
		s.PaceStatus = PaceAtRisk
		s.ProjectedExhaustionAt = at
	} else {
		s.PaceStatus = PaceOnTrack
	}
}

// ceilDiv returns ceil(num/den) for num >= 0 and den > 0 without overflow.
func ceilDiv(num *big.Int, den int64) *big.Int {
	d := big.NewInt(den)
	q, r := new(big.Int), new(big.Int)
	q.QuoRem(num, d, r)
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func saturateInt64(v *big.Int) int64 {
	if !v.IsInt64() {
		return math.MaxInt64
	}
	return v.Int64()
}

// exhaustionAt is when the budget reaches its limit at the average rate since the period began. The time is rounded
// to the nearest nanosecond and kept strictly inside (now, end), so even a forecast that barely crosses the limit
// stays in the current period and a time close to midnight still has room before the reset.
func exhaustionAt(w periodWindow, elapsedNs, used, limit int64, now time.Time, loc *time.Location) string {
	nsPerSec := big.NewInt(int64(time.Second))
	bigNowNs := func(t time.Time) *big.Int {
		ns := new(big.Int).Mul(big.NewInt(t.Unix()), nsPerSec)
		return ns.Add(ns, big.NewInt(int64(t.Nanosecond())))
	}
	// target = start + elapsed * limit / used, in nanoseconds.
	startNs := new(big.Int).Mul(big.NewInt(w.start.Unix()), nsPerSec)
	num := new(big.Int).Mul(big.NewInt(elapsedNs), big.NewInt(limit))
	num.Add(num, new(big.Int).Mul(startNs, big.NewInt(used)))
	target := roundDiv(num, big.NewInt(used))
	lo := new(big.Int).Add(bigNowNs(now), big.NewInt(1))
	hi := new(big.Int).Sub(bigNowNs(w.end), big.NewInt(1))
	if lo.Cmp(hi) > 0 {
		return ""
	}
	chosen := new(big.Int).Set(hi)
	if target.Cmp(lo) < 0 {
		chosen.Set(lo)
	} else if target.Cmp(hi) <= 0 {
		chosen.Set(target)
	}
	sec, nsec := new(big.Int), new(big.Int)
	sec.QuoRem(chosen, nsPerSec, nsec)
	return time.Unix(sec.Int64(), nsec.Int64()).In(loc).Format(time.RFC3339Nano)
}

// roundDiv returns the integer nearest to num/den, with halves away from zero, for den > 0.
func roundDiv(num, den *big.Int) *big.Int {
	q, r := new(big.Int), new(big.Int)
	q.QuoRem(num, den, r)
	r.Abs(r)
	r.Lsh(r, 1)
	if r.Cmp(den) >= 0 {
		if num.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	return q
}
