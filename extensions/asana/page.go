package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewRecords     = 250
	maxProjectChoices  = 50
	maxConfirmRunes    = 600
	maxHistoryEntries  = 10
	maxDetailNoteRunes = 60000
)

const (
	// dueFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop
	// Action.Values.
	dueFilterActionPrefix = "due-filter:"
	detailActionPrefix    = "detail:"
	moreActionPrefix      = "more:"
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
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownDueRunes   = 200
	maxMarkdownDueBytes   = 400
	maxMarkdownNameRunes  = 200
	maxMarkdownNameBytes  = 400
)

func boundedKey(prefix, raw string) string {
	key := prefix + raw
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + hex.EncodeToString(sum[:])
}

type pageState struct {
	Mode          string   `json:"m,omitempty"`
	WorkspaceGID  string   `json:"w,omitempty"`
	WorkspaceName string   `json:"n,omitempty"`
	TaskGID       string   `json:"t,omitempty"`
	Offset        string   `json:"o,omitempty"`
	History       []string `json:"h,omitempty"`
	DraftID       string   `json:"d,omitempty"`
	Name          string   `json:"a,omitempty"`
	Notes         string   `json:"b,omitempty"`
	DueOn         string   `json:"e,omitempty"`
	ProjectGID    string   `json:"p,omitempty"`
	DueFilter     string   `json:"f,omitempty"`
	ShowMarkdown  bool     `json:"x,omitempty"`
}

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

