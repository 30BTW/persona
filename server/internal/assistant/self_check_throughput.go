package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Read-only, fail-open 24h & 7d throughput metrics attached to GET /api/v1/assistant/self-check.
//
// Aggregates four observational signals from existing tables without adding storage or affecting
// SelfCheckReport.Actionable():
//   1. Token & turn throughput (machine_usage via db.UsageSpans; turns are model requests), split
//      deterministically by machine and engine.
//   2. Daytime vs nighttime turn and token share in the owner's timezone, aligned with configured
//      todos_v2_quiet_hours (falling back to 23:00-08:59 local when unset or invalid).
//   3. Concurrent active worker watermark (O(N log N) sweep-line over bounded session_work_events intervals +
//      5-minute worker state samples + decorated reachable live active workers when available).
//   4. Human interventions per 1,000 turns (NorthStarCards / ConfirmationCounts over total turns, safe 0 on zero turns).

const (
	selfCheckThroughputTopLimit = 16
	selfCheckThroughputDays     = 7
	selfCheckThroughputTimeout  = 8 * time.Second
	selfCheckWorkerOpenCap      = 2 * time.Hour
	selfCheckDefaultNightWindow = "23:00-08:59"
)

var selfCheckDefaultQuietWindow = todosV2QuietWindow{
	startMin: 23 * 60, // 23:00 inclusive
	endMin:   9 * 60,  // 09:00 exclusive (covers 23:00-08:59)
}

var selfCheckWorkerEventKinds = []string{
	"sample",
	"resumed",
	"continued",
	"limit_continued",
	"woke",
	"triaged",
	"failed",
	"withdrawn",
}

type selfCheckUsageSpanStore interface {
	UsageSpans(ctx context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error)
}

type selfCheckWorkEventStore interface {
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

type workerInterval struct {
	start time.Time
	end   time.Time
}

// collectSelfCheckThroughput gathers observational 24h and 7d throughput metrics anchored at until in loc.
// Strictly read-only, bounded by selfCheckThroughputTimeout, and fail-open: returns nil when ctx is canceled
// or no underlying database sub-source is available or succeeds (even when live Devices is configured).
func (s *Service) collectSelfCheckThroughput(
	ctx context.Context,
	until time.Time,
	loc *time.Location,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) *assistantwire.SelfCheckThroughput {
	if ctx.Err() != nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, selfCheckThroughputTimeout)
	defer cancel()

	if loc == nil {
		loc = time.UTC
	}
	// Truncate to Postgres timestamptz microsecond resolution so span boundaries and inclusive -1µs clamps
	// never collapse to duplicate timestamps when now has sub-microsecond nanoseconds.
	until = until.UTC().Truncate(time.Microsecond)
	win24hStart := until.Add(-24 * time.Hour)
	win7dStart := until.Add(-selfCheckThroughputDays * 24 * time.Hour)

	nightWindowLabel, nightWin := resolveSelfCheckNightWindow(s.settings(tctx))
	out := &assistantwire.SelfCheckThroughput{
		Timezone:    loc.String(),
		NightWindow: nightWindowLabel,
		ByMachine:   []assistantwire.SelfCheckMachineThroughput{},
		ByEngine:    []assistantwire.SelfCheckEngineThroughput{},
	}

	usageHasData, usageComplete := s.collectSelfCheckUsageThroughput(tctx, out, win7dStart, win24hStart, until, loc, nightWin)
	workersHistoryOK := s.collectSelfCheckWorkerConcurrency(tctx, out, win7dStart, win24hStart, until)
	interventionsOK := s.collectSelfCheckThroughputInterventions(tctx, out, win7dStart, win24hStart, until, prefetched7dCards, hasPrefetched7dCards)

	if !usageHasData && !workersHistoryOK && !interventionsOK {
		return nil
	}
	out.UsageUnknown = !usageComplete
	out.WorkersUnknown = !workersHistoryOK
	out.InterventionsUnknown = !interventionsOK

	if usageHasData && interventionsOK {
		out.InterventionsPer1kTurns24h = finiteRatePer1k(out.HumanInterventions24h, out.TotalTurns24h)
		out.InterventionsPer1kTurns7d = finiteRatePer1k(out.HumanInterventions7d, out.TotalTurns7d)
	}
	return out
}

