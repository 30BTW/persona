package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxDueScanPages bounds how many 50-task pages vikunja_due may read.
	maxDueScanPages     = 5
	defaultDueScanPages = 2
	maxDueDays          = 30
	defaultDueDays      = 7
	maxDueLimit         = 50
	defaultDueLimit     = 20
	maxDueOutputRunes   = 90000
	maxDueOutputBytes   = 90000
	// duePageUpcomingDays is the list page quick filter's upcoming window.
	duePageUpcomingDays = 7
)

// dueTask pairs a task with its parsed UTC due time. Vikunja sends the zero
// time 0001-01-01T00:00:00Z for tasks without a due date; task.due() already
// maps that to "" and dueTaskInfo also treats unparsable dates as undated.
type dueTask struct {
	item   task
	due    time.Time
	hasDue bool
}

func dueTaskInfo(item task) dueTask {
	raw := strings.TrimSpace(item.due())
	if raw == "" {
		return dueTask{item: item}
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil || parsed.Year() <= 1 {
		return dueTask{item: item}
	}
	return dueTask{item: item, due: parsed.UTC(), hasDue: true}
}

func dueIsOverdue(dt dueTask, now time.Time) bool {
	return dt.hasDue && dt.due.Before(now.UTC())
}

func dueDayBounds(now time.Time) (time.Time, time.Time) {
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

func dueIsToday(dt dueTask, now time.Time) bool {
	if !dt.hasDue {
		return false
	}
	start, end := dueDayBounds(now)
	return !dt.due.Before(start) && dt.due.Before(end)
}

func dueIsUpcoming(dt dueTask, now time.Time, days int) bool {
	if !dt.hasDue || days <= 0 {
		return false
	}
	now = now.UTC()
	end := now.Add(time.Duration(days) * 24 * time.Hour)
	return !dt.due.Before(now) && !dt.due.After(end)
}

func dueBucketMatches(dt dueTask, bucket string, now time.Time, days int) bool {
	switch bucket {
	case "all":
		return true
	case "overdue":
		return dueIsOverdue(dt, now)
	case "today":
		return dueIsToday(dt, now)
	case "upcoming":
		return dueIsUpcoming(dt, now, days)
	default:
		return false
	}
}

// dueTaskMatchesFilter applies the list page quick filter. The page filter has
// no today option and its upcoming window is fixed at 7 days.
func dueTaskMatchesFilter(dt dueTask, filter string, now time.Time) bool {
	switch filter {
	case "":
		return true
	case "overdue":
		return dueIsOverdue(dt, now)
	case "upcoming":
		return dueIsUpcoming(dt, now, duePageUpcomingDays)
	default:
		return false
	}
}

func sortDueTasks(items []dueTask) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && !a.due.Equal(b.due) {
			return a.due.Before(b.due)
		}
		return a.item.ID < b.item.ID
	})
}

type dueScan struct {
	Items   []dueTask
	Pages   int
	HasMore bool
}

// scanDueTasks reads up to pages pages of the existing assigned open tasks
// endpoint, deduplicating task IDs across pages and recording whether the last
// scanned page reported more pages.
func scanDueTasks(ctx context.Context, cl *client, username string, pages int) (dueScan, error) {
	var scan dueScan
	seen := map[int64]bool{}
	for page := 1; page <= pages; page++ {
		batch, err := cl.tasks(ctx, username, "", page)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Items {
			if item.ID <= 0 || item.Done || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			scan.Items = append(scan.Items, dueTaskInfo(item))
		}
		scan.HasMore = batch.HasMore
		if !batch.HasMore {
			break
		}
	}
	return scan, nil
}

type dueArgs struct {
	bucket    string
	projectID int64
	days      int
	pages     int
	limit     int
}

type dueCounts struct {
	Open     int
	Overdue  int
	Today    int
	Upcoming int
	NoDue    int
	Matched  int
	Shown    int
}

