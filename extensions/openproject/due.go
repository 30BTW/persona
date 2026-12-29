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
	// maxDueScanPages bounds how many 50-item pages openproject_due may read.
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

// dueWorkPackage pairs a work package with its parsed UTC midnight due date.
// DueDate may be YYYY-MM-DD or RFC3339; classification compares time.Time
// values so year boundaries and five-digit years never depend on string
// ordering or the process local time zone.
type dueWorkPackage struct {
	item   workPackage
	date   time.Time
	hasDue bool
}

func dueMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func parseDueDateOnlyValue(raw string) (time.Time, bool) {
	// Accept extended-year date-only values (for example 10000-01-01) while
	// rejecting normalized invalid dates such as 2026-02-30.
	parts := strings.Split(raw, "-")
	if len(parts) != 3 || len(parts[0]) < 4 || len(parts[0]) > 6 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return time.Time{}, false
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return time.Time{}, false
			}
		}
	}
	year, err1 := strconv.Atoi(parts[0])
	month, err2 := strconv.Atoi(parts[1])
	day, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || year <= 1 || month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return time.Time{}, false
	}
	return t, true
}

func parseDueDateValue(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil && t.Year() > 1 {
		return dueMidnight(t), true
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil && t.Year() > 1 {
		return dueMidnight(t), true
	}
	if t, ok := parseDueDateOnlyValue(raw); ok {
		return t, true
	}
	// Accept extended-year RFC3339 timestamps (for example 10000-01-01T00:00:00Z).
	if i := strings.IndexAny(raw, "Tt"); i > 0 && i+1 < len(raw) {
		datePart := raw[:i]
		d, ok := parseDueDateOnlyValue(datePart)
		if !ok {
			return time.Time{}, false
		}
		rest := raw[i+1:]
		if strings.HasSuffix(rest, "z") {
			rest = rest[:len(rest)-1] + "Z"
		}
		parsed, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", "2000-01-02T"+rest)
		if err != nil {
			return time.Time{}, false
		}
		_, offset := parsed.Zone()
		combined := time.Date(d.Year(), d.Month(), d.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), time.FixedZone("", offset))
		return dueMidnight(combined.UTC()), true
	}
	return time.Time{}, false
}

func dueWorkPackageInfo(item workPackage) dueWorkPackage {
	raw := strings.TrimSpace(item.DueDate)
	if raw == "" {
		return dueWorkPackage{item: item}
	}
	if parsed, ok := parseDueDateValue(raw); ok {
		return dueWorkPackage{item: item, date: parsed, hasDue: true}
	}
	return dueWorkPackage{item: item}
}

