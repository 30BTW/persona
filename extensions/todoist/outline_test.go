package main

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
	_ "time/tzdata"
)

func outlineNow(t *testing.T) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2027, 1, 15, 12, 0, 0, 0, loc)
}

func outlineFixture() []outlineTask {
	return []outlineTask{
		{ID: "root", Project: "p", Content: "Release", Priority: 2, OrderKey: "a", Due: &dueDate{Date: "2027-01-17"}, Duration: &duration{Amount: 5, Unit: "day"}},
		{ID: "other", Project: "p", Content: "Separate", Priority: 4, OrderKey: "b", Duration: &duration{Amount: 30, Unit: "minute"}},
		{ID: "branch", Project: "p", Parent: "root", Content: "Prepare", Priority: 2, OrderKey: "b", Deadline: &outlineDeadline{Date: "2027-01-16"}, Duration: &duration{Amount: 90, Unit: "minute"}},
		{ID: "first", Project: "p", Parent: "root", Content: "Outline", Priority: 4, OrderKey: "a", Due: &dueDate{Date: "2027-01-15T01:30:00Z"}, Duration: &duration{Amount: 45, Unit: "minute"}},
		{ID: "last", Project: "p", Parent: "branch", Content: "Review", Priority: 1, OrderKey: "c", Due: &dueDate{Date: "2027-01-18", IsRecurring: true}},
		{ID: "writing", Project: "p", Parent: "branch", Content: "Draft", Priority: 3, OrderKey: "a", Due: &dueDate{Date: "2027-01-15T14:00:00"}, Duration: &duration{Amount: 2, Unit: "day"}},
		{ID: "detached", Project: "p", Parent: "absent", Content: "Find parent", Priority: 1, OrderKey: "c", Duration: &duration{Amount: 25, Unit: "minute"}},
	}
}

