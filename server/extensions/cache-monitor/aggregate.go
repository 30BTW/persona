package cachemonitor

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type window struct {
	id   string
	size time.Duration
}

var windows = [...]window{{"1h", time.Hour}, {"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}}

const coldInput = 50_000

var gapLimitsMs = [...]int64{
	time.Minute.Milliseconds(),
	(5 * time.Minute).Milliseconds(),
	(10 * time.Minute).Milliseconds(),
	time.Hour.Milliseconds(),
}

type u128 struct {
	hi, lo uint64
}

func u128FromInt64(v int64) u128 {
	if v <= 0 {
		return u128{}
	}
	return u128{lo: uint64(v)}
}

func (a u128) isZero() bool { return a.hi == 0 && a.lo == 0 }

func (a u128) addInt64(v int64) u128 {
	if v <= 0 {
		return a
	}
	lo, carry := bits.Add64(a.lo, uint64(v), 0)
	hi, overflow := bits.Add64(a.hi, 0, carry)
	if overflow != 0 {
		return u128{hi: math.MaxUint64, lo: math.MaxUint64}
	}
	return u128{hi: hi, lo: lo}
}

func (a u128) cmp(b u128) int {
	if byHi := cmp.Compare(a.hi, b.hi); byHi != 0 {
		return byHi
	}
	return cmp.Compare(a.lo, b.lo)
}

func (a u128) float64() float64 {
	return math.Ldexp(float64(a.hi), 64) + float64(a.lo)
}

type metrics struct {
	steps, cold                   int64
	input, write, read, coldInput u128
}

func addCount(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b <= 0 {
		return a
	}
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

func (m *metrics) add(entry wire.MachineUsageEntry, cold bool) {
	m.steps = addCount(m.steps, 1)
	m.input = m.input.addInt64(entry.Input)
	m.write = m.write.addInt64(entry.CacheWrite)
	m.read = m.read.addInt64(entry.CacheRead)
	if cold {
		m.cold = addCount(m.cold, 1)
		m.coldInput = m.coldInput.addInt64(entry.Input)
	}
}

func (m metrics) hit() (float64, bool) {
	if m.input.isZero() && m.write.isZero() && m.read.isZero() {
		return 0, false
	}
	total := m.input.float64() + m.write.float64() + m.read.float64()
	if total <= 0 || math.IsInf(total, 0) || math.IsNaN(total) {
		return 0, false
	}
	ratio := m.read.float64() / total
	if ratio > 1 {
		ratio = 1
	}
	return ratio, true
}

// atTarget reports whether the cache hit rate reaches the 90% target. It compares
// read/(input+write+read) with 9/10 using exact 192-bit integer arithmetic so large
// 128-bit token totals cannot saturate or round across the threshold.
func (m metrics) atTarget() bool {
	t0, c1 := bits.Add64(m.input.lo, m.write.lo, 0)
	t1, c2 := bits.Add64(m.input.hi, m.write.hi, c1)
	t0, c3 := bits.Add64(t0, m.read.lo, 0)
	t1, c4 := bits.Add64(t1, m.read.hi, c3)
	t2 := c2 + c4
	if t0 == 0 && t1 == 0 && t2 == 0 {
		return false
	}
	l1, l0 := bits.Mul64(m.read.lo, 10)
	l2, l1b := bits.Mul64(m.read.hi, 10)
	l1, lc := bits.Add64(l1, l1b, 0)
	l2 += lc

	r1, r0 := bits.Mul64(t0, 9)
	r2, r1b := bits.Mul64(t1, 9)
	r1, rc := bits.Add64(r1, r1b, 0)
	r2 += rc + t2*9

	if l2 != r2 {
		return l2 > r2
	}
	if l1 != r1 {
		return l1 > r1
	}
	return l0 >= r0
}

type group struct{ engine, model string }

type sample struct {
	total   metrics
	groups  map[group]metrics
	gaps    [6]metrics
	engines map[string]*engineMetrics
}

type engineMetrics struct {
	total metrics
	gaps  [6]metrics
}

func gapBucketMs(gapMs int64) int {
	for i, limit := range gapLimitsMs {
		if gapMs <= limit {
			return i + 1
		}
	}
	return 5
}

func validEntry(entry wire.MachineUsageEntry, windowMs int64) bool {
	if entry.AgeMs < 0 || entry.AgeMs > windowMs {
		return false
	}
	if entry.Input < 0 || entry.Output < 0 || entry.CacheWrite < 0 || entry.CacheRead < 0 {
		return false
	}
	if entry.GapMs != nil && *entry.GapMs < 0 {
		return false
	}
	return true
}

func normalizeModel(model wire.MachineUsageModel) string {
	trimmed := strings.TrimSpace(string(model))
	if trimmed == "" {
		return string(wire.MachineUsageModelOther)
	}
	return trimmed
}

func aggregate(entries []wire.MachineUsageEntry, window time.Duration) sample {
	result := sample{groups: make(map[group]metrics), engines: make(map[string]*engineMetrics)}
	windowMs := window.Milliseconds()
	if windowMs < 0 {
		return result
	}
	for _, entry := range entries {
		if !validEntry(entry, windowMs) {
			continue
		}
		bucket := 0
		if entry.GapMs != nil {
			bucket = gapBucketMs(*entry.GapMs)
		}
		cold := entry.GapMs != nil && entry.CacheRead == 0 && entry.Input >= coldInput
		result.total.add(entry, cold)
		result.gaps[bucket].add(entry, cold)
		engine := strings.TrimSpace(string(entry.Engine))
		if result.engines[engine] == nil {
			result.engines[engine] = &engineMetrics{}
		}
		result.engines[engine].total.add(entry, cold)
		result.engines[engine].gaps[bucket].add(entry, cold)
		key := group{engine, normalizeModel(entry.Model)}
		values := result.groups[key]
		values.add(entry, cold)
		result.groups[key] = values
	}
	return result
}

func sortedGroups(s sample) []group {
	groups := make([]group, 0, len(s.groups))
	for g := range s.groups {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b group) int {
		if byEngine := cmp.Compare(a.engine, b.engine); byEngine != 0 {
			return byEngine
		}
		if bySteps := cmp.Compare(s.groups[b].steps, s.groups[a].steps); bySteps != 0 {
			return bySteps
		}
		return cmp.Compare(a.model, b.model)
	})
	return groups
}

func sortedColdGroups(s sample) []group {
	var groups []group
	for g, m := range s.groups {
		if m.cold > 0 {
			groups = append(groups, g)
		}
	}
	slices.SortFunc(groups, func(a, b group) int {
		ma, mb := s.groups[a], s.groups[b]
		if byCold := cmp.Compare(mb.cold, ma.cold); byCold != 0 {
			return byCold
		}
		if byInput := mb.coldInput.cmp(ma.coldInput); byInput != 0 {
			return byInput
		}
		if byEngine := cmp.Compare(a.engine, b.engine); byEngine != 0 {
			return byEngine
		}
		return cmp.Compare(a.model, b.model)
	})
	return groups
}
