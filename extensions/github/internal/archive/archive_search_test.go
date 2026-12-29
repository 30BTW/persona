package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeSearchThread struct {
	repo     string
	number   int
	updated  time.Time
	title    string
	body     string
	comments []fakeSearchComment
}

type fakeSearchComment struct {
	id      int64
	created time.Time
	body    string
}

func (ft fakeSearchThread) threadID() string {
	return ThreadID(ft.repo, ft.number)
}

func (ft fakeSearchThread) toIssue() Issue {
	created := ft.updated.Add(-time.Hour)
	return Issue{
		Number:    ft.number,
		Title:     ft.title,
		State:     "open",
		User:      User{Login: "alice", Type: "User"},
		Body:      ft.body,
		RepoURL:   "https://api.github.com/repos/" + ft.repo,
		CreatedAt: created,
		UpdatedAt: ft.updated,
	}
}

func parseUpdatedFilter(q string) (op string, from, to time.Time, err error) {
	_, expr, ok := strings.Cut(q, "updated:")
	if !ok {
		return "", time.Time{}, time.Time{}, fmt.Errorf("missing updated filter in %q", q)
	}
	expr = strings.Fields(expr)[0]
	switch {
	case strings.HasPrefix(expr, ">="):
		t, parseErr := time.Parse(time.RFC3339, strings.TrimPrefix(expr, ">="))
		return ">=", t, time.Time{}, parseErr
	case strings.HasPrefix(expr, ">"):
		t, parseErr := time.Parse(time.RFC3339, strings.TrimPrefix(expr, ">"))
		return ">", t, time.Time{}, parseErr
	case strings.Contains(expr, ".."):
		lo, hi, _ := strings.Cut(expr, "..")
		t0, err0 := time.Parse(time.RFC3339, lo)
		if err0 != nil {
			return "", time.Time{}, time.Time{}, err0
		}
		t1, err1 := time.Parse(time.RFC3339, hi)
		return "..", t0, t1, err1
	default:
		return "", time.Time{}, time.Time{}, fmt.Errorf("unsupported updated filter %q", expr)
	}
}

func TestArchiveSearchSortsOutOfOrderPageDeterministically(t *testing.T) {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	t.Run("sorts minor out-of-order timestamps with stable repo and number tie-break", func(t *testing.T) {
		rawItems := []Issue{
			{Number: 12, Title: "late", State: "open", RepoURL: "https://api.github.com/repos/org-a/repo", UpdatedAt: base.Add(5 * time.Second)},
			{Number: 10, Title: "tie-high-num", State: "open", RepoURL: "https://api.github.com/repos/org-a/repo", UpdatedAt: base.Add(2 * time.Second)},
			{Number: 3, Title: "tie-org-b", State: "open", RepoURL: "https://api.github.com/repos/org-b/repo", UpdatedAt: base.Add(2 * time.Second)},
			{Number: 2, Title: "tie-low-num", State: "open", RepoURL: "https://api.github.com/repos/org-a/repo", UpdatedAt: base.Add(2 * time.Second)},
			{Number: 7, Title: "mid", State: "open", RepoURL: "https://api.github.com/repos/org-a/repo", UpdatedAt: base.Add(4 * time.Second)},
		}
		req := Request(func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
			payload, err := json.Marshal(archiveSearchResult{Total: len(rawItems), Items: rawItems})
			if err != nil {
				return http.StatusInternalServerError, nil, err
			}
			return http.StatusOK, http.Header{}, json.Unmarshal(payload, out)
		})
		a := NewArchive(req, func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)
		res, err := a.archiveSearch(t.Context(), ">="+base.Format(time.RFC3339), 1)
		if err != nil {
			t.Fatalf("archiveSearch returned error on out-of-order page: %v", err)
		}
		got := make([]string, len(res.Items))
		for i, it := range res.Items {
			got[i] = fmt.Sprintf("%s@+%ds", archiveThread(it), int(it.UpdatedAt.Sub(base).Seconds()))
		}
		want := []string{
			"org-a/repo#2@+2s",
			"org-a/repo#10@+2s",
			"org-b/repo#3@+2s",
			"org-a/repo#7@+4s",
			"org-a/repo#12@+5s",
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("sorted order mismatch:\ngot:  %v\nwant: %v", got, want)
		}
	})

	t.Run("still rejects invalid items and in-page duplicates", func(t *testing.T) {
		cases := []struct {
			name  string
			items []Issue
		}{
			{
				name:  "non-positive issue number",
				items: []Issue{{Number: 0, RepoURL: "https://api.github.com/repos/org/repo", UpdatedAt: base}},
			},
			{
				name:  "zero updated_at",
				items: []Issue{{Number: 1, RepoURL: "https://api.github.com/repos/org/repo"}},
			},
			{
				name:  "invalid repo",
				items: []Issue{{Number: 1, RepoURL: "https://api.github.com/repos/org/repo?inject=1", UpdatedAt: base}},
			},
			{
				name: "duplicate thread on same page",
				items: []Issue{
					{Number: 1, RepoURL: "https://api.github.com/repos/org/repo", UpdatedAt: base},
					{Number: 1, RepoURL: "https://api.github.com/repos/org/repo", UpdatedAt: base.Add(time.Second)},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := Request(func(_ context.Context, _, _ string, _ http.Header, out any) (int, http.Header, error) {
					payload, _ := json.Marshal(archiveSearchResult{Total: len(tc.items), Items: tc.items})
					return http.StatusOK, http.Header{}, json.Unmarshal(payload, out)
				})
				a := NewArchive(req, func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)
				if _, err := a.archiveSearch(t.Context(), ">="+base.Format(time.RFC3339), 1); err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
			})
		}
	})
}