// collectSelfCheckUsageThroughput queries machine_usage spans aligned to local clock hours so one bounded
// 7d read yields exact 24h/7d totals, per-machine/per-engine splits, and daytime/nighttime shares.
// Returns (hasData, complete): if UsageByMachine succeeds but UsageByAgent fails or ctx cancels, hasData is
// true (retaining totals and machine splits) while complete is false so UsageUnknown is set honestly.
func (s *Service) collectSelfCheckUsageThroughput(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	loc *time.Location,
	nightWin todosV2QuietWindow,
) (hasData, complete bool) {
	if ctx.Err() != nil {
		return false, false
	}
	uStore, ok := s.store().(selfCheckUsageSpanStore)
	if !ok {
		return false, false
	}
	bounds := buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until, loc, nightWin)
	if len(bounds) < 2 {
		return false, false
	}
	spanCount := len(bounds) - 1

	machineSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByMachine)
	if err != nil {
		s.logf("self_check: throughput usage by machine: %v", err)
		return false, false
	}
	if ctx.Err() != nil {
		return false, false
	}

	byMachine := map[string]*assistantwire.SelfCheckMachineThroughput{}
	for _, sp := range machineSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		spanStart := bounds[sp.Span]
		in24h := !spanStart.Before(win24hStart)
		day := !nightWin.contains(spanStart.In(loc))

		out.TotalTokens7d += tok
		out.TotalTurns7d += turns
		if day {
			out.DayNight7d.DayTokens += tok
			out.DayNight7d.DayTurns += turns
		} else {
			out.DayNight7d.NightTokens += tok
			out.DayNight7d.NightTurns += turns
		}
		if in24h {
			out.TotalTokens24h += tok
			out.TotalTurns24h += turns
			if day {
				out.DayNight24h.DayTokens += tok
				out.DayNight24h.DayTurns += turns
			} else {
				out.DayNight24h.NightTokens += tok
				out.DayNight24h.NightTurns += turns
			}
		}

		machineKey := normalizeThroughputMachineID(sp.Machine)
		entry := byMachine[machineKey]
		if entry == nil {
			entry = &assistantwire.SelfCheckMachineThroughput{
				MachineID:   wireids.MachineID(machineKey),
				MachineName: s.throughputMachineName(machineKey),
			}
			byMachine[machineKey] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}

	out.AvgDailyTokens7d = out.TotalTokens7d / selfCheckThroughputDays
	finalizeDayNightSplit(&out.DayNight24h)
	finalizeDayNightSplit(&out.DayNight7d)

	machines := make([]assistantwire.SelfCheckMachineThroughput, 0, len(byMachine))
	for _, entry := range byMachine {
		machines = append(machines, *entry)
	}
	slices.SortFunc(machines, func(a, b assistantwire.SelfCheckMachineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(string(a.MachineID), string(b.MachineID)),
		)
	})
	if len(machines) > selfCheckThroughputTopLimit {
		machines = machines[:selfCheckThroughputTopLimit]
	}
	out.ByMachine = machines

	if ctx.Err() != nil {
		return true, false
	}
	agentSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByAgent)
	if err != nil {
		s.logf("self_check: throughput usage by engine: %v", err)
		return true, false
	}
	if ctx.Err() != nil {
		return true, false
	}
	byEngine := map[string]*assistantwire.SelfCheckEngineThroughput{}
	for _, sp := range agentSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		in24h := !bounds[sp.Span].Before(win24hStart)
		engine := normalizeThroughputEngine(sp.Agent)
		entry := byEngine[engine]
		if entry == nil {
			entry = &assistantwire.SelfCheckEngineThroughput{Engine: engine}
			byEngine[engine] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}
	engines := make([]assistantwire.SelfCheckEngineThroughput, 0, len(byEngine))
	for _, entry := range byEngine {
		engines = append(engines, *entry)
	}
	slices.SortFunc(engines, func(a, b assistantwire.SelfCheckEngineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(a.Engine, b.Engine),
		)
	})
	if len(engines) > selfCheckThroughputTopLimit {
		engines = engines[:selfCheckThroughputTopLimit]
	}
	out.ByEngine = engines
	return true, true
}

