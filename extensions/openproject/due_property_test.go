package main

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const openprojectDuePropertySeeds = 24

func propDueTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil && t.Year() > 1 {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil && t.Year() > 1 {
		u := t.UTC()
		return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC), true
	}
	return time.Time{}, false
}

func propDueClosed(item workPackage) bool {
	switch strings.ToLower(strings.TrimSpace(item.Links.Status.Title)) {
	case "closed", "done", "completed", "rejected", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func propDueInProject(item workPackage, project string) bool {
	if project == "" {
		return true
	}
	href := strings.TrimSpace(item.Links.Project.Href)
	title := strings.TrimSpace(item.Links.Project.Title)
	if href == project {
		return true
	}
	if strings.HasPrefix(href, "/api/v3/projects/") {
		if id := strings.TrimPrefix(href, "/api/v3/projects/"); id != "" && id == project {
			return true
		}
	}
	return title != "" && strings.EqualFold(title, project)
}

type propDueExpected struct {
	scanned, scoped, overdue, today, upcoming, noDue, matched, shown int
	ids                                                              []string
}

func propDueReference(items []workPackage, args dueArgs, now time.Time) propDueExpected {
	res := propDueExpected{scanned: len(items)}
	scoped := make([]workPackage, 0, len(items))
	for _, item := range items {
		if propDueInProject(item, args.project) {
			scoped = append(scoped, item)
		}
	}
	res.scoped = len(scoped)
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	end := today.AddDate(0, 0, args.days)
	type keyed struct {
		id     int64
		due    time.Time
		hasDue bool
	}
	var matched []keyed
	for _, item := range scoped {
		due, hasDue := propDueTime(item.DueDate)
		closed := propDueClosed(item)
		overdue := !closed && hasDue && due.Before(today)
		isToday := !closed && hasDue && due.Equal(today)
		upcoming := !closed && hasDue && args.days > 0 && !due.Before(today) && !due.After(end)
		if overdue {
			res.overdue++
		}
		if isToday {
			res.today++
		}
		if upcoming {
			res.upcoming++
		}
		if !hasDue {
			res.noDue++
		}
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
			matched = append(matched, keyed{id: item.ID, due: due, hasDue: hasDue})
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
		return a.id < b.id
	})
	res.matched = len(matched)
	if args.limit > 0 && len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, m := range matched {
		res.ids = append(res.ids, strconv.FormatInt(m.id, 10))
	}
	return res
}

func TestOpenProjectDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-token-abc123"
	buckets := []string{"all", "overdue", "today", "upcoming"}
	projects := []struct{ href, title string }{
		{"/api/v3/projects/7", "Reading"},
		{"/api/v3/projects/8", "Work"},
		{"/api/v3/projects/9", "Personal"},
	}
	projectScopes := []string{"", "/api/v3/projects/7", "7", "Reading", "work"}
	statuses := []string{"New", "In progress", "Done", "Closed", "Rejected", "Cancelled"}
	counters := map[string]int{}
	for seed := range openprojectDuePropertySeeds {
		rng := rand.New(rand.NewPCG(uint64(seed+1), uint64(seed+1)*0x9e3779b97f4a7c15))
		now := time.Date(2026, 12, 29+seed%3, 5+seed%12, 30, 0, 0, time.UTC)
		days := 1 + rng.IntN(30)
		args := dueArgs{
			bucket: buckets[seed%len(buckets)],
			days:   days,
			pages:  1 + rng.IntN(5),
			limit:  1 + rng.IntN(50),
		}
		if seed%3 == 0 {
			args.project = projectScopes[seed%len(projectScopes)]
		}
		if seed%7 == 0 {
			args.limit = maxDueLimit
		}
		total := 1 + rng.IntN(34)
		if seed%7 == 0 && seed%5 != 0 {
			total = 60
			args.bucket = "all"
			args.project = ""
			args.days = 30
		}
		rawItems := make([]workPackage, 0, total)
		seen := map[int64]bool{}
		for i := 0; i < total; i++ {
			id := int64(i + 1)
			if i%11 == 0 && i > 0 {
				id = 1 // duplicate ID must be deduplicated
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			subject := fmt.Sprintf("Work package %02d", i)
			desc := "Short description"
			if seed%5 == 0 {
				subject = strings.Repeat("题", 500)
				desc = strings.Repeat("详", 500)
			}
			if seed%4 == 0 && i%3 == 0 {
				subject += " " + token
				desc += " Authorization: Bearer abc123456789 " + token
			}
			proj := projects[i%len(projects)]
			item := workPackage{ID: id, Subject: subject}
			item.Description.Raw = desc
			item.Links.Project = link{Href: proj.href, Title: proj.title}
			item.Links.Type = link{Href: "/api/v3/types/1", Title: "Task"}
			status := statuses[i%len(statuses)]
			if i%9 == 0 {
				status = "Done " + token
			}
			item.Links.Status = link{Href: "/api/v3/statuses/1", Title: status}
			switch i % 8 {
			case 0:
				item.DueDate = ""
			case 1:
				item.DueDate = "not-a-date"
			case 2:
				item.DueDate = now.AddDate(0, 0, -(1 + i%3)).Format(time.DateOnly)
			case 3:
				item.DueDate = now.Format(time.DateOnly)
			case 4:
				item.DueDate = now.AddDate(0, 0, 1+i%days).Format(time.DateOnly)
			case 5:
				item.DueDate = now.AddDate(0, 0, days+1+i%3).Format(time.DateOnly)
			case 6:
				day := now.AddDate(0, 0, i%2).Add(time.Duration(i%23) * time.Hour)
				item.DueDate = day.Format(time.RFC3339)
			case 7:
				zone := time.FixedZone("Z8", 8*3600)
				day := now.AddDate(0, 0, i%3).In(zone)
				item.DueDate = day.Format(time.RFC3339)
			}
			rawItems = append(rawItems, item)
		}
		scanItems := make([]dueWorkPackage, 0, len(rawItems))
		for _, item := range rawItems {
			scanItems = append(scanItems, dueWorkPackageInfo(item))
		}
		scan := dueScan{Items: scanItems, Pages: args.pages, HasMore: seed%2 == 0}
		expected := propDueReference(rawItems, args, now)
		shown, counts := summarizeDue(scan, args, now)
		if counts.Scanned != expected.scanned || counts.Scoped != expected.scoped || counts.Overdue != expected.overdue || counts.Today != expected.today || counts.Upcoming != expected.upcoming || counts.NoDue != expected.noDue || counts.Matched != expected.matched || counts.Shown != expected.shown {
			t.Fatalf("seed %d: counts = %+v, want %+v", seed, counts, expected)
		}
		out := formatDueReport(scan, args, shown, counts, now, token)
		if out != formatDueReport(scan, args, shown, counts, now, token) {
			t.Fatalf("seed %d: report is not deterministic", seed)
		}
		headerMatch := regexpHeaderShowing.FindStringSubmatch(out)
		if headerMatch == nil {
			t.Fatalf("seed %d missing header:\n%s", seed, out)
		}
		emitted, err := strconv.Atoi(headerMatch[1])
		if err != nil {
			t.Fatalf("seed %d bad showing %q", seed, headerMatch[1])
		}
		projectLabel := "all"
		if args.project != "" {
			projectLabel = args.project
		}
		expectedHeader := fmt.Sprintf("OpenProject due | bucket: %s | project: %s | work packages scanned: %d | pages scanned: %d | has more pages: %s | scoped work packages: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
			args.bucket, projectLabel, expected.scanned, args.pages, yesNo(scan.HasMore), expected.scoped, expected.overdue, expected.today, args.days, expected.upcoming, expected.noDue, expected.matched, emitted)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		gotIDs := dueOutputIDs(out)
		if len(gotIDs) != emitted {
			t.Fatalf("seed %d listed %d work packages but header showing %d", seed, len(gotIDs), emitted)
		}
		if emitted > len(expected.ids) {
			t.Fatalf("seed %d emitted %d more than expected %d", seed, emitted, len(expected.ids))
		}
		for i, id := range gotIDs {
			if id != expected.ids[i] {
				t.Fatalf("seed %d work package %d = %q, want %q", seed, i, id, expected.ids[i])
			}
		}
		capped := strings.Contains(out, "(output cap reached)")
		if capped {
			counters["capped"]++
			if emitted >= len(expected.ids) && expected.matched <= args.limit {
				t.Fatalf("seed %d cap notice with no dropped work package:\n%s", seed, out)
			}
			if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work packages; (output cap reached).\n", emitted, expected.matched)) {
				t.Fatalf("seed %d missing cap notice:\n%s", seed, out)
			}
		} else {
			if emitted != len(expected.ids) {
				t.Fatalf("seed %d emitted %d, want %d without cap", seed, emitted, len(expected.ids))
			}
			if expected.matched > emitted {
				if args.limit < maxDueLimit {
					if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work packages; raise limit to see more.\n", emitted, expected.matched)) {
						t.Fatalf("seed %d raise limit footer wrong:\n%s", seed, out)
					}
					counters["raise_limit"]++
				} else {
					if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work packages; narrow project, bucket, or days to see more.\n", emitted, expected.matched)) {
						t.Fatalf("seed %d narrow footer wrong:\n%s", seed, out)
					}
					counters["narrow"]++
				}
			}
		}
		if expected.matched == 0 {
			counters["empty"]++
			if !strings.Contains(out, fmt.Sprintf("No work packages match bucket %q in the scanned pages.\n", args.bucket)) {
				t.Fatalf("seed %d empty notice missing:\n%s", seed, out)
			}
		}
		if args.project != "" {
			counters["project_scoped"]++
		}
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("seed %d output bounds exceeded: runes=%d bytes=%d", seed, utf8.RuneCountInString(out), len(out))
		}
		if strings.Contains(out, token) || strings.Contains(out, "abc123456789") {
			t.Fatalf("seed %d output leaked secret:\n%s", seed, out)
		}
		if again := formatDueReport(scan, args, shown, counts, now, token); again != out {
			t.Fatalf("seed %d output is not deterministic:\n%s\n---\n%s", seed, out, again)
		}
	}
	for _, name := range []string{"capped", "raise_limit", "narrow", "empty", "project_scoped"} {
		if counters[name] == 0 {
			t.Fatalf("property coverage missing %q: %+v", name, counters)
		}
	}
}

var regexpHeaderShowing = regexp.MustCompile(`\| showing: ([0-9]+)\n`)
