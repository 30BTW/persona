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
	// maxDueScanPages bounds how many 50-item pages plane_due may read.
	maxDueScanPages     = 5
	defaultDueScanPages = 2
	maxDueDays          = 30
	defaultDueDays      = 7
	maxDueLimit         = 50
	defaultDueLimit     = 20
	maxDueOutputRunes   = 90000
	maxDueOutputBytes   = 90000
)

// dueItem pairs a work item with its parsed UTC target date (YYYY-MM-DD).
// Empty or invalid target dates count as no target date.
type dueItem struct {
	item    workItem
	date    time.Time
	hasDate bool
}

func dueItemInfo(item workItem) dueItem {
	raw := strings.TrimSpace(item.TargetDate)
	if len(raw) != 10 {
		return dueItem{item: item}
	}
	parsed, err := time.Parse("2006-01-02", raw)
	if err != nil || parsed.Year() <= 1 {
		return dueItem{item: item}
	}
	return dueItem{item: item, date: parsed.UTC(), hasDate: true}
}

func dueTodayDate(now time.Time) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func dueIsOverdue(dt dueItem, now time.Time) bool {
	return !workItemClosed(dt.item) && dt.hasDate && dt.date.Before(dueTodayDate(now))
}

func dueIsToday(dt dueItem, now time.Time) bool {
	return !workItemClosed(dt.item) && dt.hasDate && dt.date.Equal(dueTodayDate(now))
}

func dueIsUpcoming(dt dueItem, now time.Time, days int) bool {
	if workItemClosed(dt.item) || !dt.hasDate || days <= 0 {
		return false
	}
	today := dueTodayDate(now)
	return !dt.date.Before(today) && !dt.date.After(today.AddDate(0, 0, days))
}

func dueBucketMatches(dt dueItem, bucket string, now time.Time, days int) bool {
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

func normalizedPriority(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "urgent", "high", "medium", "low", "none":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "none"
	}
}