// collectSelfCheckWorkerConcurrency computes 24h & 7d peak concurrent active workers from session_work_events
// and reads the live instantaneous active worker count from reachable fleet machines. Returns true ONLY when
// historical work-events could be read (decoupled from live Devices presence so DB errors are never masked).
func (s *Service) collectSelfCheckWorkerConcurrency(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
) bool {
	if ctx.Err() != nil {
		return false
	}
	if currentActive, liveOK := s.currentActiveWorkers(ctx); liveOK {
		out.CurrentActiveWorkers = currentActive
	}

	evStore, ok := s.store().(selfCheckWorkEventStore)
	if !ok {
		return false
	}
	queryStart := win7dStart.Add(-selfCheckWorkerOpenCap)
	inclusiveUntil := selfCheckInclusiveUntil(queryStart, until)
	events, err := evStore.WorkEventsBetween(ctx, queryStart, inclusiveUntil, selfCheckWorkerEventKinds)
	if err != nil {
		s.logf("self_check: throughput work events: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}

	intervals := buildWorkerIntervals(events, until)
	sweepPeak24h := peakConcurrentIntervals(intervals, win24hStart, until)
	sweepPeak7d := peakConcurrentIntervals(intervals, win7dStart, until)

	var samplePeak24h, samplePeak7d int
	for _, e := range events {
		if e.Kind != "sample" || e.At.Before(win7dStart) || !e.At.Before(until) {
			continue
		}
		w := workEventInt(e.Detail, proto.StateWorking)
		if w > samplePeak7d {
			samplePeak7d = w
		}
		if !e.At.Before(win24hStart) && w > samplePeak24h {
			samplePeak24h = w
		}
	}

	out.PeakConcurrentWorkers24h = max(sweepPeak24h, samplePeak24h, out.CurrentActiveWorkers)
	out.PeakConcurrentWorkers7d = max(sweepPeak7d, samplePeak7d, out.PeakConcurrentWorkers24h)
	return true
}

func (s *Service) collectSelfCheckThroughputInterventions(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) bool {
	if ctx.Err() != nil {
		return false
	}
	countCards := func(cards []db.NorthStarCard) {
		for _, c := range cards {
			if probeDir(c.Cwd) || c.UserNotifiedAt == nil {
				continue
			}
			at := *c.UserNotifiedAt
			if at.Before(win7dStart) || !at.Before(until) {
				continue
			}
			out.HumanInterventions7d++
			if !at.Before(win24hStart) {
				out.HumanInterventions24h++
			}
		}
	}
	if hasPrefetched7dCards {
		countCards(prefetched7dCards)
		return true
	}

	st := s.store()
	inclusiveUntil := selfCheckInclusiveUntil(win7dStart, until)

	if nsStore, ok := st.(northStarStore); ok {
		cards, err := nsStore.NorthStarCards(ctx, win7dStart, inclusiveUntil)
		if err != nil {
			s.logf("self_check: throughput north star cards: %v", err)
		} else if ctx.Err() == nil {
			countCards(cards)
			return true
		}
	}

	if ctx.Err() != nil {
		return false
	}
	confStore, ok := st.(confirmationStore)
	if !ok {
		return false
	}
	inclusiveUntil24h := selfCheckInclusiveUntil(win24hStart, until)
	rows24h, err := confStore.ConfirmationCounts(ctx, win24hStart, inclusiveUntil24h)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 24h: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	rows7d, err := confStore.ConfirmationCounts(ctx, win7dStart, inclusiveUntil)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 7d: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	for _, r := range rows24h {
		out.HumanInterventions24h += max(r.UserNotified, 0)
	}
	for _, r := range rows7d {
		out.HumanInterventions7d += max(r.UserNotified, 0)
	}
	if out.HumanInterventions7d < out.HumanInterventions24h {
		out.HumanInterventions7d = out.HumanInterventions24h
	}
	return true
}

// currentActiveWorkers counts currently working non-assistant, non-hidden, non-archived agent sessions across
// reachable fleet machines using decorated s.listedSessions (aligning with sampleWork and machines_list.go).
func (s *Service) currentActiveWorkers(ctx context.Context) (count int, known bool) {
	if s.devs == nil || ctx.Err() != nil {
		return 0, false
	}
	seen := map[[2]string]bool{}
	for _, d := range s.devs.List() {
		if ctx.Err() != nil {
			break
		}
		if !d.Reachable {
			continue
		}
		if shown, ok := s.devs.Shown(d.ID); ok && !shown.Listed {
			continue
		}
		list, err := s.listedSessions(ctx, d.ID)
		if err != nil {
			s.logf("self_check: throughput listed sessions %s: %v", d.ID, err)
			continue
		}
		for _, c := range list {
			if c.HiddenByDirectory() || c.Assistant || c.Archived || c.State != proto.StateWorking {
				continue
			}
			k := [2]string{d.ID, c.SessionID}
			if !seen[k] {
				seen[k] = true
				count++
			}
		}
	}
	return count, true
}

// buildWorkerIntervals pairs per-session start and end work events into bounded, per-session non-overlapping
// intervals up to until. Every interval — both explicitly closed and unclosed — is capped at
// selfCheckWorkerOpenCap so a missed turn-end event (triage disabled, settle-window restart, or delayed
// withdrawn) can never fabricate multi-day synthetic concurrency spikes across the 7d or 24h windows.
func buildWorkerIntervals(events []db.WorkEvent, until time.Time) []workerInterval {
	if len(events) == 0 {
		return nil
	}
	ordered := events
	if !slices.IsSortedFunc(events, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) }) {
		ordered = slices.Clone(events)
		slices.SortStableFunc(ordered, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	}

	open := map[[2]string]time.Time{}
	intervals := make([]workerInterval, 0, len(ordered)/2+1)
	emitBounded := func(start, end time.Time) {
		if capEnd := start.Add(selfCheckWorkerOpenCap); capEnd.Before(end) {
			end = capEnd
		}
		if end.After(until) {
			end = until
		}
		if start.Before(end) {
			intervals = append(intervals, workerInterval{start: start, end: end})
		}
	}

	for _, e := range ordered {
		if e.SessionID == "" {
			continue
		}
		key := [2]string{e.MachineID, e.SessionID}
		switch e.Kind {
		case "resumed", "continued", "limit_continued", "woke":
			if !e.At.Before(until) {
				continue
			}
			if prev, isOpen := open[key]; isOpen {
				if e.At.Sub(prev) > selfCheckWorkerOpenCap {
					emitBounded(prev, prev.Add(selfCheckWorkerOpenCap))
					open[key] = e.At
				}
			} else {
				open[key] = e.At
			}
		case "triaged", "failed":
			if prev, isOpen := open[key]; isOpen {
				emitBounded(prev, e.At)
				delete(open, key)
			}
		case "withdrawn":
			if by, _ := e.Detail["by"].(string); by == "gone" {
				if prev, isOpen := open[key]; isOpen {
					emitBounded(prev, e.At)
					delete(open, key)
				}
			}
		}
	}

	for _, start := range open {
		if !start.Before(until) {
			continue
		}
		emitBounded(start, until)
	}
	return intervals
}

// peakConcurrentIntervals computes the exact maximum number of overlapping intervals clipped to [winStart, winEnd]
// in O(N log N) time using a sweep line. End points (-1) are ordered before start points (+1) at equal timestamps
// so touching half-open intervals [t0, t1) and [t1, t2) never overcount peak concurrency.
func peakConcurrentIntervals(intervals []workerInterval, winStart, winEnd time.Time) int {
	if !winStart.Before(winEnd) || len(intervals) == 0 {
		return 0
	}
	type sweepPoint struct {
		at    time.Time
		delta int
	}
	pts := make([]sweepPoint, 0, len(intervals)*2)
	for _, iv := range intervals {
		s, e := iv.start, iv.end
		if s.Before(winStart) {
			s = winStart
		}
		if e.After(winEnd) {
			e = winEnd
		}
		if !s.Before(e) {
			continue
		}
		pts = append(pts, sweepPoint{at: s, delta: 1}, sweepPoint{at: e, delta: -1})
	}
	if len(pts) == 0 {
		return 0
	}
	slices.SortFunc(pts, func(a, b sweepPoint) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return cmp.Compare(a.delta, b.delta)
	})
	cur, peak := 0, 0
	for _, p := range pts {
		cur += p.delta
		if cur > peak {
			peak = cur
		}
	}
	return peak
}