func encodeBoundedState(st pageState) (string, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return "", errors.New("task draft exceeds page state limit; use the asana_create_task action")
	}
	return encoded, nil
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost, dropping optional presentation fields first and never
// failing the whole page.
func boundStateForView(st pageState) (pageState, string) {
	for len(st.History) > 0 && len(ext.EncodeState(st)) > wire.StateMost {
		st.History = st.History[1:]
	}
	if raw, err := encodeViewState(st); err == nil {
		return st, raw
	}
	clean := st
	clean.ShowMarkdown = false
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	clean.Name, clean.Notes, clean.DueOn, clean.ProjectGID = "", "", "", ""
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	clean.WorkspaceName = ""
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	clean.History = nil
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	clean.Offset = ""
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	clean.DraftID = ""
	if raw, err := encodeViewState(clean); err == nil {
		return clean, raw
	}
	switch st.Mode {
	case "detail":
		candidates := []pageState{
			{Mode: "detail", WorkspaceGID: st.WorkspaceGID, TaskGID: st.TaskGID, DraftID: st.DraftID, DueFilter: st.DueFilter},
			{Mode: "detail", WorkspaceGID: st.WorkspaceGID, TaskGID: st.TaskGID, DraftID: st.DraftID},
			{Mode: "detail", WorkspaceGID: st.WorkspaceGID, TaskGID: st.TaskGID},
		}
		for _, cand := range candidates {
			if raw, err := encodeViewState(cand); err == nil {
				return cand, raw
			}
		}
	case "tasks":
		candidates := []pageState{
			{Mode: "tasks", WorkspaceGID: st.WorkspaceGID, DueFilter: st.DueFilter},
			{Mode: "tasks", WorkspaceGID: st.WorkspaceGID},
		}
		for _, cand := range candidates {
			if raw, err := encodeViewState(cand); err == nil {
				return cand, raw
			}
		}
	case "create", "review-create":
		candidates := []pageState{
			{Mode: st.Mode, WorkspaceGID: st.WorkspaceGID, DueFilter: st.DueFilter},
			{Mode: st.Mode, WorkspaceGID: st.WorkspaceGID},
		}
		for _, cand := range candidates {
			if raw, err := encodeViewState(cand); err == nil {
				return cand, raw
			}
		}
	}
	fallback := pageState{Mode: st.Mode}
	raw := ext.EncodeState(fallback)
	if len(raw) > wire.StateMost {
		raw = "{}"
		fallback = pageState{}
	}
	return fallback, raw
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page request")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if strings.TrimSpace(r.State) != "" {
		if err := decodeStrictJSONObject([]byte(r.State), &st, strictJSONOptions{
			allowUnknown:    false,
			exactStructKeys: true,
		}); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	switch st.Mode {
	case "", "tasks", "create", "review-create", "detail":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	switch st.DueFilter {
	case "", "overdue", "upcoming":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.DueFilter != "" && st.Mode == "" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if (st.WorkspaceGID != "" && validGID(st.WorkspaceGID) != nil) ||
		(st.TaskGID != "" && validGID(st.TaskGID) != nil) ||
		(st.ProjectGID != "" && validGID(st.ProjectGID) != nil) ||
		utf8.RuneCountInString(st.WorkspaceName) > maxWorkspaceNameChars || strings.ContainsFunc(st.WorkspaceName, isForbiddenSingleLineRune) ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) ||
		utf8.RuneCountInString(st.Name) > maxNameChars || strings.ContainsFunc(st.Name, isForbiddenSingleLineRune) ||
		utf8.RuneCountInString(st.Notes) > maxNotesChars || strings.ContainsFunc(st.Notes, isForbiddenMultilineRune) ||
		validDueDate(st.DueOn) != nil ||
		validOffset(st.Offset) != nil ||
		len(st.History) > maxHistoryEntries {
		return pageState{}, errors.New("invalid page state")
	}
	seen := map[string]bool{}
	for _, off := range st.History {
		if validOffset(off) != nil || seen[off] {
			return pageState{}, errors.New("invalid page state")
		}
		seen[off] = true
	}
	if len(st.History) > 0 && seen[st.Offset] {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodeViewState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a == nil {
		return nil, errors.New("Asana connector is unavailable")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func nextPageState(st pageState, nextOff string) (pageState, bool) {
	next := st
	next.ShowMarkdown = false
	next.History = append(append([]string(nil), st.History...), st.Offset)
	if len(next.History) > maxHistoryEntries {
		next.History = next.History[len(next.History)-maxHistoryEntries:]
	}
	next.Offset = nextOff
	if _, err := encodeViewState(next); err != nil {
		return pageState{}, false
	}
	return next, true
}

func applyMore(st *pageState, nextOff string) error {
	if err := validOffset(nextOff); err != nil || nextOff == "" || nextOff == st.Offset || slices.Contains(st.History, nextOff) {
		return errors.New("invalid next offset")
	}
	st.History = append(st.History, st.Offset)
	if len(st.History) > maxHistoryEntries {
		st.History = st.History[len(st.History)-maxHistoryEntries:]
	}
	st.Offset = nextOff
	st.ShowMarkdown = false
	for len(st.History) > 0 && len(ext.EncodeState(*st)) > wire.StateMost {
		st.History = st.History[1:]
	}
	return nil
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a == nil {
		return nil, errors.New("Asana connector is unavailable")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, dueFilterActionPrefix) && r.Action != "due-filter" {
		if st.Mode != "tasks" {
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
		if st.Mode != "tasks" {
			return nil, errors.New("detail is only available in the task list")
		}
		gid := strings.TrimPrefix(r.Action, detailActionPrefix)
		if validGID(gid) != nil {
			return nil, errors.New("invalid task GID")
		}
		st.Mode, st.TaskGID, st.DraftID, st.ShowMarkdown = "detail", gid, "", false
		st.Name, st.Notes, st.ProjectGID, st.DueOn = "", "", "", ""
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" && st.Mode != "tasks" {
			return nil, errors.New("invalid pagination state")
		}
		if err := applyMore(&st, strings.TrimPrefix(r.Action, moreActionPrefix)); err != nil {
			return nil, err
		}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "workspace":
		if err := validGID(r.Values["gid"]); err != nil {
			return nil, err
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > maxWorkspaceNameChars || strings.ContainsFunc(name, isForbiddenSingleLineRune) {
			return nil, errors.New("invalid workspace name")
		}
		st = pageState{Mode: "tasks", WorkspaceGID: r.Values["gid"], WorkspaceName: name}
	case "workspaces":
		st = pageState{}
	case "more":
		if st.Mode != "" && st.Mode != "tasks" {
			return nil, errors.New("invalid pagination state")
		}
		if err := applyMore(&st, r.Values["offset"]); err != nil {
			return nil, err
		}
	case "previous":
		if st.Mode != "" && st.Mode != "tasks" {
			return nil, errors.New("invalid pagination state")
		}
		if len(st.History) == 0 {
			st.Offset = ""
		} else {
			st.Offset = st.History[len(st.History)-1]
			st.History = st.History[:len(st.History)-1]
		}
		st.ShowMarkdown = false
	case "due-filter":
		if st.Mode != "tasks" {
			return nil, errors.New("due filter is only available in the task list")
		}
		filter, ok := dueFilterValue(r.Values["due"])
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
	case "clear-due-filter":
		if st.Mode != "tasks" {
			return nil, errors.New("due filter is only available in the task list")
		}
		st.DueFilter, st.ShowMarkdown = "", false
	case "markdown", "md":
		if st.Mode != "detail" || validGID(st.TaskGID) != nil {
			return nil, errors.New("task detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "detail":
		if st.Mode != "tasks" {
			return nil, errors.New("detail is only available in the task list")
		}
		if err := validGID(r.Values["gid"]); err != nil {
			return nil, err
		}
		st.Mode, st.TaskGID, st.DraftID, st.ShowMarkdown = "detail", r.Values["gid"], "", false
		st.Name, st.Notes, st.ProjectGID, st.DueOn = "", "", "", ""
	case "create":
		if err := validGID(st.WorkspaceGID); err != nil {
			return nil, err
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", WorkspaceGID: st.WorkspaceGID, WorkspaceName: st.WorkspaceName, DraftID: randomID(), DueFilter: st.DueFilter}
		} else {
			st.Mode = "create"
			if !validDraftID(st.DraftID) {
				st.DraftID = randomID()
			}
		}
	case "back":
		if st.WorkspaceGID == "" {
			st = pageState{}
		} else {
			st.Mode, st.TaskGID, st.DraftID, st.ShowMarkdown = "tasks", "", "", false
			st.Name, st.Notes, st.ProjectGID, st.DueOn = "", "", "", ""
		}
	case "review-create":
		if st.Mode != "create" {
			return nil, errors.New("review requires an active task draft")
		}
		in := createArgs{WorkspaceGID: st.WorkspaceGID, ProjectGID: r.Values["project_gid"], Name: r.Values["name"], Notes: r.Values["notes"], DueOn: r.Values["due_on"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		if !validDraftID(st.DraftID) {
			st.DraftID = randomID()
		}
		st.ProjectGID, st.Name, st.Notes, st.DueOn = in.ProjectGID, in.Name, in.Notes, in.DueOn
		st.Mode = "review-create"
		if _, err := encodeBoundedState(st); err != nil {
			return nil, err
		}
	case "confirm-create":
		if st.Mode != "review-create" {
			return nil, errors.New("review is required before creating a task")
		}
		if !validDraftID(st.DraftID) {
			return nil, errors.New("draft is required")
		}
		in := createArgs{WorkspaceGID: st.WorkspaceGID, ProjectGID: st.ProjectGID, Name: st.Name, Notes: st.Notes, DueOn: st.DueOn}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "asana_create_task", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "complete":
		if st.Mode != "detail" {
			return nil, errors.New("task detail view is required before completing a task")
		}
		if validGID(st.TaskGID) != nil || !validDraftID(st.DraftID) {
			return nil, errors.New("task and draft are required")
		}
		raw, err := json.Marshal(completeArgs{TaskGID: st.TaskGID})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-complete:"+st.DraftID, "asana_complete_task", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func canCarryMoreAction(r *ext.UIRequest, offset string) bool {
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		return utf8.RuneCountInString(moreActionPrefix+offset) <= maxActionIDRunes
	}
	return true
}

func moreActionFor(r *ext.UIRequest, offset string) wire.Action {
	act := wire.Action{ID: "more", Values: map[string]string{"offset": offset}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		act.ID = moreActionPrefix + offset
	}
	return act
}

func detailRowAction(r *ext.UIRequest, gid string) wire.Action {
	act := wire.Action{ID: "detail", Values: map[string]string{"gid": gid}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+gid) <= maxActionIDRunes {
		act.ID = detailActionPrefix + gid
	}
	return act
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	c, _, _ := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "" {
		page, err := c.workspaces(ctx, st.Offset)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		st, encodedState := boundStateForView(st)
		section := wire.Section{Title: t.workspaces}
		seenWS := map[string]bool{}
		truncated := false
		for _, item := range page.Data {
			if validGID(item.GID) != nil || seenWS[item.GID] {
				continue
			}
			cleanName := redactedInline(item.Name, c.token)
			if cleanName == "" {
				continue
			}
			seenWS[item.GID] = true
			if len(section.Items) >= maxViewRecords {
				truncated = true
				break
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("workspace-", item.GID),
				Title:    clipText(cleanName, 1800),
				Subtitle: clipText(redactedInline(item.GID, c.token), 1800),
				Action:   &wire.Action{ID: "workspace", Values: map[string]string{"gid": item.GID, "name": clipText(cleanName, maxWorkspaceNameChars)}},
			})
		}
		if truncated {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncated, Style: wire.TextStyleSecondary})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noWorkspaces})
		}
		next, unpaginatable := viewNextOffset(page.NextPage, st)
		if next != "" {
			if _, ok := nextPageState(st, next); ok && canCarryMoreAction(r, next) {
				act := moreActionFor(r, next)
				section.More = &wire.More{Title: t.more, Action: act}
			} else {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
			}
		} else if unpaginatable {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
		}
		return &wire.View{Title: t.tasks, State: encodedState, Sections: []wire.Section{section}}, nil
	}
	if err := validGID(st.WorkspaceGID); err != nil {
		return nil, err
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, c, r, st)
	}
	if st.Mode == "tasks" {
		page, err := c.tasks(ctx, st.WorkspaceGID, st.Offset)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		now := a.nowTime()
		st, encodedState := boundStateForView(st)
		loaded := make([]task, 0, min(len(page.Data), maxViewRecords))
		seenTasks := map[string]bool{}
		loadedTruncated := false
		for _, item := range page.Data {
			if validGID(item.GID) != nil || seenTasks[item.GID] {
				continue
			}
			if sanitizeSingleLine(item.Name) == "" {
				continue
			}
			seenTasks[item.GID] = true
			if len(loaded) >= maxViewRecords {
				loadedTruncated = true
				break
			}
			loaded = append(loaded, item)
		}
		section := wire.Section{Title: t.tasks}
		matched := 0
		for _, item := range loaded {
			if !dueTaskMatchesFilter(dueTaskInfo(item), st.DueFilter, now) {
				continue
			}
			matched++
			title := clipText(redactedInline(item.Name, c.token), 1800)
			if strings.TrimSpace(title) == "" {
				title = clipText(redactedInline(item.GID, c.token), 1800)
			}
			subtitle := clipText(redactedInline(taskSummaryLabel(item, t.markdownCompleted), c.token), 1800)
			rowAction := detailRowAction(r, item.GID)
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("task-", item.GID),
				Title:    title,
				Subtitle: subtitle,
				Action:   &rowAction,
			})
		}
		shown := len(section.Items)
		if shown == 0 {
			emptyTitle := t.noTasks
			if st.DueFilter != "" {
				emptyTitle = t.noDueMatches
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		if loadedTruncated {
			if st.DueFilter != "" {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800), Style: wire.TextStyleSecondary})
			} else {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncated, Style: wire.TextStyleSecondary})
			}
		}
		nextOff, unpaginatable := viewNextOffset(page.NextPage, st)
		if st.DueFilter != "" && shown == 0 && nextOff != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noDueMatchesMorePages, Style: wire.TextStyleSecondary})
		}
		if nextOff != "" {
			if _, ok := nextPageState(st, nextOff); ok && canCarryMoreAction(r, nextOff) {
				act := moreActionFor(r, nextOff)
				section.More = &wire.More{Title: t.more, Action: act}
			} else {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
			}
		} else if unpaginatable {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
		}
		wsTitle := clipText(redactedInline(st.WorkspaceName, c.token), 1800)
		if wsTitle == "" {
			wsTitle = t.tasks
		}
		pushState := encodeStateForView(pageState{Mode: "create", WorkspaceGID: st.WorkspaceGID, WorkspaceName: st.WorkspaceName, DraftID: randomID(), DueFilter: st.DueFilter})
		sections := []wire.Section{section}
		if filterSection := dueFilterSection(r, t, st.DueFilter, matched); filterSection != nil {
			sections = append(sections, *filterSection)
		}
		sections = append(sections, wire.Section{Title: t.tasks, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: pushState}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "workspaces"}},
		}})
		return &wire.View{Title: wsTitle, State: encodedState, Sections: sections}, nil
	}
	if st.Mode != "detail" {
		return nil, errors.New("invalid task view")
	}
	if err := validGID(st.TaskGID); err != nil {
		return nil, err
	}
	item, err := c.task(ctx, st.TaskGID)
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	st.DraftID = randomID()
	return detailViewWithToken(r, st, item, c.token), nil
}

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

