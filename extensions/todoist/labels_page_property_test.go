package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	labelsPropertySeeds = 20
	pagePropertySeeds   = 20
)

// Independent oracle helpers. They intentionally avoid the production
// normalization, folding, redaction, filtering and sorting helpers so a bug
// shared by the implementation and the oracle cannot hide.

func propStripText(s string, multiline bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\r':
			if multiline {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		case r == '\n':
			if multiline {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		case r == '\t':
			b.WriteByte(' ')
		case r == 0x2028 || r == 0x2029:
			if multiline {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x180E:
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func propCleanLabel(raw, token string) string {
	name := strings.TrimSpace(propStripText(raw, false))
	if token != "" {
		name = strings.ReplaceAll(name, token, "[REDACTED]")
	}
	return strings.TrimSpace(name)
}

func propSafeLabel(label, token string) bool {
	if label == "" || len([]rune(label)) > maxLabelRunes {
		return false
	}
	if strings.EqualFold(label, "[REDACTED]") || strings.EqualFold(label, "[redacted]") {
		return false
	}
	return propCleanLabel(label, token) == label
}

func propTaskAppPriority(api int) int {
	switch api {
	case 1:
		return 4
	case 2:
		return 3
	case 3:
		return 2
	case 4:
		return 1
	}
	return 0
}

func propDueDay(item task) string {
	if item.Due == nil {
		return ""
	}
	d := item.Due.Date
	if strings.HasPrefix(d, "0000-") {
		return ""
	}
	if len(d) >= 10 && d[4] == '-' && d[7] == '-' {
		return d[:10]
	}
	return ""
}

func propDueLabel(item task) string {
	if item.Due == nil {
		return ""
	}
	d := item.Due.Date
	if strings.HasPrefix(d, "0000-") {
		return d
	}
	if i := strings.IndexByte(d, 'T'); i == 10 {
		return d[:10] + " 10:00"
	}
	return d
}

type propLabelStat struct {
	name    string
	count   int
	overdue int
	today   int
	high    int
}

func propSortLabelStats(out []propLabelStat) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		li, lj := strings.ToLower(out[i].name), strings.ToLower(out[j].name)
		if li != lj {
			return li < lj
		}
		return out[i].name < out[j].name
	})
}

func propAggregateTaskLabels(items []task, token, today string) []propLabelStat {
	byKey := map[string]*propLabelStat{}
	for _, item := range items {
		seen := map[string]bool{}
		day := propDueDay(item)
		overdue := day != "" && day < today
		dueToday := day != "" && day == today
		prio := propTaskAppPriority(item.Priority)
		high := prio == 1 || prio == 2
		for _, raw := range item.Labels {
			name := propCleanLabel(raw, token)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &propLabelStat{name: name}
				byKey[key] = st
			} else if name < st.name {
				st.name = name
			}
			st.count++
			if overdue {
				st.overdue++
			}
			if dueToday {
				st.today++
			}
			if high {
				st.high++
			}
		}
	}
	out := make([]propLabelStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	propSortLabelStats(out)
	return out
}

func propTaskHasLabel(item task, label, token string) bool {
	cleanWant := strings.TrimSpace(propStripText(label, false))
	if cleanWant == "" || strings.EqualFold(cleanWant, "[REDACTED]") || strings.EqualFold(cleanWant, "[redacted]") || propCleanLabel(cleanWant, token) != cleanWant {
		return false
	}
	want := strings.ToLower(cleanWant)
	for _, raw := range item.Labels {
		name := strings.TrimSpace(propStripText(raw, false))
		if name == "" || strings.EqualFold(name, "[REDACTED]") || strings.EqualFold(name, "[redacted]") || propCleanLabel(name, token) != name {
			continue
		}
		if strings.ToLower(name) == want {
			return true
		}
	}
	return false
}

func propPopularLabels(items []task, token string) []propLabelStat {
	byKey := map[string]*propLabelStat{}
	for _, item := range items {
		seen := map[string]bool{}
		for _, raw := range item.Labels {
			name := strings.TrimSpace(propStripText(raw, false))
			if !propSafeLabel(name, token) {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &propLabelStat{name: name}
				byKey[key] = st
			} else if name < st.name {
				st.name = name
			}
			st.count++
		}
	}
	out := make([]propLabelStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	propSortLabelStats(out)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

func propFilterByView(items []task, view, today string) []task {
	var out []task
	for _, item := range items {
		day := propDueDay(item)
		switch view {
		case "today":
			if day != today {
				continue
			}
		case "overdue":
			if day == "" || day >= today {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func propDedupTasks(items []task) []task {
	out := make([]task, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	return out
}

func propActiveLabel(active, token string) string {
	if active == "" {
		return ""
	}
	if strings.TrimSpace(propStripText(active, false)) != active {
		return ""
	}
	if !propSafeLabel(active, token) {
		return ""
	}
	return active
}

func viewSignature(v *wire.View) string {
	if v == nil {
		return ""
	}
	c := *v
	c.Sections = make([]wire.Section, len(v.Sections))
	for si := range v.Sections {
		c.Sections[si] = v.Sections[si]
		c.Sections[si].Items = make([]wire.Component, len(v.Sections[si].Items))
		for ii := range v.Sections[si].Items {
			item := v.Sections[si].Items[ii]
			if item.Action != nil && item.Action.Push != nil {
				action := *item.Action
				push := *item.Action.Push
				push.State = ""
				action.Push = &push
				item.Action = &action
			}
			c.Sections[si].Items[ii] = item
		}
	}
	raw, _ := json.Marshal(c)
	return string(raw)
}

func TestLabelsToolPropertyBoundedAndDeterministic(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	labelPool := []string{
		"Reading", "reading", "later", "news", "work", "科技", "読書",
		"string", "Kelvin", "[REDACTED]",
		"\u202eLater\x00", "read\u200bing", "lbl-" + testToken[:4] + "\u200b" + testToken[4:],
		"join-" + testToken[:4] + "\u200d" + testToken[4:],
	}
	today, yesterday, _ := labelDates()
	for seed := range labelsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		nTasks := rng.Intn(8)
		switch {
		case seed == 19:
			nTasks = 0
		case seed%2 == 0:
			nTasks = 20 + rng.Intn(40)
		case seed%6 == 3:
			nTasks = min(nTasks, 4)
		case seed%6 == 5:
			nTasks = max(nTasks, 3)
		}
		lib := make([]task, nTasks)
		for i := range lib {
			item := task{
				ID:          fmt.Sprintf("s%02d-t%03d", seed, i),
				Content:     fmt.Sprintf("Task %d", i),
				Description: fmt.Sprintf("Desc %d", i),
				Priority:    1 + rng.Intn(4),
			}
			switch i {
			case 0:
				item.Labels = []string{"reading", "later"}
				item.Priority = 4
				item.Due = &dueDate{Date: today}
			case 1:
				item.Labels = []string{"reading", "news"}
				item.Priority = 3
				item.Due = &dueDate{Date: yesterday}
			default:
				k := rng.Intn(4)
				for range k {
					item.Labels = append(item.Labels, labelPool[rng.Intn(len(labelPool))])
				}
				switch rng.Intn(5) {
				case 0:
					item.Due = &dueDate{Date: today}
				case 1:
					item.Due = &dueDate{Date: yesterday}
				case 2:
					item.Due = &dueDate{Date: today + "T10:00:00"}
				case 3:
					item.Due = &dueDate{Date: "0000-01-01"}
				}
			}
			if i%7 == 0 {
				item.ProjectID = "proj-1"
				item.SectionID = "sec-1"
			}
			lib[i] = item
		}
		if seed%4 == 0 && len(lib) > 1 {
			lib[1] = lib[0]
		}
		pageSize := 1 + rng.Intn(5)
		if seed%6 == 0 {
			pageSize = 50
		}
		pages := map[string][]task{}
		next := map[string]string{}
		if len(lib) == 0 {
			pages[""] = []task{}
		} else {
			cursor := ""
			for pos := 0; pos < len(lib); pos += pageSize {
				end := min(pos+pageSize, len(lib))
				pages[cursor] = lib[pos:end]
				if end < len(lib) {
					nc := fmt.Sprintf("p-%d", end)
					next[cursor] = nc
					cursor = nc
				} else {
					next[cursor] = ""
				}
			}
		}
		projectID := ""
		if seed%5 == 0 {
			projectID = "proj-1"
			note("project_filter")
		}
		priority := 0
		if seed%4 == 0 {
			priority = 1
			note("priority_filter")
		}
		pagesReq := 1 + rng.Intn(maxTaskPages)
		switch seed % 6 {
		case 0, 2:
			pagesReq = 1
		case 3:
			pagesReq = maxTaskPages
		case 4:
			pagesReq = 2
		}
		limit := 1 + rng.Intn(maxLabelLimit)
		if seed == 0 {
			limit = 1
		}
		if seed%6 == 5 {
			limit = 1
		}
		labelArg := ""
		if seed%3 != 0 {
			note("label_mode")
			switch seed % 6 {
			case 1:
				labelArg = "no-such-label"
			case 2:
				labelArg = "READING"
			case 5:
				labelArg = " \u202ereading\u200b\u0000 "
				note("sanitized_label")
			default:
				candidate := labelPool[rng.Intn(len(labelPool))]
				cleaned := strings.TrimSpace(propStripText(candidate, false))
				if !propSafeLabel(cleaned, testToken) {
					candidate = "reading"
				}
				labelArg = strings.ToUpper(candidate)
			}
		} else {
			note("summary")
		}
		args := map[string]any{"pages": pagesReq, "limit": limit}
		if projectID != "" {
			args["project_id"] = projectID
		}
		if priority != 0 {
			args["priority"] = priority
		}
		if labelArg != "" {
			args["label"] = labelArg
		}
		raw, _ := json.Marshal(args)

		f := newScriptedTodoist(t, pages, next)
		f.projectFilter = projectID
		f.setContext([]project{{ID: "proj-1", Name: "Work"}}, []section{{ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}}, nil)
		a := f.app()
		out1, err := callLabels(t, a, string(raw))
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, raw)
		}
		out2, err := callLabels(t, a, string(raw))
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxLabelOutputBytes || utf8.RuneCountInString(out1) > maxLabelOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes", seed, len(out1))
		}

		// Independent bounded scan oracle.
		seenIDs := map[string]bool{}
		var scanned []task
		pagesScanned := 0
		more := false
		rawItems := 0
		cursor := ""
		for page := 0; page < pagesReq; page++ {
			batch, ok := pages[cursor]
			if !ok {
				t.Fatalf("seed %d: missing oracle page %q", seed, cursor)
			}
			pagesScanned++
			for _, item := range batch {
				rawItems++
				if seenIDs[item.ID] {
					continue
				}
				seenIDs[item.ID] = true
				scanned = append(scanned, item)
			}
			nc := next[cursor]
			if nc == "" {
				more = false
				break
			}
			cursor = nc
			more = true
		}
		if rawItems > len(scanned) {
			note("dedup")
		}
		if pagesScanned > 1 {
			note("multi_page")
		} else {
			note("single_page")
		}
		if more {
			note("has_more")
		} else {
			note("no_more")
		}
		if len(scanned) == 0 {
			note("empty_scan")
		}
		var matched []task
		for _, item := range scanned {
			if priority != 0 && propTaskAppPriority(item.Priority) != priority {
				continue
			}
			matched = append(matched, item)
		}
		overdue, todayCount, high := 0, 0, 0
		for _, item := range matched {
			day := propDueDay(item)
			if day != "" && day < today {
				overdue++
			}
			if day != "" && day == today {
				todayCount++
			}
			if p := propTaskAppPriority(item.Priority); p == 1 || p == 2 {
				high++
			}
		}
		if overdue > 0 {
			note("overdue_seen")
		}
		if todayCount > 0 {
			note("today_seen")
		}
		if high > 0 {
			note("high_seen")
		}
		projectText := projectID
		if projectText == "" {
			projectText = "all"
		}
		priorityText := "all"
		if priority != 0 {
			priorityText = fmt.Sprintf("P%d", priority)
		}
		header := fmt.Sprintf("Todoist labels | project: %s | priority: %s | pages scanned: %d | tasks scanned: %d | matching tasks: %d | overdue: %d | due today: %d | high priority: %d | more tasks: %s",
			projectText, priorityText, pagesScanned, len(scanned), len(matched), overdue, todayCount, high, yesNo(more))
		if labelArg != "" {
			cleaned := strings.TrimSpace(propStripText(labelArg, false))
			displayLabel := strings.TrimSpace(strings.ReplaceAll(cleaned, testToken, "[REDACTED]"))
			var labelMatched []task
			for _, item := range matched {
				if propTaskHasLabel(item, cleaned, testToken) {
					labelMatched = append(labelMatched, item)
				}
			}
			wantHeader := fmt.Sprintf("Todoist label %q | project: %s | priority: %s | pages scanned: %d | tasks scanned: %d | matching tasks: %d | matched: %d | more tasks: %s",
				displayLabel, projectText, priorityText, pagesScanned, len(scanned), len(matched), len(labelMatched), yesNo(more))
			if !strings.Contains(out1, wantHeader) {
				t.Fatalf("seed %d: label header missing %q:\n%s", seed, wantHeader, out1)
			}
			if len(labelMatched) == 0 {
				note("no_match")
				if !strings.Contains(out1, fmt.Sprintf("No tasks with label %q in the scanned tasks.", displayLabel)) {
					t.Fatalf("seed %d: no-match line missing:\n%s", seed, out1)
				}
			} else {
				note("matched")
			}
			shown := min(limit, len(labelMatched))
			var taskLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- Task ") {
					taskLines = append(taskLines, line)
				}
			}
			if len(taskLines) != shown {
				t.Fatalf("seed %d: %d task lines want %d:\n%s", seed, len(taskLines), shown, out1)
			}
			for i, item := range labelMatched[:shown] {
				title := item.Content
				want := "- Task " + item.ID + ": " + title
				if taskLines[i] != want {
					t.Fatalf("seed %d: task line %d = %q want %q", seed, i, taskLines[i], want)
				}
				prio := "none"
				if p := propTaskAppPriority(item.Priority); p != 0 {
					prio = fmt.Sprintf("P%d", p)
				}
				due := propDueLabel(item)
				if due == "" {
					due = "none"
				}
				proj := "none"
				if item.ProjectID == "proj-1" {
					proj = "Work"
				}
				sec := "none"
				if item.SectionID == "sec-1" {
					sec = "Planning"
				}
				var labels []string
				for _, rawLabel := range item.Labels {
					if name := propCleanLabel(rawLabel, testToken); name != "" {
						labels = append(labels, name)
					}
				}
				labelList := "none"
				if len(labels) > 0 {
					labelList = strings.Join(labels, ", ")
				}
				desc := strings.TrimSpace(propStripText(item.Description, false))
				if desc == "" {
					desc = "none"
				} else {
					desc = strings.TrimSpace(strings.ReplaceAll(desc, testToken, "[REDACTED]"))
				}
				wantDetails := fmt.Sprintf("  priority: %s | due: %s | project: %s | section: %s | labels: %s", prio, due, proj, sec, labelList)
				if !strings.Contains(out1, wantDetails) || !strings.Contains(out1, "  description: "+desc+"\n") {
					t.Fatalf("seed %d: task %s details missing %q / %q:\n%s", seed, item.ID, wantDetails, desc, out1)
				}
			}
			if len(labelMatched) > shown {
				note("limit_trim")
				hint := "raise limit to see more."
				if limit >= maxLabelLimit {
					hint = "narrow project_id or filters to see more."
				}
				if !strings.Contains(out1, fmt.Sprintf("Showing first %d of %d matched tasks; %s", shown, len(labelMatched), hint)) {
					t.Fatalf("seed %d: label limit disclosure missing:\n%s", seed, out1)
				}
			}
			expectedReqs := 2*pagesScanned + 3
			if reqs := f.recorded(); len(reqs) != expectedReqs {
				t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), expectedReqs, reqs)
			}
		} else {
			if !strings.Contains(out1, header) {
				t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
			}
			labels := propAggregateTaskLabels(matched, testToken, today)
			if len(labels) == 0 {
				if !strings.Contains(out1, "No labels found in the scanned tasks.") {
					t.Fatalf("seed %d: empty labels line missing:\n%s", seed, out1)
				}
			}
			shown := min(limit, len(labels))
			var labelLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- ") {
					labelLines = append(labelLines, line)
				}
			}
			if len(labelLines) != shown {
				t.Fatalf("seed %d: %d label lines want %d:\n%s", seed, len(labelLines), shown, out1)
			}
			for i, ls := range labels[:shown] {
				want := fmt.Sprintf("- %s: %d tasks (overdue: %d, due today: %d, P1/P2: %d)", ls.name, ls.count, ls.overdue, ls.today, ls.high)
				if labelLines[i] != want {
					t.Fatalf("seed %d: label line %d = %q want %q:\n%s", seed, i, labelLines[i], want, out1)
				}
			}
			if len(labels) > shown {
				note("limit_trim")
				hint := "raise limit to see more."
				if limit >= maxLabelLimit {
					hint = "narrow project_id or filters to see more."
				}
				if !strings.Contains(out1, fmt.Sprintf("Showing top %d of %d labels; %s", shown, len(labels), hint)) {
					t.Fatalf("seed %d: summary limit disclosure missing:\n%s", seed, out1)
				}
			}
			expectedReqs := 2 * pagesScanned
			if reqs := f.recorded(); len(reqs) != expectedReqs {
				t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), expectedReqs, reqs)
			}
		}
	}
	for _, key := range []string{
		"summary", "label_mode", "matched", "no_match", "multi_page", "single_page", "has_more", "no_more",
		"limit_trim", "dedup", "priority_filter", "sanitized_label", "project_filter", "empty_scan",
		"overdue_seen", "today_seen", "high_seen",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

func TestPageLabelFilterAndMarkdownExportPropertyBounded(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	safePool := []string{"Reading", "reading", "later", "news", "work", "科技", "読書"}
	longPool := []string{"documentation-architecture", "documentation-operations"}
	secretLabel := "secret-" + testToken
	markerLabel := "[REDACTED]"
	today, yesterday, _ := labelDates()
	for seed := range pagePropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 23)))
		nTasks := 1 + rng.Intn(5)
		switch {
		case seed == 19:
			nTasks = 0
		case seed%2 == 0 && seed%4 != 0:
			nTasks = 3
		case seed%2 == 0:
			nTasks = 60
		case seed%4 == 3:
			nTasks = max(nTasks, 3)
		}
		view := []string{"all", "today", "overdue"}[seed%3]
		switch view {
		case "all":
			note("view_all")
		case "today":
			note("view_today")
		case "overdue":
			note("view_overdue")
		}
		var tasks []task
		for i := range nTasks {
			title := fmt.Sprintf("Task %02d", i)
			if nTasks == 60 {
				title = fmt.Sprintf("T%02d %s", i, strings.Repeat("x", 80))
			}
			item := task{
				ID:          fmt.Sprintf("p%02d-t%02d", seed, i),
				Content:     title,
				Priority:    1 + rng.Intn(4),
				ProjectID:   "proj-1",
				SectionID:   "sec-1",
				Description: "Desc",
			}
			switch {
			case i == 0:
				item.Labels = []string{"reading", "later"}
				item.Priority = 4
				item.Due = &dueDate{Date: today}
			case i == 1:
				item.Labels = []string{"reading", "news"}
				item.Priority = 3
				item.Due = &dueDate{Date: yesterday}
			default:
				if seed%4 == 3 {
					item.Labels = []string{longPool[i%2]}
				} else {
					k := rng.Intn(3)
					for range k {
						item.Labels = append(item.Labels, safePool[rng.Intn(len(safePool))])
					}
				}
				if nTasks == 60 {
					if view == "today" {
						item.Due = &dueDate{Date: today}
					} else if view == "overdue" {
						item.Due = &dueDate{Date: yesterday}
					}
				} else if i%5 == 0 {
					item.Due = &dueDate{Date: yesterday}
				} else if i%3 == 0 {
					item.Due = &dueDate{Date: today}
				}
			}
			if seed%4 == 3 {
				item.Labels = []string{longPool[i%2]}
			}
			if i == 2 && seed%4 != 3 {
				item.Labels = append(item.Labels, secretLabel, markerLabel)
			}
			tasks = append(tasks, item)
		}
		if seed%5 == 0 && len(tasks) > 1 {
			tasks[1] = tasks[0]
		}
		pages := map[string][]task{}
		next := map[string]string{}
		if len(tasks) == 0 {
			pages[""] = []task{}
		} else {
			cursor := ""
			for pos := 0; pos < len(tasks); pos += apiPageSize {
				end := min(pos+apiPageSize, len(tasks))
				pages[cursor] = tasks[pos:end]
				if end < len(tasks) {
					nc := fmt.Sprintf("p-%d", end)
					next[cursor] = nc
					cursor = nc
				} else {
					next[cursor] = ""
				}
			}
		}
		active := ""
		switch seed % 4 {
		case 0:
			active = secretLabel
		case 1:
			active = "reading"
		case 2:
			active = "later"
		case 3:
			active = "missing"
		}
		st := pageState{View: view, Label: active, ShowMarkdown: seed%2 == 0 || seed == 19}
		version := 1 + seed%6
		f := newScriptedTodoist(t, pages, next)
		f.setContext([]project{{ID: "proj-1", Name: "Work"}}, []section{{ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}}, nil)
		a := f.app()
		r := pageUIRequest("en", version)
		r.State = ext.EncodeState(st)
		v, err := a.render(t.Context(), r)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("seed %d: CheckView: %v", seed, err)
		}
		if n := viewComponentCount(v); n > 300 {
			t.Fatalf("seed %d: %d components", seed, n)
		}
		r2 := pageUIRequest("en", version)
		r2.State = ext.EncodeState(st)
		v2, err := a.render(t.Context(), r2)
		if err != nil {
			t.Fatalf("seed %d second render: %v", seed, err)
		}
		if viewSignature(v) != viewSignature(v2) {
			t.Fatalf("seed %d: view not deterministic", seed)
		}

		// Independent list oracle: load up to 1 page for all or 6 pages for a
		// filtered view, filter by view, dedupe, then take the current 50 window.
		loadPages := maxTaskPages
		if view == "all" {
			loadPages = 1
		}
		var loadedItems []task
		cursor := ""
		incomplete := false
		for page := 0; page < loadPages; page++ {
			batch, ok := pages[cursor]
			if !ok {
				t.Fatalf("seed %d: missing oracle page %q", seed, cursor)
			}
			loadedItems = append(loadedItems, batch...)
			nc := next[cursor]
			if nc == "" {
				incomplete = false
				break
			}
			cursor = nc
			incomplete = page == loadPages-1
		}
		filtered := propFilterByView(loadedItems, view, today)
		dedup := propDedupTasks(filtered)
		loadedValid := len(dedup)
		remaining := max(0, loadedValid-50)
		pageTasks := dedup[:min(len(dedup), 50)]
		showMore := len(dedup) > 50
		if view == "all" {
			showMore = (len(dedup) > 50 || incomplete) && 0 < 5
		}
		activeSafe := propActiveLabel(active, testToken)
		if active != "" && activeSafe == "" {
			note("cleared_secret")
		}
		var visible []task
		if activeSafe != "" {
			for _, item := range pageTasks {
				if propTaskHasLabel(item, activeSafe, testToken) {
					visible = append(visible, item)
				}
			}
			if len(visible) > 0 {
				note("filtered_active")
			}
		} else {
			visible = pageTasks
		}
		if len(visible) == 0 {
			note("empty_visible")
		}
		var gotRows []string
		for _, item := range visible {
			gotRows = append(gotRows, "task-"+item.ID)
		}
		if keys := strings.Join(rowKeys(v.Sections[0]), ","); keys != strings.Join(gotRows, ",") {
			t.Fatalf("seed %d: rows = %s want %s", seed, keys, strings.Join(gotRows, ","))
		}
		decoded := decodePageState(t, v)
		if decoded.Label != activeSafe {
			t.Fatalf("seed %d: state label = %q want %q", seed, decoded.Label, activeSafe)
		}
		wantShowMarkdown := st.ShowMarkdown && len(visible) > 0
		if decoded.ShowMarkdown != wantShowMarkdown {
			t.Fatalf("seed %d: state ShowMarkdown = %v want %v", seed, decoded.ShowMarkdown, wantShowMarkdown)
		}
		rawView := viewJSON(t, v)
		if strings.Contains(rawView, testToken) {
			t.Fatalf("seed %d: view leaked token", seed)
		}

		popular := propPopularLabels(pageTasks, testToken)
		hasLong := false
		for _, ls := range popular {
			if len([]rune(ls.name)) > 12 {
				hasLong = true
			}
		}
		if len(popular) > 0 {
			note("popular_present")
		}
		labelSec := (*wire.Section)(nil)
		for si := range v.Sections {
			if v.Sections[si].Title == "Filter by label" {
				labelSec = &v.Sections[si]
			}
		}
		if len(popular) == 0 && activeSafe == "" {
			if labelSec != nil {
				t.Fatalf("seed %d: label section without labels or active filter", seed)
			}
		} else {
			if labelSec == nil {
				t.Fatalf("seed %d: label section missing", seed)
			}
			for _, item := range labelSec.Items {
				for _, ch := range item.Choices {
					if strings.EqualFold(ch.Value, "[REDACTED]") || strings.EqualFold(ch.Title, "[REDACTED]") ||
						strings.Contains(ch.Value, testToken) || strings.Contains(ch.Title, testToken) {
						t.Fatalf("seed %d: bad segmented choice %+v", seed, ch)
					}
				}
				if item.Action != nil {
					if strings.EqualFold(item.Action.ID, "[REDACTED]") || strings.Contains(item.Action.ID, testToken) {
						t.Fatalf("seed %d: bad action %+v", seed, item.Action)
					}
					for _, val := range item.Action.Values {
						if strings.EqualFold(val, "[REDACTED]") || strings.Contains(val, testToken) {
							t.Fatalf("seed %d: bad action value %+v", seed, item.Action)
						}
					}
				}
			}
			if activeSafe != "" {
				activeText := findComponent(&wire.View{Sections: []wire.Section{*labelSec}}, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, activeSafe) &&
						strings.Contains(c.Text, fmt.Sprintf("%d", len(visible)))
				})
				if activeText == nil {
					t.Fatalf("seed %d: active label status missing: %+v", seed, labelSec.Items)
				}
			}
			clear := findComponent(&wire.View{Sections: []wire.Section{*labelSec}}, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-label"
			})
			if (clear != nil) != (activeSafe != "") {
				t.Fatalf("seed %d: clear button present=%v active=%q", seed, clear != nil, activeSafe)
			}
			seg := findComponent(&wire.View{Sections: []wire.Section{*labelSec}}, func(c wire.Component) bool {
				return c.Type == wire.ComponentSegmented
			})
			wantSegmented := version >= 2 && !hasLong && len(popular) > 0 && len([]rune(activeSafe)) <= 12
			if wantSegmented {
				if seg == nil || seg.Name != "label" {
					t.Fatalf("seed %d v%d: segmented missing (popular=%+v active=%q)", seed, version, popular, activeSafe)
				}
				note("segmented")
			} else if seg != nil {
				t.Fatalf("seed %d v%d: unexpected segmented (popular=%+v active=%q)", seed, version, popular, activeSafe)
			}
			if len(popular) > 0 && seg == nil {
				if version < 2 {
					note("buttons")
				} else if hasLong {
					note("long_label_buttons")
				}
				btn := findComponent(&wire.View{Sections: []wire.Section{*labelSec}}, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && (c.Action.ID == "label" || strings.HasPrefix(c.Action.ID, "label:"))
				})
				if btn == nil {
					t.Fatalf("seed %d v%d: label buttons missing", seed, version)
				}
			}
		}

		// Truncation footer and More depend on loaded tasks, not label matches.
		more := v.Sections[0].More
		if more != nil {
			note("more_mounted")
		} else {
			note("no_more")
		}
		if (more != nil) != showMore {
			t.Fatalf("seed %d: More present=%v showMore=%v (incomplete=%v dedup=%d)", seed, more != nil, showMore, incomplete, len(dedup))
		}
		wantFooter := ""
		if remaining > 0 && more == nil {
			wantFooter = fmt.Sprintf("Only the first %d loaded tasks are shown; narrow the view to see the rest.", len(pageTasks))
		}
		if v.Sections[0].Footer != wantFooter {
			t.Fatalf("seed %d: footer = %q want %q (loaded=%d remaining=%d visible=%d)", seed, v.Sections[0].Footer, wantFooter, loadedValid, remaining, len(visible))
		}

		// Markdown export.
		mdSec := markdownSection(v)
		toggle := findComponent(v, func(c wire.Component) bool {
			return c.Action != nil && c.Action.ID == "markdown"
		})
		if (toggle != nil) != (len(visible) > 0) {
			t.Fatalf("seed %d: markdown toggle present=%v visible=%d", seed, toggle != nil, len(visible))
		}
		if len(visible) == 0 {
			note("markdown_hidden_empty")
			if mdSec != nil {
				t.Fatalf("seed %d: markdown section rendered without visible tasks", seed)
			}
		} else if !st.ShowMarkdown {
			if mdSec == nil {
				t.Fatalf("seed %d: markdown toggle section missing", seed)
			}
			if text, _ := markdownExportText(v); text != "" {
				t.Fatalf("seed %d: markdown export rendered while collapsed", seed)
			}
		} else {
			note("markdown_open")
			text, comp := markdownExportText(v)
			if comp == nil || text == "" {
				t.Fatalf("seed %d: markdown export missing", seed)
			}
			if len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
				t.Fatalf("seed %d: markdown export is %d bytes, %d runes", seed, len(text), utf8.RuneCountInString(text))
			}
			if strings.Contains(text, testToken) {
				t.Fatalf("seed %d: markdown export leaked token", seed)
			}
			if version >= minCodeUIVersion {
				if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
					t.Fatalf("seed %d: markdown component = %+v", seed, comp)
				}
			} else if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("seed %d: markdown fallback = %+v", seed, comp)
			}
			lines := 0
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "- [ ] ") {
					lines++
				}
			}
			notice := findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "Exported ")
			})
			if lines < len(visible) {
				note("markdown_truncated")
				if notice == nil {
					t.Fatalf("seed %d: truncation notice missing (%d of %d lines)", seed, lines, len(visible))
				}
				want := fmt.Sprintf("Exported %d of %d tasks; the Markdown export stops at the 2000-character and 2000-byte limit.", lines, len(visible))
				if notice.Text != want {
					t.Fatalf("seed %d: notice = %q want %q", seed, notice.Text, want)
				}
			} else {
				note("markdown_all_fit")
				if lines != len(visible) || notice != nil {
					t.Fatalf("seed %d: unexpected truncation (%d lines, %d visible, notice=%+v)", seed, lines, len(visible), notice)
				}
			}
			for i, item := range visible {
				marker := item.Content
				if nTasks == 60 && len(marker) >= 4 {
					marker = marker[:4]
				}
				if i < lines {
					if !strings.Contains(text, marker) {
						t.Fatalf("seed %d: exported task %d missing %q:\n%s", seed, i, marker, text)
					}
				} else if strings.Contains(text, marker) {
					t.Fatalf("seed %d: excluded task %d leaked %q:\n%s", seed, i, marker, text)
				}
			}
		}
	}

	// Direct defensive check: when More cannot mount, the footer uses the loaded
	// valid total even while a label filter matches only one task.
	lo, hi := 0, wire.StateMost
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(ext.EncodeState(pageState{View: "today", Label: "reading", Query: strings.Repeat("q", mid)})) <= wire.StateMost {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	boundary := strings.Repeat("q", lo)
	var todayTasks []task
	for i := range 60 {
		labels := []string{"other"}
		if i == 0 {
			labels = []string{"reading"}
		}
		todayTasks = append(todayTasks, task{ID: fmt.Sprintf("f%02d", i), Content: "Task", Labels: labels, Due: &dueDate{Date: today}})
	}
	ff := newScriptedTodoist(t, map[string][]task{"": todayTasks[:50], "p2": todayTasks[50:]}, map[string]string{"": "p2"})
	fv, err := ff.app().page(t.Context(), pageUIRequest("en", 6), pageState{View: "today", Label: "reading", Query: boundary})
	if err != nil {
		t.Fatal(err)
	}
	if fv.Sections[0].More != nil {
		t.Fatal("More mounted although the next state exceeds StateMost")
	}
	wantFooter := "Only the first 50 loaded tasks are shown; narrow the view to see the rest."
	if fv.Sections[0].Footer != wantFooter || len(rowKeys(fv.Sections[0])) != 1 {
		t.Fatalf("defensive footer = %q rows=%d, want %q and 1 row", fv.Sections[0].Footer, len(rowKeys(fv.Sections[0])), wantFooter)
	}
	note("footer_truncated")

	for _, key := range []string{
		"view_all", "view_today", "view_overdue", "cleared_secret", "filtered_active", "empty_visible",
		"popular_present", "segmented", "buttons", "long_label_buttons", "more_mounted", "no_more",
		"footer_truncated", "markdown_open", "markdown_truncated", "markdown_all_fit", "markdown_hidden_empty",
	} {
		if seen[key] == 0 {
			t.Fatalf("page property coverage missing %q: %v", key, seen)
		}
	}
}
