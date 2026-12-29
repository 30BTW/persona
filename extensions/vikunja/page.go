package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode         string `json:"m,omitempty"`
	Query        string `json:"q,omitempty"`
	Page         int    `json:"o,omitempty"`
	TaskID       int64  `json:"i,omitempty"`
	ProjectID    int64  `json:"p,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Title        string `json:"t,omitempty"`
	Description  string `json:"b,omitempty"`
	DueDate      string `json:"e,omitempty"`
	DueFilter    string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const (
	// dueFilterActionPrefix, detailActionPrefix, moreActionPrefix and
	// createActionPrefix carry values in action ids for apps before UI version
	// 4, which drop Action.Values.
	dueFilterActionPrefix = "due-filter:"
	detailActionPrefix    = "detail:"
	moreActionPrefix      = "more:"
	createActionPrefix    = "create:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown task brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes       = 2000
	maxMarkdownBytes       = 2000
	maxMarkdownTitleRunes  = 1800
	maxMarkdownTitleBytes  = 1800
	maxMarkdownAuthorRunes = 200
	maxMarkdownAuthorBytes = 400
	maxMarkdownDueRunes    = 200
	maxMarkdownDueBytes    = 400
)

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// encodeStateBounded keeps the view state within the wire limit by dropping
// optional draft and list fields when an action or crafted state grew past it.
func encodeStateBounded(st pageState) (string, error) {
	if raw, err := encodeViewState(st); err == nil {
		return raw, nil
	}
	clean := st
	clean.Title, clean.Description, clean.DueDate, clean.DraftID = "", "", "", ""
	if raw, err := encodeViewState(clean); err == nil {
		return raw, nil
	}
	if st.Mode == "detail" && st.DraftID != "" {
		detail := pageState{Mode: "detail", TaskID: st.TaskID, DraftID: st.DraftID, DueFilter: st.DueFilter, Query: st.Query, Page: st.Page, ShowMarkdown: st.ShowMarkdown}
		if raw, err := encodeViewState(detail); err == nil {
			return raw, nil
		}
	}
	return "", errors.New("page state exceeds wire limit")
}

func encodeStateForView(st pageState) string {
	if raw, err := encodeStateBounded(st); err == nil {
		return raw
	}
	return ext.EncodeState(pageState{Mode: st.Mode})
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if r.State != "" {
		if err := checkStrictJSONObject([]byte(r.State), wire.StateMost, true, knownJSONFields(&st)); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if err := r.DecodeState(&st); err != nil || st.Page < 0 || st.TaskID < 0 || st.ProjectID < 0 || len([]rune(st.Query)) > maxQueryChars || len(st.DraftID) > 128 || len([]rune(st.Title)) > maxTitleChars || len(st.Description) > 11000 || len(st.DueDate) > 64 {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "projects", "detail", "create", "review-create":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	switch st.DueFilter {
	case "", "overdue", "upcoming":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodeViewState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, dueFilterActionPrefix) && r.Action != "due-filter" {
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the task list")
		}
		filter, ok := dueFilterActionValue(strings.TrimPrefix(r.Action, dueFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the task list")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, detailActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid task ID")
		}
		st.Mode, st.TaskID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" && st.Mode != "projects" {
			return nil, errors.New("more is only available in the task or project list")
		}
		page, err := strconv.Atoi(strings.TrimPrefix(r.Action, moreActionPrefix))
		if err != nil || page < 2 {
			return nil, errors.New("invalid next page")
		}
		st.Page, st.ShowMarkdown = page, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, createActionPrefix) && r.Action != "create" {
		if st.Mode != "projects" {
			return nil, errors.New("create is only available in the project list")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, createActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid project ID")
		}
		st = pageState{Mode: "create", ProjectID: id, DraftID: randomID()}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Page, st.Mode, st.DueFilter, st.ShowMarkdown = strings.TrimSpace(clipText(r.Values["q"], maxQueryChars)), 1, "", "", false
	case "more":
		if st.Mode != "" && st.Mode != "projects" {
			return nil, errors.New("more is only available in the task or project list")
		}
		st.Page, err = strconv.Atoi(r.Values["page"])
		if err != nil || st.Page < 2 {
			return nil, errors.New("invalid next page")
		}
		st.ShowMarkdown = false
	case "detail":
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the task list")
		}
		st.TaskID, err = strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || st.TaskID <= 0 {
			return nil, errors.New("invalid task ID")
		}
		st.Mode, st.DraftID, st.ShowMarkdown = "detail", "", false
	case "back":
		st.Mode, st.TaskID, st.DraftID, st.ShowMarkdown = "", 0, "", false
	case "due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the task list")
		}
		filter, ok := dueFilterValue(r.Values["due"])
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
	case "clear-due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the task list")
		}
		st.DueFilter, st.ShowMarkdown = "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.TaskID <= 0 {
			return nil, errors.New("task detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "projects":
		st = pageState{Mode: "projects"}
	case "create":
		if st.Mode != "review-create" {
			st.ProjectID, err = strconv.ParseInt(r.Values["project_id"], 10, 64)
			if err != nil || st.ProjectID <= 0 {
				return nil, errors.New("invalid project ID")
			}
			st = pageState{Mode: "create", ProjectID: st.ProjectID, DraftID: randomID()}
		} else {
			st.Mode = "create"
		}
	case "review-create":
		in := createArgs{ProjectID: st.ProjectID, Title: strings.TrimSpace(r.Values["title"]), Description: strings.TrimSpace(r.Values["description"]), DueDate: strings.TrimSpace(r.Values["due_date"])}
		if err := in.validate(); err != nil || len(in.Description) > 5000 {
			return nil, errors.New("the Web task must be valid and its description at most 5000 UTF-8 bytes")
		}
		st.Title, st.Description, st.DueDate, st.Mode = in.Title, in.Description, in.DueDate, "review-create"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit; use the vikunja_create_task action")
		}
	case "confirm-create":
		in := createArgs{ProjectID: st.ProjectID, Title: st.Title, Description: st.Description, DueDate: st.DueDate}
		if err := in.validate(); err != nil || st.Mode != "review-create" || st.DraftID == "" || len(st.Description) > 5000 {
			return nil, errors.New("a valid reviewed task draft is required")
		}
		raw, _ := json.Marshal(in)
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "vikunja_create_task", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "complete":
		if st.Mode != "detail" || st.TaskID <= 0 || st.DraftID == "" {
			return nil, errors.New("a task completion draft is required")
		}
		raw, _ := json.Marshal(map[string]int64{"task_id": st.TaskID})
		out, err := a.doAction(ctx, "ui-complete:"+st.DraftID, "vikunja_complete_task", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

const maxViewRecords = 250

const (
	maxTaskPages    = maxViewRecords / tasksPerPage
	maxProjectPages = (maxViewRecords + projectsPerPage - 1) / projectsPerPage
)

type taskCollection struct {
	items     []task
	more      bool
	truncated bool
}

// collectTasks reads page 1 through the current page so that Load more answers
// the whole list, longer. It stops at maxViewRecords and reports whether more
// results remain beyond that cap.
func (a *app) collectTasks(ctx context.Context, username, query string, current int) (taskCollection, error) {
	cl, _, _ := a.snapshot()
	return collectTasksWithClient(ctx, cl, username, query, current)
}

func collectTasksWithClient(ctx context.Context, cl *client, username, query string, current int) (taskCollection, error) {
	var out []task
	lastMore := false
	limit := min(current, maxTaskPages)
	for page := 1; page <= limit && len(out) < maxViewRecords; page++ {
		batch, err := cl.tasks(ctx, username, query, page)
		if err != nil {
			return taskCollection{}, err
		}
		out = append(out, batch.Items...)
		lastMore = batch.HasMore
		if !lastMore {
			break
		}
	}
	truncated := false
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
		truncated = true
	}
	if lastMore && (len(out) >= maxViewRecords || current >= maxTaskPages) {
		truncated = true
	}
	return taskCollection{
		items:     out,
		more:      lastMore && len(out) < maxViewRecords && !truncated,
		truncated: truncated,
	}, nil
}

type projectCollection struct {
	items     []project
	more      bool
	truncated bool
}

func (a *app) collectProjects(ctx context.Context, current int) (projectCollection, error) {
	cl, _, _ := a.snapshot()
	return collectProjectsWithClient(ctx, cl, current)
}

func collectProjectsWithClient(ctx context.Context, cl *client, current int) (projectCollection, error) {
	var out []project
	lastMore := false
	limit := min(current, maxProjectPages)
	for page := 1; page <= limit && len(out) < maxViewRecords; page++ {
		batch, err := cl.projects(ctx, page)
		if err != nil {
			return projectCollection{}, err
		}
		out = append(out, batch.Items...)
		lastMore = batch.HasMore
		if !lastMore {
			break
		}
	}
	truncated := false
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
		truncated = true
	}
	if lastMore && (len(out) >= maxViewRecords || current >= maxProjectPages) {
		truncated = true
	}
	return projectCollection{
		items:     out,
		more:      lastMore && len(out) < maxViewRecords && !truncated,
		truncated: truncated,
	}, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	cl, _, _ := a.snapshot()
	if cl == nil || cl.base == "" || cl.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		if st.Mode == "review-create" {
			if err := (createArgs{ProjectID: st.ProjectID, Title: st.Title, Description: st.Description, DueDate: st.DueDate}).validate(); err != nil || len(st.Description) > 5000 {
				return nil, errors.New("a valid reviewed task draft is required")
			}
		}
		return createView(r, st), nil
	}
	if st.Mode == "projects" {
		if st.Page < 1 {
			st.Page = 1
		}
		collected, err := collectProjectsWithClient(ctx, cl, st.Page)
		a.recordFor(cl, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.projects}
		seenProjects := map[int64]bool{}
		for _, item := range collected.items {
			if item.ID <= 0 || item.IsArchived || item.DeletedAt != "" || seenProjects[item.ID] {
				continue
			}
			seenProjects[item.ID] = true
			if len(section.Items) >= maxViewRecords {
				break
			}
			name := strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), cl.token))
			if name == "" {
				name = fmt.Sprintf("#%d", item.ID)
			}
			ident := redactSecrets(cleanInlineText(item.Identifier), cl.token)
			createAction := &wire.Action{ID: "create", Values: map[string]string{"project_id": fmt.Sprint(item.ID)}}
			if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(createActionPrefix+fmt.Sprint(item.ID)) <= maxActionIDRunes {
				createAction.ID = createActionPrefix + fmt.Sprint(item.ID)
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: fmt.Sprintf("project-%d", item.ID), Title: clipText(name, 1800), Subtitle: clipText(ident, 1800), Action: createAction})
		}
		shown := len(section.Items)
		if shown == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		if collected.more {
			next := pageState{Mode: "projects", Page: st.Page + 1}
			if _, err := encodeViewState(next); err == nil {
				moreAction := wire.Action{ID: "more", Values: map[string]string{"page": fmt.Sprint(next.Page)}}
				if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+fmt.Sprint(next.Page)) <= maxActionIDRunes {
					moreAction.ID = moreActionPrefix + fmt.Sprint(next.Page)
				}
				section.More = &wire.More{Title: t.more, Action: moreAction}
			}
		}
		if collected.truncated {
			if shown > 0 {
				section.Footer = fmt.Sprintf(t.projectsTruncated, shown)
			} else {
				section.Footer = t.projectsTruncatedEmpty
			}
		}
		stateStr, err := encodeStateBounded(st)
		if err != nil {
			return nil, err
		}
		return &wire.View{Title: t.projects, State: stateStr, Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}}}}, nil
	}
	if st.Mode == "detail" {
		item, err := cl.task(ctx, st.TaskID)
		a.recordFor(cl, err)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		if !hasMarkdownBriefContent(item) {
			st.ShowMarkdown = false
		}
		return detailViewWithToken(r, st, item, cl.token), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid task view")
	}
	me, err := cl.currentUser(ctx)
	if err != nil {
		a.recordFor(cl, err)
		return nil, err
	}
	if st.Page == 0 {
		st.Page = 1
	}
	collected, err := collectTasksWithClient(ctx, cl, me.Username, st.Query, st.Page)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	now := a.nowTime()
	stateStr, err := encodeStateBounded(st)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.tasks, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: t.tasks}
	seenTasks := map[int64]bool{}
	matched := 0
	for _, item := range collected.items {
		if item.ID <= 0 || item.Title == "" || seenTasks[item.ID] {
			continue
		}
		seenTasks[item.ID] = true
		if !dueTaskMatchesFilter(dueTaskInfo(item), st.DueFilter, now) {
			continue
		}
		matched++
		rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}}
		if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+fmt.Sprint(item.ID)) <= maxActionIDRunes {
			rowAction.ID = detailActionPrefix + fmt.Sprint(item.ID)
		}
		title := clipText(redactSecrets(cleanInlineText(item.Title), cl.token), 1800)
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("#%d", item.ID)
		}
		subtitle := clipText(redactSecrets(cleanInlineText(item.subtitle()), cl.token), 1800)
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: fmt.Sprintf("task-%d", item.ID), Title: title, Subtitle: subtitle, Action: rowAction})
		if len(section.Items) >= maxViewRecords {
			break
		}
	}
	shown := len(section.Items)
	if shown == 0 {
		emptyTitle := t.noTasks
		if st.DueFilter != "" {
			emptyTitle = t.noDueMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if collected.more {
		// Offer Load more only when the complete next state, including the
		// active due filter, fits the wire limit.
		next := st
		next.Page = st.Page + 1
		next.ShowMarkdown = false
		if _, err := encodeViewState(next); err == nil {
			moreAction := wire.Action{ID: "more", Values: map[string]string{"page": fmt.Sprint(next.Page)}}
			if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+fmt.Sprint(next.Page)) <= maxActionIDRunes {
				moreAction.ID = moreActionPrefix + fmt.Sprint(next.Page)
			}
			section.More = &wire.More{Title: t.more, Action: moreAction}
		}
	}
	if collected.truncated {
		if shown > 0 {
			section.Footer = fmt.Sprintf(t.tasksTruncated, shown)
		} else {
			section.Footer = t.tasksTruncatedEmpty
		}
	}
	v.Sections = []wire.Section{section}
	if filterSection := dueFilterSection(r, t, st.DueFilter, matched); filterSection != nil {
		v.Sections = append(v.Sections, *filterSection)
	}
	v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "projects", Push: &wire.Push{Title: t.projects, State: ext.EncodeState(pageState{Mode: "projects"})}}}}})
	return v, nil
}

// dueFilterValue decodes a page due filter action value. Empty or "all"
// clears the filter; "overdue" and "upcoming" select that filter.
func dueFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "overdue", "upcoming":
		return raw, true
	default:
		return "", false
	}
}

// dueFilterActionValue decodes the value carried in a due-filter:<value>
// action id. The colon form always names one of the three options explicitly.
func dueFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "overdue", "upcoming":
		return raw, true
	default:
		return "", false
	}
}

func activeDueKey(active string) string {
	if active == "" {
		return "all"
	}
	return active
}

// dueFilterSection builds the task list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead.
// Clearing the filter uses the dedicated clear-due-filter action id.
func dueFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.allDue},
		{"overdue", t.overdueDue},
		{"upcoming", t.upcomingDue},
	}
	activeLabel := t.allDue
	key := activeDueKey(active)
	for _, opt := range options {
		if opt.value == key {
			activeLabel = opt.title
		}
	}
	sec := &wire.Section{Title: t.dueFilter}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.activeDueFilter, activeLabel, matched), 1800)})
	segmented := r != nil && r.UIVersion >= minSegmentedUIVersion
	if segmented {
		for _, opt := range options {
			if utf8.RuneCountInString(opt.title) > maxSegmentedTitleRunes {
				segmented = false
				break
			}
		}
	}
	if segmented {
		choices := make([]wire.Choice, 0, len(options))
		for _, opt := range options {
			choices = append(choices, wire.Choice{Value: opt.value, Title: opt.title})
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "due", Value: key, Choices: choices, Action: &wire.Action{ID: "due-filter"}})
	} else {
		for _, opt := range options {
			actionID := "due-filter"
			if r != nil && r.UIVersion < minActionValuesUIVersion {
				actionID = dueFilterActionPrefix + opt.value
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(opt.title, 200), Action: &wire.Action{ID: actionID, Values: map[string]string{"due": opt.value}}})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearDueFilter, Action: &wire.Action{ID: "clear-due-filter"}})
	}
	return sec
}

func createView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	if st.Mode == "review-create" {
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Title, 1800)}}
		if st.DueDate != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: st.DueDate})
		}
		if st.Description != "" {
			items = append(items, textComponents(st.Description)...)
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: t.create + "\n" + st.Title}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: encodeStateForView(st), Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	return &wire.View{Title: t.create, State: encodeStateForView(st), Sections: []wire.Section{{Title: t.create, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title, Value: clipText(st.Title, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "due_date", Label: t.due, Value: clipText(st.DueDate, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "projects"}},
	}}}}
}

const (
	maxViewItems        = 250
	maxDescriptionItems = 120
)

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

func detailView(r *ext.UIRequest, st pageState, item task) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item task, token string) *wire.View {
	t := textsFor(r.Locale)
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token)
	}
	var items []wire.Component
	if sub := strings.TrimSpace(redactSecrets(cleanInlineText(item.subtitle()), token)); sub != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(sub, 1800)})
	}
	if !item.Done {
		confirmTitle := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), token)), 500)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete", Confirm: t.complete + "\n" + confirmTitle}})
	}
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), token))
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	v := &wire.View{Title: clipText(title, 1800), State: encodeStateForView(st), Sections: []wire.Section{{Title: t.tasks, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if cleanDescription := redactSecretsMultiline(item.Description, token); cleanDescription != "" {
		rawDescription := textComponents(clipText(cleanDescription, 40000))
		descriptionTruncated := len([]rune(cleanDescription)) > 40000 || len(rawDescription) > maxDescriptionItems
		desc := capComponents(rawDescription, maxDescriptionItems)
		used += len(desc)
		descriptionSection := wire.Section{Title: t.description, Items: desc}
		if descriptionTruncated {
			descriptionSection.Footer = t.descriptionTruncated
		}
		v.Sections = append(v.Sections, descriptionSection)
	}
	section := wire.Section{Title: t.comments}
	for _, c := range item.Comments {
		name := commentAuthorName(c.Author.Name, c.Author.Username, t.user, token)
		if cleanComment := strings.TrimSpace(redactSecretsMultiline(c.Comment, token)); cleanComment != "" {
			combined := strings.TrimSpace(redactSecretsMultiline(name+": "+cleanComment, token))
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(combined, 1800)})
		}
	}
	commentCount := len(section.Items)
	section.Items = capComponents(section.Items, maxViewItems-used)
	if commentCount > len(section.Items) {
		section.Footer = fmt.Sprintf(t.commentsTruncated, len(section.Items))
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

// markdownComponent draws the Markdown task brief with ComponentCode on UI
// version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

type markdownBrief struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

// commentAuthorName cleans and redacts each author candidate before choosing
// the first non-empty one, then applies the localized fallback.
func commentAuthorName(name, username, fallback, token string) string {
	for _, candidate := range []string{name, username} {
		if cleaned := strings.TrimSpace(redactSecrets(cleanInlineText(candidate), token)); cleaned != "" {
			return cleaned
		}
	}
	return fallback
}

func hasVisibleBriefText(s string) bool {
	if s == "" {
		return false
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	for _, r := range s {
		if !secretMatchSkip(r) {
			return true
		}
	}
	return false
}

// hasMarkdownBriefContent checks whether the task has visible title,
// description or comment text without building or redacting the full brief.
func hasMarkdownBriefContent(item task) bool {
	if hasVisibleBriefText(item.Title) || hasVisibleBriefText(item.Description) {
		return true
	}
	for _, c := range item.Comments {
		if hasVisibleBriefText(c.Comment) {
			return true
		}
	}
	return false
}

func clipMarkdownTitle(title string) (string, bool) {
	if utf8.RuneCountInString(title) <= maxMarkdownTitleRunes && len(title) <= maxMarkdownTitleBytes {
		return title, false
	}
	const ellipsis = "…"
	limitRunes := maxMarkdownTitleRunes - 1
	limitBytes := maxMarkdownTitleBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes), true
	}
	return clipRunesBytes(title, limitRunes, limitBytes) + ellipsis, true
}

type briefLineWriter struct {
	b     strings.Builder
	shown int
	total int
	runes int
	full  bool
}

func (w *briefLineWriter) add(line string) {
	w.total++
	if w.full {
		return
	}
	lineRunes := utf8.RuneCountInString(line)
	sepRunes, sepBytes := 0, 0
	if w.shown > 0 {
		sepRunes, sepBytes = 1, 1
	}
	if w.runes+sepRunes+lineRunes > maxMarkdownRunes || w.b.Len()+sepBytes+len(line) > maxMarkdownBytes {
		w.full = true
		return
	}
	if w.shown > 0 {
		w.b.WriteByte('\n')
	}
	w.b.WriteString(line)
	w.runes += sepRunes + lineRunes
	w.shown++
}

func (w *briefLineWriter) skipLines(text string) {
	w.total += strings.Count(text, "\n") + 1
}

func (w *briefLineWriter) addLines(text string) {
	if text == "" {
		return
	}
	if w.full {
		w.skipLines(text)
		return
	}
	for {
		idx := strings.IndexByte(text, '\n')
		if idx < 0 {
			w.add(text)
			return
		}
		w.add(text[:idx])
		text = text[idx+1:]
		if w.full {
			w.skipLines(text)
			return
		}
	}
}

func (w *briefLineWriter) addComment(author, text string) {
	if w.full {
		w.skipLines(text)
		return
	}
	first := true
	rest := text
	for {
		idx := strings.IndexByte(rest, '\n')
		line := rest
		if idx >= 0 {
			line = rest[:idx]
		}
		switch {
		case first:
			w.add("- " + author + ": " + line)
			first = false
		case line == "":
			w.add("")
		default:
			w.add("  " + line)
		}
		if idx < 0 {
			return
		}
		rest = rest[idx+1:]
		if w.full {
			w.skipLines(rest)
			return
		}
	}
}

// buildMarkdownBrief renders a copyable Markdown brief for one task. All task
// text is normalized and redacted before line assembly, the description and
// comments keep their line breaks, and whole lines are included only while the
// text stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item task, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	title := strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), token))
	description := strings.TrimSpace(redactSecretsMultiline(item.Description, token))
	type briefComment struct {
		author string
		text   string
	}
	var comments []briefComment
	for _, c := range item.Comments {
		author := commentAuthorName(c.Author.Name, c.Author.Username, t.user, token)
		author = clipRunesBytes(author, maxMarkdownAuthorRunes, maxMarkdownAuthorBytes)
		text := strings.TrimSpace(redactSecretsMultiline(c.Comment, token))
		if text == "" {
			continue
		}
		comments = append(comments, briefComment{author: author, text: text})
	}
	if title == "" && description == "" && len(comments) == 0 {
		return markdownBrief{}
	}
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	if headerTitle != "" {
		w.add(fmt.Sprintf(t.markdownHeader, item.ID, headerTitle))
	} else {
		w.add(fmt.Sprintf(t.markdownHeaderUntitled, item.ID))
	}
	w.add(fmt.Sprintf(t.markdownProject, item.ProjectID))
	due := t.markdownNone
	if dt := dueTaskInfo(item); dt.hasDue {
		if cleaned := strings.TrimSpace(redactSecrets(cleanInlineText(dt.item.due()), token)); cleaned != "" {
			due = clipRunesBytes(cleaned, maxMarkdownDueRunes, maxMarkdownDueBytes)
		}
	}
	w.add(fmt.Sprintf(t.markdownDue, due))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	if len(comments) > 0 {
		w.add("")
		w.add(t.markdownComments)
		w.add("")
		for _, c := range comments {
			w.addComment(c.author, c.text)
		}
	}
	return markdownBrief{Text: w.b.String(), Shown: w.shown, Total: w.total, Truncated: w.shown < w.total || titleClipped, HasContent: true}
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	lines := strings.Split(text, "\n")
	for lineIndex, line := range lines {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 220 {
				remaining := len(r) > 0
				if !remaining {
					for _, rest := range lines[lineIndex+1:] {
						if rest != "" {
							remaining = true
							break
						}
					}
				}
				if remaining {
					out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				}
				return out
			}
		}
	}
	if len(out) == 0 {
		out = append(out, wire.Component{Type: wire.ComponentText, Text: " ", Style: wire.TextStyleSecondary})
	}
	return out
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
