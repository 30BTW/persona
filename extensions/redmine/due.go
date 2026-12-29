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
	// maxDueScanPages bounds how many issue pages redmine_due may read.
	maxDueScanPages     = 5
	defaultDueScanPages = 2
	maxDueDays          = 30
	defaultDueDays      = 7
	maxDueLimit         = 50
	defaultDueLimit     = 20
	maxDueOutputRunes   = 90000
	maxDueOutputBytes   = 90000
	// duePageUpcomingDays is the issue list quick filter's upcoming window.
	duePageUpcomingDays = 7
	maxDuePriorityRunes = 100
)

// dueIssue pairs an issue with its UTC deadline day. DueDate is parsed as
// RFC3339 or YYYY-MM-DD; both are classified by their UTC calendar day so
// results do not depend on the process local time zone.
type dueIssue struct {
	item   issue
	due    time.Time
	day    string
	source string
	hasDue bool
}

func dueIssueInfo(item issue) dueIssue {
	raw := strings.TrimSpace(item.DueDate)
	if raw == "" {
		return dueIssue{item: item}
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		u := parsed.UTC()
		midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		return dueIssue{item: item, due: midnight, day: midnight.Format("2006-01-02"), source: raw, hasDue: true}
	}
	if parsed, err := time.Parse("2006-01-02", raw); err == nil {
		u := parsed.UTC()
		midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		return dueIssue{item: item, due: midnight, day: midnight.Format("2006-01-02"), source: raw, hasDue: true}
	}
	return dueIssue{item: item}
}

