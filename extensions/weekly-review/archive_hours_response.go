package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (w *historyWriter) formatSchedule(s localHours) string {
	var days []string
	for i, on := range s.weekdays {
		if on {
			days = append(days, w.label("hours_day_"+strconv.Itoa(i+1)))
		}
	}
	label := "hours_schedule"
	if s.start > s.end {
		label = "hours_overnight"
	}
	return w.label(label, arguments{
		"days":  strings.Join(days, " · "),
		"start": fmt.Sprintf("%02d:00", s.start),
		"end":   fmt.Sprintf("%02d:00", s.end),
	})
}

func (w *historyWriter) messageHoursLine(week hourWeek, compare bool) {
	primary := week.primary
	w.line(w.label("hours_week", arguments{
		"messages": strconv.Itoa(week.total),
		"inside":   strconv.Itoa(primary.inside), "outside": strconv.Itoa(primary.outside),
		"active": strconv.Itoa(week.active), "days": strconv.Itoa(primary.outsideDays),
	}))
	if primary.peakCount > 0 {
		w.line(w.label("hours_peak", arguments{
			"start": fmt.Sprintf("%02d:00", primary.peakHour),
			"end":   fmt.Sprintf("%02d:00", primary.peakHour+1),
			"count": strconv.Itoa(primary.peakCount), "run": strconv.Itoa(primary.longest),
		}))
	}
	if compare {
		w.line(w.label("hours_reclassified", arguments{
			"inside":  strconv.Itoa(week.alternate.inside),
			"outside": strconv.Itoa(week.alternate.outside),
			"days":    strconv.Itoa(week.alternate.outsideDays),
			"in":      strconv.Itoa(week.enter), "out": strconv.Itoa(week.leave),
		}))
	}
}

func (w *historyWriter) messageDayLines(latest hourWeek, compare bool) {
	w.line(w.label("hours_daily"))
	for _, day := range latest.days {
		line := w.label("hours_day", arguments{
			"date": day.date, "total": strconv.Itoa(day.total), "outside": strconv.Itoa(day.outside),
		})
		if compare {
			line += " · " + w.label("hours_other_day", arguments{"outside": strconv.Itoa(day.otherOutside)})
		}
		w.line(line)
	}
}

func renderHours(lang string, points []reviewPoint, opts hourOptions) wire.MCPToolCallResult {
	if len(points) == 0 {
		return wire.MCPToolCallResult{Text: textFor(lang, "history_empty")}
	}
	w := historyWriter{lang: lang}
	w.line(w.label("hours_title"))
	w.line(w.label("hours_primary", arguments{"hours": w.formatSchedule(opts.primary)}))
	if opts.alternate != nil {
		w.line(w.label("hours_comparison", arguments{"hours": w.formatSchedule(*opts.alternate)}))
	}
	report := analyzeHours(points, opts)
	if report.gaps > 0 {
		w.line(w.label("gaps", arguments{"count": strconv.Itoa(report.gaps)}))
	}
	if report.misaligned > 0 {
		w.line(w.label("different", arguments{"count": strconv.Itoa(report.misaligned)}))
	}
	partial := false
	for i, p := range points {
		w.line(w.period(p))
		if p.state != "ready" {
			continue
		}
		week := report.weeks[i]
		if week.quality != measured {
			w.line(w.label(string(week.quality)))
			continue
		}
		w.messageHoursLine(week, opts.alternate != nil)
		if p.window.cutoff < 1440 {
			partial = true
		}
	}
	latest := report.weeks[len(points)-1]
	if latest.quality == measured {
		if base := report.baseline; base != nil {
			w.line(w.label("hours_baseline", arguments{
				"week":   points[len(points)-1].id.String(),
				"n":      strconv.Itoa(base.samples),
				"median": strconv.FormatFloat(base.median, 'f', -1, 64),
				"change": signed(base.difference),
			}))
		} else {
			w.line(w.label("hours_need_history"))
		}
		if opts.days {
			w.messageDayLines(latest, opts.alternate != nil)
		}
	} else {
		w.line(w.label("hours_missing_latest"))
	}
	if partial {
		w.line(w.label("hours_partial_day"))
	}
	w.line(w.label("hours_scope"))
	return wire.MCPToolCallResult{Text: w.body.String()}
}
