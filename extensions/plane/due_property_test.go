package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const planeDuePropertySeeds = 24

func planePropDueParseDate(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) != 10 {
		return time.Time{}, false
	}
	parsed, err := time.Parse("2006-01-02", raw)
	if err != nil || parsed.Year() <= 1 {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func planePropPriorityNorm(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "urgent", "high", "medium", "low", "none":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "none"
	}
}

func planePropPriorityRank(value string) int {
	switch planePropPriorityNorm(value) {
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

type planePropDueResult struct {
	scanned, scoped, overdue, today, upcoming, noDate, matched, shown int
	shownSeqs                                                         []int64
	pagesScanned                                                      int
	hasMore                                                           bool
}

func planePropSummarizeDue(pages map[int][]workItem, pageCount int, args dueArgs, now time.Time) planePropDueResult {
	scannedPages := min(args.pages, pageCount)
	if scannedPages < 1 {
		scannedPages = 1
	}
	seen := map[string]bool{}
	type propDueItem struct {
		item    workItem
		date    time.Time
		hasDate bool
	}
	var scanned []propDueItem
	for page := 1; page <= scannedPages; page++ {
		for _, item := range pages[page] {
			if validID(item.ID) != nil || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			date, ok := planePropDueParseDate(item.TargetDate)
			scanned = append(scanned, propDueItem{item: item, date: date, hasDate: ok})
		}
	}
	res := planePropDueResult{scanned: len(scanned), pagesScanned: scannedPages, hasMore: scannedPages < pageCount}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	windowEnd := today.AddDate(0, 0, args.days)
	closedState := func(item workItem) bool {
		switch strings.ToLower(strings.TrimSpace(item.State.Group)) {
		case "completed", "cancelled", "canceled":
			return true
		default:
			return false
		}
	}
	var scoped []propDueItem
	for _, item := range scanned {
		if args.priority != "all" && planePropPriorityNorm(item.item.Priority) != args.priority {
			continue
		}
		scoped = append(scoped, item)
	}
	res.scoped = len(scoped)
	for _, item := range scoped {
		closed := closedState(item.item)
		overdue := !closed && item.hasDate && item.date.Before(today)
		isToday := !closed && item.hasDate && item.date.Equal(today)
		upcoming := !closed && item.hasDate && args.days > 0 && !item.date.Before(today) && !item.date.After(windowEnd)
		if overdue {
			res.overdue++
		}
		if isToday {
			res.today++
		}
		if upcoming {
			res.upcoming++
		}
		if !item.hasDate {
			res.noDate++
		}
	}
	var matched []propDueItem
	for _, item := range scoped {
		closed := closedState(item.item)
		overdue := !closed && item.hasDate && item.date.Before(today)
		isToday := !closed && item.hasDate && item.date.Equal(today)
		upcoming := !closed && item.hasDate && args.days > 0 && !item.date.Before(today) && !item.date.After(windowEnd)
		match := false
		switch args.bucket {
		case "all":
			match = true
		case "overdue":
			match = overdue
		case "today":
			match = isToday
		case "upcoming":
			match = upcoming
		}
		if match {
			matched = append(matched, item)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.hasDate != b.hasDate {
			return a.hasDate
		}
		if a.hasDate && !a.date.Equal(b.date) {
			return a.date.Before(b.date)
		}
		if ra, rb := planePropPriorityRank(a.item.Priority), planePropPriorityRank(b.item.Priority); ra != rb {
			return ra > rb
		}
		return a.item.ID < b.item.ID
	})
	res.matched = len(matched)
	if args.limit > 0 && len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, item := range matched {
		res.shownSeqs = append(res.shownSeqs, item.item.SequenceID)
	}
	return res
}

func TestPlaneDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	planeClearProxyEnv(t)
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	outputSeqs := regexp.MustCompile(`(?m)^- Work item #(\d+):`)
	priorities := []string{"all", "urgent", "high", "medium", "low", "none"}
	buckets := []string{"all", "overdue", "today", "upcoming"}
	for seed := range planeDuePropertySeeds {
		rng := rand.New(rand.NewPCG(uint64(seed*104729+17), uint64(seed*7919+31)))
		now := time.Date(2026, 12, 29, 8+seed%12, 15, 0, 0, time.UTC)
		total := 8 + rng.IntN(40)
		switch {
		case seed%10 == 0:
			total = 70
		case seed%12 == 0:
			total = 60
		case seed%5 == 0:
			total = 0
		case seed%8 == 0:
			total = 230
		case seed%7 == 0:
			total = 130
		case seed%4 == 1:
			total = 60
		}
		if seed%9 == 0 && total > 0 && total < 20 {
			total = 20
		}
		hugeDescriptions := seed%12 == 0 && seed%10 != 0
		if total == 0 {
			note("empty_scan")
		} else {
			note("non_empty")
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		all := make([]workItem, 0, total)
		hasInvalidID, hasDuplicate, hasInvalidDate := false, false, false
		for i := range total {
			seq := int64(i + 1)
			id := fmt.Sprintf("item-%d", i+1)
			if i > 0 && i%31 == 0 {
				id = fmt.Sprintf("item-%d", i)
				hasDuplicate = true
			}
			if i%29 == 0 {
				id = ".."
				hasInvalidID = true
			}
			item := workItem{
				ID:         id,
				Name:       fmt.Sprintf("Work item %d", i),
				SequenceID: seq,
				Project:    "project-1",
				State:      entityRef{ID: "state-progress", Name: "In Progress", Group: "started"},
			}
			if i%3 == 0 {
				item.Name = fmt.Sprintf("Work item %d 任务", i)
			}
			item.Priority = []string{"urgent", "high", "medium", "low", "none"}[i%5]
			if i%19 == 0 {
				item.Priority = "weird"
			}
			if i%11 == 0 {
				if i%22 == 0 {
					item.State.Group = "completed"
				} else {
					item.State.Group = "cancelled"
				}
			}
			switch i % 7 {
			case 0:
				item.TargetDate = today.AddDate(0, 0, -(1 + i%3)).Format("2006-01-02")
			case 1:
				item.TargetDate = today.Format("2006-01-02")
			case 2:
				item.TargetDate = today.AddDate(0, 0, 1+i%6).Format("2006-01-02")
			case 3:
				item.TargetDate = today.AddDate(0, 0, 40+i).Format("2006-01-02")
			case 4:
				item.TargetDate = "not-a-date"
				hasInvalidDate = true
			case 5:
				item.TargetDate = ""
			case 6:
				item.TargetDate = today.AddDate(0, 0, -(2 + i%2)).Format("2006-01-02")
			}
			if i%5 == 0 {
				item.Name = "Split " + testToken[:4] + "\u200b" + testToken[4:] + " 任务"
			}
			if i%7 == 0 {
				item.DescriptionStripped = "Line one https://user:pass@plane.example/x\nLine two " + testToken[:5] + "\u202e" + testToken[5:]
			}
			if hugeDescriptions {
				item.Name = strings.Repeat("字", 800)
				item.DescriptionStripped = strings.Repeat("详", 1000)
			}
			all = append(all, item)
		}
		pages := map[int][]workItem{}
		for start := 0; start < len(all); start += 50 {
			end := min(start+50, len(all))
			pages[start/50+1] = all[start:end]
		}
		pageCount := max(1, len(pages))
		f := newPlaneDueTestServer(t, pages, pageCount)

		priority := priorities[seed%len(priorities)]
		bucket := buckets[seed%len(buckets)]
		days := 1 + rng.IntN(maxDueDays)
		switch {
		case seed%11 == 0:
			days = 1
		case seed%13 == 0:
			days = maxDueDays
		}
		pagesReq := 1 + rng.IntN(maxDueScanPages)
		switch {
		case seed%6 == 0:
			pagesReq = 1
		case seed%8 == 0:
			pagesReq = maxDueScanPages
		}
		limit := 1 + rng.IntN(maxDueLimit)
		switch {
		case seed%9 == 0:
			limit = 1
		case seed%10 == 0:
			limit = maxDueLimit
		}
		if seed%10 == 0 {
			priority, bucket, days, pagesReq = "all", "all", 7, 2
		}
		if hugeDescriptions {
			priority, bucket, days, pagesReq, limit = "all", "all", 7, 2, maxDueLimit
		}
		args := dueArgs{priority: priority, bucket: bucket, projectID: "project-1", days: days, pages: pagesReq, limit: limit}
		raw, _ := json.Marshal(map[string]any{
			"project_id": "project-1",
			"priority":   priority,
			"bucket":     bucket,
			"days":       days,
			"pages":      pagesReq,
			"limit":      limit,
		})
		expected := planePropSummarizeDue(pages, pageCount, args, now)
		zone := []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)}[seed%3]
		a := f.app(now.In(zone))
		out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		headerMatch := regexp.MustCompile(`(?m)^Plane due \|.*\| showing: (\d+)\n`).FindStringSubmatch(out)
		if headerMatch == nil {
			t.Fatalf("seed %d missing header:\n%s", seed, out)
		}
		var emitted int
		if _, err := fmt.Sscanf(headerMatch[1], "%d", &emitted); err != nil {
			t.Fatalf("seed %d bad showing %q", seed, headerMatch[1])
		}
		expectedHeader := fmt.Sprintf("Plane due | bucket: %s | project: project-1 | priority: %s | work items scanned: %d | pages scanned: %d | has more pages: %s | scoped work items: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no target date: %d | matched: %d | showing: %d\n",
			bucket, priority, expected.scanned, expected.pagesScanned, yesNo(expected.hasMore), expected.scoped, expected.overdue, expected.today, days, expected.upcoming, expected.noDate, expected.matched, emitted)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		truncated := strings.Contains(out, "(output cap reached)")
		var gotSeqs []int64
		for _, match := range outputSeqs.FindAllStringSubmatch(out, -1) {
			var seq int64
			if _, err := fmt.Sscanf(match[1], "%d", &seq); err != nil {
				t.Fatalf("seed %d bad seq %q", seed, match[1])
			}
			gotSeqs = append(gotSeqs, seq)
		}
		if len(gotSeqs) != emitted {
			t.Fatalf("seed %d listed %d items but header showing %d", seed, len(gotSeqs), emitted)
		}
		if truncated {
			if emitted >= expected.shown || emitted > len(expected.shownSeqs) {
				t.Fatalf("seed %d cap emitted %d vs shown %d", seed, emitted, expected.shown)
			}
			if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work items (output cap reached)\n", emitted, expected.matched)) {
				t.Fatalf("seed %d missing cap notice:\n%s", seed, out)
			}
			for i := range gotSeqs {
				if gotSeqs[i] != expected.shownSeqs[i] {
					t.Fatalf("seed %d truncated prefix ID %d = %d, want %d", seed, i, gotSeqs[i], expected.shownSeqs[i])
				}
			}
			note("output_truncated")
		} else {
			if emitted != expected.shown || len(gotSeqs) != len(expected.shownSeqs) {
				t.Fatalf("seed %d shown seqs = %v, want %v", seed, gotSeqs, expected.shownSeqs)
			}
			for i := range gotSeqs {
				if gotSeqs[i] != expected.shownSeqs[i] {
					t.Fatalf("seed %d shown seq %d = %d, want %d", seed, i, gotSeqs[i], expected.shownSeqs[i])
				}
			}
		}
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("seed %d output bounds exceeded: runes=%d bytes=%d", seed, utf8.RuneCountInString(out), len(out))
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
		if expected.noDate > 0 {
			note("nodate_positive")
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
		note("priority_" + priority)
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
		if limit == maxDueLimit && expected.matched > expected.shown && !truncated {
			if strings.Contains(out, "narrow priority, bucket, or days") && !strings.Contains(out, "raise limit") {
				note("limit_50_narrow_footer")
			} else {
				t.Fatalf("seed %d limit 50 footer wrong:\n%s", seed, out)
			}
		}
		if hasDuplicate {
			note("duplicate_id")
		}
		if hasInvalidID {
			note("invalid_id")
		}
		if hasInvalidDate {
			note("invalid_date")
		}
		utcOut, err := f.app(now).callTool(t.Context(), "plane_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d UTC: %v", seed, err)
		}
		if utcOut != out {
			t.Fatalf("seed %d output depends on local zone:\n%s\n---\n%s", seed, out, utcOut)
		}
	}
	for _, key := range []string{
		"empty_scan", "non_empty", "overdue_positive", "today_positive", "upcoming_positive", "nodate_positive",
		"matched_zero", "matched_positive", "shown_less_than_matched", "has_more_true", "has_more_false",
		"priority_all", "priority_urgent", "priority_high", "priority_medium", "priority_low", "priority_none",
		"bucket_all", "bucket_overdue", "bucket_today", "bucket_upcoming",
		"days_1", "days_30", "pages_1", "pages_5", "limit_1", "limit_50_narrow_footer",
		"duplicate_id", "invalid_id", "invalid_date", "split_secret_redacted", "cjk_output", "output_truncated",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage missed %q: %v", key, coverage)
		}
	}
}
