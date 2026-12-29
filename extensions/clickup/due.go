package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxDueScanPages bounds how many 100-task pages clickup_due may read.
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

// dueTask pairs a task with its UTC due day and sortable due time. ClickUp
// sends due_date as Unix milliseconds, so the calendar day is derived in UTC
// and results do not depend on the process local time zone.
type dueTask struct {
	item   task
	due    time.Time
	date   time.Time
	day    string
	source string
	hasDue bool
}

func dueTaskInfo(item task) dueTask {
	raw := strings.TrimSpace(item.DueDate)
	if raw == "" {
		return dueTask{item: item}
	}
	parsed, ok := msTime(raw)
	if !ok {
		return dueTask{item: item}
	}
	u := parsed.UTC()
	date := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return dueTask{item: item, due: u, date: date, day: u.Format(time.DateOnly), source: raw, hasDue: true}
}

func dueTodayDate(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// taskClosed reports whether ClickUp marks the task's status type as closed or
// completed, so it is not actionable for overdue, today or upcoming focus.
func taskClosed(item task) bool {
	switch strings.ToLower(strings.TrimSpace(item.Status.Type)) {
	case "closed", "done", "completed", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func dueIsOverdue(dt dueTask, now time.Time) bool {
	return !taskClosed(dt.item) && dt.hasDue && dt.date.Before(dueTodayDate(now))
}

func dueIsToday(dt dueTask, now time.Time) bool {
	return !taskClosed(dt.item) && dt.hasDue && dt.date.Equal(dueTodayDate(now))
}

// dueIsUpcoming reports whether the task is due from today through days days
// ahead (UTC calendar days), including tasks due today.
func dueIsUpcoming(dt dueTask, now time.Time, days int) bool {
	if taskClosed(dt.item) || !dt.hasDue || days <= 0 {
		return false
	}
	today := dueTodayDate(now)
	end := today.AddDate(0, 0, days)
	return !dt.date.Before(today) && !dt.date.After(end)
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

func taskInList(item task, listID string) bool {
	return listID == "" || item.List.ID == listID
}

// sortDueTasks orders by UTC due day ascending with no due date last, then by
// task ID ascending within the same day.
func sortDueTasks(items []dueTask) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && !a.date.Equal(b.date) {
			return a.date.Before(b.date)
		}
		return a.item.ID < b.item.ID
	})
}

type dueScan struct {
	Items   []dueTask
	Pages   int
	HasMore bool
}

// scanDueTasks reads pages 0 through pages-1 of the existing assigned-task
// endpoint, deduplicating task IDs across pages and stopping on an empty or
// short page. A full page leaves has more pages true only until a later short
// or empty page proves the end.
func scanDueTasks(ctx context.Context, cl *client, teamID string, userID int64, pages int) (dueScan, error) {
	var scan dueScan
	seenID := map[string]bool{}
	for page := 0; page < pages; page++ {
		batch, err := cl.tasks(ctx, teamID, userID, page)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Tasks {
			if validID(item.ID) != nil || seenID[item.ID] {
				continue
			}
			seenID[item.ID] = true
			scan.Items = append(scan.Items, dueTaskInfo(item))
		}
		if len(batch.Tasks) < taskBatch {
			scan.HasMore = false
			return scan, nil
		}
		scan.HasMore = true
	}
	return scan, nil
}

type dueArgs struct {
	teamID string
	listID string
	bucket string
	days   int
	pages  int
	limit  int
}

type dueCounts struct {
	Scanned  int
	Scoped   int
	Overdue  int
	Today    int
	Upcoming int
	NoDue    int
	Matched  int
	Shown    int
}

// summarizeDue applies the optional list scope before computing every count,
// then filters by bucket, sorts and applies the limit.
func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueTask, dueCounts) {
	counts := dueCounts{Scanned: len(scan.Items)}
	scoped := make([]dueTask, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if !taskInList(dt.item, args.listID) {
			continue
		}
		scoped = append(scoped, dt)
	}
	counts.Scoped = len(scoped)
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

func dueTaskLabel(dt dueTask, now time.Time, days int) string {
	switch {
	case taskClosed(dt.item):
		return "closed"
	case !dt.hasDue:
		return "no due date"
	case dueIsOverdue(dt, now):
		return "overdue"
	case dueIsToday(dt, now):
		return "today"
	case dueIsUpcoming(dt, now, days):
		return "upcoming"
	default:
		return "later"
	}
}

// formatDueTaskBlock renders one complete task entry. Every dynamic field is
// normalized and redacted exactly once from its own source text.
func formatDueTaskBlock(dt dueTask, now time.Time, args dueArgs, token string) string {
	item := dt.item
	id := redactedInline(item.ID, token)
	if id == "" {
		id = "unknown"
	}
	title := redactedInline(item.Name, token)
	if title == "" {
		title = id
	}
	statusName := redactedInline(item.Status.Status, token)
	if statusName == "" {
		statusName = "none"
	}
	statusType := redactedInline(item.Status.Type, token)
	if statusType == "" {
		statusType = "none"
	}
	listName := redactedInline(item.List.Name, token)
	if listName == "" {
		listName = "none"
	}
	listID := redactedInline(item.List.ID, token)
	if listID == "" {
		listID = "none"
	}
	dueText := "none"
	if dt.hasDue {
		dueText = dt.day
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Task %s: %s\n", clipText(id, 128), clipText(title, 500))
	fmt.Fprintf(&b, "  ID: %s | status: %s (%s) | list: %s (%s) | due: %s | bucket: %s\n",
		clipText(id, 128), clipText(statusName, 100), clipText(statusType, 100),
		clipText(listName, 200), clipText(listID, 128), dueText, dueTaskLabel(dt, now, args.days))
	if desc := redactedMultiline(item.Description, token); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
	}
	return b.String()
}

func dueHeaderLine(scan dueScan, args dueArgs, counts dueCounts, teamLabel, listLabel string, showing int) string {
	return fmt.Sprintf("ClickUp due | bucket: %s | team: %s | list: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | scoped tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
		args.bucket, teamLabel, listLabel, counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, showing)
}

func dueEmptyLine(args dueArgs) string {
	return fmt.Sprintf("No tasks match bucket %q in the scanned pages.\n", args.bucket)
}

func dueLimitFooter(args dueArgs, emitted, matched int) string {
	if matched <= emitted {
		return ""
	}
	if args.limit < maxDueLimit {
		return fmt.Sprintf("Showing first %d of %d matched tasks; raise limit to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched tasks; narrow list_id, bucket, or days to see more.\n", emitted, matched)
}

func dueCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched tasks; (output cap reached).\n", emitted, matched)
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched tasks in deterministic order. Every dynamic field is normalized and
// redacted once on its own, never as a second pass over the assembled report.
// Complete task blocks are added one by one within a budget that reserves the
// worst-case header and tail notice in both characters and bytes; the header
// reports the actual emitted count and hitting the output cap is disclosed.
func formatDueReport(scan dueScan, args dueArgs, shown []dueTask, counts dueCounts, now time.Time, token string) string {
	teamLabel := clipText(redactedInline(args.teamID, token), 128)
	if teamLabel == "" {
		teamLabel = "unknown"
	}
	listLabel := "all"
	if args.listID != "" {
		listLabel = clipText(redactedInline(args.listID, token), 128)
		if listLabel == "" {
			listLabel = "unknown"
		}
	}
	maxShown := len(shown)
	worstHeader := dueHeaderLine(scan, args, counts, teamLabel, listLabel, maxShown)
	tailRunes, tailBytes := 0, 0
	considerTail := func(s string) {
		if r := utf8.RuneCountInString(s); r > tailRunes {
			tailRunes = r
		}
		if n := len(s); n > tailBytes {
			tailBytes = n
		}
	}
	considerTail(dueCapNotice(maxShown, counts.Matched))
	considerTail(dueLimitFooter(args, maxShown, counts.Matched))
	considerTail(dueEmptyLine(args))
	budgetRunes := maxDueOutputRunes - utf8.RuneCountInString(worstHeader) - tailRunes
	budgetBytes := maxDueOutputBytes - len(worstHeader) - tailBytes
	if budgetRunes < 0 {
		budgetRunes = 0
	}
	if budgetBytes < 0 {
		budgetBytes = 0
	}
	blocks := make([]string, 0, maxShown)
	usedRunes, usedBytes := 0, 0
	capReached := false
	for _, dt := range shown {
		block := formatDueTaskBlock(dt, now, args, token)
		blockRunes, blockBytes := utf8.RuneCountInString(block), len(block)
		if usedRunes+blockRunes > budgetRunes || usedBytes+blockBytes > budgetBytes {
			capReached = true
			break
		}
		blocks = append(blocks, block)
		usedRunes += blockRunes
		usedBytes += blockBytes
	}
	emitted := len(blocks)
	var out strings.Builder
	out.WriteString(dueHeaderLine(scan, args, counts, teamLabel, listLabel, emitted))
	if maxShown == 0 {
		out.WriteString(dueEmptyLine(args))
		return out.String()
	}
	for _, block := range blocks {
		out.WriteString(block)
	}
	if capReached {
		out.WriteString(dueCapNotice(emitted, counts.Matched))
	} else if counts.Matched > emitted {
		out.WriteString(dueLimitFooter(args, emitted, counts.Matched))
	}
	return out.String()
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

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}
