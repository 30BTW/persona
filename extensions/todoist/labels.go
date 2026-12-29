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
	// maxLabelRunes bounds a label filter argument and the labels accepted in
	// page state, matching the todoist_labels input schema and Todoist labels.
	maxLabelRunes = 60
	// defaultLabelPages bounds the default scan of todoist_labels.
	defaultLabelPages        = 2
	maxLabelLimit            = 50
	defaultLabelLimit        = 20
	maxLabelOutputRunes      = 90000
	maxLabelOutputBytes      = 90000
	maxLabelDisplayRunes     = 200
	maxLabelTitleRunes       = 500
	maxLabelIDRunes          = 200
	maxLabelDescriptionRunes = 200
	maxLabelDueRunes         = 80
	maxLabelListRunes        = 1000
)

// labelStat is one label's real counts across the scanned tasks. Only counts
// the extension can observe are kept: the tasks endpoint returns active tasks
// only, so no completed or archived counts are invented.
type labelStat struct {
	Name    string
	Count   int
	Overdue int
	Today   int
	High    int // P1 and P2 on the Todoist app scale
}

// labelScan is the bounded result of reading up to pages task pages.
type labelScan struct {
	Project string
	Items   []task
	Pages   int
	HasMore bool
}

func taskAppPriority(item task) int {
	if item.Priority < 1 || item.Priority > 4 {
		return 0
	}
	return flipPriority(item.Priority)
}

func taskDueDay(item task, now time.Time) string {
	day, _ := item.Due.localDay(now.Location())
	if strings.HasPrefix(day, "0000-") {
		return ""
	}
	return day
}

func filterTasksByPriority(items []task, priority int) []task {
	if priority == 0 {
		return items
	}
	out := make([]task, 0, len(items))
	for _, item := range items {
		if taskAppPriority(item) == priority {
			out = append(out, item)
		}
	}
	return out
}

// taskHasLabelWithToken reports whether item carries label, matching
// case-insensitively and exactly after cleaning control characters, BiDi
// overrides and invisible format characters. Labels that contain secrets or
// are the redaction marker are skipped so they cannot form a matching oracle.
func taskHasLabelWithToken(item task, label, token string) bool {
	cleanWant := strings.TrimSpace(cleanInlineText(label))
	if cleanWant == "" || isRedactionMarker(cleanWant) || redactSecrets(cleanWant, token) != cleanWant {
		return false
	}
	want := foldJSONKey(cleanWant)
	for _, raw := range item.Labels {
		clean := cleanLibraryLabel(raw)
		if clean == "" || !labelHasVisibleRune(clean) || isRedactionMarker(clean) || redactSecrets(clean, token) != clean {
			continue
		}
		if foldJSONKey(clean) == want {
			return true
		}
	}
	return false
}

func limitHint(limit int) string {
	if limit < maxLabelLimit {
		return "raise limit to see more."
	}
	return "narrow project_id or filters to see more."
}

func filterTasksByLabelWithToken(items []task, label, token string) []task {
	var out []task
	for _, item := range items {
		if taskHasLabelWithToken(item, label, token) {
			out = append(out, item)
		}
	}
	return out
}

func scanTaskCounts(items []task, now time.Time) (overdue, today, high int) {
	todayDay := now.Format(time.DateOnly)
	for _, item := range items {
		day := taskDueDay(item, now)
		if day != "" && day < todayDay {
			overdue++
		}
		if day != "" && day == todayDay {
			today++
		}
		if p := taskAppPriority(item); p == 1 || p == 2 {
			high++
		}
	}
	return overdue, today, high
}

