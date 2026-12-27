package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const maxViewItems = 250

type pageState struct {
	View     string     `json:"v,omitempty"`
	Query    string     `json:"q,omitempty"`
	Pages    int        `json:"n,omitempty"`
	TaskID   string     `json:"t,omitempty"`
	Mode     string     `json:"m,omitempty"`
	CreateID string     `json:"c,omitempty"`
	Create   createArgs `json:"d,omitempty"`
}

func (a *app) state(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	var st pageState
	if r.State != "" {
		if len(r.State) > wire.StateMost || checkStrictJSONObject([]byte(r.State), wire.StateMost, true, false) != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if err := json.Unmarshal([]byte(r.State), &st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Pages < 0 || st.Pages > 5 || validText(st.Query, 200, false) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.TaskID != "" && validID(st.TaskID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" && validID(st.TaskID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.CreateID != "" && !validDraftID(st.CreateID) {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	v, err := a.page(ctx, r, st)
	return v, a.scrubFor(nil, err)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (result *wire.ActionResult, err error) {
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	switch r.Action {
	case "search":
		if err := validText(r.Values["q"], 200, false); err != nil {
			return nil, errors.New("search query is invalid or too long")
		}
		st.View, st.Query, st.Pages, st.Mode = "search", r.Values["q"], 0, "list"
		st.TaskID, st.Create = "", createArgs{}
	case "view":
		st.View, st.Pages, st.Mode = r.Values["view"], 0, "list"
		st.TaskID, st.Create = "", createArgs{}
	case "more":
		st.Pages = min(st.Pages+1, 5)
		st.Create = createArgs{}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.TaskID, st.Mode = r.Values["id"], "detail"
		st.CreateID, st.Create = randomID(), createArgs{}
	case "back":
		st.Mode, st.TaskID, st.Create = "list", "", createArgs{}
	case "create":
		st.Mode, st.CreateID, st.Create = "create", randomID(), createArgs{}
	case "submit-create":
		priority, err := strconv.Atoi(r.Values["priority"])
		if err != nil {
			return nil, errors.New("invalid priority")
		}
		in := createArgs{Content: r.Values["content"], Description: r.Values["description"], DueDate: r.Values["due_date"], ProjectID: r.Values["project_id"], Priority: priority}
		if raw := strings.TrimSpace(r.Values["labels"]); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if label := strings.TrimSpace(part); label != "" {
					in.Labels = append(in.Labels, label)
				}
			}
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Create, st.Mode = in, "review"
		if !validDraftID(st.CreateID) {
			st.CreateID = randomID()
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit")
		}
	case "confirm-create":
		if !validDraftID(st.CreateID) {
			return nil, errors.New("the create form expired; reopen it")
		}
		raw, _ := json.Marshal(st.Create)
		result, err := a.doAction(ctx, "ui-create:"+st.CreateID, "todoist_create", raw)
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		return &wire.ActionResult{Toast: result["text"].(string), Pop: true}, nil
	case "complete":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if !validDraftID(st.CreateID) {
			return nil, errors.New("the task view expired; reopen it")
		}
		result, err := a.doAction(ctx, "ui-complete:"+st.CreateID, "todoist_complete", []byte(`{"id":`+strconv.Quote(st.TaskID)+`}`))
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		return &wire.ActionResult{Toast: result["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, a.scrubFor(nil, err)
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c := a.api()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingToken}}}}}, nil
	}
	if c.err != nil {
		return nil, c.err
	}
	if st.Mode == "create" {
		st.Create = createArgs{}
		return a.createView(ctx, r, st)
	}
	if st.Mode == "review" {
		return a.reviewCreateView(ctx, r, st)
	}
	st.Create = createArgs{}
	now, err := timeInZone(r.TZ)
	if err != nil {
		return nil, err
	}
	if st.Mode == "detail" {
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		item, err := c.task(ctx, st.TaskID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		data, err := a.contextRead(ctx)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item, data, now.Location()), nil
	}
	switch st.View {
	case "today", "overdue", "upcoming", "all", "search":
	default:
		st.View = "today"
	}
	pages := maxTaskPages
	if st.View == "all" {
		pages = st.Pages + 1
	}
	items, incomplete, err := c.tasks(ctx, "", pages)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	filtered := filterTasks(items, st.View, st.Query, now)
	dedup := make([]task, 0, len(filtered))
	seen := map[string]bool{}
	seenKey := map[string]bool{}
	for _, item := range filtered {
		key := boundedKey("task-", item.ID)
		if seen[item.ID] || seenKey[key] {
			continue
		}
		seen[item.ID] = true
		seenKey[key] = true
		dedup = append(dedup, item)
	}
	// Filtered views page through matches, independently of the API cursor.
	showMore := len(items) >= 50*(st.Pages+1) && st.Pages < 5
	if st.View != "all" {
		dedup = dedup[min(st.Pages*50, len(dedup)):]
		showMore = len(dedup) > 50
	}
	dedup = dedup[:min(len(dedup), 50)]
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.today, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	choices := []wire.Choice{{Value: "today", Title: t.today}, {Value: "overdue", Title: t.overdue}, {Value: "upcoming", Title: t.upcoming}, {Value: "all", Title: t.all}}
	if st.View == "search" {
		choices = append(choices, wire.Choice{Value: "search", Title: t.search})
	}
	v.Filter = &wire.Filter{Name: "view", Title: t.tasks, Value: st.View, Choices: choices, Action: wire.Action{ID: "view"}}
	section := wire.Section{Title: fmt.Sprintf(t.tasks, len(dedup)), Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "create", CreateID: randomID()}), Title: t.create}},
	}}}
	if st.View != "all" && incomplete {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.incomplete})
	}
	for _, item := range dedup {
		section.Items = append(section.Items, taskRow(item, data, now.Location()))
	}
	if len(dedup) == 0 && (st.View == "all" || !incomplete) {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noTasks})
	}
	if showMore {
		section.More = &wire.More{Title: textsFor(r.Locale).more, Action: wire.Action{ID: "more"}}
	}
	v.Sections = []wire.Section{section}
	return v, nil
}