func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueTask, dueCounts) {
	scoped := make([]dueTask, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if args.projectID > 0 && dt.item.ProjectID != args.projectID {
			continue
		}
		scoped = append(scoped, dt)
	}
	counts := dueCounts{Open: len(scoped)}
	for _, dt := range scoped {
		if dueIsOverdue(dt, now) {
			counts.Overdue++
		}
		if dueIsToday(dt, now) {
			counts.Today++
		}
		if dueIsUpcoming(dt, now, args.days) {
			counts.Upcoming++
		}
		if !dt.hasDue {
			counts.NoDue++
		}
	}
	matched := make([]dueTask, 0, len(scoped))
	for _, dt := range scoped {
		if dueBucketMatches(dt, args.bucket, now, args.days) {
			matched = append(matched, dt)
		}
	}
	sortDueTasks(matched)
	counts.Matched = len(matched)
	if args.limit > 0 && len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	counts.Shown = len(matched)
	return matched, counts
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched tasks sorted by due time then task ID. All task text is normalized
// and redacted before output, and the result is bounded in both runes and
// bytes.
func formatDueReport(scan dueScan, args dueArgs, shown []dueTask, counts dueCounts, now time.Time, token string) string {
	project := "all"
	if args.projectID > 0 {
		project = strconv.FormatInt(args.projectID, 10)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Vikunja due | bucket: %s | project: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | open tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
		args.bucket, project, len(scan.Items), scan.Pages, yesNo(scan.HasMore), counts.Open, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, counts.Shown)
	if len(shown) == 0 {
		fmt.Fprintf(&b, "No tasks match bucket %q in the scanned pages.\n", args.bucket)
		return clipOutput(redactSecretsMultiline(b.String(), token), maxDueOutputRunes, maxDueOutputBytes)
	}
	for _, dt := range shown {
		title := strings.TrimSpace(redactSecrets(cleanInlineText(dt.item.Title), token))
		if title == "" {
			title = fmt.Sprintf("#%d", dt.item.ID)
		}
		ident := strings.TrimSpace(redactSecrets(cleanInlineText(dt.item.Identifier), token))
		if ident != "" {
			fmt.Fprintf(&b, "- Task #%d (%s): %s\n", dt.item.ID, clipText(ident, 200), clipText(title, 500))
		} else {
			fmt.Fprintf(&b, "- Task #%d: %s\n", dt.item.ID, clipText(title, 500))
		}
		dueText := "none"
		if dt.hasDue {
			if cleaned := strings.TrimSpace(redactSecrets(cleanInlineText(dt.item.due()), token)); cleaned != "" {
				dueText = cleaned
			}
		}
		state := "later"
		switch {
		case !dt.hasDue:
			state = "no due date"
		case dueIsOverdue(dt, now):
			state = "overdue"
		case dueIsToday(dt, now):
			state = "today"
		case dueIsUpcoming(dt, now, args.days):
			state = "upcoming"
		}
		fmt.Fprintf(&b, "  Project: %d | due: %s | state: %s\n", dt.item.ProjectID, clipText(dueText, 64), state)
		if desc := strings.TrimSpace(redactSecretsMultiline(dt.item.Description, token)); desc != "" {
			flat := strings.Join(strings.Fields(desc), " ")
			fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
		}
	}
	if counts.Matched > counts.Shown {
		if args.limit < maxDueLimit {
			fmt.Fprintf(&b, "Showing first %d of %d matched tasks; raise limit to see more.\n", counts.Shown, counts.Matched)
		} else {
			fmt.Fprintf(&b, "Showing first %d of %d matched tasks; narrow project_id or bucket to see more.\n", counts.Shown, counts.Matched)
		}
	}
	return clipOutput(redactSecretsMultiline(b.String(), token), maxDueOutputRunes, maxDueOutputBytes)
}

// clipRunesBytes clips s to at most maxRunes runes and maxBytes UTF-8 bytes.
func clipRunesBytes(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = utf8.RuneLen(utf8.RuneError)
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// clipOutput bounds text to maxRunes characters and maxBytes UTF-8 bytes,
// appending an ellipsis when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, limitRunes, limitBytes) + ellipsis
}

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}
