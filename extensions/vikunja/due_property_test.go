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

const duePropertySeeds = 24

func propParseDue(item task) (time.Time, bool) {
	raw := strings.TrimSpace(item.DueDate)
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil || parsed.Year() <= 1 {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func propDueIsToday(due time.Time, now time.Time) bool {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	return !due.Before(start) && due.Before(end)
}

type propDueResult struct {
	scanned, open, overdue, today, upcoming, noDue, matched, shown int
	shownIDs                                                       []int64
	pagesScanned                                                   int
	hasMore                                                        bool
}

func propSummarize(pages map[int][]task, pageCount int, args dueArgs, now time.Time) propDueResult {
	scanned := min(args.pages, pageCount)
	if scanned < 1 {
		scanned = 1
	}
	seen := map[int64]bool{}
	type propDueTask struct {
		item   task
		due    time.Time
		hasDue bool
	}
	var considered []propDueTask
	for page := 1; page <= scanned; page++ {
		for _, item := range pages[page] {
			if item.ID <= 0 || item.Done || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			due, ok := propParseDue(item)
			considered = append(considered, propDueTask{item: item, due: due, hasDue: ok})
		}
	}
	res := propDueResult{scanned: len(considered), pagesScanned: scanned, hasMore: scanned < pageCount}
	var matched []propDueTask
	for _, c := range considered {
		if args.projectID > 0 && c.item.ProjectID != args.projectID {
			continue
		}
		res.open++
		overdue := c.hasDue && c.due.Before(now)
		today := c.hasDue && propDueIsToday(c.due, now)
		upcoming := c.hasDue && !c.due.Before(now) && !c.due.After(now.Add(time.Duration(args.days)*24*time.Hour))
		if overdue {
			res.overdue++
		}
		if today {
			res.today++
		}
		if upcoming {
			res.upcoming++
		}
		if !c.hasDue {
			res.noDue++
		}
		match := false
		switch args.bucket {
		case "all":
			match = true
		case "overdue":
			match = overdue
		case "today":
			match = today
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
		return a.item.ID < b.item.ID
	})
	res.matched = len(matched)
	if len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, c := range matched {
		res.shownIDs = append(res.shownIDs, c.item.ID)
	}
	return res
}

func TestDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	outputIDs := regexp.MustCompile(`(?m)^- Task #(\d+)`)
	for seed := range duePropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		now := time.Date(2026, 12, 29, 8+seed%12, 15, 0, 0, time.UTC)
		total := 8 + rng.Intn(40)
		switch {
		case seed%5 == 0:
			total = 0
		case seed%8 == 0:
			total = 230
		case seed%7 == 0:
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
		hasInvalidID, hasDone, hasZeroDate := false, false, false
		for i := range total {
			id := int64(i + 1)
			if i > 0 && i%31 == 0 {
				id = int64(i)
			}
			if i%29 == 0 {
				id = 0
				hasInvalidID = true
			}
			item := task{
				ID:        id,
				Title:     fmt.Sprintf("Task %d 任务", i),
				ProjectID: int64(1 + i%3),
			}
			if i%23 == 0 {
				item.Done = true
				hasDone = true
			}
			switch i % 7 {
			case 0:
				item.DueDate = now.Add(-time.Duration(1+i%3) * 24 * time.Hour).Format(time.RFC3339)
			case 1:
				item.DueDate = dayStart.Add(time.Duration((i*3)%24) * time.Hour).Format(time.RFC3339)
			case 2:
				item.DueDate = now.Add(time.Duration(1+i%6) * time.Hour).Format(time.RFC3339)
			case 3:
				item.DueDate = now.Add(time.Duration(40+i) * 24 * time.Hour).Format(time.RFC3339)
			case 4:
				item.DueDate = "0001-01-01T00:00:00Z"
				hasZeroDate = true
			case 5:
				item.DueDate = ""
			case 6:
				item.DueDate = "not-a-date"
			}
			if i%5 == 0 {
				item.Title = "Split " + testToken[:4] + "\u200b" + testToken[4:] + " 任务"
			}
			if i%7 == 0 {
				item.Description = "Line one https://user:pass@vikunja.example/x\nLine two " + testToken[:5] + "\u202e" + testToken[5:]
			}
			all = append(all, item)
		}
		pages := map[int][]task{}
		for start := 0; start < len(all); start += 50 {
			end := min(start+50, len(all))
			pages[start/50+1] = all[start:end]
		}
		pageCount := max(1, len(pages))
		f := newDueServer(t, pages, pageCount)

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
		}
		limit := 1 + rng.Intn(maxDueLimit)
		if seed%9 == 0 {
			limit = 1
		}
		var projectID int64
		if seed%3 == 0 {
			if seed%6 == 0 {
				projectID = 4
			} else {
				projectID = int64(1 + seed%3)
			}
		}
		args := dueArgs{bucket: bucket, projectID: projectID, days: days, pages: pagesReq, limit: limit}
		argMap := map[string]any{"bucket": bucket, "days": days, "pages": pagesReq, "limit": limit}
		if projectID > 0 {
			argMap["project_id"] = projectID
		}
		raw, _ := json.Marshal(argMap)

		expected := propSummarize(pages, pageCount, args, now)
		zone := []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)}[seed%3]
		a := f.app(now.In(zone))
		out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		expectedHeader := fmt.Sprintf("Vikunja due | bucket: %s | project: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | open tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
			bucket, map[bool]string{true: fmt.Sprint(projectID), false: "all"}[projectID > 0], expected.scanned, expected.pagesScanned, yesNo(expected.hasMore), expected.open, expected.overdue, expected.today, days, expected.upcoming, expected.noDue, expected.matched, expected.shown)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		var gotIDs []int64
		for _, match := range outputIDs.FindAllStringSubmatch(out, -1) {
			id, _ := strconvParseInt(match[1])
			gotIDs = append(gotIDs, id)
		}
		if len(gotIDs) != len(expected.shownIDs) {
			t.Fatalf("seed %d shown IDs = %v, want %v", seed, gotIDs, expected.shownIDs)
		}
		for i := range gotIDs {
			if gotIDs[i] != expected.shownIDs[i] {
				t.Fatalf("seed %d shown ID %d = %d, want %d", seed, i, gotIDs[i], expected.shownIDs[i])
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
		if projectID > 0 {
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
		rawOpen := 0
		for page := 1; page <= expected.pagesScanned; page++ {
			for _, item := range pages[page] {
				if item.ID > 0 && !item.Done && (projectID == 0 || item.ProjectID == projectID) {
					rawOpen++
				}
			}
		}
		if rawOpen > expected.open {
			note("duplicate_id")
		}
		if hasInvalidID {
			note("invalid_id")
		}
		if hasDone {
			note("done_skipped")
		}
		if hasZeroDate {
			note("zero_date")
		}

		// The same instant in UTC must produce byte-identical output.
		utcOut, err := f.app(now).callTool(t.Context(), "vikunja_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d UTC: %v", seed, err)
		}
		if utcOut != out {
			t.Fatalf("seed %d output depends on local zone:\n%s\n---\n%s", seed, out, utcOut)
		}
	}
	for _, key := range []string{
		"empty_scan", "non_empty", "overdue_positive", "today_positive", "upcoming_positive", "nodue_positive",
		"matched_zero", "matched_positive", "shown_less_than_matched", "has_more_true", "has_more_false",
		"project_filter", "bucket_all", "bucket_overdue", "bucket_today", "bucket_upcoming",
		"days_1", "days_30", "pages_1", "pages_5", "limit_1", "duplicate_id", "invalid_id", "done_skipped",
		"zero_date", "split_secret_redacted", "cjk_output",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage missed %q: %v", key, coverage)
		}
	}
}

func strconvParseInt(raw string) (int64, error) {
	var n int64
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not an integer")
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}