// resolveSelfCheckNightWindow resolves the local night-window specification for day/night throughput
// classification from assistant.todos_v2_quiet_hours, falling back to 23:00-08:59 ([23:00, 09:00)) when unset or invalid.
func resolveSelfCheckNightWindow(cfg Settings) (string, todosV2QuietWindow) {
	if qh := cfg.todosV2QuietHours(); qh != "" {
		if win, ok := parseTodosV2QuietHours(qh); ok {
			return qh, win
		}
	}
	return selfCheckDefaultNightWindow, selfCheckDefaultQuietWindow
}

// buildThroughputUsageBounds constructs strictly increasing microsecond-aligned span boundaries over
// [win7dStart, until] aligned to local clock hours in loc and explicitly split at win24hStart so every span
// belongs to exactly one local hour and either entirely inside or entirely outside the trailing 24h window.
func buildThroughputUsageBounds(win7dStart, win24hStart, until time.Time, loc *time.Location) []time.Time {
	return buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until, loc, selfCheckDefaultQuietWindow)
}

// buildThroughputUsageBoundsForWindow delegates span boundary generation (aligned to local hours
// and sub-hour night-window boundaries) to assistant/autopull.
func buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until time.Time, loc *time.Location, nightWin todosV2QuietWindow) []time.Time {
	return autopull.BuildThroughputUsageBounds(win7dStart, win24hStart, until, loc, nightWin.startMin, nightWin.endMin)
}