type fakeSearchServer struct {
	threads        []*fakeSearchThread
	commentFetches map[string]int
	searchQueries  []string
	// reorderPage optionally mutates the slice of items returned for a search query/page.
	reorderPage func(op string, from time.Time, page int, items []Issue) []Issue
}

func newFakeSearchServer(threads ...*fakeSearchThread) *fakeSearchServer {
	return &fakeSearchServer{
		threads:        threads,
		commentFetches: map[string]int{},
	}
}

func (s *fakeSearchServer) request() Request {
	return func(_ context.Context, _, rawPath string, _ http.Header, out any) (int, http.Header, error) {
		u, err := url.Parse(rawPath)
		if err != nil {
			return http.StatusBadRequest, http.Header{}, err
		}
		if u.Path == "/search/issues" {
			q := u.Query().Get("q")
			s.searchQueries = append(s.searchQueries, rawPath)
			op, from, to, err := parseUpdatedFilter(q)
			if err != nil {
				return http.StatusBadRequest, http.Header{}, err
			}
			page := 1
			if p := u.Query().Get("page"); p != "" {
				page, _ = strconv.Atoi(p)
			}
			perPage := archiveSearchPageSize
			if p := u.Query().Get("per_page"); p != "" {
				perPage, _ = strconv.Atoi(p)
			}
			var matched []Issue
			for _, ft := range s.threads {
				switch op {
				case ">=":
					if !ft.updated.Before(from) {
						matched = append(matched, ft.toIssue())
					}
				case ">":
					if ft.updated.After(from) {
						matched = append(matched, ft.toIssue())
					}
				case "..":
					if !ft.updated.Before(from) && !ft.updated.After(to) {
						matched = append(matched, ft.toIssue())
					}
				}
			}
			start := min((page-1)*perPage, len(matched))
			end := min(start+perPage, len(matched))
			pageItems := append([]Issue(nil), matched[start:end]...)
			if s.reorderPage != nil {
				pageItems = s.reorderPage(op, from, page, pageItems)
			}
			payload, err := json.Marshal(archiveSearchResult{Total: len(matched), Items: pageItems})
			if err != nil {
				return http.StatusInternalServerError, http.Header{}, err
			}
			return http.StatusOK, http.Header{}, json.Unmarshal(payload, out)
		}

		// Match /repos/<owner>/<name>/issues/<num>/comments
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if len(parts) == 6 && parts[0] == "repos" && parts[3] == "issues" && parts[5] == "comments" {
			repo := parts[1] + "/" + parts[2]
			num, _ := strconv.Atoi(parts[4])
			tid := ThreadID(repo, num)
			s.commentFetches[tid]++
			var since time.Time
			if rawSince := u.Query().Get("since"); rawSince != "" {
				since, _ = time.Parse(time.RFC3339, rawSince)
			}
			var remarks []Remark
			for _, ft := range s.threads {
				if ft.repo == repo && ft.number == num {
					for _, cm := range ft.comments {
						if !since.IsZero() && cm.created.Before(since) {
							continue
						}
						remarks = append(remarks, Remark{
							ID:        cm.id,
							User:      User{Login: "bob", Type: "User"},
							Body:      cm.body,
							CreatedAt: cm.created,
							UpdatedAt: cm.created,
						})
					}
					break
				}
			}
			payload, err := json.Marshal(remarks)
			if err != nil {
				return http.StatusInternalServerError, http.Header{}, err
			}
			return http.StatusOK, http.Header{}, json.Unmarshal(payload, out)
		}
		return http.StatusNotFound, http.Header{}, fmt.Errorf("unexpected path %s", rawPath)
	}
}

