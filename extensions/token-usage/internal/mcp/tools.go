package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

const (
	onDate      = "date"
	customRange = "custom"
	yesterday   = "yesterday"
	weekToDate  = "week_to_date"
	lastWeek    = "last_week"
	monthToDate = "month_to_date"
	lastMonth   = "last_month"
)

var (
	// Store and budget file errors can contain host paths and raw file snippets; keep them out of MCP replies.
	errUsageUnavailable   = errors.New("usage history is unavailable, check the saved data and retry")
	errBudgetsUnavailable = errors.New("budgets are unavailable, check the saved data and retry")
)

func calendarReport(name string) bool {
	return name == onDate || name == customRange || name == yesterday || name == weekToDate || name == lastWeek || name == monthToDate || name == lastMonth
}

type usageSelection struct {
	Range     string             `json:"range"`
	Date      *string            `json:"date"`
	StartDate *string            `json:"start_date"`
	EndDate   *string            `json:"end_date"`
	Filter    map[string]*string `json:"filter"`
}

func reportingDate(raw string, loc *time.Location) (time.Time, error) {
	date, err := time.Parse(time.DateOnly, raw)
	if err != nil || date.Year() < 1 {
		return time.Time{}, errors.New("provide a valid date in YYYY-MM-DD format")
	}
	// Local midnight can be missing. Even noon can normalize to a different
	// date when a time zone skips a whole calendar day.
	day := time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, loc)
	if day.Format(time.DateOnly) != raw {
		return time.Time{}, errors.New("date does not exist in the reporting time zone")
	}
	return day, nil
}

// selectedDates resolves range=date and range=custom before opening the store.
func (q usageSelection) selectedDates(now time.Time) (time.Time, int, error) {
	last := q.Date
	if q.Range == customRange {
		if q.StartDate == nil || q.EndDate == nil {
			return time.Time{}, 0, errors.New("range=custom requires both start_date and end_date")
		}
		last = q.EndDate
	} else if last == nil {
		return time.Time{}, 0, errors.New("range=date requires a date in YYYY-MM-DD format")
	}
	end, err := reportingDate(*last, now.Location())
	if err != nil {
		return time.Time{}, 0, err
	}
	if *last > now.Format(time.DateOnly) {
		return time.Time{}, 0, errors.New("date cannot be in the future in the reporting time zone")
	}
	if q.StartDate == nil {
		return end, 1, nil
	}
	start, err := reportingDate(*q.StartDate, now.Location())
	if err != nil {
		return time.Time{}, 0, err
	}
	days := usage.CalendarDays(start, end, now.Location())
	if days < 1 || days > 31 {
		return time.Time{}, 0, errors.New("start_date through end_date must span 1 to 31 calendar dates")
	}
	return end, days, nil
}

// readUsage takes one clock reading so a rollover cannot change the end date
// between choosing the reporting window and reading the snapshot.
func (s *server) readUsage(q usageSelection) (usage.Range, error) {
	if q.Date != nil && q.Range != onDate {
		return usage.Range{}, fmt.Errorf("date can only be used with range=date")
	}
	if q.Range != customRange && (q.StartDate != nil || q.EndDate != nil) {
		return usage.Range{}, errors.New("start_date and end_date can only be used with range=custom")
	}
	// A map preserves case. A misspelled or null field must never silently
	// broaden the request to all computers, models or launchers.
	fields := q.Filter
	if fields != nil {
		if len(fields) == 0 {
			return usage.Range{}, fmt.Errorf("provide a model, machine or launcher, or omit filter")
		}
		allowed := usageFilterFields()
		for k, v := range fields {
			if _, ok := allowed[k]; !ok || v == nil {
				return usage.Range{}, fmt.Errorf("filter accepts only model, machine and launcher names")
			}
		}
	}
	filter := usage.ExactFilter{Machine: fields["machine"], Model: fields["model"], Launcher: fields["launcher"]}
	if err := filter.Validate(); err != nil {
		return usage.Range{}, err
	}

	end := s.now().In(s.loc)
	var days int
	switch q.Range {
	case "today":
		days = 1
	case onDate, customRange:
		var err error
		end, days, err = q.selectedDates(end)
		if err != nil {
			return usage.Range{}, err
		}
	case yesterday:
		// Yesterday can be 23 or 25 hours long. Anchor the local date at noon.
		end = time.Date(end.Year(), end.Month(), end.Day()-1, 12, 0, 0, 0, s.loc)
		days = 1
	case "7d":
		days = 7
	case "30d":
		days = 30
	case weekToDate:
		days = budget.DaysSinceMonday(end) + 1
	case lastWeek:
		// Find the Sunday before this Monday by local date, even across a clock change.
		sunday := end.Day() - budget.DaysSinceMonday(end) - 1
		end = time.Date(end.Year(), end.Month(), sunday, 12, 0, 0, 0, s.loc)
		days = 7
	case monthToDate:
		days = end.Day()
	case lastMonth:
		// Day zero is the previous month's last date. Subtracting a month
		// from March 31 can land back in March. Use noon to avoid midnight gaps.
		end = time.Date(end.Year(), end.Month(), 0, 12, 0, 0, 0, s.loc)
		days = end.Day()
	default:
		return usage.Range{}, errors.New("range must be today, yesterday, 7d, 30d, week_to_date, last_week, month_to_date, last_month, date or custom")
	}
	var r usage.Range
	err := s.st.View(func(st *store.State) error {
		r = usage.Summarize(st, end, days, s.loc, filter)
		return nil
	})
	if err != nil {
		return usage.Range{}, errUsageUnavailable
	}
	return r, nil
}

