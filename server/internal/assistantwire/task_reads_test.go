package assistantwire

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestReadTaskPageFiltersCorePhases(t *testing.T) {
	for _, tc := range []struct {
		filter TaskListFilter
		phases []CoreTaskPhase
	}{
		{TaskListFilterAll, CoreTaskPhases},
		{TaskListFilterActive, []CoreTaskPhase{
			CoreTaskPhaseIdle, CoreTaskPhaseWorking, CoreTaskPhaseWaiting, CoreTaskPhaseNeedsYou, CoreTaskPhasePendingReview,
		}},
		{TaskListFilterNeedsYou, []CoreTaskPhase{CoreTaskPhaseNeedsYou, CoreTaskPhasePendingReview}},
		{TaskListFilterClosed, []CoreTaskPhase{CoreTaskPhaseDone, CoreTaskPhaseCancelled}},
	} {
		page, err := ReadTaskPage(url.Values{"filter": {string(tc.filter)}})
		if err != nil {
			t.Fatalf("parse filter %q: %v", tc.filter, err)
		}
		for _, phase := range CoreTaskPhases {
			if want := slices.Contains(tc.phases, phase); page.Matches(phase) != want {
				t.Errorf("filter %q matching %q: want %t", tc.filter, phase, want)
			}
		}
	}
}

func TestTaskPageErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		query url.Values
		code  string
	}{
		{url.Values{"filter": {"working"}}, "invalid_task_filter"},
		{url.Values{"filter": {" active "}}, "invalid_task_filter"},
		{url.Values{"cursor": {"invalid!"}}, "invalid_task_cursor"},
		{url.Values{"limit": {"201"}}, "invalid_task_limit"},
		{url.Values{"q": {strings.Repeat("任", 201)}}, "invalid_task_search"},
	} {
		if _, err := ReadTaskPage(tc.query); err == nil || TaskPageErrorCode(err) != tc.code {
			t.Errorf("parse %v: %v, want %s", tc.query, err, tc.code)
		}
	}
}