func dueTodayTime(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func dueIsOverdue(dt dueIssue, now time.Time) bool {
	return dt.hasDue && dt.due.Before(dueTodayTime(now))
}

func dueIsToday(dt dueIssue, now time.Time) bool {
	return dt.hasDue && dt.due.Equal(dueTodayTime(now))
}

// dueIsUpcoming reports whether the issue is due from today through days days
// ahead (UTC calendar days), including issues due today.
func dueIsUpcoming(dt dueIssue, now time.Time, days int) bool {
	if !dt.hasDue || days <= 0 {
		return false
	}
	today := dueTodayTime(now)
	end := today.AddDate(0, 0, days)
	return !dt.due.Before(today) && !dt.due.After(end)
}

func dueBucketMatches(dt dueIssue, bucket string, now time.Time, days int) bool {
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

// issueMatchesDueFilter applies the list page quick filter. The page filter has
// no today option and its upcoming window is fixed at 7 days.
func issueMatchesDueFilter(dt dueIssue, filter string, now time.Time) bool {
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

func issueInScope(dt dueIssue, projectID int64, priority string) bool {
	if projectID != 0 && dt.item.Project.ID != projectID {
		return false
	}
	if priority != "" && !strings.EqualFold(strings.TrimSpace(dt.item.Priority.Name), priority) {
		return false
	}
	return true
}

// sortDueIssues orders matched issues deterministically: dated issues first by
// UTC midnight ascending, undated issues last, and issues on the same day by
// issue ID ascending.
func sortDueIssues(items []dueIssue) {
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
	Items   []dueIssue
	Pages   int
	HasMore bool
}

// scanDueIssues reads up to pages pages of the existing assigned open issue
// list, advancing the offset by the number of issues each page returned,
// deduplicating issue IDs, and stopping early on an empty page, when the
// reported total_count is reached, when the offset would exceed the server
// limit, or after pages pages. It never invents an endpoint or page number.
func scanDueIssues(ctx context.Context, cl *client, pages int) (dueScan, error) {
	var scan dueScan
	seenID := map[int64]bool{}
	pos := 0
	totalCount := 0
	for page := 1; page <= pages; page++ {
		batch, err := cl.issues(ctx, pos)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		if batch.TotalCount > totalCount {
			totalCount = batch.TotalCount
		}
		if len(batch.Issues) == 0 {
			return scan, nil
		}
		for _, item := range batch.Issues {
			if item.ID <= 0 || seenID[item.ID] {
				continue
			}
			seenID[item.ID] = true
			scan.Items = append(scan.Items, dueIssueInfo(item))
		}
		step := batch.Offset + len(batch.Issues)
		if step <= pos {
			step = pos + len(batch.Issues)
		}
		if totalCount <= 0 || step >= totalCount || step > maxOffset {
			return scan, nil
		}
		if page == pages {
			scan.HasMore = true
			return scan, nil
		}
		pos = step
	}
	return scan, nil
}

type dueArgs struct {
	projectID int64
	priority  string
	bucket    string
	days      int
	pages     int
	limit     int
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

func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueIssue, dueCounts) {
	counts := dueCounts{Scanned: len(scan.Items)}
	scoped := make([]dueIssue, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if !issueInScope(dt, args.projectID, args.priority) {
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
	matched := make([]dueIssue, 0, len(scoped))
	for _, dt := range scoped {
		if dueBucketMatches(dt, args.bucket, now, args.days) {
			matched = append(matched, dt)
		}
	}
	sortDueIssues(matched)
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

func dueStateLabel(dt dueIssue, now time.Time, days int) string {
	switch {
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

// formatDueIssueBlock renders one complete issue entry. Every dynamic field is
// normalized and redacted exactly once from its own source text.
func formatDueIssueBlock(dt dueIssue, now time.Time, days int, token string) string {
	var b strings.Builder
	title := redactedInline(dt.item.Subject, token)
	if title == "" {
		title = fmt.Sprintf("#%d", dt.item.ID)
	}
	fmt.Fprintf(&b, "- Issue #%d: %s\n", dt.item.ID, clipText(title, 500))
	due := "none"
	if dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			due = cleaned
		}
	}
	project := redactedInline(dt.item.Project.Name, token)
	if project == "" {
		project = "unknown"
	}
	tracker := redactedInline(dt.item.Tracker.Name, token)
	if tracker == "" {
		tracker = "unknown"
	}
	status := redactedInline(dt.item.Status.Name, token)
	if status == "" {
		status = "unknown"
	}
	priority := redactedInline(dt.item.Priority.Name, token)
	if priority == "" {
		priority = "none"
	}
	fmt.Fprintf(&b, "  Project: %s | tracker: %s | status: %s | priority: %s | due: %s | state: %s\n",
		clipText(project, 200), clipText(tracker, 100), clipText(status, 100), clipText(priority, 100), clipText(due, 64), dueStateLabel(dt, now, days))
	if desc := redactedMultiline(dt.item.Description, token); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
	}
	return b.String()
}

func dueProjectLabel(args dueArgs) string {
	if args.projectID == 0 {
		return "all"
	}
	return fmt.Sprintf("%d", args.projectID)
}

func duePriorityLabel(args dueArgs, token string) string {
	if args.priority == "" {
		return "all"
	}
	cleaned := redactedInline(args.priority, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxDuePriorityRunes)
}

func dueHeaderLine(scan dueScan, args dueArgs, counts dueCounts, showing int, token string) string {
	return fmt.Sprintf("Redmine due | bucket: %s | project: %s | priority: %s | issues scanned: %d | pages scanned: %d | has more pages: %s | scoped issues: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
		args.bucket, dueProjectLabel(args), duePriorityLabel(args, token), counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, showing)
}

func dueCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched issues; (output cap reached).\n", emitted, matched)
}

func dueLimitFooter(args dueArgs, emitted, matched int) string {
	if args.limit < maxDueLimit {
		return fmt.Sprintf("Showing first %d of %d matched issues; raise limit to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched issues; narrow project_id, priority, bucket or days to see more.\n", emitted, matched)
}

func dueEmptyLine(args dueArgs) string {
	return fmt.Sprintf("No issues match bucket %q in the scanned pages.\n", args.bucket)
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched issues sorted deterministically. Every dynamic field is normalized
// and redacted once on its own, never as a second pass over the assembled
// report. Complete issue blocks are emitted one by one within a budget that
// reserves the worst-case header and tail notice, the header reports the
// actual emitted count, and hitting the output cap is disclosed with
// "(output cap reached)".
func formatDueReport(scan dueScan, args dueArgs, shown []dueIssue, counts dueCounts, now time.Time, token string) string {
	maxShown := len(shown)
	worstHeader := dueHeaderLine(scan, args, counts, maxShown, token)
	capTail := dueCapNotice(maxShown, counts.Matched)
	otherTail := ""
	if maxShown == 0 {
		otherTail = dueEmptyLine(args)
	} else if counts.Matched > maxShown {
		otherTail = dueLimitFooter(args, maxShown, counts.Matched)
	}
	worstTailRunes, worstTailBytes := utf8.RuneCountInString(capTail), len(capTail)
	if otherTail != "" {
		worstTailRunes = max(worstTailRunes, utf8.RuneCountInString(otherTail))
		worstTailBytes = max(worstTailBytes, len(otherTail))
	}
	budgetRunes := maxDueOutputRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxDueOutputBytes - len(worstHeader) - worstTailBytes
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
		block := formatDueIssueBlock(dt, now, args.days, token)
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
	out.WriteString(dueHeaderLine(scan, args, counts, emitted, token))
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

// clipOutput bounds text to maxRunes characters and maxBytes UTF-8 bytes,
// reserving space for a trailing ellipsis when anything is cut.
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
