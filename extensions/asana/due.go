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
	// maxDueScanPages bounds how many task pages asana_due may read.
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

// dueTask pairs a task with its UTC due day and sortable due time. DueAt is
// parsed as RFC3339 and DueOn as YYYY-MM-DD; both are classified by their UTC
// calendar day so results do not depend on the process local time zone.
type dueTask struct {
	item   task
	due    time.Time
	day    string
	source string
	hasDue bool
}

func dueTaskInfo(item task) dueTask {
	if raw := strings.TrimSpace(item.DueAt); raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return dueTask{item: item, due: u, day: u.Format("2006-01-02"), source: raw, hasDue: true}
		}
	}
	if raw := strings.TrimSpace(item.DueOn); raw != "" {
		if parsed, err := time.Parse("2006-01-02", raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return dueTask{item: item, due: u, day: u.Format("2006-01-02"), source: raw, hasDue: true}
		}
	}
	return dueTask{item: item}
}

func dueToday(now time.Time) string {
	return now.UTC().Format("2006-01-02")
}

func dueIsOverdue(dt dueTask, now time.Time) bool {
	return dt.hasDue && dt.day < dueToday(now)
}

func dueIsToday(dt dueTask, now time.Time) bool {
	return dt.hasDue && dt.day == dueToday(now)
}

// dueIsUpcoming reports whether the task is due from today through days days
// ahead (UTC calendar days), including tasks due today.
func dueIsUpcoming(dt dueTask, now time.Time, days int) bool {
	if !dt.hasDue || days <= 0 {
		return false
	}
	start := now.UTC()
	today := start.Format("2006-01-02")
	end := start.AddDate(0, 0, days).Format("2006-01-02")
	return dt.day >= today && dt.day <= end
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

func taskInProject(item task, projectGID string) bool {
	if projectGID == "" {
		return true
	}
	for _, proj := range item.Projects {
		if proj.GID == projectGID {
			return true
		}
	}
	return false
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
		return a.item.GID < b.item.GID
	})
}

type dueScan struct {
	Items   []dueTask
	Pages   int
	HasMore bool
}

// scanDueTasks reads up to pages pages of the existing assigned incomplete
// tasks endpoint using the opaque offset cursor, deduplicating task GIDs and
// refusing empty, repeated or cyclic offsets so pagination always terminates.
func scanDueTasks(ctx context.Context, cl *client, workspaceGID string, pages int) (dueScan, error) {
	var scan dueScan
	seenGID := map[string]bool{}
	seenOffsets := map[string]bool{}
	offset := ""
	for page := 1; page <= pages; page++ {
		batch, err := cl.tasks(ctx, workspaceGID, offset)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Data {
			if item.Completed || validGID(item.GID) != nil || seenGID[item.GID] {
				continue
			}
			seenGID[item.GID] = true
			scan.Items = append(scan.Items, dueTaskInfo(item))
		}
		next := ""
		if batch.NextPage != nil {
			cand := batch.NextPage.Offset
			if strings.TrimSpace(cand) != "" && validOffset(cand) == nil && cand != offset && !seenOffsets[cand] {
				next = cand
			}
		}
		if next == "" {
			scan.HasMore = false
			return scan, nil
		}
		seenOffsets[offset] = true
		offset = next
		if page == pages {
			scan.HasMore = true
			return scan, nil
		}
	}
	return scan, nil
}

type dueArgs struct {
	workspaceGID string
	projectGID   string
	bucket       string
	days         int
	pages        int
	limit        int
}

type dueCounts struct {
	Scoped   int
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
		if !taskInProject(dt.item, args.projectGID) {
			continue
		}
		scoped = append(scoped, dt)
	}
	counts := dueCounts{Scoped: len(scoped)}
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