// The list's search (#24893): the words in the title or notes within the filter, case and edge spaces ignored, and a
// cursor that goes on only with the words it was made for.
func TestTaskPageSearch(t *testing.T) {
	page, err := ReadTaskPage(url.Values{"filter": {"active"}, "q": {"  ReLease "}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		phase        CoreTaskPhase
		title, notes string
		want         bool
	}{
		{CoreTaskPhaseIdle, "Plan the release", "", true},
		{CoreTaskPhaseWorking, "Tidy up", "Before the RELEASE day", true},
		{CoreTaskPhaseIdle, "Tidy up", "", false},
		{CoreTaskPhaseDone, "Plan the release", "", false},
	} {
		if got := page.Shows(tc.phase, tc.title, tc.notes); got != tc.want {
			t.Errorf("Shows(%s, %q, %q) = %t", tc.phase, tc.title, tc.notes, got)
		}
	}
	if all, _ := ReadTaskPage(url.Values{"q": {"   "}}); !all.Shows(CoreTaskPhaseDone, "Anything", "") {
		t.Error("blank words searched")
	}
	if long, err := ReadTaskPage(url.Values{"q": {strings.Repeat("任", 200)}}); err != nil || long.words == "" {
		t.Errorf("200 characters refused: %v", err)
	}

	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	rows := []TaskSummary{{ID: "a", Manager: "m", UpdatedAt: now}, {ID: "b", Manager: "m", UpdatedAt: now.Add(-time.Hour)}}
	cursor := func(q string) string {
		p, err := ReadTaskPage(url.Values{"q": {q}, "limit": {"1"}})
		if err != nil {
			t.Fatal(err)
		}
		_, next := p.Slice(slices.Clone(rows), false)
		if next == "" {
			t.Fatalf("q %q: no cursor", q)
		}
		return string(next)
	}
	searched, plain := cursor("release"), cursor("")
	for _, tc := range []struct {
		q, cursor string
		ok        bool
	}{
		{" RELEASE", searched, true},
		{"", plain, true},
		{"other", searched, false},
		{"", searched, false},
		{"release", plain, false},
	} {
		_, err := ReadTaskPage(url.Values{"q": {tc.q}, "cursor": {tc.cursor}})
		if tc.ok != (err == nil) || err != nil && TaskPageErrorCode(err) != "invalid_task_cursor" {
			t.Errorf("q %q with that cursor: %v, want accepted %t", tc.q, err, tc.ok)
		}
	}
}

// The include=owner_rows opt-in (#34745 W2-S4, owner option A): closed value
// set, a separate cache key, and cursors that never mix the two projections.
func TestTaskPageOwnerRowsInclude(t *testing.T) {
	def, err := ReadTaskPage(url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if def.OwnerRows() || def.CacheKey() != "" {
		t.Fatalf("default page: owner=%v cacheKey=%q", def.OwnerRows(), def.CacheKey())
	}
	on, err := ReadTaskPage(url.Values{"include": {"owner_rows"}})
	if err != nil {
		t.Fatal(err)
	}
	if !on.OwnerRows() || on.CacheKey() != TaskIncludeOwnerRows {
		t.Fatalf("owner page: owner=%v cacheKey=%q", on.OwnerRows(), on.CacheKey())
	}
	if spaced, err := ReadTaskPage(url.Values{"include": {" owner_rows "}}); err != nil || !spaced.OwnerRows() {
		t.Fatalf("trimmed include: %v %v", spaced, err)
	}
	if repeated, err := ReadTaskPage(url.Values{"include": {"owner_rows,owner_rows"}}); err != nil || !repeated.OwnerRows() {
		t.Fatalf("repeated include token: %v %v", repeated, err)
	}
	for _, raw := range []string{"ledger", "owner_rows,ledger", "LEDGER", "owner"} {
		if _, err := ReadTaskPage(url.Values{"include": {raw}}); err == nil || TaskPageErrorCode(err) != "invalid_task_include" {
			t.Errorf("include=%q: err=%v, want invalid_task_include", raw, err)
		}
	}

	if OwnerRowsEnabled(context.Background()) {
		t.Error("bare context must not enable owner rows")
	}
	if !OwnerRowsEnabled(WithOwnerRows(context.Background(), true)) {
		t.Error("WithOwnerRows(true) must enable")
	}
	if OwnerRowsEnabled(WithOwnerRows(context.Background(), false)) {
		t.Error("WithOwnerRows(false) must leave the value absent")
	}

	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	rows := []TaskSummary{{ID: "a", Manager: "m", UpdatedAt: now}}
	makeCursor := func(page TaskPage) string {
		_, next := page.Slice(slices.Clone(rows), true)
		if next == "" {
			t.Fatal("expected cursor")
		}
		return string(next)
	}
	ownerCursor := makeCursor(on)
	defaultCursor := makeCursor(def)
	if _, err := ReadTaskPage(url.Values{"include": {"owner_rows"}, "cursor": {ownerCursor}}); err != nil {
		t.Errorf("owner cursor on owner page: %v", err)
	}
	if _, err := ReadTaskPage(url.Values{"cursor": {ownerCursor}}); err == nil || TaskPageErrorCode(err) != "invalid_task_cursor" {
		t.Errorf("owner cursor on default page: err=%v, want invalid_task_cursor", err)
	}
	if _, err := ReadTaskPage(url.Values{"include": {"owner_rows"}, "cursor": {defaultCursor}}); err == nil || TaskPageErrorCode(err) != "invalid_task_cursor" {
		t.Errorf("default cursor on owner page: err=%v, want invalid_task_cursor", err)
	}
}

func TestTaskPagePlanningScopes(t *testing.T) {
	rows := []TaskSummary{{ID: "task", Manager: "assistant", UpdatedAt: time.Unix(1, 0).UTC()}}
	for _, include := range []string{"", "owner_rows", "planning", "owner_rows,planning"} {
		query := url.Values{"include": {include}}
		page, err := ReadTaskPage(query)
		if err != nil || page.Planning() != strings.Contains(include, "planning") || page.OwnerRows() != strings.Contains(include, "owner_rows") ||
			page.BaseCacheKey() != strings.ReplaceAll(include, ",", "/") || page.NeedsColdDetails() != page.Planning() {
			t.Fatalf("include=%q: %+v, %v", include, page, err)
		}
		_, cursor := page.WithSnapshot("pin").Slice(rows, true)
		for _, other := range []string{"", "owner_rows", "planning", " planning , owner_rows "} {
			read, err := ReadTaskPage(url.Values{"include": {other}, "cursor": {cursor.String()}})
			same := strings.Contains(other, "owner_rows") == page.OwnerRows() && strings.Contains(other, "planning") == page.Planning()
			if same && (err != nil || read.CursorSnapshot() != "pin" || read.CacheKey() != page.CacheKey()) ||
				!same && (err == nil || TaskPageErrorCode(err) != "invalid_task_cursor") {
				t.Errorf("cursor %q -> %q: %v", include, other, err)
			}
		}
	}
	if _, err := ReadTaskPage(url.Values{"include": {"planning,other"}}); err == nil || TaskPageErrorCode(err) != "invalid_task_include" {
		t.Fatalf("unknown include: %v", err)
	}
}

// Partition a stream with equal timestamps and overlapping task IDs at
// arbitrary manager boundaries. No continuation may repeat or skip a key.
func TestPlanningCursorProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 100).Draw(rt, "rows")
		limit := rapid.IntRange(1, 200).Draw(rt, "limit")
		width := rapid.IntRange(1, n).Draw(rt, "manager prefix")
		plan := &TaskPlanning{After: []TaskID{}, Agents: []TaskPlanningAgent{}, PrerequisiteBlockers: []TaskPrerequisiteID{}, DependenciesComplete: true}
		rows := make([]TaskSummary, n)
		for i := range rows {
			rows[i] = TaskSummary{ID: TaskID(strconv.Itoa(i / 2)), Manager: TaskManagerID(strconv.Itoa(i % 2)), Phase: CoreTaskPhaseDone,
				UpdatedAt: time.Unix(int64(n-i/2), 0).UTC(), Planning: plan}
		}
		q := url.Values{"include": {"planning"}, "limit": {strconv.Itoa(limit)}}
		for seen := 0; seen < n; {
			page, err := ReadTaskPage(q)
			if err != nil {
				rt.Fatal(err)
			}
			more := seen+width < n
			if more {
				page = page.Through(rows[seen+width-1])
			}
			got, cursor, err := page.ListPage(slices.Clone(rows), more)
			end := min(n, seen+width, seen+limit)
			if err != nil || !slices.Equal(got, rows[seen:end]) || (cursor == "") != (end == n) {
				rt.Fatalf("window %d..%d returned %d rows, cursor %q: %v", seen, end, len(got), cursor, err)
			}
			q.Set("cursor", cursor.String())
			seen = end
		}
	})
}
