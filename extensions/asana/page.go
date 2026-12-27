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
	return st, nil
}

func trimHistoryToFit(st pageState) (pageState, string, error) {
	encoded := ext.EncodeState(st)
	for len(encoded) > wire.StateMost && len(st.History) > 0 {
		st.History = st.History[1:]
		encoded = ext.EncodeState(st)
	}
	if len(encoded) > wire.StateMost {
		return pageState{}, "", errors.New("page state exceeds limit")
	}
	return st, encoded, nil
}

func encodeBoundedState(st pageState) (string, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return "", errors.New("task draft exceeds page state limit; use the asana_create_task action")
	}
	return encoded, nil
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

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a == nil {
		return nil, errors.New("Asana connector is unavailable")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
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
		nextOff := r.Values["offset"]
		if err := validOffset(nextOff); err != nil || nextOff == "" || nextOff == st.Offset || slices.Contains(st.History, nextOff) {
			return nil, errors.New("invalid next offset")
		}
		st.History = append(st.History, st.Offset)
		if len(st.History) > maxHistoryEntries {
			st.History = st.History[len(st.History)-maxHistoryEntries:]
		}
		st.Offset = nextOff
		st, _, err = trimHistoryToFit(st)
		if err != nil {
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
	case "detail":
		if err := validGID(st.WorkspaceGID); err != nil {
			return nil, err
		}
		if err := validGID(r.Values["gid"]); err != nil {
			return nil, err
		}
		st.Mode, st.TaskGID, st.DraftID = "detail", r.Values["gid"], ""
		st.Name, st.Notes, st.ProjectGID, st.DueOn = "", "", "", ""
	case "create":
		if err := validGID(st.WorkspaceGID); err != nil {
			return nil, err
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", WorkspaceGID: st.WorkspaceGID, WorkspaceName: st.WorkspaceName, DraftID: randomID()}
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
			st.Mode, st.TaskGID, st.DraftID = "tasks", "", ""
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
		st, encodedState, err := trimHistoryToFit(st)
		if err != nil {
			return nil, err
		}
		page, err := c.workspaces(ctx, st.Offset)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.workspaces}
		seenWS := map[string]bool{}
		truncated := false
		for _, item := range page.Data {
			if validGID(item.GID) != nil || seenWS[item.GID] {
				continue
			}
			cleanName := sanitizeSingleLine(item.Name)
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
				Subtitle: clipText(item.GID, 1800),
				Action:   &wire.Action{ID: "workspace", Values: map[string]string{"gid": item.GID, "name": clipText(cleanName, maxWorkspaceNameChars)}},
			})
		}
		if truncated {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncated, Style: wire.TextStyleSecondary})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noWorkspaces})
		}
		if next, unpaginatable := viewNextOffset(page.NextPage, st); next != "" {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"offset": next}}}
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
		st, encodedState, err := trimHistoryToFit(st)
		if err != nil {
			return nil, err
		}
		page, err := c.tasks(ctx, st.WorkspaceGID, st.Offset)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.tasks}
		seenTasks := map[string]bool{}
		truncated := false
		for _, item := range page.Data {
			if validGID(item.GID) != nil || seenTasks[item.GID] {
				continue
			}
			cleanName := sanitizeSingleLine(item.Name)
			if cleanName == "" {
				continue
			}
			seenTasks[item.GID] = true
			if len(section.Items) >= maxViewRecords {
				truncated = true
				break
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("task-", item.GID),
				Title:    clipText(cleanName, 1800),
				Subtitle: clipText(taskSummary(item), 1800),
				Action:   &wire.Action{ID: "detail", Values: map[string]string{"gid": item.GID}},
			})
		}
		if truncated {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncated, Style: wire.TextStyleSecondary})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noTasks})
		}
		if next, unpaginatable := viewNextOffset(page.NextPage, st); next != "" {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"offset": next}}}
		} else if unpaginatable {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
		}
		wsTitle := clipText(sanitizeSingleLine(st.WorkspaceName), 1800)
		if wsTitle == "" {
			wsTitle = t.tasks
		}
		pushState := ext.EncodeState(pageState{Mode: "create", WorkspaceGID: st.WorkspaceGID, WorkspaceName: st.WorkspaceName, DraftID: randomID()})
		v := &wire.View{Title: wsTitle, State: encodedState, Sections: []wire.Section{section, {Title: t.tasks, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: pushState}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "workspaces"}},
		}}}}
		return v, nil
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
	st, encodedState, err := trimHistoryToFit(st)
	if err != nil {
		return nil, err
	}
	v := detailView(r, st, item)
	v.State = encodedState
	return v, nil
}

func (a *app) createView(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	encodedState, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	if st.Mode == "review-create" {
		in := createArgs{WorkspaceGID: st.WorkspaceGID, ProjectGID: st.ProjectGID, Name: st.Name, Notes: st.Notes, DueOn: st.DueOn}
		if err := in.validate(); err != nil {
			return nil, err
		}
		cleanTitle := sanitizeSingleLine(st.Name)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanTitle, 1800)}}
		if notes := sanitizeMultiline(st.Notes); notes != "" {
			items = append(items, capComponents(textComponents(notes), maxNotesItems)...)
		}
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: t.due + ": " + st.DueOn},
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanTitle, maxConfirmRunes)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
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
		cleanName := sanitizeSingleLine(proj.Name)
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
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	title := sanitizeSingleLine(item.Name)
	if title == "" {
		title = sanitizeSingleLine(item.GID)
	}
	if title == "" {
		title = t.tasks
	}
	var items []wire.Component
	if summary := taskSummary(item); summary != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(summary, 1800)})
	}
	if link := safeTaskLink(item.PermalinkURL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if !item.Completed {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete", Confirm: clipText(t.complete+"\n"+title, maxConfirmRunes)}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	sections := []wire.Section{{Title: t.tasks, Items: items}}
	if notes := sanitizeMultiline(item.Notes); notes != "" {
		sections = append(sections, wire.Section{Title: t.description, Items: capComponents(textComponents(clipText(notes, maxDetailNoteRunes)), maxNotesItems)})
	} else {
		sections = append(sections, wire.Section{Title: t.description, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noNotes, Style: wire.TextStyleSecondary}}})
	}
	return &wire.View{Title: clipText(title, 1800), State: ext.EncodeState(st), Sections: sections}
}

// maxNotesItems keeps the task view within the hub's 300 component limit, whatever the notes hold.
const maxNotesItems = 250

// capComponents keeps the first n components and shows the cut on the last one.
func capComponents(items []wire.Component, n int) []wire.Component {
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func taskSummary(item task) string {
	var parts []string
	if dueAt := sanitizeSingleLine(item.DueAt); dueAt != "" {
		parts = append(parts, dueAt)
	} else if dueOn := sanitizeSingleLine(item.DueOn); dueOn != "" {
		parts = append(parts, dueOn)
	}
	if item.Completed {
		parts = append(parts, "completed")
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

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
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