// aggregateTaskLabels counts each label once per task after cleaning and
// redacting secrets. Labels that differ only by case are grouped under the
// lexicographically smallest observed spelling. The result is sorted by task
// count descending, then lowercase label name ascending, then original name
// ascending.
func aggregateTaskLabels(items []task, token string, now time.Time) []labelStat {
	byKey := map[string]*labelStat{}
	todayDay := now.Format(time.DateOnly)
	for _, item := range items {
		seen := map[string]bool{}
		day := taskDueDay(item, now)
		overdue := day != "" && day < todayDay
		dueToday := day != "" && day == todayDay
		appPriority := taskAppPriority(item)
		high := appPriority == 1 || appPriority == 2
		for _, raw := range item.Labels {
			name := cleanDisplayLabel(raw, token)
			if name == "" || !labelHasVisibleRune(name) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &labelStat{Name: name}
				byKey[key] = st
			} else if name < st.Name {
				st.Name = name
			}
			st.Count++
			if overdue {
				st.Overdue++
			}
			if dueToday {
				st.Today++
			}
			if high {
				st.High++
			}
		}
	}
	out := make([]labelStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// popularTaskLabels counts only labels that stay unchanged after cleaning and
// redaction, so a secret-bearing label or a redaction marker can never enter
// the page's popular label controls.
func popularTaskLabels(items []task, token string) []labelStat {
	byKey := map[string]*labelStat{}
	for _, item := range items {
		seen := map[string]bool{}
		for _, raw := range item.Labels {
			name := cleanLibraryLabel(raw)
			if !labelSafeForControl(name, token) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &labelStat{Name: name}
				byKey[key] = st
			} else if name < st.Name {
				st.Name = name
			}
			st.Count++
		}
	}
	out := make([]labelStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// scanLabelTasks reads up to pages pages from the existing bounded task cursor
// API, deduplicating task IDs and skipping unusable IDs.
func scanLabelTasks(ctx context.Context, c *client, projectID string, pages int) (labelScan, error) {
	out := labelScan{Project: projectID}
	if c == nil {
		return out, errNoToken
	}
	items, more, scanned, err := c.tasksPages(ctx, projectID, pages)
	if err != nil {
		return labelScan{}, err
	}
	out.Pages = scanned
	out.HasMore = more
	seen := map[string]bool{}
	for _, item := range items {
		if validID(item.ID) != nil || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func formatLabelProject(project, token string) string {
	if project == "" {
		return "all"
	}
	return clipText(strings.TrimSpace(redactSecrets(cleanInlineText(project), token)), 128)
}

func formatLabelPriority(priority int) string {
	if priority == 0 {
		return "all"
	}
	return fmt.Sprintf("P%d", priority)
}

// formatLabelsSummary renders the deterministic label ranking for
// todoist_labels.
func formatLabelsSummary(scan labelScan, items []task, labels []labelStat, limit int, token string, priority int, now time.Time) string {
	overdue, today, high := scanTaskCounts(items, now)
	var b strings.Builder
	fmt.Fprintf(&b, "Todoist labels | project: %s | priority: %s | pages scanned: %d | tasks scanned: %d | matching tasks: %d | overdue: %d | due today: %d | high priority: %d | more tasks: %s\n",
		formatLabelProject(scan.Project, token), formatLabelPriority(priority), scan.Pages, len(scan.Items), len(items),
		overdue, today, high, yesNo(scan.HasMore))
	if len(labels) == 0 {
		b.WriteString("No labels found in the scanned tasks.\n")
		return b.String()
	}
	shown := labels
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ls := range shown {
		name := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(ls.Name), token)), maxLabelDisplayRunes)
		fmt.Fprintf(&b, "- %s: %d tasks (overdue: %d, due today: %d, P1/P2: %d)\n",
			name, ls.Count, ls.Overdue, ls.Today, ls.High)
	}
	if len(labels) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d labels; %s\n", len(shown), len(labels), limitHint(limit))
	}
	return b.String()
}

// formatLabelTasks renders the tasks that carry one label for todoist_labels.
func formatLabelTasks(scan labelScan, items []task, label string, limit int, token string, data contextData, priority int, now time.Time) string {
	matched := filterTasksByLabelWithToken(items, label, token)
	displayLabel := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(label), token)), maxLabelRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Todoist label %q | project: %s | priority: %s | pages scanned: %d | tasks scanned: %d | matching tasks: %d | matched: %d | more tasks: %s\n",
		displayLabel, formatLabelProject(scan.Project, token), formatLabelPriority(priority), scan.Pages,
		len(scan.Items), len(items), len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No tasks with label %q in the scanned tasks.\n", displayLabel)
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		id := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.ID), token)), maxLabelIDRunes)
		title := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.Content), token)), maxLabelTitleRunes)
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "- Task %s: %s\n", id, title)
		prio := "none"
		if p := taskAppPriority(item); p != 0 {
			prio = fmt.Sprintf("P%d", p)
		}
		due := "none"
		if item.Due != nil {
			if lbl := strings.TrimSpace(redactSecrets(cleanInlineText(item.Due.label(now.Location())), token)); lbl != "" {
				due = clipText(lbl, maxLabelDueRunes)
				if item.Due.IsRecurring {
					due += " (recurring)"
				}
			}
		}
		proj := "none"
		if p, ok := data.Projects[item.ProjectID]; ok {
			if name := strings.TrimSpace(redactSecrets(cleanInlineText(p.Name), token)); name != "" {
				proj = clipText(name, maxLabelDisplayRunes)
			}
		}
		sec := "none"
		if s, ok := data.Sections[item.SectionID]; ok {
			if name := strings.TrimSpace(redactSecrets(cleanInlineText(s.Name), token)); name != "" {
				sec = clipText(name, maxLabelDisplayRunes)
			}
		}
		var labels []string
		for _, raw := range item.Labels {
			if name := clipText(cleanDisplayLabel(raw, token), maxLabelDisplayRunes); name != "" {
				labels = append(labels, name)
			}
		}
		labelList := "none"
		if len(labels) > 0 {
			labelList = clipText(strings.Join(labels, ", "), maxLabelListRunes)
		}
		desc := strings.TrimSpace(redactSecrets(cleanInlineText(item.Description), token))
		if desc == "" {
			desc = "none"
		} else {
			desc = clipText(desc, maxLabelDescriptionRunes)
		}
		fmt.Fprintf(&b, "  priority: %s | due: %s | project: %s | section: %s | labels: %s\n", prio, due, proj, sec, labelList)
		fmt.Fprintf(&b, "  description: %s\n", desc)
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched tasks; %s\n", len(shown), len(matched), limitHint(limit))
	}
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

// clipOutput bounds text to both maxRunes characters and maxBytes UTF-8 bytes,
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
