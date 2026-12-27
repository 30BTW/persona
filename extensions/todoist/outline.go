package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
)

// Project details, descriptions, labels and assignee data do not belong
// in the tree. The same projection is used to check repeat page reads.
type outlineTask struct {
	ID        string           `json:"id"`
	Project   string           `json:"project_id"`
	Parent    string           `json:"parent_id"`
	Section   string           `json:"section_id"`
	Content   string           `json:"content"`
	OrderKey  string           `json:"order_key"`
	Order     int              `json:"child_order"`
	Priority  int              `json:"priority"`
	Due       *dueDate         `json:"due"`
	Deadline  *outlineDeadline `json:"deadline"`
	Duration  *duration        `json:"duration"`
	Deleted   bool             `json:"is_deleted"`
	Checked   bool             `json:"checked"`
	Completed string           `json:"completed_at"`
}

type outlineDeadline struct {
	Date string `json:"date"`
}

type outlineQuery struct {
	Project  string `json:"project_id"`
	Root     string `json:"root_id,omitempty"`
	View     string `json:"view"`
	Limit    int    `json:"limit"`
	Offset   int    `json:"offset"`
	Revision string `json:"revision"`
}

type outlineWork struct {
	Leaves         int   `json:"leaf_tasks"`
	Minutes        int64 `json:"estimated_minutes"`
	Days           int64 `json:"estimated_days"`
	Unknown        int   `json:"leaves_without_usable_estimate"`
	SkippedParents int   `json:"excluded_parent_estimates"`
}

func (w *outlineWork) include(other outlineWork) {
	w.Leaves += other.Leaves
	w.Minutes += other.Minutes
	w.Days += other.Days
	w.Unknown += other.Unknown
	w.SkippedParents += other.SkippedParents
}

type outlineTotal struct {
	Active    int         `json:"active"`
	Roots     int         `json:"roots"`
	Detached  int         `json:"missing_parents"`
	Overdue   int         `json:"past_due_day"`
	Undated   int         `json:"without_due"`
	Recurring int         `json:"recurring"`
	Review    int         `json:"needs_review"`
	Work      outlineWork `json:"work"`
}

type outlineDate struct {
	Task string `json:"task_id"`
	Kind string `json:"kind"`
	Date string `json:"date"`
}

type outlineRow struct {
	ID          string       `json:"id"`
	Parent      string       `json:"parent_id,omitempty"`
	Depth       int          `json:"depth"`
	Title       string       `json:"title"`
	Priority    int          `json:"priority"`
	Day         string       `json:"due_day,omitempty"`
	Clock       string       `json:"due_time,omitempty"`
	Deadline    string       `json:"deadline,omitempty"`
	Recurring   bool         `json:"recurring,omitempty"`
	Children    int          `json:"active_children"`
	Descendants int          `json:"active_descendants"`
	Ancestor    *outlineDate `json:"earliest_ancestor_date,omitempty"`
	Review      []string     `json:"review,omitempty"`
	Work        outlineWork  `json:"subtree_work"`
}

type outlineReport struct {
	Project  string       `json:"project_id"`
	Root     string       `json:"root_id,omitempty"`
	View     string       `json:"view"`
	Today    string       `json:"today"`
	Zone     string       `json:"time_zone"`
	Total    outlineTotal `json:"totals"`
	Rows     []outlineRow `json:"rows"`
	Matches  int          `json:"matches"`
	Next     int          `json:"next_offset,omitempty"`
	Revision string       `json:"revision"`
}

var (
	errOutlineRoot  = errors.New("choose an active task from this Todoist project")
	errOutlineData  = errors.New("cannot determine a consistent active Todoist hierarchy")
	errOutlineStale = errors.New("the Todoist selection or project changed, restart the outline")
	errOutlineSize  = errors.New("this project exceeds the complete outline limit of six pages of 50 active tasks")
)

type outlineNode struct {
	item     outlineTask
	children []*outlineNode
	detached bool
	visited  bool
}

func compareSiblings(a, b *outlineNode) int {
	x, y := a.item, b.item
	return cmp.Or(strings.Compare(x.Section, y.Section), strings.Compare(x.OrderKey, y.OrderKey),
		cmp.Compare(x.Order, y.Order), strings.Compare(x.ID, y.ID))
}

// Link before filtering by branch, date or row kind. A missing parent
// remains an explicit finding, never an invented completed task.
func outlineRoots(items []outlineTask, q outlineQuery) ([]*outlineNode, error) {
	if len(items) > outlineMaxTasks {
		return nil, errOutlineSize
	}
	index := make(map[string]*outlineNode, len(items))
	for _, t := range items {
		if validID(t.ID) != nil || index[t.ID] != nil || t.Project != q.Project ||
			t.Parent != "" && validID(t.Parent) != nil || t.Checked || t.Deleted || t.Completed != "" ||
			t.Priority < 1 || t.Priority > 4 || sanitizeOneLine(t.Content) == "" {
			return nil, errOutlineData
		}
		index[t.ID] = &outlineNode{item: t}
	}
	roots := make([]*outlineNode, 0)
	for _, n := range index {
		if parent := index[n.item.Parent]; parent != nil {
			parent.children = append(parent.children, n)
		} else {
			n.detached = n.item.Parent != ""
			roots = append(roots, n)
		}
	}
	// Each task has at most one parent. A cycle therefore has no path
	// from any root. Validate even components outside a focused subtree.
	stack := slices.Clone(roots)
	reached := 0
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.visited {
			return nil, errOutlineData
		}
		n.visited = true
		reached++
		slices.SortFunc(n.children, compareSiblings)
		stack = append(stack, n.children...)
	}
	if reached != len(index) {
		return nil, errOutlineData
	}
	if q.Root != "" {
		if index[q.Root] == nil {
			return nil, errOutlineRoot
		}
		return []*outlineNode{index[q.Root]}, nil
	}
	slices.SortFunc(roots, compareSiblings)
	return roots, nil
}