func (s *server) period(name string, r usage.Range, fields map[string]*string, rankBy string) map[string]any {
	out := map[string]any{"range": name}
	if rankBy != "" {
		out["dim"] = rankBy
	}
	if calendarReport(name) || rankBy == "day" {
		out["start_date"] = r.Trend[0].Date
		out["end_date"] = r.Trend[len(r.Trend)-1].Date
		out["time_zone"] = s.loc.String()
	}
	if fields != nil {
		out["filter"] = fields
	}
	// Preserve the original month_to_date reply for unfiltered group rankings and summaries.
	if (calendarReport(name) && name != monthToDate) || fields != nil || rankBy == "day" {
		out["recorded_days"] = r.RecordedDays
	}
	return out
}

// Keep the original wire shape for existing ranges.
func rankedUsage(shares []usage.Share, includeTotal bool) any {
	if !includeTotal {
		return shares
	}
	type entry struct {
		usage.Share
		TokenCount int64 `json:"token_count"`
	}
	rows := make([]entry, len(shares))
	for i, share := range shares {
		rows[i] = entry{Share: share, TokenCount: share.Total()}
	}
	return rows
}

// summary answers usage_summary.
func (s *server) summary(args json.RawMessage) (any, error) {
	var p struct {
		usageSelection
		GroupBy *string `json:"group_by"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("invalid usage_summary arguments")
	}
	if p.GroupBy != nil {
		switch *p.GroupBy {
		case "model", "machine", "launcher", "day":
		default:
			return nil, fmt.Errorf("group_by 只能是 model、machine、launcher 或 day")
		}
	}
	r, err := s.readUsage(p.usageSelection)
	if err != nil {
		return nil, err
	}
	out := s.period(p.Range, r, p.Filter, "")
	out["total"] = r.Total
	calendar := calendarReport(p.Range)
	if calendar {
		// Calendar reports give absolute counts. Use usage_changes to compare complete days.
		out["token_count"] = r.Total.Total()
	} else {
		out["before"] = r.Before
	}
	want := func(dim string) bool { return p.GroupBy == nil || *p.GroupBy == dim }
	if want("model") {
		out["by_model"] = rankedUsage(r.Models, calendar)
	}
	if want("machine") {
		out["by_machine"] = rankedUsage(r.Machines, calendar)
	}
	if want("launcher") {
		out["by_launcher"] = rankedUsage(r.Launchers, calendar)
	}
	if want("day") {
		out["by_day"] = r.Trend
	}
	return out, nil
}

// top answers usage_top.
func (s *server) top(args json.RawMessage) (any, error) {
	var p struct {
		usageSelection
		Dim    string  `json:"dim"`
		Metric *string `json:"metric"`
		N      int     `json:"n"`
	}
	p.N = 8
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("invalid usage_top arguments")
	}
	if p.N < 1 || p.N > 50 {
		return nil, fmt.Errorf("n must be between 1 and 50")
	}
	if p.Metric != nil && !slices.Contains(usage.ChangeMetrics(), *p.Metric) {
		return nil, fmt.Errorf("unknown usage ranking metric")
	}
	if !slices.Contains(usageDimensions(), p.Dim) {
		return nil, fmt.Errorf("dim must be model, machine, launcher or day")
	}
	r, err := s.readUsage(p.usageSelection)
	if err != nil {
		return nil, err
	}
	var shares []usage.Share
	switch p.Dim {
	case "model":
		shares = r.Models
	case "machine":
		shares = r.Machines
	case "launcher":
		shares = r.Launchers
	case "day":
		shares = r.DayShares()
	}
	out := s.period(p.Range, r, p.Filter, p.Dim)
	metric := "tokens"
	if p.Metric != nil {
		metric = *p.Metric
		out["metric"] = metric
	}
	// Other dimensions are already ranked by total tokens.
	if p.Dim == "day" || metric != "tokens" {
		usage.RankShares(shares, metric)
	}
	if len(shares) > p.N {
		if ties := usage.OmittedTies(shares, metric, p.N); ties > 0 {
			out["omitted_ties"] = ties
		}
		shares = shares[:p.N]
	}
	out["top"] = rankedUsage(shares, calendarReport(p.Range) || p.Dim == "day")
	return out, nil
}

// status answers budget_status.
func (s *server) status() (any, error) {
	var out []budget.Status
	var budgetErr error
	err := s.st.View(func(st *store.State) error {
		out, budgetErr = s.bf.Statuses(st, s.now(), s.loc)
		return nil
	})
	if err != nil {
		return nil, errUsageUnavailable
	}
	if budgetErr != nil {
		return nil, errBudgetsUnavailable
	}
	return map[string]any{"budgets": out, "time_zone": s.loc.String()}, nil
}

// set answers budget_set.
func (s *server) set(args json.RawMessage) (any, error) {
	var p struct {
		Model string `json:"model"`
		Span  string `json:"span"`
		Limit int64  `json:"limit"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	b := budget.Budget{Model: p.Model, Span: p.Span, Limit: p.Limit}
	if err := s.bf.Set(b); err != nil {
		if errors.Is(err, budget.ErrInvalidSpan) || errors.Is(err, budget.ErrInvalidLimit) {
			return nil, err
		}
		return nil, errBudgetsUnavailable
	}
	return map[string]any{"saved": b}, nil
}

// del answers budget_delete.
func (s *server) del(args json.RawMessage) (any, error) {
	var p struct {
		Model string `json:"model"`
		Span  string `json:"span"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	if p.Span != budget.Daily && p.Span != budget.Weekly {
		return nil, budget.ErrInvalidSpan
	}
	deleted, err := s.bf.DeleteIfPresent(p.Span, p.Model)
	if err != nil {
		return nil, errBudgetsUnavailable
	}
	return map[string]any{"deleted": deleted}, nil
}