func TestArchiveChangesHandlesOutOfOrderCrossPageBoundaryWithoutLossOrDuplicates(t *testing.T) {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	// Build 125 threads where GitHub's search index returns item #105 (+104s) on page 1
	// ahead of items #100..#104 (+99s..+103s), which sit on page 2. Also introduce
	// minor local inversions inside page 1.
	var threads []*fakeSearchThread
	makeThread := func(num int, offsetSec int) *fakeSearchThread {
		at := base.Add(time.Duration(offsetSec) * time.Second)
		return &fakeSearchThread{
			repo:    "example-org/example-repo",
			number:  num,
			updated: at,
			title:   fmt.Sprintf("Issue %d", num),
			body:    fmt.Sprintf("Body %d", num),
		}
	}
	for i := 1; i <= 99; i++ {
		threads = append(threads, makeThread(i, i-1))
	}
	// Put #105 at index 99 (the 100th slot on page 1), while #100..#104 are on page 2.
	threads = append(threads, makeThread(105, 104))
	for i := 100; i <= 104; i++ {
		threads = append(threads, makeThread(i, i-1))
	}
	for i := 106; i <= 125; i++ {
		threads = append(threads, makeThread(i, i-1))
	}
	// Swap a pair inside page 1 so page 1 is also non-monotonic on its own.
	threads[10], threads[11] = threads[11], threads[10]

	srv := newFakeSearchServer(threads...)
	a := NewArchive(srv.request(), func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)

	cursor := encode(ArchiveCursor{Since: base})
	archived := map[string]int{}
	for step := 0; step < 10; step++ {
		batches, next, more, err := a.Changes(t.Context(), cursor, 100, "me")
		if err != nil {
			t.Fatalf("step %d: unexpected error: %v", step, err)
		}
		for _, b := range batches {
			archived[string(b.Chat.ID)]++
		}
		cursor = next
		if !more {
			break
		}
	}

	if len(archived) != 125 {
		t.Fatalf("archived %d distinct threads, want 125", len(archived))
	}
	for i := 1; i <= 125; i++ {
		chatID := fmt.Sprintf("example-org-example-repo-%d", i)
		if archived[chatID] != 1 {
			t.Fatalf("thread #%d archived %d times, want 1", i, archived[chatID])
		}
		tid := ThreadID("example-org/example-repo", i)
		if srv.commentFetches[tid] != 1 {
			t.Fatalf("thread %s comments fetched %d times, want 1 (overlap should deduplicate)", tid, srv.commentFetches[tid])
		}
	}

	var finalCur ArchiveCursor
	if err := json.Unmarshal([]byte(cursor), &finalCur); err != nil {
		t.Fatalf("decode final cursor: %v", err)
	}
	wantSince := base.Add(124 * time.Second)
	if !finalCur.Since.Equal(wantSince) {
		t.Fatalf("final cursor Since = %s, want %s", finalCur.Since, wantSince)
	}
}