func (r *outlineRow) estimate(value *duration) {
	known := value != nil && value.Amount >= 1 && value.Amount <= math.MaxInt32 && (value.Unit == "day" || value.Unit == "minute")
	if value != nil && !known {
		r.Review = append(r.Review, "invalid_duration")
	}
	if r.Children != 0 {
		if value != nil {
			r.Work.SkippedParents++
		}
		return
	}
	r.Work.Leaves = 1
	switch {
	case !known:
		r.Work.Unknown = 1
	case value.Unit == "day":
		r.Work.Days = int64(value.Amount)
	default:
		r.Work.Minutes = int64(value.Amount)
	}
}

// Compare calendar days. An untimed parent does not imply midnight, and
// two tasks on the same day do not imply a particular completion order.
func (r *outlineRow) dates(t outlineTask, now time.Time, totals *outlineTotal) *outlineDate {
	r.Day, r.Clock = t.Due.localDay(now.Location())
	if t.Due == nil {
		totals.Undated++
	} else {
		if t.Due.IsRecurring {
			r.Recurring = true
			totals.Recurring++
		}
		if r.Day == "" || strings.HasPrefix(r.Day, "0000-") {
			r.Day, r.Clock = "", ""
			r.Review = append(r.Review, "invalid_due")
		} else if r.Day < now.Format(time.DateOnly) {
			totals.Overdue++
		}
	}
	if t.Deadline != nil {
		if date, err := time.Parse(time.DateOnly, t.Deadline.Date); err != nil || date.Year() < 1 {
			r.Review = append(r.Review, "invalid_deadline")
		} else {
			r.Deadline = t.Deadline.Date
		}
	}
	if r.Deadline != "" && r.Day > r.Deadline {
		r.Review = append(r.Review, "due_after_deadline")
	}
	earliest := r.Ancestor
	if earliest != nil {
		if r.Day > earliest.Date {
			r.Review = append(r.Review, "due_after_ancestor")
		}
		if r.Deadline > earliest.Date {
			r.Review = append(r.Review, "deadline_after_ancestor")
		}
	}
	if r.Day != "" && (earliest == nil || r.Day < earliest.Date) {
		earliest = &outlineDate{Task: r.ID, Kind: "due", Date: r.Day}
	}
	if r.Deadline != "" && (earliest == nil || r.Deadline <= earliest.Date) {
		earliest = &outlineDate{Task: r.ID, Kind: "deadline", Date: r.Deadline}
	}
	return earliest
}

func (r *outlineReport) visit(n *outlineNode, parent string, depth int, ancestor *outlineDate, now time.Time) outlineRow {
	t := n.item
	row := outlineRow{ID: t.ID, Parent: parent, Depth: depth, Title: clipText(sanitizeOneLine(t.Content), 200),
		Children: len(n.children), Priority: flipPriority(t.Priority), Ancestor: ancestor}
	if n.detached {
		row.Review = append(row.Review, "missing_parent")
		r.Total.Detached++
	}
	next := row.dates(t, now, &r.Total)
	row.estimate(t.Duration)
	r.Total.Active++
	if len(row.Review) > 0 {
		r.Total.Review++
	}
	position := len(r.Rows)
	r.Rows = append(r.Rows, row)
	for _, child := range n.children {
		nested := r.visit(child, row.ID, depth+1, next, now)
		row.Work.include(nested.Work)
		row.Descendants += nested.Descendants + 1
	}
	r.Rows[position] = row
	return row
}

func buildOutline(items []outlineTask, q outlineQuery, now time.Time) (outlineReport, error) {
	roots, err := outlineRoots(items, q)
	if err != nil {
		return outlineReport{}, err
	}
	r := outlineReport{Project: q.Project, Root: q.Root, View: q.View, Today: now.Format(time.DateOnly), Zone: now.Location().String(),
		Total: outlineTotal{Roots: len(roots)}, Rows: []outlineRow{}}
	for _, root := range roots {
		row := r.visit(root, "", 0, nil, now)
		r.Total.Work.include(row.Work)
	}
	// Bind a continuation to the complete visible branch and reporting
	// day before applying a view filter. Service page order is immaterial.
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(r); err != nil {
		return outlineReport{}, errOutlineData
	}
	r.Revision = hex.EncodeToString(hash.Sum(nil))
	if q.Revision != "" && q.Revision != r.Revision {
		return outlineReport{}, errOutlineStale
	}
	switch q.View {
	case "tree":
	case "review":
		r.Rows = slices.DeleteFunc(r.Rows, func(row outlineRow) bool { return len(row.Review) == 0 })
	case "leaves":
		r.Rows = slices.DeleteFunc(r.Rows, func(row outlineRow) bool { return row.Children > 0 })
		slices.SortFunc(r.Rows, func(a, b outlineRow) int {
			return cmp.Or(strings.Compare(cmp.Or(a.Day, "~"), cmp.Or(b.Day, "~")),
				cmp.Compare(a.Priority, b.Priority), strings.Compare(a.ID, b.ID))
		})
	default:
		return outlineReport{}, errOutlineInput
	}
	r.Matches = len(r.Rows)
	if q.Limit < 1 || q.Limit > 20 || q.Offset < 0 || q.Offset != 0 && (q.Offset >= r.Matches || q.Revision == "") {
		return outlineReport{}, errOutlineInput
	}
	end := min(q.Offset+q.Limit, r.Matches)
	r.Rows = r.Rows[q.Offset:end]
	if end < r.Matches {
		r.Next = end
	}
	return r, nil
}