func priorityRank(value string) int {
	switch normalizedPriority(value) {
	case "urgent":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func workItemClosed(item workItem) bool {
	switch strings.ToLower(strings.TrimSpace(item.State.Group)) {
	case "completed", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

// focusItemMatches applies the list page focus filter. High priority means
// urgent or high; overdue means not completed or cancelled and target_date
// before today.
func focusItemMatches(item workItem, filter string, now time.Time) bool {
	switch filter {
	case "":
		return true
	case "high":
		p := normalizedPriority(item.Priority)
		return p == "urgent" || p == "high"
	case "overdue":
		if workItemClosed(item) {
			return false
		}
		return dueIsOverdue(dueItemInfo(item), now)
	default:
		return false
	}
}

// sortDueItems orders by target date ascending with no target date last, then
// priority high to low, then ID ascending.
func sortDueItems(items []dueItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasDate != b.hasDate {
			return a.hasDate
		}
		if a.hasDate && !a.date.Equal(b.date) {
			return a.date.Before(b.date)
		}
		if ra, rb := priorityRank(a.item.Priority), priorityRank(b.item.Priority); ra != rb {
			return ra > rb
		}
		return a.item.ID < b.item.ID
	})
}

type dueScan struct {
	Items   []dueItem
	Pages   int
	HasMore bool
}

// scanDueItems reads up to pages pages of the existing cursor-paginated work
// items endpoint, deduplicating IDs across pages, stopping on empty batches,
// duplicate or invalid cursors, and recording whether more pages remain.
func scanDueItems(ctx context.Context, cl *client, workspace, projectID string, pages int) (dueScan, error) {
	var scan dueScan
	seenItems := map[string]bool{}
	seenCursors := map[string]bool{"": true}
	cursor := ""
	for page := 0; page < pages; page++ {
		batch, err := cl.workItems(ctx, workspace, projectID, cursor)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Results {
			if validID(item.ID) != nil || seenItems[item.ID] {
				continue
			}
			seenItems[item.ID] = true
			scan.Items = append(scan.Items, dueItemInfo(item))
		}
		if len(batch.Results) == 0 {
			scan.HasMore = false
			break
		}
		next := batch.NextCursor
		if !batch.NextPageResults || next == "" || seenCursors[next] || validCursor(next) != nil {
			scan.HasMore = false
			break
		}
		scan.HasMore = true
		if page+1 == pages {
			break
		}
		seenCursors[next] = true
		cursor = next
	}
	return scan, nil
}

type dueArgs struct {
	bucket        string
	priority      string
	workspaceSlug string
	projectID     string
	days          int
	pages         int
	limit         int
}

type dueCounts struct {
	Scanned  int
	Scoped   int
	Overdue  int
	Today    int
	Upcoming int
	NoDate   int
	Matched  int
	Shown    int
}

// summarizeDue applies the priority scope before computing overdue, today,
// upcoming and no-target-date counts, then filters by bucket and sorts.
func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueItem, dueCounts) {
	counts := dueCounts{Scanned: len(scan.Items)}
	scoped := make([]dueItem, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if args.priority != "all" && normalizedPriority(dt.item.Priority) != args.priority {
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
		if !dt.hasDate {
			counts.NoDate++
		}
	}
	matched := make([]dueItem, 0, len(scoped))
	for _, dt := range scoped {
		if dueBucketMatches(dt, args.bucket, now, args.days) {
			matched = append(matched, dt)
		}
	}
	sortDueItems(matched)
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

func dueTitle(item workItem, token string) string {
	title := strings.TrimSpace(redactSecrets(item.Name, token))
	if title == "" {
		if item.SequenceID > 0 {
			title = fmt.Sprintf("#%d", item.SequenceID)
		} else if id := strings.TrimSpace(redactSecrets(item.ID, token)); id != "" {
			title = id
		} else {
			title = "Work item"
		}
	}
	return clipText(title, 500)
}

func dueHeaderLine(scan dueScan, args dueArgs, counts dueCounts, projectLabel string, showing int) string {
	return fmt.Sprintf("Plane due | bucket: %s | project: %s | priority: %s | work items scanned: %d | pages scanned: %d | has more pages: %s | scoped work items: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no target date: %d | matched: %d | showing: %d\n",
		args.bucket, projectLabel, args.priority, counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDate, counts.Matched, showing)
}

func dueEmptyLine(args dueArgs) string {
	return fmt.Sprintf("No work items match bucket %q in the scanned pages.\n", args.bucket)
}

func dueLimitFooter(args dueArgs, emitted, matched int) string {
	if matched <= emitted {
		return ""
	}
	if args.limit < maxDueLimit {
		return fmt.Sprintf("Showing first %d of %d matched work items; raise limit to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched work items; narrow priority, bucket, or days to see more.\n", emitted, matched)
}

func dueCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched work items (output cap reached)\n", emitted, matched)
}

func dueItemReport(dt dueItem, now time.Time, args dueArgs, token string) string {
	item := dt.item
	var b strings.Builder
	fmt.Fprintf(&b, "- Work item #%d: %s\n", item.SequenceID, dueTitle(item, token))
	stateName := strings.TrimSpace(redactSecrets(item.State.Name, token))
	if stateName == "" {
		stateName = "none"
	}
	priority := strings.TrimSpace(redactSecrets(item.Priority, token))
	if priority == "" {
		priority = "none"
	}
	dueText := "none"
	if dt.hasDate {
		if cleaned := strings.TrimSpace(redactSecrets(item.TargetDate, token)); cleaned != "" {
			dueText = cleaned
		}
	}
	status := "later"
	switch {
	case !dt.hasDate:
		status = "no target date"
	case dueIsOverdue(dt, now):
		status = "overdue"
	case dueIsToday(dt, now):
		status = "today"
	case dueIsUpcoming(dt, now, args.days):
		status = "upcoming"
	}
	id := strings.TrimSpace(redactSecrets(item.ID, token))
	fmt.Fprintf(&b, "  ID: %s | state: %s | priority: %s | target date: %s | status: %s\n",
		clipText(id, 128), clipText(stateName, 100), clipText(priority, 32), clipText(dueText, 64), status)
	if desc := strings.TrimSpace(redactSecretsMultiline(itemDescription(item), token)); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
	}
	return b.String()
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched work items in deterministic order. Every untrusted field is
// normalized and redacted before output. Whole work items are assembled only
// while they fit the budget left after reserving the worst-case header and
// trailing notice; the header reports the real emitted count and output that
// stops early says so explicitly.
func formatDueReport(scan dueScan, args dueArgs, shown []dueItem, counts dueCounts, now time.Time, token string) string {
	projectLabel := clipText(strings.TrimSpace(redactSecrets(args.projectID, token)), 128)
	if projectLabel == "" {
		projectLabel = "unknown"
	}
	maxShown := max(counts.Shown, len(shown))
	maxMatched := max(counts.Matched, maxShown)
	worstHeader := dueHeaderLine(scan, args, counts, projectLabel, maxShown)
	tailRunes, tailBytes := 0, 0
	considerTail := func(s string) {
		if r := utf8.RuneCountInString(s); r > tailRunes {
			tailRunes = r
		}
		if n := len(s); n > tailBytes {
			tailBytes = n
		}
	}
	considerTail(dueCapNotice(maxShown, maxMatched))
	considerTail(dueLimitFooter(args, maxShown, maxMatched))
	considerTail(dueEmptyLine(args))
	bodyBudgetRunes := maxDueOutputRunes - utf8.RuneCountInString(worstHeader) - tailRunes
	bodyBudgetBytes := maxDueOutputBytes - len(worstHeader) - tailBytes
	if bodyBudgetRunes < 0 {
		bodyBudgetRunes = 0
	}
	if bodyBudgetBytes < 0 {
		bodyBudgetBytes = 0
	}
	var body strings.Builder
	bodyRunes, bodyBytes := 0, 0
	emitted := 0
	capReached := false
	if len(shown) > 0 {
		for _, dt := range shown {
			itemText := dueItemReport(dt, now, args, token)
			itemRunes := utf8.RuneCountInString(itemText)
			itemBytes := len(itemText)
			if bodyRunes+itemRunes > bodyBudgetRunes || bodyBytes+itemBytes > bodyBudgetBytes {
				capReached = true
				break
			}
			body.WriteString(itemText)
			bodyRunes += itemRunes
			bodyBytes += itemBytes
			emitted++
		}
	}
	var out strings.Builder
	out.WriteString(dueHeaderLine(scan, args, counts, projectLabel, emitted))
	if len(shown) == 0 {
		out.WriteString(dueEmptyLine(args))
		return out.String()
	}
	out.WriteString(body.String())
	if capReached {
		out.WriteString(dueCapNotice(emitted, counts.Matched))
	} else if counts.Matched > counts.Shown {
		out.WriteString(dueLimitFooter(args, counts.Shown, counts.Matched))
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

const dueTruncationNotice = "\n[output truncated]"

// clipOutput bounds text to maxRunes characters and maxBytes UTF-8 bytes,
// reserving space for the trailing truncation notice when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	noteRunes := utf8.RuneCountInString(dueTruncationNotice)
	noteBytes := len(dueTruncationNotice)
	if noteRunes >= maxRunes || noteBytes >= maxBytes {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, maxRunes-noteRunes, maxBytes-noteBytes) + dueTruncationNotice
}

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}