func TestArchiveChangesOverlapDedupeAndReprocessingOnUpdate(t *testing.T) {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := &fakeSearchThread{repo: "example-org/example-repo", number: 1, updated: base.Add(10 * time.Second), title: "One", body: "b1"}
	t2 := &fakeSearchThread{repo: "example-org/example-repo", number: 2, updated: base.Add(20 * time.Second), title: "Two", body: "b2"}
	t3 := &fakeSearchThread{repo: "example-org/example-repo", number: 3, updated: base.Add(30 * time.Second), title: "Three", body: "b3"}

	srv := newFakeSearchServer(t1, t2, t3)
	a := NewArchive(srv.request(), func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)

	// Poll 1: archive all 3 threads; finishes caught up (!more).
	cursor := encode(ArchiveCursor{Since: base})
	batches, next, more, err := a.Changes(t.Context(), cursor, 20, "me")
	if err != nil || more || len(batches) != 3 {
		t.Fatalf("poll 1: batches=%d more=%v err=%v", len(batches), more, err)
	}
	cursor = next

	// Poll 2: nothing changed. #1 and #2 stay deduplicated via Overlap (no extra comment reads),
	// while #3 at cur.Since is revisited for same-second messages with zero duplicate batches.
	batches, next, more, err = a.Changes(t.Context(), cursor, 20, "me")
	if err != nil || more || len(batches) != 0 {
		t.Fatalf("poll 2: batches=%d more=%v err=%v", len(batches), more, err)
	}
	if srv.commentFetches["example-org/example-repo#1"] != 1 || srv.commentFetches["example-org/example-repo#2"] != 1 {
		t.Fatalf("poll 2 unexpectedly re-read overlap-deduplicated threads: %+v", srv.commentFetches)
	}
	if srv.commentFetches["example-org/example-repo#3"] != 2 {
		t.Fatalf("poll 2 should revisit cur.Since thread #3, got fetches=%d", srv.commentFetches["example-org/example-repo#3"])
	}
	cursor = next

	// Poll 3: a late-indexed thread #4 (+25s, earlier than cur.Since=+30s) appears in the overlap
	// window, AND #2 receives a new comment at +28s (still earlier than cur.Since=+30s).
	t4 := &fakeSearchThread{repo: "example-org/example-repo", number: 4, updated: base.Add(25 * time.Second), title: "Four", body: "late-indexed"}
	t2.updated = base.Add(28 * time.Second)
	t2.comments = append(t2.comments, fakeSearchComment{id: 201, created: base.Add(28 * time.Second), body: "follow-up"})
	srv.threads = []*fakeSearchThread{t1, t4, t2, t3}

	batches, next, more, err = a.Changes(t.Context(), cursor, 20, "me")
	if err != nil || more {
		t.Fatalf("poll 3: more=%v err=%v", more, err)
	}
	gotByChat := map[string]int{}
	for _, b := range batches {
		gotByChat[string(b.Chat.ID)] += len(b.Messages)
	}
	if len(gotByChat) != 2 || gotByChat["example-org-example-repo-4"] != 1 || gotByChat["example-org-example-repo-2"] != 1 {
		t.Fatalf("poll 3 expected #4 (1 msg) and #2 (1 new comment), got %+v", gotByChat)
	}
	if srv.commentFetches["example-org/example-repo#1"] != 1 {
		t.Fatalf("poll 3 should still skip unchanged #1, got fetches=%d", srv.commentFetches["example-org/example-repo#1"])
	}
	cursor = next

	// Poll 4: #1, #2, and #4 are all deduplicated in Overlap with no extra fetches.
	batches, _, more, err = a.Changes(t.Context(), cursor, 20, "me")
	if err != nil || more || len(batches) != 0 {
		t.Fatalf("poll 4: batches=%d more=%v err=%v", len(batches), more, err)
	}
	if srv.commentFetches["example-org/example-repo#2"] != 2 || srv.commentFetches["example-org/example-repo#4"] != 1 {
		t.Fatalf("poll 4 re-read already seen overlap threads: %+v", srv.commentFetches)
	}
}