func finalizeDayNightSplit(s *assistantwire.SelfCheckDayNightSplit) {
	s.NightTurnRatio = finiteRatio(s.NightTurns, s.DayTurns+s.NightTurns)
	s.NightTokenRatio = finiteRatio(s.NightTokens, s.DayTokens+s.NightTokens)
}

func spanTotalTokens(sp db.UsageSpan) int64 {
	return max(sp.Input, 0) + max(sp.CacheWrite, 0) + max(sp.CacheRead, 0) + max(sp.Output, 0)
}

func normalizeThroughputMachineID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "unknown"
	}
	return id
}

func (s *Service) throughputMachineName(machineID string) string {
	if machineID == "" || machineID == "unknown" {
		return ""
	}
	if m, ok := s.fleetMachine(machineID); ok {
		return strings.TrimSpace(m.Name)
	}
	return ""
}

func normalizeThroughputEngine(agent string) string {
	engine := strings.ToLower(strings.TrimSpace(agent))
	if engine == "" {
		return "unknown"
	}
	return engine
}

func selfCheckInclusiveUntil(since, until time.Time) time.Time {
	inclusive := until.Add(-time.Microsecond)
	if inclusive.Before(since) {
		return since
	}
	return inclusive
}

func workEventInt(detail map[string]any, key string) int {
	if detail == nil {
		return 0
	}
	switch v := detail[key].(type) {
	case int:
		return max(v, 0)
	case int64:
		return max(int(v), 0)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	}
	return 0
}

func finiteRatio(num, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

func finiteRatePer1k(num int, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) * 1000.0 / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}
