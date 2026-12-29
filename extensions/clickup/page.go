package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	TeamID       string `json:"t,omitempty"`
	TeamName     string `json:"n,omitempty"`
	SpaceID      string `json:"s,omitempty"`
	SpaceName    string `json:"p,omitempty"`
	ListID       string `json:"l,omitempty"`
	ListName     string `json:"b,omitempty"`
	TaskID       string `json:"i,omitempty"`
	Page         int    `json:"g,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Name         string `json:"a,omitempty"`
	Description  string `json:"e,omitempty"`
	Status       string `json:"y,omitempty"`
	DueFilter    string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const (
	// dueFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop Action.Values.
	dueFilterActionPrefix = "due-filter:"
	detailActionPrefix    = "detail:"
	moreActionPrefix      = "more:"
	teamActionPrefix      = "team:"
	listsActionPrefix     = "lists:"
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
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownDueRunes   = 200
	maxMarkdownDueBytes   = 400
	maxMarkdownNameRunes  = 200
	maxMarkdownNameBytes  = 400
)

func validMode(mode string) bool {
	switch mode {
	case "", "tasks", "detail", "spaces", "lists", "create", "review-create", "edit", "review-edit":
		return true
	default:
		return false
	}
}

func validDueFilterState(value string) bool {
	return value == "" || value == "overdue" || value == "upcoming"
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || !validMode(st.Mode) || st.Page < 0 || len(st.TeamID) > 100 || len([]rune(st.TeamName)) > maxNameChars || len(st.SpaceID) > 100 || len([]rune(st.SpaceName)) > maxNameChars || len(st.ListID) > 100 || len([]rune(st.ListName)) > maxNameChars || len(st.TaskID) > 100 || (st.DraftID != "" && !validDraftID(st.DraftID)) || len([]rune(st.Name)) > maxNameChars || len([]rune(st.Description)) > maxDescriptionChars || len([]rune(st.Status)) > maxStatusChars || !validDueFilterState(st.DueFilter) || (st.ShowMarkdown && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodeViewState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// boundStateForView keeps a page state within wire.StateMost by dropping
// optional display fields in a fixed hierarchy: display names and extra IDs,
// filter, pagination and markdown presentation flags, while always keeping
// the identity each mode needs (TeamID for the task list, TeamID and TaskID
// for detail, and the list or task plus draft for editors). Create, edit and
// review states keep the user's pending Name, Description and Status payload;
// only when even that core state cannot fit does it fall back to the empty
// root state pageState{}.
func boundStateForView(st pageState) (pageState, string) {
	identityOK := func(c pageState) bool {
		switch c.Mode {
		case "tasks", "spaces":
			return c.TeamID != ""
		case "lists":
			return c.TeamID != "" && c.SpaceID != ""
		case "detail":
			return c.TeamID != "" && c.TaskID != ""
		case "create", "review-create":
			return c.TeamID != "" && c.ListID != "" && c.DraftID != ""
		case "edit", "review-edit":
			return c.TaskID != "" && c.DraftID != ""
		default:
			return true
		}
	}
	try := func(candidates ...pageState) (pageState, string, bool) {
		for _, candidate := range candidates {
			if !identityOK(candidate) {
				continue
			}
			if raw, err := encodeViewState(candidate); err == nil {
				return candidate, raw, true
			}
		}
		return pageState{}, "", false
	}
	clean := st
	clean.Name, clean.Description, clean.Status, clean.DraftID = "", "", "", ""
	if clean.Mode != "detail" {
		clean.ShowMarkdown = false
	}
	dropNames := func(in pageState) pageState {
		in.TeamName, in.SpaceID, in.SpaceName, in.ListID, in.ListName = "", "", "", "", ""
		return in
	}
	switch st.Mode {
	case "tasks":
		dropPage := clean
		dropPage.Page = 0
		dropFilter := dropPage
		dropFilter.DueFilter = ""
		names := dropNames(dropFilter)
		minimal := pageState{Mode: "tasks", TeamID: st.TeamID}
		if c, raw, ok := try(st, clean, dropPage, dropFilter, names, minimal); ok {
			return c, raw
		}
	case "detail":
		dropPage := clean
		dropPage.Page = 0
		dropFilter := dropPage
		dropFilter.DueFilter = ""
		dropMD := dropFilter
		dropMD.ShowMarkdown = false
		names := dropNames(dropMD)
		minimal := pageState{Mode: "detail", TeamID: st.TeamID, TaskID: st.TaskID}
		if c, raw, ok := try(st, clean, dropPage, dropFilter, dropMD, names, minimal); ok {
			return c, raw
		}
	case "spaces":
		dropFilter := clean
		dropFilter.DueFilter = ""
		names := dropNames(dropFilter)
		minimal := pageState{Mode: "spaces", TeamID: st.TeamID}
		if c, raw, ok := try(st, clean, dropFilter, names, minimal); ok {
			return c, raw
		}
	case "lists":
		dropFilter := clean
		dropFilter.DueFilter = ""
		names := dropFilter
		names.TeamName, names.SpaceName, names.ListName, names.ListID = "", "", "", ""
		minimal := pageState{Mode: "lists", TeamID: st.TeamID, SpaceID: st.SpaceID}
		if c, raw, ok := try(st, clean, dropFilter, names, minimal); ok {
			return c, raw
		}
	case "create", "review-create":
		names := st
		names.TeamName, names.SpaceName, names.ListName = "", "", ""
		names.ShowMarkdown = false
		dropFilter := names
		dropFilter.DueFilter = ""
		dropSpace := dropFilter
		dropSpace.SpaceID, dropSpace.SpaceName = "", ""
		dropPage := dropSpace
		dropPage.Page = 0
		core := pageState{
			Mode:        st.Mode,
			TeamID:      st.TeamID,
			ListID:      st.ListID,
			DraftID:     st.DraftID,
			Name:        st.Name,
			Description: st.Description,
			Status:      st.Status,
		}
		if c, raw, ok := try(st, names, dropFilter, dropSpace, dropPage, core); ok {
			return c, raw
		}
	case "edit", "review-edit":
		names := st
		names.TeamName, names.SpaceName, names.ListName, names.ListID = "", "", "", ""
		names.ShowMarkdown = false
		dropFilter := names
		dropFilter.DueFilter = ""
		dropSpace := dropFilter
		dropSpace.SpaceID, dropSpace.SpaceName = "", ""
		dropPage := dropSpace
		dropPage.Page = 0
		core := pageState{
			Mode:        st.Mode,
			TeamID:      st.TeamID,
			TaskID:      st.TaskID,
			DraftID:     st.DraftID,
			Name:        st.Name,
			Description: st.Description,
			Status:      st.Status,
		}
		if c, raw, ok := try(st, names, dropFilter, dropSpace, dropPage, core); ok {
			return c, raw
		}
	default:
		dropFilter := clean
		dropFilter.DueFilter = ""
		dropPage := dropFilter
		dropPage.Page = 0
		names := dropNames(dropPage)
		minimal := pageState{}
		if c, raw, ok := try(st, clean, dropFilter, dropPage, names, minimal); ok {
			return c, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

func (a *app) tokenFor(c *client) string {
	if c != nil {
		return c.token
	}
	return ""
}

// sanitizeStateNames redacts display names carried in state (team, space and
// list names) while leaving user-typed form draft fields untouched.
func sanitizeStateNames(st pageState, token string) pageState {
	st.TeamName = clipText(redactedInline(st.TeamName, token), maxNameChars)
	st.SpaceName = clipText(redactedInline(st.SpaceName, token), maxNameChars)
	st.ListName = clipText(redactedInline(st.ListName, token), maxNameChars)
	return st
}

func idContainsSecret(id, token string) bool {
	return id != "" && redactedInline(id, token) != id
}

// keyIDFor keeps ordinary IDs stable in component keys while hashing any ID
// that would otherwise echo a known secret into the view JSON.
func keyIDFor(id, token string) string {
	if !idContainsSecret(id, token) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "h-" + hex.EncodeToString(sum[:16])
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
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

func parseMorePage(raw string, current int) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 || n != current+1 {
		return 0, errors.New("invalid next page")
	}
	return n, nil
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, errors.New("invalid page request")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	token := a.tokenFor(a.api())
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
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "tasks" {
			return nil, errors.New("detail is only available in the task list")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if validID(id) != nil {
			return nil, errors.New("invalid task ID")
		}
		st.Mode, st.TaskID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		st.Name, st.Description, st.Status = "", "", ""
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "tasks" {
			return nil, errors.New("more is only available in the task list")
		}
		next, err := parseMorePage(strings.TrimPrefix(r.Action, moreActionPrefix), st.Page)
		if err != nil {
			return nil, err
		}
		st.Page, st.ShowMarkdown = next, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, teamActionPrefix) && r.Action != "team" {
		id := strings.TrimPrefix(r.Action, teamActionPrefix)
		if validID(id) != nil {
			return nil, errors.New("invalid workspace")
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" {
			name = id
		}
		st = pageState{Mode: "tasks", TeamID: id, TeamName: clipText(redactedInline(name, token), maxNameChars)}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, listsActionPrefix) && r.Action != "lists" {
		id := strings.TrimPrefix(r.Action, listsActionPrefix)
		if validID(id) != nil {
			return nil, errors.New("invalid space")
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" {
			name = id
		}
		st = pageState{Mode: "lists", TeamID: st.TeamID, TeamName: st.TeamName, SpaceID: id, SpaceName: clipText(redactedInline(name, token), maxNameChars), DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, createActionPrefix) && r.Action != "create" {
		id := strings.TrimPrefix(r.Action, createActionPrefix)
		if validID(id) != nil {
			return nil, errors.New("invalid list")
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" {
			name = id
		}
		st = pageState{Mode: "create", TeamID: st.TeamID, TeamName: st.TeamName, SpaceID: st.SpaceID, SpaceName: st.SpaceName, ListID: id, ListName: clipText(redactedInline(name, token), maxNameChars), DraftID: randomID(), DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "team":
		if err := validID(r.Values["id"]); err != nil || strings.TrimSpace(r.Values["name"]) == "" {
			return nil, errors.New("invalid workspace")
		}
		st = pageState{Mode: "tasks", TeamID: r.Values["id"], TeamName: clipText(redactedInline(r.Values["name"], token), maxNameChars)}
	case "teams":
		st = pageState{}
	case "spaces":
		st = pageState{Mode: "spaces", TeamID: st.TeamID, TeamName: st.TeamName, DueFilter: st.DueFilter}
	case "lists":
		if err := validID(r.Values["id"]); err != nil || strings.TrimSpace(r.Values["name"]) == "" {
			return nil, errors.New("invalid space")
		}
		st = pageState{Mode: "lists", TeamID: st.TeamID, TeamName: st.TeamName, SpaceID: r.Values["id"], SpaceName: clipText(redactedInline(r.Values["name"], token), maxNameChars), DueFilter: st.DueFilter}
	case "create":
		if st.Mode != "review-create" {
			if err := validID(r.Values["id"]); err != nil || strings.TrimSpace(r.Values["name"]) == "" {
				return nil, errors.New("invalid list")
			}
			st = pageState{Mode: "create", TeamID: st.TeamID, TeamName: st.TeamName, SpaceID: st.SpaceID, SpaceName: st.SpaceName, ListID: r.Values["id"], ListName: clipText(redactedInline(r.Values["name"], token), maxNameChars), DraftID: randomID(), DueFilter: st.DueFilter}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
		}
	case "more":
		if st.Mode != "tasks" {
			return nil, errors.New("more is only available in the task list")
		}
		next := st.Page + 1
		if v := strings.TrimSpace(r.Values["page"]); v != "" {
			parsed, err := parseMorePage(v, st.Page)
			if err != nil {
				return nil, err
			}
			next = parsed
		}
		st.Page, st.ShowMarkdown = next, false
	case "detail":
		if st.Mode != "tasks" {
			return nil, errors.New("detail is only available in the task list")
		}
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.TaskID, st.DraftID, st.ShowMarkdown = "detail", r.Values["id"], "", false
		st.Name, st.Description, st.Status = "", "", ""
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
		if st.Mode != "detail" || validID(st.TaskID) != nil {
			return nil, errors.New("task detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "edit":
		st.Mode = "edit"
		st.ShowMarkdown = false
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		if st.TeamID != "" {
			st.Mode = "tasks"
			st.TaskID, st.DraftID = "", ""
			st.Name, st.Description, st.Status = "", "", ""
			st.ShowMarkdown = false
		} else {
			st = pageState{}
		}
	case "review-create":
		in := createArgs{ListID: st.ListID, Name: r.Values["name"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Description, st.Mode = in.Name, in.Description, "review-create"
		st.ShowMarkdown = false
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit")
		}
	case "review-edit":
		in := statusArgs{TaskID: st.TaskID, Status: r.Values["status"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Status, st.Mode = in.Status, "review-edit"
		st.ShowMarkdown = false
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("status draft exceeds page state limit")
		}
	case "confirm-create":
		if !validDraftID(st.DraftID) {
			return nil, errors.New("missing draft ID")
		}
		raw, _ := json.Marshal(createArgs{ListID: st.ListID, Name: st.Name, Description: st.Description})
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "clickup_create_task", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "confirm-edit":
		if !validDraftID(st.DraftID) {
			return nil, errors.New("missing draft ID")
		}
		raw, _ := json.Marshal(statusArgs{TaskID: st.TaskID, Status: st.Status})
		out, err := a.doAction(ctx, "ui-edit:"+st.DraftID, "clickup_update_status", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

const (
	taskBatch    = 100 // tasks per ClickUp page
	maxViewTasks = 250 // keeps the accumulated list within the SDK's component limit
)

// collectTasks reads pages 0 through page so that Load more extends the list instead of replacing it.
// Filtered Team Tasks returns only tasks, so only a short page proves the end; a full page may have a successor.
// The two booleans report another page to check and a possible remote remainder hidden by the view cap.
func (a *app) collectTasks(ctx context.Context, c *client, teamID string, userID int64, page int) ([]task, bool, bool, error) {
	var out []task
	more := false
	for p := 0; p <= page && len(out)+taskBatch <= maxViewTasks; p++ {
		batch, err := c.tasks(ctx, teamID, userID, p)
		if err != nil {
			return nil, false, false, err
		}
		out = append(out, batch.Tasks...)
		more = len(batch.Tasks) == taskBatch
		if !more {
			break
		}
	}
	canLoad := more && len(out)+taskBatch <= maxViewTasks
	return out, canLoad, more && !canLoad, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("invalid page request")
	}
	t := textsFor(r.Locale)
	c := a.api()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	st = sanitizeStateNames(st, token)
	if st.Mode == "create" || st.Mode == "review-create" || st.Mode == "edit" || st.Mode == "review-edit" {
		return a.editorViewWithToken(r, st, token)
	}
	if st.Mode == "detail" {
		item, err := c.task(ctx, st.TaskID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		return detailViewWithToken(r, st, item, token), nil
	}
	if st.Mode == "spaces" {
		items, err := c.spaces(ctx, st.TeamID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		_, encodedState := boundStateForView(st)
		section := wire.Section{Title: t.spaces}
		seen := map[string]bool{}
		truncated := false
		for _, item := range items {
			if item.ID == "" || item.Name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if len(section.Items) >= maxViewTasks {
				truncated = true
				break
			}
			name := redactedInline(item.Name, token)
			id := redactedInline(item.ID, token)
			if name == "" || id == "" {
				continue
			}
			row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("space-", keyIDFor(item.ID, token)), Title: clipText(name, 1800), Subtitle: clipText(id, 500)}
			if validID(item.ID) == nil && !idContainsSecret(item.ID, token) {
				act := idAction(r, "lists", listsActionPrefix, item.ID, map[string]string{"id": item.ID, "name": clipText(name, maxNameChars)})
				row.Action = &act
			}
			section.Items = append(section.Items, row)
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.spaces})
		}
		return &wire.View{Title: t.spaces, State: encodedState, Sections: discloseLimit([]wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "teams"}}}}}, truncated, t)}, nil
	}
	if st.Mode == "lists" {
		items, err := c.lists(ctx, st.SpaceID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		_, encodedState := boundStateForView(st)
		section := wire.Section{Title: t.lists}
		seen := map[string]bool{}
		truncated := false
		for _, item := range items {
			if item.ID == "" || item.Name == "" || item.Archived || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if len(section.Items) >= maxViewTasks {
				truncated = true
				break
			}
			name := redactedInline(item.Name, token)
			id := redactedInline(item.ID, token)
			if name == "" || id == "" {
				continue
			}
			row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("list-", keyIDFor(item.ID, token)), Title: clipText(name, 1800), Subtitle: clipText(id, 500)}
			if validID(item.ID) == nil && !idContainsSecret(item.ID, token) {
				act := idAction(r, "create", createActionPrefix, item.ID, map[string]string{"id": item.ID, "name": clipText(name, maxNameChars)})
				row.Action = &act
			}
			section.Items = append(section.Items, row)
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.lists})
		}
		return &wire.View{Title: t.lists, State: encodedState, Sections: discloseLimit([]wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "spaces"}}}}}, truncated, t)}, nil
	}
	if st.Mode == "tasks" {
		me, err := c.user(ctx)
		if err != nil {
			a.recordFor(c, err)
			return nil, err
		}
		tasks, more, limited, err := a.collectTasks(ctx, c, st.TeamID, me.ID, st.Page)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		st, encodedState := boundStateForView(st)
		now := a.nowTime()
		loaded := make([]task, 0, min(len(tasks), maxViewTasks))
		seen := map[string]bool{}
		loadedTruncated := false
		for _, item := range tasks {
			if item.ID == "" || item.Name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if len(loaded) >= maxViewTasks {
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
			title := clipText(redactedInline(item.Name, token), 1800)
			if title == "" {
				title = clipText(redactedInline(item.ID, token), 1800)
			}
			subtitle := clipText(redactedInline(joinParts(item.Status.Status, item.List.Name, dayIn(item.DueDate, r.TZ)), token), 1800)
			row := wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("task-", keyIDFor(item.ID, token)),
				Title:    title,
				Subtitle: subtitle,
			}
			if validID(item.ID) == nil && !idContainsSecret(item.ID, token) {
				rowAction := detailRowAction(r, item.ID)
				row.Action = &rowAction
			}
			section.Items = append(section.Items, row)
		}
		shown := len(section.Items)
		if shown == 0 {
			emptyTitle := t.noTasks
			if st.DueFilter != "" {
				emptyTitle = t.noDueMatches
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		if st.DueFilter != "" && shown == 0 && more {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noDueMatchesMorePages, Style: wire.TextStyleSecondary})
		}
		if more {
			next := st
			next.Page++
			next.ShowMarkdown = false
			if _, err := encodeViewState(next); err == nil {
				act := moreActionFor(r, next.Page)
				section.More = &wire.More{Title: t.more, Action: act}
			}
		}
		wsTitle := clipText(redactedInline(st.TeamName, token), 1800)
		if wsTitle == "" {
			wsTitle = t.tasks
		}
		pushState := encodeStateForView(pageState{Mode: "spaces", TeamID: st.TeamID, TeamName: st.TeamName, DueFilter: st.DueFilter})
		sections := []wire.Section{section}
		if filterSection := dueFilterSection(r, t, st.DueFilter, matched); filterSection != nil {
			sections = append(sections, *filterSection)
		}
		sections = append(sections, wire.Section{Title: t.tasks, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "spaces", Push: &wire.Push{Title: t.spaces, State: pushState}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "teams"}},
		}})
		truncated := limited || loadedTruncated
		if truncated {
			text := t.limited
			if st.DueFilter != "" {
				text = clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800)
			}
			sections = append(sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentText, Text: text, Style: wire.TextStyleSecondary}}})
		}
		return &wire.View{Title: wsTitle, State: encodedState, Sections: sections}, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid task view")
	}
	teams, err := c.teams(ctx)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	st, encodedState := boundStateForView(st)
	section := wire.Section{Title: t.teams}
	seen := map[string]bool{}
	truncated := false
	for _, item := range teams {
		if item.ID == "" || item.Name == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if len(section.Items) >= maxViewTasks {
			truncated = true
			break
		}
		name := redactedInline(item.Name, token)
		id := redactedInline(item.ID, token)
		if name == "" || id == "" {
			continue
		}
		row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("team-", keyIDFor(item.ID, token)), Title: clipText(name, 1800), Subtitle: clipText(id, 500)}
		if validID(item.ID) == nil && !idContainsSecret(item.ID, token) {
			act := idAction(r, "team", teamActionPrefix, item.ID, map[string]string{"id": item.ID, "name": clipText(name, maxNameChars)})
			row.Action = &act
		}
		section.Items = append(section.Items, row)
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.teams})
	}
	return &wire.View{Title: t.tasks, State: encodedState, Sections: discloseLimit([]wire.Section{section}, truncated, t)}, nil
}

func discloseLimit(sections []wire.Section, truncated bool, t *texts) []wire.Section {
	if truncated {
		sections = append(sections, wire.Section{Items: []wire.Component{{
			Type: wire.ComponentText, Text: t.limited, Style: wire.TextStyleSecondary,
		}}})
	}
	return sections
}

func moreActionFor(r *ext.UIRequest, nextPage int) wire.Action {
	act := wire.Action{ID: "more", Values: map[string]string{"page": strconv.Itoa(nextPage)}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+strconv.Itoa(nextPage)) <= maxActionIDRunes {
		act.ID = moreActionPrefix + strconv.Itoa(nextPage)
	}
	return act
}

func detailRowAction(r *ext.UIRequest, id string) wire.Action {
	return idAction(r, "detail", detailActionPrefix, id, map[string]string{"id": id})
}

func idAction(r *ext.UIRequest, base, prefix, id string, values map[string]string) wire.Action {
	act := wire.Action{ID: base, Values: values}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(prefix+id) <= maxActionIDRunes {
		act.ID = prefix + id
	}
	return act
}

// dueFilterSection builds the task list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// all option uses the nonempty sentinel value "all"; clearing the filter uses
// the dedicated clear-due-filter action id.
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

func (a *app) editorView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	token := a.tokenFor(a.api())
	return a.editorViewWithToken(r, st, token)
}

func (a *app) editorViewWithToken(r *ext.UIRequest, st pageState, token string) (*wire.View, error) {
	t := textsFor(r.Locale)
	st = sanitizeStateNames(st, token)
	if st.Mode == "review-create" || st.Mode == "review-edit" {
		action, back := "confirm-create", "create"
		headline := redactedInline(st.Name, token)
		if st.Mode == "review-edit" {
			if err := (statusArgs{TaskID: st.TaskID, Status: st.Status}).validate(); err != nil {
				return nil, err
			}
			action, back = "confirm-edit", "edit"
			headline = redactedInline(st.Status, token)
		} else {
			if err := (createArgs{ListID: st.ListID, Name: st.Name, Description: st.Description}).validate(); err != nil {
				return nil, err
			}
		}
		if headline == "" {
			headline = "…"
		}
		st, encodedState := boundStateForView(st)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(headline, 1800)}}
		if st.Mode == "review-create" && st.Description != "" {
			if desc := redactedMultiline(st.Description, token); desc != "" {
				items = append(items, capComponents(textComponents(clipText(desc, 60000)), max(1, wire.ItemsMost-len(items)-2))...)
			}
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Confirm: clipText(t.review+"\n"+headline, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: back}})
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
	}
	st, encodedState := boundStateForView(st)
	var items []wire.Component
	action := "review-create"
	if st.Mode == "edit" {
		action = "review-edit"
		items = []wire.Component{{Type: wire.ComponentField, Kind: "text", Name: "status", Label: t.status, Value: clipText(st.Status, wire.StringMost)}}
	} else {
		items = []wire.Component{{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)}, {Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)}}
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Submit: true}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Items: items}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item task) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item task, token string) *wire.View {
	locale := ""
	zone := ""
	if r != nil {
		locale = r.Locale
		zone = r.TZ
	}
	t := textsFor(locale)
	st = sanitizeStateNames(st, token)
	secretID := idContainsSecret(item.ID, token) || idContainsSecret(st.TaskID, token) || idContainsSecret(st.TeamID, token)
	if secretID {
		st = pageState{}
	}
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token, zone)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	statusName := redactedInline(item.Status.Status, token)
	listName := redactedInline(item.List.Name, token)
	head := t.status + ": " + statusName + " · " + t.list + ": " + listName
	if day := redactedInline(dayIn(item.DueDate, zone), token); day != "" {
		head += " · " + t.due + ": " + day
	}
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(head, 1800)}}
	if link := safeRedactedTaskLink(item.URL, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if hasContent && !secretID {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	editState := pageState{
		Mode:         "edit",
		TeamID:       st.TeamID,
		TeamName:     st.TeamName,
		TaskID:       item.ID,
		Status:       clipText(redactedInline(item.Status.Status, token), maxStatusChars),
		DraftID:      randomID(),
		DueFilter:    st.DueFilter,
		ShowMarkdown: false,
	}
	if !secretID {
		editAction := &wire.Action{ID: "edit", Push: &wire.Push{Title: t.update, State: encodeStateForView(editState)}}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.update, Action: editAction})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(redactedInline(item.Name, token), 1800)
	if title == "" {
		title = clipText(redactedInline(item.ID, token), 1800)
	}
	if title == "" {
		title = t.tasks
	}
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
	if descText := redactedMultiline(item.Description, token); descText != "" {
		remaining := wire.ItemsMost - used
		desc := capComponents(textComponents(clipText(descText, 60000)), remaining)
		if len(desc) > 0 {
			sections = append(sections, wire.Section{Title: t.description, Items: desc})
		}
	}
	return &wire.View{Title: clipText(title, 1800), State: encodedState, Sections: sections}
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
// description without building or redacting the full brief.
func hasMarkdownBriefContent(item task) bool {
	return hasVisibleBriefText(item.Name) || hasVisibleBriefText(item.Description)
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
// title, localized status, due date and list labels and the redacted
// description keep line breaks; whole lines are included only while the text
// stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item task, t *texts, token, zone string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Name, token)
	description := redactedMultiline(item.Description, token)
	var w briefLineWriter
	id := clipRunesBytes(redactedInline(item.ID, token), 64, 128)
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, id)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, id, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	status := redactedInline(item.Status.Status, token)
	if status == "" {
		status = t.markdownNone
	} else {
		status = clipRunesBytes(status, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownStatus, status))
	due := t.markdownNone
	if day := redactedInline(dayIn(item.DueDate, zone), token); day != "" {
		due = clipRunesBytes(day, maxMarkdownDueRunes, maxMarkdownDueBytes)
	}
	w.add(fmt.Sprintf(t.markdownDue, due))
	listName := redactedInline(item.List.Name, token)
	if listName == "" {
		listName = t.markdownNone
	} else {
		listName = clipRunesBytes(listName, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownList, listName))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	return markdownBrief{
		Text:       w.b.String(),
		Shown:      w.shown,
		Total:      w.total,
		Truncated:  w.shown < w.total || titleClipped,
		HasContent: true,
	}
}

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

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 240 {
				out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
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