func timeInZone(zone string) (time.Time, error) {
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, errors.New("invalid time zone")
	}
	return time.Now().In(loc), nil
}

func taskTitle(item task) string {
	if title := clipText(sanitizeOneLine(item.Content), 2000); title != "" {
		return title
	}
	if id := clipText(sanitizeOneLine(item.ID), 2000); id != "" {
		return id
	}
	return "Task"
}

func taskRow(item task, data contextData, loc *time.Location) wire.Component {
	parts := []string{}
	if p, ok := data.Projects[item.ProjectID]; ok {
		if name := sanitizeOneLine(p.Name); name != "" {
			parts = append(parts, name)
		}
	}
	if item.Due != nil {
		if lbl := sanitizeOneLine(item.Due.label(loc)); lbl != "" {
			parts = append(parts, lbl)
		}
		if item.Due.IsRecurring {
			parts = append(parts, "↻")
		}
	}
	if len(item.Labels) > 0 {
		cleanLabels := make([]string, 0, len(item.Labels))
		for _, l := range item.Labels {
			if cl := sanitizeOneLine(l); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			parts = append(parts, strings.Join(cleanLabels, ", "))
		}
	}
	row := wire.Component{
		Type:     wire.ComponentRow,
		Key:      boundedKey("task-", item.ID),
		Title:    taskTitle(item),
		Subtitle: clipText(strings.Join(parts, " · "), 2000),
	}
	if validID(item.ID) == nil {
		row.Action = &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
	}
	return row
}