func (a *app) createView(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	token := ""
	if c != nil {
		token = c.token
	}
	if st.Mode == "review-create" {
		in := createArgs{WorkspaceGID: st.WorkspaceGID, ProjectGID: st.ProjectGID, Name: st.Name, Notes: st.Notes, DueOn: st.DueOn}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st, encodedState := boundStateForView(st)
		cleanTitle := redactedInline(st.Name, token)
		if cleanTitle == "" {
			cleanTitle = t.create
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanTitle, 1800)}}
		if notes := redactedMultiline(st.Notes, token); notes != "" {
			items = append(items, capComponents(textComponents(notes), maxNotesItems)...)
		}
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: t.due + ": " + st.DueOn},
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanTitle, maxConfirmRunes)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	st, encodedState := boundStateForView(st)
	projects, err := c.projects(ctx, st.WorkspaceGID, "")
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	choices := []wire.Choice{{Value: "", Title: t.none}}
	seenProj := map[string]bool{"": true}
	truncatedProjects := projects.NextPage != nil && strings.TrimSpace(projects.NextPage.Offset) != ""
	for _, proj := range projects.Data {
		if validGID(proj.GID) != nil || seenProj[proj.GID] {
			continue
		}
		cleanName := redactedInline(proj.Name, token)
		if cleanName == "" {
			continue
		}
		seenProj[proj.GID] = true
		if len(choices) >= maxProjectChoices {
			truncatedProjects = true
			break
		}
		choices = append(choices, wire.Choice{Value: proj.GID, Title: clipText(cleanName, 100)})
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "notes", Label: t.notes, Value: clipText(st.Notes, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "project_gid", Label: t.project, Value: selectedProject(st.ProjectGID, choices), Choices: choices},
		{Type: wire.ComponentField, Kind: "text", Name: "due_on", Label: t.due, Value: clipText(st.DueOn, wire.StringMost)},
	}
	if truncatedProjects {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: t.projectsTruncated, Style: wire.TextStyleSecondary})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	return &wire.View{Title: t.create, State: encodedState, Sections: []wire.Section{{Items: items}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item task) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item task, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	title := redactedInline(item.Name, token)
	if title == "" {
		title = redactedInline(item.GID, token)
	}
	if title == "" {
		title = t.tasks
	}
	var items []wire.Component
	if summary := redactedInline(taskSummaryLabel(item, t.markdownCompleted), token); summary != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(summary, 1800)})
	}
	if link := safeRedactedTaskLink(item.PermalinkURL, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if !item.Completed {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete", Confirm: clipText(t.complete+"\n"+title, maxConfirmRunes)}})
	}
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	sections := []wire.Section{{Title: t.tasks, Items: items}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		sections = append(sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if notes := redactedMultiline(item.Notes, token); notes != "" {
		budget := min(maxNotesItems, max(1, wire.ItemsMost-used-1))
		comps := capComponents(textComponents(clipText(notes, maxDetailNoteRunes)), budget)
		sections = append(sections, wire.Section{Title: t.description, Items: comps})
	} else {
		sections = append(sections, wire.Section{Title: t.description, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noNotes, Style: wire.TextStyleSecondary}}})
	}
	return &wire.View{Title: clipText(title, 1800), State: encodedState, Sections: sections}
}

