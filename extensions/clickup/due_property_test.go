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

const clickupDuePropertySeeds = 24

func propDueDay(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 {
		return "", false
	}
	return time.UnixMilli(parsed).UTC().Format(time.DateOnly), true
}

func propDueClosed(item task) bool {
	switch strings.ToLower(strings.TrimSpace(item.Status.Type)) {
	case "closed", "done", "completed", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

type propDueExpected struct {
	scanned, scoped, overdue, today, upcoming, noDue, matched, shown int
	ids                                                              []string
}

func propDueReference(items []task, args dueArgs, now time.Time) propDueExpected {
	res := propDueExpected{scanned: len(items)}
	scoped := make([]task, 0, len(items))
	for _, item := range items {
		if args.listID != "" && item.List.ID != args.listID {
			continue
		}
		scoped = append(scoped, item)
	}
	res.scoped = len(scoped)
	today := now.UTC().Format(time.DateOnly)
	end := now.UTC().AddDate(0, 0, args.days).Format(time.DateOnly)
	type keyed struct {
		id     string
		day    string
		hasDue bool
	}
	var matched []keyed
	for _, item := range scoped {
		day, hasDue := propDueDay(item.DueDate)
		closed := propDueClosed(item)
		overdue := !closed && hasDue && day < today
		isToday := !closed && hasDue && day == today
		upcoming := !closed && hasDue && args.days > 0 && day >= today && day <= end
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
			matched = append(matched, keyed{id: item.ID, day: day, hasDue: hasDue})
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && a.day != b.day {
			return a.day < b.day
		}
		return a.id < b.id
	})
	res.matched = len(matched)
	if args.limit > 0 && len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, m := range matched {
		res.ids = append(res.ids, m.id)
	}
	return res
}

func TestClickUpDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	clickupClearProxyEnv(t)
	token := "synthetic-token-abc123"
	buckets := []string{"all", "overdue", "today", "upcoming"}
	lists := []string{"list-1", "list-2", "list-3"}
	statuses := []string{"open", "custom", "done", "closed"}
	for seed := range clickupDuePropertySeeds {
		rng := rand.New(rand.NewPCG(uint64(seed+1), uint64(seed+1)*0x9e3779b97f4a7c15))
		now := time.Date(2026, 12, 29+seed%3, 5+seed%12, 30, 0, 0, time.UTC)
		days := 1 + rng.IntN(30)
		args := dueArgs{
			teamID: "team-1",
			bucket: buckets[seed%len(buckets)],
			days:   days,
			pages:  1 + rng.IntN(5),
			limit:  1 + rng.IntN(50),
		}
		if seed%3 == 0 {
			args.listID = lists[seed%len(lists)]
		}
		if seed%7 == 0 {
			args.limit = maxDueLimit
		}
		total := 1 + rng.IntN(34)
		rawTasks := make([]task, 0, total)
		seen := map[string]bool{}
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("task-%02d", i)
			if i%11 == 0 && i > 0 {
				id = "task-00" // duplicate ID must be deduplicated
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			name := fmt.Sprintf("Task %02d", i)
			desc := "Short description"
			if seed%5 == 0 {
				name = strings.Repeat("题", 500)
				desc = strings.Repeat("详", 500)
			}
			if seed%4 == 0 && i%3 == 0 {
				name += " " + token
				desc += " Authorization: Bearer abc123456789 " + token
			}
			statusType := statuses[i%len(statuses)]
			statusName := "to do"
			if i%9 == 0 {
				statusName = "done " + token
			}
			list := lists[i%len(lists)]
			due := ""
			switch i % 7 {
			case 0:
				due = ""
			case 1:
				due = "not-a-time"
			case 2:
				due = ms(now.AddDate(0, 0, -(1 + i%3)))
			case 3:
				due = ms(now.AddDate(0, 0, 0))
			case 4:
				due = ms(now.AddDate(0, 0, 1+i%days))
			case 5:
				due = ms(now.AddDate(0, 0, days+1+i%3))
			case 6:
				due = ms(now.AddDate(0, 0, i%2).Add(time.Duration(i%23) * time.Hour))
			}
			item := task{ID: id, Name: name, Description: desc, DueDate: due}
			item.Status.Status, item.Status.Type = statusName, statusType
			item.List.ID, item.List.Name = list, "List "+list
			rawTasks = append(rawTasks, item)
		}
		scanItems := make([]dueTask, 0, len(rawTasks))
		for _, item := range rawTasks {
			scanItems = append(scanItems, dueTaskInfo(item))
		}
		scan := dueScan{Items: scanItems, Pages: args.pages, HasMore: seed%2 == 0}
		expected := propDueReference(rawTasks, args, now)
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
		listLabel := "all"
		if args.listID != "" {
			listLabel = args.listID
		}
		expectedHeader := fmt.Sprintf("ClickUp due | bucket: %s | team: team-1 | list: %s | tasks scanned: %d | pages scanned: %d | has more pages: %s | scoped tasks: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no due date: %d | matched: %d | showing: %d\n",
			args.bucket, listLabel, expected.scanned, args.pages, yesNo(scan.HasMore), expected.scoped, expected.overdue, expected.today, args.days, expected.upcoming, expected.noDue, expected.matched, emitted)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		gotIDs := dueOutputIDs(out)
		if len(gotIDs) != emitted {
			t.Fatalf("seed %d listed %d tasks but header showing %d", seed, len(gotIDs), emitted)
		}
		if emitted > len(expected.ids) {
			t.Fatalf("seed %d emitted %d more than expected %d", seed, emitted, len(expected.ids))
		}
		for i, id := range gotIDs {
			if id != expected.ids[i] {
				t.Fatalf("seed %d task %d = %q, want %q", seed, i, id, expected.ids[i])
			}
		}
		capped := strings.Contains(out, "(output cap reached)")
		if capped {
			if emitted >= len(expected.ids) && expected.matched <= args.limit {
				t.Fatalf("seed %d cap notice with no dropped task:\n%s", seed, out)
			}
			if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched tasks; (output cap reached).\n", emitted, expected.matched)) {
				t.Fatalf("seed %d missing cap notice:\n%s", seed, out)
			}
		} else {
			if emitted != len(expected.ids) {
				t.Fatalf("seed %d emitted %d, want %d without cap", seed, emitted, len(expected.ids))
			}
			if expected.matched > emitted {
				if args.limit < maxDueLimit {
					if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched tasks; raise limit to see more.\n", emitted, expected.matched)) {
						t.Fatalf("seed %d raise limit footer wrong:\n%s", seed, out)
					}
				} else if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched tasks; narrow list_id, bucket, or days to see more.\n", emitted, expected.matched)) {
					t.Fatalf("seed %d narrow footer wrong:\n%s", seed, out)
				}
			}
		}
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("seed %d output bounds exceeded: runes=%d bytes=%d", seed, utf8.RuneCountInString(out), len(out))
		}
		if strings.Contains(out, token) || strings.Contains(out, "abc123456789") {
			t.Fatalf("seed %d output leaked secret:\n%s", seed, out)
		}
		// The report is deterministic across repeated calls; UTC day
		// classification is verified by the suite under local TZ and TZ=UTC.
		if again := formatDueReport(scan, args, shown, counts, now, token); again != out {
			t.Fatalf("seed %d output is not deterministic:\n%s\n---\n%s", seed, out, again)
		}
	}
}

var regexpHeaderShowing = regexp.MustCompile(`\| showing: (\d+)\n`)