// workPackageClosed reports whether OpenProject marks the work package's
// status as closed, done, completed, rejected or cancelled. Closed work
// packages never count as overdue, today or upcoming.
func workPackageClosed(item workPackage) bool {
	switch strings.ToLower(strings.TrimSpace(item.Links.Status.Title)) {
	case "closed", "done", "completed", "rejected", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func dueTodayDate(now time.Time) time.Time {
	return dueMidnight(now.UTC())
}

func dueIsOverdue(dt dueWorkPackage, now time.Time) bool {
	return !workPackageClosed(dt.item) && dt.hasDue && dt.date.Before(dueTodayDate(now))
}

func dueIsToday(dt dueWorkPackage, now time.Time) bool {
	return !workPackageClosed(dt.item) && dt.hasDue && dt.date.Equal(dueTodayDate(now))
}

// dueIsUpcoming reports whether the work package is due from today through
// days days ahead (UTC calendar days), including work packages due today.
func dueIsUpcoming(dt dueWorkPackage, now time.Time, days int) bool {
	if workPackageClosed(dt.item) || !dt.hasDue || days <= 0 {
		return false
	}
	today := dueTodayDate(now)
	end := today.AddDate(0, 0, days)
	return !dt.date.Before(today) && !dt.date.After(end)
}

func dueBucketMatches(dt dueWorkPackage, bucket string, now time.Time, days int) bool {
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

// dueWorkPackageMatchesFilter applies the list page quick filter. The page
// filter has no today option and its upcoming window is fixed at 7 days.
func dueWorkPackageMatchesFilter(dt dueWorkPackage, filter string, now time.Time) bool {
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

func hrefNumericID(href, prefix string) string {
	if !strings.HasPrefix(href, prefix) {
		return ""
	}
	id := strings.TrimPrefix(href, prefix)
	if id == "" || strings.ContainsAny(id, "/?#") {
		return ""
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return ""
		}
	}
	return id
}

func projectIDFromHref(href string) string {
	return hrefNumericID(href, "/api/v3/projects/")
}

// workPackageInProject matches an exact project HAL href, a numeric project
// ID carried in the HAL href, or a case-insensitive exact project title.
func workPackageInProject(item workPackage, project string) bool {
	if project == "" {
		return true
	}
	href := strings.TrimSpace(item.Links.Project.Href)
	title := strings.TrimSpace(item.Links.Project.Title)
	if href == project {
		return true
	}
	if id := projectIDFromHref(href); id != "" && id == project {
		return true
	}
	return title != "" && strings.EqualFold(title, project)
}

// sortDueWorkPackages orders by due date ascending with undated work packages
// last, then by numeric work package ID ascending.
func sortDueWorkPackages(items []dueWorkPackage) {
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
	Items   []dueWorkPackage
	Pages   int
	HasMore bool
}

// scanDueWorkPackages reads pages 1 through pages of the existing assigned
// work packages endpoint, deduplicating work package IDs. It stops early on an
// empty page, a page with fewer than workPackagePageSize elements or a page
// without NextByOffset, and reports whether more pages remain accurately.
func scanDueWorkPackages(ctx context.Context, cl *client, userID int64, pages int) (dueScan, error) {
	var scan dueScan
	seenID := map[int64]bool{}
	for page := 1; page <= pages; page++ {
		batch, err := cl.workPackages(ctx, userID, page)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		elements := batch.Embedded.Elements
		for _, item := range elements {
			if item.ID <= 0 || seenID[item.ID] {
				continue
			}
			seenID[item.ID] = true
			scan.Items = append(scan.Items, dueWorkPackageInfo(item))
		}
		hasNext := batch.Links.NextByOffset.Href != ""
		if len(elements) == 0 || !hasNext || len(elements) < workPackagePageSize {
			scan.HasMore = false
			return scan, nil
		}
		scan.HasMore = true
		if page == pages {
			return scan, nil
		}
	}
	return scan, nil
}

type dueArgs struct {
	project string
	bucket  string
	days    int
	pages   int
	limit   int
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

// summarizeDue applies the optional project scope before computing every
// count, then filters by bucket, sorts and applies the limit.
func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueWorkPackage, dueCounts) {
	counts := dueCounts{Scanned: len(scan.Items)}
	scoped := make([]dueWorkPackage, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if !workPackageInProject(dt.item, args.project) {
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
	candidates := make([]dueWorkPackage, 0, len(scoped))
	for _, dt := range scoped {
		if dueBucketMatches(dt, args.bucket, now, args.days) {
			candidates = append(candidates, dt)
		}
	}
	sortDueWorkPackages(candidates)
	counts.Matched = len(candidates)
	matched := candidates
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

func dueWorkPackageLabel(dt dueWorkPackage, now time.Time, days int) string {
	switch {
	case workPackageClosed(dt.item):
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

func dueHeaderLine(scan dueScan, args dueArgs, counts dueCounts, projectLabel string, showing int) string {
	return fmt.Sprintf("OpenProject due | bucket: %s | project: %s | work packages scanned: %d | pages scanned: %d | has more pages: %s | scoped work packages: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
		args.bucket, projectLabel, counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, showing)
}

func dueEmptyLine(args dueArgs) string {
	return fmt.Sprintf("No work packages match bucket %q in the scanned pages.\n", args.bucket)
}

func dueLimitFooter(args dueArgs, emitted, matched int) string {
	if matched <= emitted {
		return ""
	}
	if args.limit < maxDueLimit {
		return fmt.Sprintf("Showing first %d of %d matched work packages; raise limit to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched work packages; narrow project, bucket, or days to see more.\n", emitted, matched)
}

func dueCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched work packages; (output cap reached).\n", emitted, matched)
}

// formatDueWorkPackageBlock renders one complete work package entry. Every
// dynamic field is normalized and redacted exactly once from its own source.
func formatDueWorkPackageBlock(dt dueWorkPackage, now time.Time, args dueArgs, token string) string {
	item := dt.item
	idText := redactedInline(strconv.FormatInt(item.ID, 10), token)
	if idText == "" {
		idText = "[redacted]"
	}
	subject := redactedInline(item.Subject, token)
	if subject == "" {
		subject = "#" + idText
	}
	project := redactedInline(item.Links.Project.Title, token)
	if project == "" {
		project = "none"
	}
	typeName := redactedInline(item.Links.Type.Title, token)
	if typeName == "" {
		typeName = "none"
	}
	statusName := redactedInline(item.Links.Status.Title, token)
	if statusName == "" {
		statusName = "none"
	}
	start := redactedInline(item.StartDate, token)
	if start == "" {
		start = "none"
	}
	due := "none"
	if dt.hasDue {
		due = dt.date.Format(time.DateOnly)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Work package #%s: %s\n", idText, clipText(subject, 500))
	fmt.Fprintf(&b, "  Project: %s | type: %s | status: %s | start: %s | due: %s | bucket: %s\n",
		clipText(project, 200), clipText(typeName, 100), clipText(statusName, 100),
		clipText(start, 64), clipText(due, 64), dueWorkPackageLabel(dt, now, args.days))
	if desc := redactedMultiline(item.Description.Raw, token); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
	}
	return b.String()
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched work packages in deterministic order. Every dynamic field is
// normalized and redacted once on its own, never as a second pass over the
// assembled report. Complete blocks are added one by one within a budget that
// reserves the worst-case header and tail notice in both characters and bytes;
// the header reports the actual emitted count and hitting the output cap is
// disclosed with "(output cap reached)".
func formatDueReport(scan dueScan, args dueArgs, shown []dueWorkPackage, counts dueCounts, now time.Time, token string) string {
	projectLabel := "all"
	if args.project != "" {
		projectLabel = clipText(redactedInline(args.project, token), 200)
		if projectLabel == "" {
			projectLabel = "unknown"
		}
	}
	maxShown := max(counts.Shown, len(shown))
	worstHeader := dueHeaderLine(scan, args, counts, projectLabel, maxShown)
	capTail := dueCapNotice(maxShown, counts.Matched)
	otherTail := ""
	if counts.Matched > args.limit {
		otherTail = dueLimitFooter(args, maxShown, counts.Matched)
	}
	worstTailRunes := max(utf8.RuneCountInString(capTail), utf8.RuneCountInString(otherTail))
	worstTailBytes := max(len(capTail), len(otherTail))
	budgetRunes := maxDueOutputRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxDueOutputBytes - len(worstHeader) - worstTailBytes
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
		block := formatDueWorkPackageBlock(dt, now, args, token)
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
	out.WriteString(dueHeaderLine(scan, args, counts, projectLabel, emitted))
	if len(shown) == 0 {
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
