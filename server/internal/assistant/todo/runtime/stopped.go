package runtime

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	monitorTimerDescRe = lazyre.New(`(?i)^Timer:\s*((?:\d+(?:\.\d+)?[hms]\s*)+)(?:,|$)`)
	monitorTimerUnitRe = lazyre.New(`(?i)(\d+(?:\.\d+)?)([hms])`)
)

func AllStoppedSince(c proto.Session, now time.Time) (time.Time, bool) {
	background := c.BackgroundWorking || c.BackgroundWaiting || BackgroundRunning(c)
	if c.State != proto.StateIdle && c.State != proto.StateUnread && !(c.State == proto.StateWorking && background) ||
		c.Status != proto.StatusIdle && c.Status != proto.StatusDone || c.Starting ||
		c.PendingInteractions > 0 || c.AwaitsReply || len(c.Queued) > 0 || c.Loop != nil ||
		c.TurnErrorResumes {
		return time.Time{}, false
	}
	since, waiting := AllStoppedBackground(c, now)
	if waiting {
		return time.Time{}, false
	}
	advance := func(at time.Time) {
		if at.After(since) {
			since = at
		}
	}
	advance(c.StateSince)
	if c.ActivityAt != nil {
		advance(*c.ActivityAt)
	}
	if w := c.Work; w != nil {
		if w.InteractionID != "" || !w.WakeAt.IsZero() && w.WakeAt.After(now) {
			return time.Time{}, false
		}
		advance(w.TurnAt)
		if !w.WakeAt.IsZero() {
			advance(w.WakeAt) // a missed wake must also be overdue for the full interval
		}
	}
	return since, !since.IsZero() && !since.After(now)
}

// Background labels alone do not prove progress. Use observed activity where it
// exists, otherwise the start time. Without either, the parent's known stop bounds
// the age: its background work started before it stopped. A monitor with a future
// expiry or a declared future schedule wake (one-shot timer or recurring cron) is
// a timed wake; a missed cron wake behaves like a missed Work.WakeAt and must be
// overdue for the full quiet interval. Activity timestamps also rearm deduplication.
func AllStoppedBackground(c proto.Session, now time.Time) (latest time.Time, waiting bool) {
	latest = c.UpdatedAt
	advance := func(at time.Time) {
		if at.After(latest) {
			latest = at
		}
	}
	advance(c.StateSince)
	if c.Work != nil {
		advance(c.Work.TurnAt)
	}
	if c.ActivityAt != nil {
		advance(*c.ActivityAt)
	}
	for b := range c.BlockingBackground() {
		advance(b.StartedAt)
	}
	for _, a := range c.Subagents {
		if a.Running {
			advance(a.StartedAt)
			advance(a.UpdatedAt)
		}
	}
	for _, w := range c.Workflows {
		if w.Running || w.Status == proto.WorkflowRunning {
			at := w.StartedAt
			if w.UpdatedAt.After(at) {
				at = w.UpdatedAt
			}
			for _, a := range w.Agents {
				if a.StartedAt.After(at) {
					at = a.StartedAt
				}
				if a.UpdatedAt.After(at) {
					at = a.UpdatedAt
				}
			}
			advance(at)
		}
	}
	if w := c.Work; w != nil && (w.InteractionID != "" || !w.WakeAt.IsZero() && w.WakeAt.After(now)) {
		return latest, true
	}
	base := latest
	loc := now.Location()
	if loc == nil {
		loc = time.UTC
	}
	var missedWake time.Time
	for b := range c.BlockingBackground() {
		if b.Kind != proto.BackgroundTaskKindMonitor {
			continue
		}
		if b.ExpiresAt != nil {
			if b.ExpiresAt.After(now) {
				return latest, true
			}
			continue
		}
		if !b.StartedAt.IsZero() {
			if d := parseMonitorTimerDuration(b.Description); d > 0 {
				if b.StartedAt.Add(d).After(now) {
					return latest, true
				}
				continue
			}
		}
		if !base.IsZero() {
			if rule, ok := parseMonitorCron(b.Description); ok {
				if next := rule.Next(base, loc); !next.IsZero() {
					if next.After(now) {
						return latest, true
					}
					if next.After(missedWake) {
						missedWake = next
					}
				}
			}
		}
	}
	advance(missedWake)
	return latest, false
}

func parseMonitorTimerDuration(description string) time.Duration {
	m := monitorTimerDescRe.FindStringSubmatch(strings.TrimSpace(description))
	if m == nil {
		return 0
	}
	var totalSec float64
	for _, unit := range monitorTimerUnitRe.FindAllStringSubmatch(m[1], -1) {
		n, err := strconv.ParseFloat(unit[1], 64)
		if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			continue
		}
		switch strings.ToLower(unit[2]) {
		case "h":
			totalSec += n * 3600
		case "m":
			totalSec += n * 60
		default:
			totalSec += n
		}
	}
	if nanos := totalSec * float64(time.Second); totalSec > 0 && totalSec < 1e9 && nanos < 1<<63 {
		return time.Duration(nanos)
	}
	return 0
}

func parseMonitorCron(description string) (cronrule.Rule, bool) {
	trimmed := strings.TrimSpace(description)
	if len(trimmed) < len("Cron:") || !strings.EqualFold(trimmed[:len("Cron:")], "Cron:") {
		return cronrule.Rule{}, false
	}
	fields := strings.Fields(trimmed[len("Cron:"):])
	if len(fields) == 0 {
		return cronrule.Rule{}, false
	}
	expr := ""
	switch {
	case strings.HasPrefix(fields[0], "@"):
		expr = fields[0]
	case len(fields) >= 5:
		expr = strings.Join(fields[:5], " ")
	default:
		return cronrule.Rule{}, false
	}
	rule, err := cronrule.Parse(strings.TrimSuffix(expr, ","), 1)
	if err != nil {
		return cronrule.Rule{}, false
	}
	return rule, true
}