func reportIDs(rows []outlineRow) []string {
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func mustOutline(t *testing.T, items []outlineTask, q outlineQuery) outlineReport {
	t.Helper()
	r, err := buildOutline(items, q, outlineNow(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOutlineUsesLeafEstimatesAndStableParentOrder(t *testing.T) {
	items := outlineFixture()
	q := outlineQuery{Project: "p", View: "tree", Limit: 20}
	r := mustOutline(t, items, q)
	if !slices.Equal(reportIDs(r.Rows), []string{"root", "first", "branch", "writing", "last", "other", "detached"}) ||
		len(r.Revision) != 64 || r.Total.Active != 7 || r.Total.Roots != 3 || r.Total.Detached != 1 ||
		r.Total.Overdue != 1 || r.Total.Recurring != 1 || r.Total.Review != 2 || r.Total.Undated != 3 {
		t.Fatalf("tree shape: %+v", r)
	}
	want := outlineWork{Leaves: 5, Minutes: 100, Days: 2, Unknown: 1, SkippedParents: 2}
	if r.Total.Work != want || r.Rows[0].Work != (outlineWork{Leaves: 3, Minutes: 45, Days: 2, Unknown: 1, SkippedParents: 2}) ||
		r.Rows[0].Children != 2 || r.Rows[0].Descendants != 4 || r.Rows[4].Depth != 2 || r.Rows[4].Parent != "branch" {
		t.Fatalf("double-counted estimate or wrong depth: %+v", r)
	}
	if r.Rows[1].Day != "2027-01-14" || r.Rows[1].Clock != "17:30" || r.Rows[1].Priority != 1 ||
		r.Rows[3].Day != "2027-01-15" || r.Rows[3].Clock != "14:00" || r.Zone != "America/Los_Angeles" {
		t.Fatalf("wrong due date or priority: %+v", r.Rows)
	}
	if !slices.Contains(r.Rows[4].Review, "due_after_ancestor") || r.Rows[4].Ancestor == nil ||
		r.Rows[4].Ancestor.Task != "branch" || r.Rows[4].Ancestor.Kind != "deadline" || r.Rows[4].Ancestor.Date != "2027-01-16" ||
		!slices.Contains(r.Rows[6].Review, "missing_parent") {
		t.Fatal(r.Rows)
	}
	slices.Reverse(items)
	if reversed := mustOutline(t, items, q); !reflect.DeepEqual(reversed, r) {
		t.Fatal("server ordering changed the outline")
	}
}

func TestOutlineOtherViewsPreserveCountsAndFocusScope(t *testing.T) {
	items := outlineFixture()
	q := outlineQuery{Project: "p", View: "leaves", Limit: 20}
	leaves := mustOutline(t, items, q)
	if leaves.Matches != 5 || leaves.Rows[0].ID != "first" || leaves.Rows[1].ID != "writing" ||
		leaves.Rows[2].ID != "last" || leaves.Rows[3].ID != "other" || leaves.Rows[4].ID != "detached" {
		t.Fatal(leaves.Rows)
	}
	for _, row := range leaves.Rows {
		if row.Children != 0 {
			t.Fatal("container appeared as a leaf", row)
		}
	}
	q.View = "review"
	review := mustOutline(t, items, q)
	if !slices.Equal(reportIDs(review.Rows), []string{"last", "detached"}) || review.Total != leaves.Total || review.Revision == leaves.Revision {
		t.Fatal("filtered away totals or shared continuation", review)
	}
	q.Root, q.View = "branch", "tree"
	branch := mustOutline(t, items, q)
	if !slices.Equal(reportIDs(branch.Rows), []string{"branch", "writing", "last"}) || branch.Rows[0].Parent != "" ||
		branch.Rows[0].Depth != 0 || branch.Rows[0].Ancestor != nil || branch.Total.Roots != 1 ||
		branch.Total.Work != (outlineWork{Leaves: 2, Days: 2, Unknown: 1, SkippedParents: 1}) {
		t.Fatal(branch)
	}
	q.Root = "missing"
	if _, err := buildOutline(items, q, outlineNow(t)); !errors.Is(err, errOutlineRoot) {
		t.Fatal(err)
	}
}

func TestOutlineDatesRemainDistinctAndFlagUnusableInputs(t *testing.T) {
	items := []outlineTask{
		{ID: "p1", Project: "p", Priority: 1, Content: "Root", Due: &dueDate{Date: "2027-01-15"}},
		{ID: "p2", Project: "p", Priority: 1, Content: "Branch", Parent: "p1", Due: &dueDate{Date: "2027-01-19"}, Deadline: &outlineDeadline{Date: "2027-01-18"}},
		{ID: "p3", Project: "p", Priority: 1, Content: "Leaf", Parent: "p2", Due: &dueDate{Date: "2027-01-16"}, Duration: &duration{Amount: 1, Unit: "fortnight"}},
		{ID: "p4", Project: "p", Priority: 1, Content: "Broken dates", Due: &dueDate{Date: "bad"}, Deadline: &outlineDeadline{Date: "2027-02-30"}},
	}
	r := mustOutline(t, items, outlineQuery{Project: "p", View: "tree", Limit: 20})
	if !slices.Contains(r.Rows[1].Review, "due_after_deadline") || !slices.Contains(r.Rows[1].Review, "deadline_after_ancestor") ||
		!slices.Contains(r.Rows[2].Review, "due_after_ancestor") || r.Rows[2].Ancestor.Task != "p1" ||
		!slices.Contains(r.Rows[2].Review, "invalid_duration") || !slices.Contains(r.Rows[3].Review, "invalid_deadline") ||
		!slices.Contains(r.Rows[3].Review, "invalid_due") || r.Total.Work.Unknown != 2 ||
		r.Total.Review != 3 || r.Total.Overdue != 0 || r.Total.Undated != 0 {
		t.Fatalf("wrong review scope: %+v", r)
	}
}

func TestOutlineDoesNotAllowCyclesIncludingDisconnectedComponents(t *testing.T) {
	for _, change := range []func([]outlineTask){
		func(a []outlineTask) { a[0].Parent = "root" }, func(a []outlineTask) { a[0].Parent = "last" },
		func(a []outlineTask) { a[0].ID = a[1].ID }, func(a []outlineTask) { a[0].Project = "p2" },
		func(a []outlineTask) { a[0].Checked = true }, func(a []outlineTask) { a[0].Deleted = true },
		func(a []outlineTask) { a[0].Completed = "2027-01-01T00:00:00Z" },
	} {
		tasks := outlineFixture()
		change(tasks)
		if r, err := buildOutline(tasks, outlineQuery{Project: "p", Root: "other", View: "tree", Limit: 10}, outlineNow(t)); err == nil || len(r.Rows) > 0 {
			t.Fatal("bad project produced a partial branch", r)
		}
	}
}

func TestOutlineDeepestBoundedChainAndLargeMinuteTotals(t *testing.T) {
	tasks := make([]outlineTask, outlineMaxTasks)
	for i := range tasks {
		id := fmt.Sprint(i + 1)
		parent := ""
		if i > 0 {
			parent = tasks[i-1].ID
		}
		tasks[i] = outlineTask{ID: id, Project: "p", Parent: parent, Content: "action", Priority: 2,
			Duration: &duration{Amount: 2147483647, Unit: "minute"}}
	}
	q := outlineQuery{Project: "p", View: "leaves", Limit: 10}
	r := mustOutline(t, tasks, q)
	if r.Matches != 1 || r.Rows[0].Depth != len(tasks)-1 || r.Total.Work.Minutes != 2147483647 || r.Total.Work.SkippedParents != len(tasks)-1 {
		t.Fatal(r)
	}
	for i := range tasks {
		tasks[i].Parent = ""
	}
	r = mustOutline(t, tasks, q)
	if r.Total.Work.Minutes != int64(len(tasks))*2147483647 || r.Next != 10 || r.Matches != len(tasks) {
		t.Fatal(r)
	}
}
