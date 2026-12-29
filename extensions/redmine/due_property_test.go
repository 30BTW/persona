package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	rng := rand.New(rand.NewSource(20261229))
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	dueFormats := []string{
		"", "not-a-date", "2026-12-28", "2026-12-29", "2026-12-30", "2027-01-05", "2027-01-06",
		"2026-12-29T08:00:00Z", "2026-12-29T23:59:59-02:00", "2027-01-01T00:30:00+02:00",
	}
	buckets := []string{"all", "overdue", "today", "upcoming"}
	projects := []namedResource{{ID: 0, Name: ""}, {ID: 7, Name: "Reading"}, {ID: 8, Name: "Ops"}}
	priorities := []namedResource{{ID: 0, Name: ""}, {ID: 1, Name: "High"}, {ID: 2, Name: "Normal"}, {ID: 3, Name: "Low"}}
	for iter := 0; iter < 60; iter++ {
		n := rng.Intn(40)
		scan := dueScan{Pages: 1 + rng.Intn(maxDueScanPages), HasMore: rng.Intn(2) == 0}
		for i := 0; i < n; i++ {
			item := issue{
				ID:       int64(rng.Intn(60) + 1),
				Subject:  strings.Repeat("字", rng.Intn(20)) + fmt.Sprintf(" subject %d", i),
				DueDate:  dueFormats[rng.Intn(len(dueFormats))],
				Project:  projects[rng.Intn(len(projects))],
				Priority: priorities[rng.Intn(len(priorities))],
			}
			if rng.Intn(3) == 0 {
				item.Description = strings.Repeat("注", rng.Intn(80))
			}
			scan.Items = append(scan.Items, dueIssueInfo(item))
		}
		args := dueArgs{
			bucket: buckets[rng.Intn(len(buckets))],
			days:   1 + rng.Intn(maxDueDays),
			limit:  1 + rng.Intn(maxDueLimit),
			pages:  scan.Pages,
		}
		if rng.Intn(2) == 0 {
			args.projectID = 7 + int64(rng.Intn(2))
		}
		if rng.Intn(2) == 0 {
			args.priority = []string{"high", "HIGH", "Normal", "low", "Urgent"}[rng.Intn(5)]
		}
		shown, counts := summarizeDue(scan, args, now)
		if counts.Scanned != len(scan.Items) || counts.Scoped > counts.Scanned || counts.Matched > counts.Scoped || counts.Shown != len(shown) {
			t.Fatalf("iter %d inconsistent counts: %+v scanned=%d shown=%d", iter, counts, len(scan.Items), len(shown))
		}
		if len(shown) > args.limit {
			t.Fatalf("iter %d shown %d > limit %d", iter, len(shown), args.limit)
		}
		for i := 1; i < len(shown); i++ {
			a, b := shown[i-1], shown[i]
			if a.hasDue != b.hasDue {
				if !a.hasDue {
					t.Fatalf("iter %d undated issue before dated issue", iter)
				}
				continue
			}
			if a.hasDue && a.due.After(b.due) {
				t.Fatalf("iter %d due order broken: %v > %v", iter, a.due, b.due)
			}
			if (!a.hasDue || a.due.Equal(b.due)) && a.item.ID > b.item.ID {
				t.Fatalf("iter %d same-day ID order broken: %d > %d", iter, a.item.ID, b.item.ID)
			}
		}
		for _, dt := range shown {
			if !issueInScope(dt, args.projectID, args.priority) || !dueBucketMatches(dt, args.bucket, now, args.days) {
				t.Fatalf("iter %d matched out-of-scope issue: %+v args=%+v", iter, dt, args)
			}
		}
		out := formatDueReport(scan, args, shown, counts, now, testToken)
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("iter %d output bounds exceeded: runes=%d bytes=%d", iter, utf8.RuneCountInString(out), len(out))
		}
		emitted := strings.Count(out, "\n- Issue #")
		if !strings.Contains(out, fmt.Sprintf("matched: %d | showing: %d\n", counts.Matched, emitted)) {
			t.Fatalf("iter %d header showing mismatch: emitted=%d counts=%+v\n%s", iter, emitted, counts, out[:min(len(out), 300)])
		}
		again := formatDueReport(scan, args, shown, counts, now, testToken)
		if again != out {
			t.Fatalf("iter %d report not deterministic", iter)
		}
	}
}