// maxNotesItems keeps the task view within the hub's 300 component limit, whatever the notes hold.
const maxNotesItems = 250

// capComponents keeps the first n components and shows the cut on the last one.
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

func taskSummary(item task) string {
	return taskSummaryLabel(item, "completed")
}

func taskSummaryLabel(item task, completedLabel string) string {
	var parts []string
	if dueAt := sanitizeSingleLine(item.DueAt); dueAt != "" {
		parts = append(parts, dueAt)
	} else if dueOn := sanitizeSingleLine(item.DueOn); dueOn != "" {
		parts = append(parts, dueOn)
	}
	if item.Completed {
		parts = append(parts, completedLabel)
	}
	for _, proj := range item.Projects {
		if name := sanitizeSingleLine(proj.Name); name != "" {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, " · ")
}

func selectedProject(value string, choices []wire.Choice) string {
	for _, choice := range choices {
		if choice.Value == value {
			return value
		}
	}
	return ""
}

func nextOffset(next *nextPage) string {
	if next == nil || validOffset(next.Offset) != nil {
		return ""
	}
	return next.Offset
}

func viewNextOffset(next *nextPage, st pageState) (string, bool) {
	if next == nil || strings.TrimSpace(next.Offset) == "" {
		return "", false
	}
	off := nextOffset(next)
	if off == "" || utf8.RuneCountInString(off) > wire.StringMost {
		return "", true
	}
	if off == st.Offset || slices.Contains(st.History, off) {
		return "", false
	}
	return off, false
}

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

// hasMarkdownBriefContent checks whether the task has a visible title or
// notes without building or redacting the full brief.
func hasMarkdownBriefContent(item task) bool {
	return hasVisibleBriefText(item.Name) || hasVisibleBriefText(item.Notes)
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

// buildMarkdownBrief renders a copyable Markdown brief for one task. The
// title, localized metadata labels (due date, project, status) and notes are
// normalized and redacted first; whole lines are included only while the text
// stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item task, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Name, token)
	notes := redactedMultiline(item.Notes, token)
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	gid := clipRunesBytes(redactedInline(item.GID, token), 64, 128)
	header := fmt.Sprintf(t.markdownHeaderUntitled, gid)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, gid, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	dueText := t.markdownNone
	if dt := dueTaskInfo(item); dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			dueText = clipRunesBytes(cleaned, maxMarkdownDueRunes, maxMarkdownDueBytes)
		}
	}
	w.add(fmt.Sprintf(t.markdownDue, dueText))
	projectText := t.markdownNone
	var projectNames []string
	seenProj := map[string]bool{}
	for _, proj := range item.Projects {
		if seenProj[proj.GID] {
			continue
		}
		seenProj[proj.GID] = true
		if name := redactedInline(proj.Name, token); name != "" {
			projectNames = append(projectNames, clipRunesBytes(name, maxMarkdownNameRunes, maxMarkdownNameBytes))
		}
	}
	if len(projectNames) > 0 {
		projectText = strings.Join(projectNames, ", ")
	}
	w.add(fmt.Sprintf(t.markdownProject, projectText))
	status := t.markdownOpen
	if item.Completed {
		status = t.markdownCompleted
	}
	w.add(fmt.Sprintf(t.markdownStatus, status))
	if notes != "" {
		w.add("")
		w.add(t.markdownNotes)
		w.add("")
		w.addLines(notes)
	}
	return markdownBrief{
		Text:       w.b.String(),
		Shown:      w.shown,
		Total:      w.total,
		Truncated:  w.shown < w.total || titleClipped,
		HasContent: true,
	}
}

const maxTextComponents = 220

func textComponents(text string) []wire.Component {
	var out []wire.Component
	lines := strings.Split(text, "\n")
	for lineIndex, line := range lines {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= maxTextComponents {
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