func TestArchiveChangesEqualTimestampPaginationBoundary(t *testing.T) {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	t.Run("within page limit processes deterministically across calls", func(t *testing.T) {
		threads := []*fakeSearchThread{
			{repo: "org-b/repo", number: 2, updated: base, title: "B2", body: "b"},
			{repo: "org-a/repo", number: 10, updated: base, title: "A10", body: "b"},
			{repo: "org-a/repo", number: 2, updated: base, title: "A2", body: "b"},
			{repo: "org-a/repo", number: 5, updated: base, title: "A5", body: "b"},
			{repo: "org-b/repo", number: 1, updated: base, title: "B1", body: "b"},
		}
		srv := newFakeSearchServer(threads...)
		a := NewArchive(srv.request(), func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)

		cursor := encode(ArchiveCursor{Since: base})
		var order []string
		for step := 0; step < 5; step++ {
			batches, next, more, err := a.Changes(t.Context(), cursor, 2, "me")
			if err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			for _, b := range batches {
				order = append(order, string(b.Chat.ID))
			}
			cursor = next
			if !more {
				break
			}
		}
		want := []string{"org-a-repo-2", "org-a-repo-5", "org-a-repo-10", "org-b-repo-1", "org-b-repo-2"}
		if strings.Join(order, ",") != strings.Join(want, ",") {
			t.Fatalf("equal-timestamp order:\ngot:  %v\nwant: %v", order, want)
		}

		// Cursor advances cleanly when a later item arrives.
		srv.threads = append(srv.threads, &fakeSearchThread{
			repo: "org-a/repo", number: 11, updated: base.Add(10 * time.Second), title: "Later", body: "later",
		})
		batches, next, more, err := a.Changes(t.Context(), cursor, 10, "me")
		if err != nil || more || len(batches) != 1 || batches[0].Chat.ID != "org-a-repo-11" {
			t.Fatalf("advance after tie: batches=%+v more=%v err=%v", batches, more, err)
		}
		var cur ArchiveCursor
		if err := json.Unmarshal([]byte(next), &cur); err != nil {
			t.Fatalf("unmarshal cursor: %v", err)
		}
		if !cur.Since.Equal(base.Add(10 * time.Second)) {
			t.Fatalf("Since = %s, want %s", cur.Since, base.Add(10*time.Second))
		}
	})

	t.Run("large equal-timestamp tie triggers boundary scan without dropping overlap items", func(t *testing.T) {
		var threads []*fakeSearchThread
		// Two earlier threads inside the overlap window before the tie second.
		for i := 1; i <= 2; i++ {
			threads = append(threads, &fakeSearchThread{
				repo: "example-org/example-repo", number: i, updated: base.Add(-10 * time.Second),
				title: fmt.Sprintf("Prior %d", i), body: fmt.Sprintf("prior %d", i),
			})
		}
		// 125 threads tied at the exact same second `base`.
		for i := 10; i < 135; i++ {
			threads = append(threads, &fakeSearchThread{
				repo: "example-org/example-repo", number: i, updated: base,
				title: fmt.Sprintf("Tie %d", i), body: fmt.Sprintf("tie %d", i),
			})
		}
		// 3 threads after the tie second, returned slightly out of order by search.
		threads = append(threads,
			&fakeSearchThread{repo: "example-org/example-repo", number: 202, updated: base.Add(7 * time.Second), title: "After 202", body: "a"},
			&fakeSearchThread{repo: "example-org/example-repo", number: 201, updated: base.Add(5 * time.Second), title: "After 201", body: "a"},
			&fakeSearchThread{repo: "example-org/example-repo", number: 203, updated: base.Add(6 * time.Second), title: "After 203", body: "a"},
		)

		srv := newFakeSearchServer(threads...)
		// Reverse each page of the boundary tie to exercise in-page sorting under ArchiveBoundaryScan.
		srv.reorderPage = func(op string, _ time.Time, _ int, items []Issue) []Issue {
			if op == ".." {
				for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
					items[i], items[j] = items[j], items[i]
				}
			}
			return items
		}

		a := NewArchive(srv.request(), func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)
		cursor := encode(ArchiveCursor{Since: base.Add(-15 * time.Second)})
		archived := map[string]int{}
		sawScan := false
		for step := 0; step < 30; step++ {
			batches, next, more, err := a.Changes(t.Context(), cursor, 50, "me")
			if err != nil {
				t.Fatalf("step %d: unexpected error: %v", step, err)
			}
			for _, b := range batches {
				archived[string(b.Chat.ID)]++
			}
			var cur ArchiveCursor
			if err := json.Unmarshal([]byte(next), &cur); err != nil {
				t.Fatalf("step %d decode cursor: %v", step, err)
			}
			if cur.Scan != nil {
				sawScan = true
			}
			cursor = next
			if !more {
				break
			}
		}

		if !sawScan {
			t.Fatal("expected large equal-timestamp tie to activate ArchiveBoundaryScan")
		}
		wantTotal := 2 + 125 + 3
		if len(archived) != wantTotal {
			t.Fatalf("archived %d distinct threads, want %d", len(archived), wantTotal)
		}
		for chatID, count := range archived {
			if count != 1 {
				t.Fatalf("chat %s archived %d times, want 1", chatID, count)
			}
		}
		var finalCur ArchiveCursor
		if err := json.Unmarshal([]byte(cursor), &finalCur); err != nil {
			t.Fatalf("decode final cursor: %v", err)
		}
		if finalCur.Scan != nil {
			t.Fatalf("expected final cursor Scan to be cleared, got %+v", finalCur.Scan)
		}
		if !finalCur.Since.Equal(base.Add(7 * time.Second)) {
			t.Fatalf("final cursor Since = %s, want %s", finalCur.Since, base.Add(7*time.Second))
		}
	})
}

