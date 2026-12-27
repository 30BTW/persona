package main

import "time"

// Task IDs and project IDs are opaque strings in Todoist's current API, not numbers.
type task struct {
	ID          string    `json:"id"`
	Content     string    `json:"content"`
	Description string    `json:"description"`
	ProjectID   string    `json:"project_id"`
	SectionID   string    `json:"section_id"`
	ParentID    string    `json:"parent_id"`
	Labels      []string  `json:"labels"`
	Priority    int       `json:"priority"`
	Due         *dueDate  `json:"due"`
	Duration    *duration `json:"duration"`
	AddedAt     string    `json:"added_at"`
	CompletedAt string    `json:"completed_at"`
	ChildOrder  int       `json:"child_order"`
}

// dueDate is the API v1 due object. Date is a full day ("2016-12-01"), a floating wall time in the
// user's zone ("2016-12-01T12:00:00[.ffffff]") or a fixed time stored in UTC ("2016-12-06T13:00:00[.ffffff]Z").
type dueDate struct {
	Date        string `json:"date"`
	String      string `json:"string"`
	IsRecurring bool   `json:"is_recurring"`
	Timezone    string `json:"timezone"`
}

// localDay returns the due day (YYYY-MM-DD) and, for timed dues, the wall clock (HH:MM) in loc.
// Both are empty when there is no due date or Todoist sent a form this version does not know.
func (d *dueDate) localDay(loc *time.Location) (day, clock string) {
	if d == nil {
		return "", ""
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.DateOnly, d.Date); err == nil {
		return t.Format(time.DateOnly), ""
	}
	if t, err := time.Parse(time.RFC3339Nano, d.Date); err == nil {
		t = t.In(loc)
		return t.Format(time.DateOnly), t.Format("15:04")
	}
	if t, err := time.Parse("2006-01-02T15:04:05.999999999", d.Date); err == nil {
		return t.Format(time.DateOnly), t.Format("15:04")
	}
	return "", ""
}

// label is the due day and clock in loc for display; an unknown form is shown as Todoist sent it.
func (d *dueDate) label(loc *time.Location) string {
	day, clock := d.localDay(loc)
	if day == "" {
		return d.Date
	}
	if clock != "" {
		return day + " " + clock
	}
	return day
}

type duration struct {
	Amount int    `json:"amount"`
	Unit   string `json:"unit"`
}

type project struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parent_id"`
	Inbox    bool   `json:"inbox_project"`
}

type section struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
}

type label struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type contextData struct {
	Projects map[string]project
	Sections map[string]section
	Labels   map[string]label
}

// taskPatch distinguishes omitted (leave unchanged) from explicitly supplied fields.
// The zero value changes nothing; validatePatch requires at least one supplied field.
type taskPatch struct {
	Content     *string   `json:"content,omitempty"`
	Description *string   `json:"description,omitempty"`
	Priority    *int      `json:"priority,omitempty"`
	DueString   *string   `json:"due_string,omitempty"`
	DueDate     *string   `json:"due_date,omitempty"`
	DueDatetime *string   `json:"due_datetime,omitempty"`
	Labels      *[]string `json:"labels,omitempty"`
	ProjectID   *string   `json:"project_id,omitempty"`
	SectionID   *string   `json:"section_id,omitempty"`
}

func (p taskPatch) empty() bool {
	return p.Content == nil && p.Description == nil && p.Priority == nil && p.DueString == nil && p.DueDate == nil &&
		p.DueDatetime == nil && p.Labels == nil && p.ProjectID == nil && p.SectionID == nil
}

// Priority has two scales. The Todoist apps, and so this extension's tools, form and output, show P1 (highest) to P4
// (the default). The API counts the other way: 1 is normal and 4 is urgent. flipPriority converts a valid priority
// between the two in either direction; anything outside 1–4 is returned as it is.
func flipPriority(p int) int {
	if p < 1 || p > 4 {
		return p
	}
	return 5 - p
}

// request is the patch as Todoist takes it: the same fields with priority on the API's scale. The patch itself stays
// on the shown scale, which is what the confirmation and the write receipt record.
func (p taskPatch) request() taskPatch {
	if p.Priority != nil {
		p.Priority = new(flipPriority(*p.Priority))
	}
	return p
}