func dueStateLabel(dt dueTask, now time.Time, days int) string {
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

func formatDueProjects(item task, token string) string {
	var parts []string
	seen := map[string]bool{}
	for _, proj := range item.Projects {
		if validGID(proj.GID) != nil || seen[proj.GID] {
			continue
		}
		seen[proj.GID] = true
		gid := redactedInline(proj.GID, token)
		if gid == "" {
			gid = "[REDACTED]"
		}
		name := clipText(redactedInline(proj.Name, token), 200)
		if name == "" {
			name = gid
		} else {
			name = name + " (" + gid + ")"
		}
		parts = append(parts, name)
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// formatDueTaskBlock renders one complete task entry. Every dynamic field is
// normalized and redacted exactly once from its own source text.
func formatDueTaskBlock(dt dueTask, now time.Time, days int, token string) string {
	var b strings.Builder
	gid := redactedInline(dt.item.GID, token)
	if gid == "" {
		gid = "[REDACTED]"
	}
	title := redactedInline(dt.item.Name, token)
	if title == "" {
		title = gid
	}
	fmt.Fprintf(&b, "- Task %s: %s\n", gid, clipText(title, 500))
	dueText := "none"
	if dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			dueText = cleaned
		}
	}
	fmt.Fprintf(&b, "  Due: %s | state: %s | projects: %s\n",
		clipText(dueText, 64), dueStateLabel(dt, now, days), formatDueProjects(dt.item, token))
	if notes := redactedMultiline(dt.item.Notes, token); notes != "" {
		flat := strings.Join(strings.Fields(notes), " ")
		fmt.Fprintf(&b, "  Notes: %s\n", clipText(flat, 500))
	}
	return b.String()
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched tasks sorted by due time then GID. Every dynamic field is
// normalized and redacted once on its own, never as a second pass over the
// assembled report. Complete task blocks are emitted one by one within a
// budget that reserves the header and worst-case tail notice, the header
// reports the actual emitted count, and hitting the output cap is disclosed
// with "(output cap reached)".
func formatDueReport(scan dueScan, args dueArgs, shown []dueTask, counts dueCounts, now time.Time, token string) string {
	workspace := redactedInline(args.workspaceGID, token)
	project := "all"
	if args.projectGID != "" {
		project = redactedInline(args.projectGID, token)
	}
	headerFor := func(emitted int) string {
		return fmt.Sprintf("Asana due | bucket: %s | workspace: %s | project: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | scoped tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
			args.bucket, workspace, project, len(scan.Items), scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, emitted)
	}
	if len(shown) == 0 {
		var b strings.Builder
		b.WriteString(headerFor(0))
		fmt.Fprintf(&b, "No tasks match bucket %q in the scanned pages.\n", args.bucket)
		return b.String()
	}
	tailFor := func(emitted int, capReached bool) string {
		if capReached {
			return fmt.Sprintf("Showing first %d of %d matched tasks; (output cap reached).\n", emitted, counts.Matched)
		}
		if counts.Matched > emitted {
			if args.limit < maxDueLimit {
				return fmt.Sprintf("Showing first %d of %d matched tasks; raise limit to see more.\n", emitted, counts.Matched)
			}
			return fmt.Sprintf("Showing first %d of %d matched tasks; narrow project_gid or bucket to see more.\n", emitted, counts.Matched)
		}
		return ""
	}
	maxHeader := headerFor(len(shown))
	maxTail := tailFor(len(shown), true)
	if other := tailFor(len(shown), false); utf8.RuneCountInString(other) > utf8.RuneCountInString(maxTail) || len(other) > len(maxTail) {
		maxTail = other
	}
	budgetRunes := maxDueOutputRunes - utf8.RuneCountInString(maxHeader) - utf8.RuneCountInString(maxTail)
	budgetBytes := maxDueOutputBytes - len(maxHeader) - len(maxTail)
	if budgetRunes < 0 {
		budgetRunes = 0
	}
	if budgetBytes < 0 {
		budgetBytes = 0
	}
	blocks := make([]string, 0, len(shown))
	usedRunes, usedBytes := 0, 0
	capReached := false
	for _, dt := range shown {
		block := formatDueTaskBlock(dt, now, args.days, token)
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
	var b strings.Builder
	b.WriteString(headerFor(emitted))
	for _, block := range blocks {
		b.WriteString(block)
	}
	b.WriteString(tailFor(emitted, capReached))
	return b.String()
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