func TestArchiveChangesSaturatedOverlapWindowAdvancesWithoutDeadlock(t *testing.T) {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	// 120 threads all inside a 30-second window (shorter than archiveSearchOverlap),
	// followed by 10 threads 90 seconds later. Call 1 (limit=100) fills page 1 with
	// already-seen threads inside the overlap window; Call 2 must advance past page 1
	// rather than looping on seen overlap entries.
	var threads []*fakeSearchThread
	for i := 1; i <= 120; i++ {
		at := base.Add(time.Duration(i/4) * time.Second)
		threads = append(threads, &fakeSearchThread{
			repo:    "example-org/example-repo",
			number:  i,
			updated: at,
			title:   fmt.Sprintf("Burst %d", i),
			body:    fmt.Sprintf("burst %d", i),
		})
	}
	for i := 121; i <= 130; i++ {
		at := base.Add(time.Duration(90+i-121) * time.Second)
		threads = append(threads, &fakeSearchThread{
			repo:    "example-org/example-repo",
			number:  i,
			updated: at,
			title:   fmt.Sprintf("Later %d", i),
			body:    fmt.Sprintf("later %d", i),
		})
	}

	srv := newFakeSearchServer(threads...)
	a := NewArchive(srv.request(), func() bool { return false }, func() bool { return false }, ArchiveListPages, ArchiveForget)

	cursor := encode(ArchiveCursor{Since: base})
	archived := map[string]int{}
	for step := 0; step < 10; step++ {
		batches, next, more, err := a.Changes(t.Context(), cursor, 100, "me")
		if err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		for _, b := range batches {
			archived[string(b.Chat.ID)]++
		}
		cursor = next
		if !more {
			break
		}
	}

	if len(archived) != 130 {
		t.Fatalf("archived %d threads, want 130", len(archived))
	}
	for i := 1; i <= 130; i++ {
		tid := ThreadID("example-org/example-repo", i)
		if srv.commentFetches[tid] != 1 {
			t.Fatalf("thread %s comments fetched %d times, want 1", tid, srv.commentFetches[tid])
		}
	}

	// Once Since advances past base+90s, old base..base+30s entries must be pruned from Overlap.
	var finalCur ArchiveCursor
	if err := json.Unmarshal([]byte(cursor), &finalCur); err != nil {
		t.Fatalf("decode final cursor: %v", err)
	}
	if !finalCur.Since.Equal(base.Add(99 * time.Second)) {
		t.Fatalf("final Since = %s, want %s", finalCur.Since, base.Add(99*time.Second))
	}
	for tid, at := range finalCur.Overlap {
		if at.Before(finalCur.Since.Add(-archiveSearchOverlap)) || !at.Before(finalCur.Since) {
			t.Fatalf("unexpected overlap entry retained after catch-up: %s @ %s (Since=%s)", tid, at, finalCur.Since)
		}
	}
}

func TestArchiveOverlapPruningAndWindowCap(t *testing.T) {
	since := time.Date(2026, 11, 1, 10, 5, 0, 0, time.UTC)
	cur := ArchiveCursor{
		Since:   since,
		Overlap: map[string]time.Time{},
	}
	// Populate more than ArchiveSearchWindow entries inside the overlap window,
	// plus one stale entry outside the window and one entry at cur.Since.
	cur.Overlap["example-org/example-repo#stale"] = since.Add(-archiveSearchOverlap - time.Second)
	for i := 1; i <= ArchiveSearchWindow+25; i++ {
		cur.Overlap[ThreadID("example-org/example-repo", i)] = since.Add(-time.Duration(ArchiveSearchWindow+26-i) * time.Millisecond)
	}
	cur.Overlap["example-org/example-repo#99999"] = since

	pruneArchiveOverlap(&cur, false)
	if _, ok := cur.Overlap["example-org/example-repo#stale"]; ok {
		t.Fatal("stale overlap entry was not pruned")
	}
	if len(cur.Overlap) != ArchiveSearchWindow {
		t.Fatalf("overlap length = %d, want %d", len(cur.Overlap), ArchiveSearchWindow)
	}
	if _, ok := cur.Overlap["example-org/example-repo#99999"]; !ok {
		t.Fatal("newest at-Since entry should be retained when clearAtSince=false")
	}
	if _, ok := cur.Overlap["example-org/example-repo#1"]; ok {
		t.Fatal("oldest overflow entry should have been trimmed")
	}

	pruneArchiveOverlap(&cur, true)
	if _, ok := cur.Overlap["example-org/example-repo#99999"]; ok {
		t.Fatal("at-Since entry should be cleared when clearAtSince=true")
	}
}
