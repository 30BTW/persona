package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const duePropertySeeds = 20

type propDueTask struct {
	item   task
	due    time.Time
	day    string
	hasDue bool
}

func propParseDue(item task) propDueTask {
	if raw := strings.TrimSpace(item.DueAt); raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return propDueTask{item: item, due: u, day: u.Format("2006-01-02"), hasDue: true}
		}
	}
	if raw := strings.TrimSpace(item.DueOn); raw != "" {
		if parsed, err := time.Parse("2006-01-02", raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return propDueTask{item: item, due: u, day: u.Format("2006-01-02"), hasDue: true}
		}
	}
	return propDueTask{item: item}
}

func propTaskInProject(item task, projectGID string) bool {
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

type propDueResult struct {
	scanned, scoped, overdue, today, upcoming, noDue, matched, shown int
	shownGIDs                                                        []string
	pagesScanned                                                     int
	hasMore                                                          bool
	sawDuplicate, sawInvalidID, sawCompleted, sawNoDue               bool
}

func propSummarize(chunks [][]task, args dueArgs, now time.Time) propDueResult {
	pageCount := len(chunks)
	if pageCount == 0 {
		pageCount = 1
	}
	scannedPages := min(args.pages, pageCount)
	seen := map[string]bool{}
	var considered []propDueTask
	for page := 0; page < scannedPages; page++ {
		var items []task
		if page < len(chunks) {
			items = chunks[page]
		}
		for _, item := range items {
			if validGID(item.GID) != nil {
				continue
			}
			if item.Completed {
				// a completed item with a valid GID is skipped by the tool
				continue
			}
			if seen[item.GID] {
				continue
			}
			seen[item.GID] = true
			considered = append(considered, propParseDue(item))
		}
	}
	res := propDueResult{scanned: len(considered), pagesScanned: scannedPages, hasMore: args.pages < pageCount}
	// Observe duplicate, invalid and completed flags over the scanned pages.
	seenObserved := map[string]bool{}
	for page := 0; page < scannedPages; page++ {
		var items []task
		if page < len(chunks) {
			items = chunks[page]
		}
		for _, item := range items {
			if validGID(item.GID) != nil {
				res.sawInvalidID = true
				continue
			}
			if item.Completed {
				res.sawCompleted = true
				continue
			}
			if seenObserved[item.GID] {
				res.sawDuplicate = true
			}
			seenObserved[item.GID] = true
		}
	}
	today := now.UTC().Format("2006-01-02")
	end := now.UTC().AddDate(0, 0, args.days).Format("2006-01-02")
	var matched []propDueTask
	for _, c := range considered {
		if !propTaskInProject(c.item, args.projectGID) {
			continue
		}
		res.scoped++
		overdue := c.hasDue && c.day < today
		todayFlag := c.hasDue && c.day == today
		upcoming := c.hasDue && c.day >= today && c.day <= end
		if overdue {
			res.overdue++
		}
		if todayFlag {
			res.today++
		}
		if upcoming {
			res.upcoming++
		}
		if !c.hasDue {
			res.noDue++
			res.sawNoDue = true
		}
		match := false
		switch args.bucket {
		case "all":
			match = true
		case "overdue":
			match = overdue
		case "today":
			match = todayFlag
		case "upcoming":
			match = upcoming
		}
		if match {
			matched = append(matched, c)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && !a.due.Equal(b.due) {
			return a.due.Before(b.due)
		}
		return a.item.GID < b.item.GID
	})
	res.matched = len(matched)
	if len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, c := range matched {
		res.shownGIDs = append(res.shownGIDs, c.item.GID)
	}
	return res
}

func buildDuePages(all []task) (map[string][]task, map[string]string, [][]task) {
	var chunks [][]task
	for start := 0; start < len(all); start += 100 {
		end := min(start+100, len(all))
		chunks = append(chunks, all[start:end])
	}
	pages := map[string][]task{}
	next := map[string]string{}
	for i, chunk := range chunks {
		key := ""
		if i > 0 {
			key = fmt.Sprintf("off-%d", i+1)
		}
		pages[key] = chunk
		if i+1 < len(chunks) {
			next[key] = fmt.Sprintf("off-%d", i+2)
		}
	}
	return pages, next, chunks
}

func TestDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	outputGIDs := regexp.MustCompile(`(?m)^- Task (\S+):`)
	for seed := range duePropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		now := time.Date(2026, 12, 29, 8+seed%12, 15, 0, 0, time.UTC)
		total := 8 + rng.Intn(40)
		switch {
		case seed%5 == 0:
			total = 0
		case seed%16 == 0:
			total = 530
		case seed%8 == 0:
			total = 230
		case seed%7 == 0:
			total = 130
		case seed%16 == 3:
			total = 130
		case seed%4 == 1:
			total = 60
		}
		if total == 0 {
			note("empty_scan")
		} else {
			note("non_empty")
		}
		dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		all := make([]task, 0, total)
		for i := range total {
			gid := fmt.Sprintf("task-%d", i+1)
			if i > 0 && i%31 == 0 {
				gid = fmt.Sprintf("task-%d", i)
			}
			if i%29 == 0 {
				gid = "../bad"
			}
			project := fmt.Sprintf("project-%d", 1+i%3)
			item := task{
				GID:      gid,
				Name:     fmt.Sprintf("Task %d 任务", i),
				Projects: []resource{{GID: project, Name: "Project " + project}},
			}
			if i%23 == 0 {
				item.Completed = true
			}
			switch i % 7 {
			case 0:
				item.DueOn = now.AddDate(0, 0, -(1 + i%3)).Format("2006-01-02")
			case 1:
				item.DueOn = dayStart.Format("2006-01-02")
			case 2:
				item.DueAt = now.Add(time.Duration(1+i%6) * time.Hour).Format(time.RFC3339)
			case 3:
				item.DueOn = now.AddDate(0, 0, 40+i).Format("2006-01-02")
			case 4:
				item.DueAt = "not-a-date"
			case 5:
				// no due date
			case 6:
				item.DueOn = now.AddDate(0, 0, 1+i%5).Format("2006-01-02")
			}
			if i%5 == 0 {
				item.Name = "Split " + testToken[:4] + "\u200b" + testToken[4:] + " 任务"
			}
			if i%7 == 0 {
				item.Notes = "Line one https://user:pass@asana.example/x\nLine two " + testToken[:5] + "\u202e" + testToken[5:]
			}
			all = append(all, item)
		}
		pages, next, chunks := buildDuePages(all)
		f := newDueServer(t, pages, next)

		bucket := []string{"all", "overdue", "today", "upcoming"}[seed%4]
		days := 1 + rng.Intn(maxDueDays)
		switch {
		case seed%11 == 0:
			days = 1
		case seed%13 == 0:
			days = maxDueDays
		}
		pagesReq := 1 + rng.Intn(maxDueScanPages)
		switch {
		case seed%6 == 0:
			pagesReq = 1
		case seed%8 == 0:
			pagesReq = maxDueScanPages
		case seed%4 == 1:
			pagesReq = 1
		case seed%16 == 3:
			pagesReq = 1
		case seed%16 == 0 && seed > 0:
			pagesReq = maxDueScanPages
		}
		limit := 1 + rng.Intn(maxDueLimit)
		if seed%9 == 0 {
			limit = 1
		}
		projectGID := ""
		if seed%3 == 0 {
			if seed%6 == 0 {
				projectGID = "project-4"
			} else {
				projectGID = fmt.Sprintf("project-%d", 1+seed%3)
			}
		}
		args := dueArgs{workspaceGID: "workspace-1", projectGID: projectGID, bucket: bucket, days: days, pages: pagesReq, limit: limit}
		argMap := map[string]any{"workspace_gid": "workspace-1", "bucket": bucket, "days": days, "pages": pagesReq, "limit": limit}
		if projectGID != "" {
			argMap["project_gid"] = projectGID
		}
		raw, _ := json.Marshal(argMap)

		expected := propSummarize(chunks, args, now)
		zone := []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)}[seed%3]
		a := f.app(now.In(zone))
		out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		projectLabel := projectGID
		if projectLabel == "" {
			projectLabel = "all"
		}
		expectedHeader := fmt.Sprintf("Asana due | bucket: %s | workspace: workspace-1 | project: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | scoped tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
			bucket, projectLabel, expected.scanned, expected.pagesScanned, yesNo(expected.hasMore), expected.scoped, expected.overdue, expected.today, days, expected.upcoming, expected.noDue, expected.matched, expected.shown)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		var gotGIDs []string
		for _, match := range outputGIDs.FindAllStringSubmatch(out, -1) {
			gotGIDs = append(gotGIDs, match[1])
		}
		if len(gotGIDs) != len(expected.shownGIDs) {
			t.Fatalf("seed %d shown GIDs = %v, want %v", seed, gotGIDs, expected.shownGIDs)
		}
		for i := range gotGIDs {
			if gotGIDs[i] != expected.shownGIDs[i] {
				t.Fatalf("seed %d shown GID %d = %s, want %s", seed, i, gotGIDs[i], expected.shownGIDs[i])
			}
		}
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("seed %d output bounds exceeded", seed)
		}
		if strings.Contains(out, testToken) || strings.Contains(out, "\u200b") || strings.Contains(out, "\u202e") || strings.Contains(out, "user:pass") {
			t.Fatalf("seed %d output leaked secret or invisible character:\n%s", seed, out)
		}
		if strings.Contains(out, "Split [REDACTED]") || strings.Contains(out, "Line two [REDACTED]") {
			note("split_secret_redacted")
		}
		if strings.Contains(out, "任务") {
			note("cjk_output")
		}
		if expected.overdue > 0 {
			note("overdue_positive")
		}
		if expected.today > 0 {
			note("today_positive")
		}
		if expected.upcoming > 0 {
			note("upcoming_positive")
		}
		if expected.noDue > 0 {
			note("nodue_positive")
		}
		if expected.matched == 0 {
			note("matched_zero")
		}
		if expected.matched > 0 {
			note("matched_positive")
		}
		if expected.shown < expected.matched {
			note("shown_less_than_matched")
		}
		if expected.hasMore {
			note("has_more_true")
		} else {
			note("has_more_false")
		}
		if projectGID != "" {
			note("project_filter")
		}
		note("bucket_" + bucket)
		if days == 1 {
			note("days_1")
		}
		if days == maxDueDays {
			note("days_30")
		}
		if expected.pagesScanned == 1 {
			note("pages_1")
		}
		if expected.pagesScanned == maxDueScanPages {
			note("pages_5")
		}
		if limit == 1 {
			note("limit_1")
		}
		if expected.sawDuplicate {
			note("duplicate_id")
		}
		if expected.sawInvalidID {
			note("invalid_id")
		}
		if expected.sawCompleted {
			note("completed_skipped")
		}
		if expected.sawNoDue {
			note("zero_date")
		}

		// The same instant in UTC must produce byte-identical output.
		utcOut, err := f.app(now).callTool(t.Context(), "asana_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d UTC: %v", seed, err)
		}
		if utcOut != out {
			t.Fatalf("seed %d output depends on local zone:\n%s\n---\n%s", seed, out, utcOut)
		}
		if v := f.takeViolations(); len(v) > 0 {
			t.Fatalf("seed %d query violations: %v", seed, v)
		}
	}
	for _, key := range []string{
		"empty_scan", "non_empty", "overdue_positive", "today_positive", "upcoming_positive", "nodue_positive",
		"matched_zero", "matched_positive", "shown_less_than_matched", "has_more_true", "has_more_false",
		"project_filter", "bucket_all", "bucket_overdue", "bucket_today", "bucket_upcoming",
		"days_1", "days_30", "pages_1", "pages_5", "limit_1", "duplicate_id", "invalid_id", "completed_skipped",
		"zero_date", "split_secret_redacted", "cjk_output",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage missed %q: %v", key, coverage)
		}
	}
}