func detailView(r *ext.UIRequest, st pageState, item task, data contextData, loc *time.Location) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	st.Create = createArgs{}
	title := taskTitle(item)
	items := []wire.Component{{Type: wire.ComponentText, Text: title}}
	if p, ok := data.Projects[item.ProjectID]; ok {
		if name := sanitizeOneLine(p.Name); name != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+name, 2000), Style: wire.TextStyleSecondary})
		}
	}
	if item.Due != nil {
		due := t.due + ": " + sanitizeOneLine(item.Due.label(loc))
		if item.Due.IsRecurring {
			due += " · " + t.recurring
		}
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(due, 2000)})
	}
	if len(item.Labels) > 0 {
		cleanLabels := make([]string, 0, len(item.Labels))
		for _, l := range item.Labels {
			if cl := sanitizeOneLine(l); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.labels+": "+strings.Join(cleanLabels, ", "), 2000)})
		}
	}
	linkID := item.ID
	if linkID == "" {
		linkID = st.TaskID
	}
	if validID(linkID) == nil {
		link := "https://app.todoist.com/app/task/" + url.PathEscape(linkID)
		if len(link) <= 2000 && wire.CheckHTTPS(link, "link") == nil {
			items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
		}
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete", Confirm: clipText(t.complete+"\n"+title, 1800)}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.detail, Items: items}}}
	if item.Description != "" {
		desc := capComponents(textComponents(sanitizeMultiline(item.Description)), maxViewItems-len(items))
		if len(desc) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: desc})
		}
	}
	return v
}

func (a *app) reviewCreateView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return nil, errors.New("task draft exceeds page state limit")
	}
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	title := clipText(sanitizeOneLine(st.Create.Content), 2000)
	if title == "" {
		title = t.create
	}
	items := []wire.Component{{Type: wire.ComponentText, Text: title}}
	if st.Create.ProjectID != "" {
		name := sanitizeOneLine(data.Projects[st.Create.ProjectID].Name)
		if name == "" {
			name = sanitizeOneLine(st.Create.ProjectID)
		}
		if name != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+name, 2000)})
		}
	}
	if st.Create.DueDate != "" {
		if due := sanitizeOneLine(st.Create.DueDate); due != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.due+": "+due, 2000)})
		}
	}
	if len(st.Create.Labels) > 0 {
		cleanLabels := make([]string, 0, len(st.Create.Labels))
		for _, l := range st.Create.Labels {
			if cl := sanitizeOneLine(l); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.labels+": "+strings.Join(cleanLabels, ", "), 2000)})
		}
	}
	if st.Create.Description != "" {
		items = append(items, capComponents(textComponents(sanitizeMultiline(st.Create.Description)), maxViewItems-len(items)-1)...)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+title, 1800)}})
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	st.Create = createArgs{}
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]project, 0, len(data.Projects))
	for _, p := range data.Projects {
		if validID(p.ID) != nil {
			continue
		}
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Inbox != list[j].Inbox {
			return list[i].Inbox
		}
		ni, nj := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if ni != nj {
			return ni < nj
		}
		return list[i].ID < list[j].ID
	})
	projects := make([]wire.Choice, 0, len(list))
	for _, p := range list {
		name := clipText(sanitizeOneLine(p.Name), 80)
		if name == "" {
			name = clipText(p.ID, 80)
		}
		projects = append(projects, wire.Choice{Value: p.ID, Title: name})
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "content", Label: t.detail},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description},
		{Type: wire.ComponentField, Kind: "text", Name: "labels", Label: t.labels, Placeholder: "research, planning"},
		{Type: wire.ComponentField, Kind: "text", Name: "due_date", Label: t.due, Placeholder: "YYYY-MM-DD"},
		{Type: wire.ComponentField, Name: "priority", Kind: "choice", Label: t.priority, Value: "4", Choices: []wire.Choice{{Value: "1", Title: "1"}, {Value: "2", Title: "2"}, {Value: "3", Title: "3"}, {Value: "4", Title: "4"}}},
	}
	if len(projects) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "project_id", Label: t.project, Value: projects[0].Value, Choices: projects})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "submit-create", Submit: true}})
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:16])
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
	}
	return out
}

func jsonValues(values map[string]string) []byte {
	out, _ := json.Marshal(values)
	return out
}

func randomID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(bytes[:])
}
