package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode         string   `json:"m,omitempty"`
	ProjectID    string   `json:"p,omitempty"`
	ProjectName  string   `json:"n,omitempty"`
	Identifier   string   `json:"r,omitempty"`
	WorkItemID   string   `json:"i,omitempty"`
	Sequence     int64    `json:"s,omitempty"`
	Cursor       string   `json:"c,omitempty"`
	History      []string `json:"h,omitempty"`
	DraftID      string   `json:"d,omitempty"`
	Name         string   `json:"t,omitempty"`
	Description  string   `json:"b,omitempty"`
	Priority     string   `json:"y,omitempty"`
	StateID      string   `json:"g,omitempty"`
	TargetDate   string   `json:"e,omitempty"`
	FocusFilter  string   `json:"f,omitempty"`
	ShowMarkdown bool     `json:"x,omitempty"`
}

const (
	// focusFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	projectActionPrefix      = "project:"
	detailActionPrefix       = "detail:"
	moreActionPrefix         = "more:"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown work item brief
	// to the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownDueRunes   = 200
	maxMarkdownDueBytes   = 400
)

func validFocusFilter(value string) bool {
	return value == "high" || value == "overdue"
}

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// encodeStateBounded keeps the view state within the wire limit by dropping
// optional fields in order: draft fields, History, Cursor, FocusFilter,
// ShowMarkdown, ProjectName and Identifier. ProjectID is always preserved and
// detail states keep ProjectID with WorkItemID so the next page request stays
// valid; only when even the minimal identity state cannot fit does it fail.
func encodeStateBounded(st pageState) (string, error) {
	try := func(candidates ...pageState) (string, error) {
		for _, candidate := range candidates {
			if raw, err := encodeViewState(candidate); err == nil {
				return raw, nil
			}
		}
		return "", errors.New("page state exceeds wire limit")
	}
	clean := st
	clean.Name, clean.Description, clean.TargetDate, clean.DraftID = "", "", "", ""
	if st.Mode == "items" {
		clean.ShowMarkdown = false
	}
	switch st.Mode {
	case "items":
		dropHistory := clean
		dropHistory.History = nil
		dropCursor := dropHistory
		dropCursor.Cursor = ""
		dropFilter := dropCursor
		dropFilter.FocusFilter = ""
		dropNames := dropFilter
		dropNames.ProjectName, dropNames.Identifier = "", ""
		minimal := pageState{Mode: "items", ProjectID: st.ProjectID}
		return try(st, clean, dropHistory, dropCursor, dropFilter, dropNames, minimal)
	case "detail":
		dropHistory := clean
		dropHistory.History = nil
		dropCursor := dropHistory
		dropCursor.Cursor = ""
		dropFocus := dropCursor
		dropFocus.FocusFilter = ""
		dropMarkdown := dropFocus
		dropMarkdown.ShowMarkdown = false
		dropNames := dropMarkdown
		dropNames.ProjectName, dropNames.Identifier = "", ""
		dropSequence := dropNames
		dropSequence.Sequence = 0
		minimal := pageState{Mode: "detail", ProjectID: st.ProjectID, WorkItemID: st.WorkItemID}
		return try(st, clean, dropHistory, dropCursor, dropFocus, dropMarkdown, dropNames, dropSequence, minimal)
	case "create", "review-create", "edit", "review-edit":
		base := st
		base.History, base.Cursor = nil, ""
		base.FocusFilter, base.ShowMarkdown = "", false
		base.ProjectName, base.Identifier = "", ""
		draftLess := base
		draftLess.Name, draftLess.Description, draftLess.TargetDate = "", "", ""
		minimal := pageState{Mode: st.Mode, ProjectID: st.ProjectID, DraftID: st.DraftID}
		return try(st, clean, base, draftLess, minimal)
	default:
		dropHistory := clean
		dropHistory.History = nil
		dropCursor := dropHistory
		dropCursor.Cursor = ""
		return try(st, clean, dropHistory, dropCursor, pageState{})
	}
}

// encodeStateForView returns a bounded view state. If no state with the
// required identity fits, it falls back to the empty root state instead of an
// invalid state missing ProjectID.
func encodeStateForView(st pageState) string {
	if raw, err := encodeStateBounded(st); err == nil {
		return raw
	}
	return ext.EncodeState(pageState{})
}

func encodeEditPushState(st pageState) (string, bool) {
	if raw, err := encodeViewState(st); err == nil {
		return raw, true
	}
	minimal := pageState{Mode: st.Mode, ProjectID: st.ProjectID, WorkItemID: st.WorkItemID, Priority: st.Priority,
		StateID: st.StateID, DraftID: st.DraftID, FocusFilter: st.FocusFilter}
	if raw, err := encodeViewState(minimal); err == nil {
		return raw, true
	}
	return "", false
}

func encodeCreatePushState(st pageState) (string, bool) {
	if raw, err := encodeViewState(st); err == nil {
		return raw, true
	}
	minimal := pageState{Mode: st.Mode, ProjectID: st.ProjectID, DraftID: st.DraftID, FocusFilter: st.FocusFilter}
	if raw, err := encodeViewState(minimal); err == nil {
		return raw, true
	}
	return "", false
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	var st pageState
	if r.State != "" {
		if len(r.State) > wire.StateMost {
			return pageState{}, errors.New("invalid page state")
		}
		raw := []byte(r.State)
		if checkStrictJSONObject(raw, wire.StateMost, true, true) != nil {
			return pageState{}, errors.New("invalid page state")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if _, err := dec.Token(); err != io.EOF {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if (st.ProjectID != "" && validID(st.ProjectID) != nil) ||
		(st.WorkItemID != "" && validID(st.WorkItemID) != nil) ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		(st.StateID != "" && validID(st.StateID) != nil) ||
		(st.Priority != "" && !validPriority(st.Priority)) ||
		validDate(st.TargetDate) != nil ||
		validText(st.ProjectName, maxProjectNameChars, false) != nil ||
		validText(st.Identifier, maxProjectIdentChars, false) != nil ||
		len(st.Identifier) > maxProjectIdentBytes ||
		validText(st.Name, maxNameChars, false) != nil ||
		validText(st.Description, maxDescriptionChars, true) != nil ||
		len(st.History) > 10 ||
		validCursor(st.Cursor) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "items", "create", "review-create", "detail", "edit", "review-edit":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.FocusFilter != "" && !validFocusFilter(st.FocusFilter) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	seen := map[string]bool{}
	for _, c := range st.History {
		if validCursor(c) != nil || seen[c] {
			return pageState{}, errors.New("invalid page state")
		}
		seen[c] = true
	}
	if len(st.History) > 0 && seen[st.Cursor] {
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

func applyMoreState(st pageState, nextCursor string) (pageState, error) {
	if err := validCursor(st.Cursor); err != nil {
		return st, errors.New("no valid next cursor")
	}
	if err := validCursor(nextCursor); err != nil || nextCursor == "" || nextCursor == st.Cursor || slices.Contains(st.History, nextCursor) {
		return st, errors.New("invalid next cursor")
	}
	st.History = append(st.History, st.Cursor)
	if len(st.History) > 10 {
		st.History = st.History[len(st.History)-10:]
	}
	st.Cursor = nextCursor
	st.ShowMarkdown = false
	return st, nil
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, projectActionPrefix) && r.Action != "project" {
		id := strings.TrimPrefix(r.Action, projectActionPrefix)
		if err := validID(id); err != nil {
			return nil, err
		}
		name := sanitizeInline(r.Values["name"])
		if name == "" {
			name = id
		}
		ident := sanitizeInline(r.Values["identifier"])
		if len([]rune(name)) > maxProjectNameChars || len([]rune(ident)) > maxProjectIdentChars || len(ident) > maxProjectIdentBytes {
			return nil, errors.New("invalid project metadata")
		}
		st = pageState{Mode: "items", ProjectID: id, ProjectName: name, Identifier: ident}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the work item list")
		}
		filter, ok := focusFilterActionValue(strings.TrimPrefix(r.Action, focusFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "items" {
			return nil, errors.New("detail is only available in the work item list")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if validID(id) != nil {
			return nil, errors.New("invalid work item ID")
		}
		st.Mode, st.WorkItemID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" && st.Mode != "items" {
			return nil, errors.New("more is only available in the work item or project list")
		}
		next, err := applyMoreState(st, strings.TrimPrefix(r.Action, moreActionPrefix))
		if err != nil {
			return nil, err
		}
		v, err := a.page(ctx, r, next)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "project":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		name := sanitizeInline(r.Values["name"])
		ident := sanitizeInline(r.Values["identifier"])
		if name == "" || len([]rune(r.Values["name"])) > maxProjectNameChars ||
			len([]rune(r.Values["identifier"])) > maxProjectIdentChars ||
			len(ident) > maxProjectIdentBytes {
			return nil, errors.New("invalid project metadata")
		}
		st = pageState{Mode: "items", ProjectID: r.Values["id"], ProjectName: name, Identifier: ident}
	case "projects":
		st = pageState{}
	case "more":
		if st.Mode != "" && st.Mode != "items" {
			return nil, errors.New("more is only available in the work item or project list")
		}
		st, err = applyMoreState(st, r.Values["cursor"])
		if err != nil {
			return nil, err
		}
	case "previous":
		if len(st.History) == 0 {
			st.Cursor = ""
		} else {
			st.Cursor = st.History[len(st.History)-1]
			st.History = st.History[:len(st.History)-1]
		}
		st.ShowMarkdown = false
	case "focus-filter":
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the work item list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
	case "clear-focus-filter":
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the work item list")
		}
		st.FocusFilter, st.ShowMarkdown = "", false
	case "detail":
		if st.Mode != "items" {
			return nil, errors.New("detail is only available in the work item list")
		}
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.WorkItemID, st.DraftID, st.ShowMarkdown = "detail", r.Values["id"], "", false
	case "markdown", "md":
		if st.Mode != "detail" || validID(st.WorkItemID) != nil {
			return nil, errors.New("work item detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, Identifier: st.Identifier, DraftID: randomID(), FocusFilter: st.FocusFilter}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		}
	case "edit":
		st.Mode = "edit"
		st.ShowMarkdown = false
		if validDraftID(st.DraftID) != nil {
			st.DraftID = randomID()
		}
	case "back":
		st.Mode, st.WorkItemID, st.DraftID = "items", "", ""
		st.Name, st.Description, st.Priority, st.StateID, st.TargetDate = "", "", "", "", ""
		st.ShowMarkdown = false
	case "review-create":
		in := createArgs{ProjectID: st.ProjectID, Name: r.Values["name"], Description: r.Values["description"], Priority: r.Values["priority"], StateID: r.Values["state_id"], TargetDate: r.Values["target_date"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Description, st.Priority, st.StateID, st.TargetDate = in.Name, in.Description, in.Priority, in.StateID, in.TargetDate
		st.Mode = "review-create"
		if _, err := encodeViewState(st); err != nil {
			return nil, errors.New("work item draft exceeds page state limit; use the plane_create_work_item action")
		}
	case "review-edit":
		in := updateArgs{ProjectID: st.ProjectID, WorkItemID: st.WorkItemID, Priority: r.Values["priority"], StateID: r.Values["state_id"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Priority, st.StateID, st.Mode = in.Priority, in.StateID, "review-edit"
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		in := createArgs{ProjectID: st.ProjectID, Name: st.Name, Description: st.Description, Priority: st.Priority, StateID: st.StateID, TargetDate: st.TargetDate}
		raw, _ := json.Marshal(in)
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "plane_create_work_item", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "confirm-edit":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		in := updateArgs{ProjectID: st.ProjectID, WorkItemID: st.WorkItemID, Priority: st.Priority, StateID: st.StateID}
		raw, _ := json.Marshal(in)
		out, err := a.doAction(ctx, "ui-edit:"+st.DraftID, "plane_update_work_item", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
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
	maxViewRecords  = 250
	maxCollectPages = 20
)

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:])
}

func workItemTitle(item workItem) string {
	return workItemTitleWithToken(item, "")
}

func workItemTitleWithToken(item workItem, token string) string {
	if s := sanitizeInlineToken(item.Name, token); s != "" {
		return s
	}
	if item.SequenceID > 0 {
		return fmt.Sprintf("#%d", item.SequenceID)
	}
	if s := sanitizeInlineToken(item.ID, token); s != "" {
		return s
	}
	return "Work item"
}

type collectedPage[T any] struct {
	Results         []T
	NextCursor      string
	NextPageResults bool
	TotalResults    int
	History         []string
	Cursor          string
	Truncated       bool
}

// collectPages reads the pages the view has gone through, the earlier cursors in History and then the current one, so
// that Load more answers the whole list, longer. Only accepted unique renderable records count toward maxViewRecords.
// When the tail page yields zero accepted records despite a non-empty server batch and a valid unseen next cursor,
// collection continues past filtered pages up to maxCollectPages rather than terminating pagination prematurely; an
// empty server batch stops immediately. Truncated records whether collection stopped at a loading cap while more
// server pages remained.
func collectPages[T any](st pageState, fetch func(cursor string) (page[T], error), accept func(T) bool) (collectedPage[T], error) {
	var out collectedPage[T]
	cursors := append(slices.Clone(st.History), st.Cursor)
	seenCursors := map[string]bool{}
	for _, cursor := range cursors {
		seenCursors[cursor] = true
	}

	var keptCursors []string
	fetched := 0
	lastAdded := 0
	lastBatchEmpty := false
	lastNext := ""
	lastHasMore := false

	processBatch := func(cursor string, batch page[T]) {
		added := 0
		for idx, item := range batch.Results {
			if len(out.Results) >= maxViewRecords {
				if idx < len(batch.Results) {
					out.Truncated = true
				}
				break
			}
			if accept != nil && !accept(item) {
				continue
			}
			out.Results = append(out.Results, item)
			added++
		}
		lastAdded = added
		lastBatchEmpty = len(batch.Results) == 0
		lastNext = batch.NextCursor
		lastHasMore = batch.NextPageResults
		out.TotalResults = batch.TotalResults
		if added > 0 {
			keptCursors = append(keptCursors, cursor)
		}
	}

	for _, cursor := range cursors {
		if len(out.Results) >= maxViewRecords || fetched >= maxCollectPages {
			break
		}
		fetched++
		batch, err := fetch(cursor)
		if err != nil {
			return collectedPage[T]{}, err
		}
		processBatch(cursor, batch)
		if lastBatchEmpty {
			lastHasMore = false
			lastNext = ""
			break
		}
	}

	for lastAdded == 0 && !lastBatchEmpty && lastHasMore &&
		lastNext != "" && !seenCursors[lastNext] && validCursor(lastNext) == nil &&
		len(out.Results) < maxViewRecords && fetched < maxCollectPages {
		cursor := lastNext
		seenCursors[cursor] = true
		fetched++
		batch, err := fetch(cursor)
		if err != nil {
			return collectedPage[T]{}, err
		}
		processBatch(cursor, batch)
		if lastBatchEmpty {
			lastHasMore = false
			lastNext = ""
			break
		}
	}

	out.NextCursor = lastNext
	out.NextPageResults = lastHasMore
	if lastHasMore && !lastBatchEmpty && (len(out.Results) >= maxViewRecords || fetched >= maxCollectPages) {
		out.Truncated = true
	}
	if len(out.Results) >= maxViewRecords || fetched >= maxCollectPages || lastBatchEmpty ||
		out.NextCursor == "" || seenCursors[out.NextCursor] || validCursor(out.NextCursor) != nil {
		out.NextPageResults = false
		out.NextCursor = ""
	}
	if len(keptCursors) > 0 {
		out.Cursor = keptCursors[len(keptCursors)-1]
		out.History = keptCursors[:len(keptCursors)-1]
		if len(out.History) > 10 {
			out.History = out.History[len(out.History)-10:]
		}
	} else {
		out.Cursor = st.Cursor
		out.History = st.History
	}
	return out, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	c, workspace, _, _, gen := a.snapshot()
	if c == nil || !c.configured() || workspace == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	switch st.Mode {
	case "items", "create", "review-create", "detail", "edit", "review-edit":
		if err := validID(st.ProjectID); err != nil {
			return nil, err
		}
	case "":
		seenProj := map[string]bool{}
		page, err := collectPages(st, func(cursor string) (page[project], error) {
			return c.projects(ctx, workspace, cursor)
		}, func(p project) bool {
			if validID(p.ID) != nil || sanitizeInlineToken(p.Name, token) == "" || seenProj[p.ID] {
				return false
			}
			seenProj[p.ID] = true
			return true
		})
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		st.History, st.Cursor = page.History, page.Cursor
		v := &wire.View{Title: t.projects, State: encodeStateForView(st)}
		section := wire.Section{Title: t.projects}
		for _, proj := range page.Results {
			cleanName := sanitizeInlineToken(proj.Name, token)
			cleanIdent := sanitizeInlineToken(proj.Identifier, token)
			identVal := clipBytesUTF8(clipText(cleanIdent, maxProjectIdentChars), maxProjectIdentBytes)
			projectAction := &wire.Action{ID: "project", Values: map[string]string{
				"id":         proj.ID,
				"name":       clipText(cleanName, maxProjectNameChars),
				"identifier": identVal,
			}}
			if r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(projectActionPrefix+proj.ID) <= maxActionIDRunes {
				projectAction.ID = projectActionPrefix + proj.ID
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("project-", proj.ID),
				Title:    clipText(cleanName, 1800),
				Subtitle: clipText(cleanIdent, 200),
				Action:   projectAction,
			})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		if page.NextPageResults && page.NextCursor != "" {
			next := st
			next.History = append(slices.Clone(st.History), st.Cursor)
			if len(next.History) > 10 {
				next.History = next.History[len(next.History)-10:]
			}
			next.Cursor = page.NextCursor
			if _, err := encodeViewState(next); err == nil {
				moreAction := wire.Action{ID: "more", Values: map[string]string{"cursor": page.NextCursor}}
				if r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+page.NextCursor) <= maxActionIDRunes {
					moreAction.ID = moreActionPrefix + page.NextCursor
				}
				section.More = &wire.More{Title: t.more, Action: moreAction}
			}
		}
		v.Sections = []wire.Section{section}
		return v, nil
	default:
		return nil, errors.New("invalid Plane view")
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, c, workspace, r, st)
	}
	if st.Mode == "items" {
		seenItems := map[string]bool{}
		page, err := collectPages(st, func(cursor string) (page[workItem], error) {
			return c.workItems(ctx, workspace, st.ProjectID, cursor)
		}, func(item workItem) bool {
			if validID(item.ID) != nil || sanitizeInlineToken(item.Name, token) == "" || seenItems[item.ID] {
				return false
			}
			seenItems[item.ID] = true
			return true
		})
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		st.History, st.Cursor = page.History, page.Cursor
		v := &wire.View{Title: clipText(sanitizeInlineToken(st.ProjectName, token), 1800), State: encodeStateForView(st)}
		section := wire.Section{}
		seenKeys := map[string]bool{}
		now := a.nowTime()
		matched := 0
		for _, item := range page.Results {
			if !focusItemMatches(item, st.FocusFilter, now) {
				continue
			}
			key := ""
			if item.SequenceID > 0 {
				candidate := fmt.Sprintf("item-%d", item.SequenceID)
				if !seenKeys[candidate] {
					key = candidate
				}
			}
			if key == "" {
				key = boundedKey("item-", item.ID)
			}
			if seenKeys[key] {
				sum := sha256.Sum256([]byte(item.ID))
				key = "item-h-" + hex.EncodeToString(sum[:])
			}
			if seenKeys[key] {
				continue
			}
			seenKeys[key] = true
			matched++
			subtitle := clipText(fmt.Sprintf("#%d · %s · %s", item.SequenceID, clipText(sanitizeInlineToken(item.State.Name, token), 100), clipText(sanitizeInlineToken(item.Priority, token), 40)), 1800)
			rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
			if r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+item.ID) <= maxActionIDRunes {
				rowAction.ID = detailActionPrefix + item.ID
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      key,
				Title:    clipText(sanitizeInlineToken(item.Name, token), 1800),
				Subtitle: subtitle,
				Action:   rowAction,
			})
		}
		section.Title = fmt.Sprintf(t.items, len(section.Items))
		if len(section.Items) == 0 {
			emptyTitle := t.noItems
			if st.FocusFilter != "" {
				emptyTitle = t.noFocusMatches
				if page.NextPageResults && page.NextCursor != "" {
					emptyTitle = t.noFocusMatchesMore
				}
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		if page.NextPageResults && page.NextCursor != "" {
			// Offer Load more only when the complete next state, including the
			// active focus filter, fits the wire limit.
			next := st
			next.History = append(slices.Clone(st.History), st.Cursor)
			if len(next.History) > 10 {
				next.History = next.History[len(next.History)-10:]
			}
			next.Cursor = page.NextCursor
			next.ShowMarkdown = false
			if _, err := encodeViewState(next); err == nil {
				moreAction := wire.Action{ID: "more", Values: map[string]string{"cursor": page.NextCursor}}
				if r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+page.NextCursor) <= maxActionIDRunes {
					moreAction.ID = moreActionPrefix + page.NextCursor
				}
				section.More = &wire.More{Title: t.more, Action: moreAction}
			}
		}
		if page.Truncated {
			loaded := len(page.Results)
			if loaded > 0 {
				section.Footer = fmt.Sprintf(t.workItemsTruncated, loaded)
			} else {
				section.Footer = t.workItemsTruncatedEmpty
			}
		}
		v.Sections = []wire.Section{section}
		v.Sections = append(v.Sections, *focusFilterSection(r, t, st.FocusFilter, matched))
		createState := pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, Identifier: st.Identifier, DraftID: randomID(), FocusFilter: st.FocusFilter}
		createAction := &wire.Action{ID: "create"}
		if raw, ok := encodeCreatePushState(createState); ok {
			createAction = &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: raw}}
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.work, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: createAction},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "projects"}},
		}})
		return v, nil
	}
	if err := validID(st.WorkItemID); err != nil {
		return nil, err
	}
	item, err := c.workItem(ctx, workspace, st.ProjectID, st.WorkItemID)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	if st.Mode == "edit" {
		st.Priority = priorityValue(item.Priority)
		if validID(item.State.ID) == nil {
			st.StateID = item.State.ID
		} else {
			st.StateID = ""
		}
	}
	if st.Mode == "edit" || st.Mode == "review-edit" {
		states, err := c.states(ctx, workspace, st.ProjectID)
		if err != nil {
			return nil, err
		}
		return editViewWithToken(r, st, states, token), nil
	}
	st.Sequence = item.SequenceID
	if ident := sanitizeInlineToken(item.ProjectIdentifier, token); ident != "" {
		st.Identifier = clipBytesUTF8(clipText(ident, maxProjectIdentChars), maxProjectIdentBytes)
	}
	return detailViewWithToken(r, st, item, c.itemURL(item), token), nil
}

// focusFilterValue decodes a page focus filter action value. Empty or "all"
// clears the filter; "high" and "overdue" select that filter.
func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "high", "overdue":
		return raw, true
	default:
		return "", false
	}
}

// focusFilterActionValue decodes the value carried in a focus-filter:<value>
// action id. The colon form always names one of the three options explicitly.
func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "high", "overdue":
		return raw, true
	default:
		return "", false
	}
}

func activeFocusKey(active string) string {
	if active == "" {
		return "all"
	}
	return active
}

// focusFilterSection builds the work item list quick filter. On UI version 2
// and newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// "all" choice uses the nonempty sentinel value "all".
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"high", t.focusHigh},
		{"overdue", t.focusOverdue},
	}
	activeLabel := t.focusAll
	key := activeFocusKey(active)
	for _, opt := range options {
		if opt.value == key {
			activeLabel = opt.title
		}
	}
	sec := &wire.Section{Title: t.focusFilter}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.activeFocusFilter, activeLabel, matched), 1800)})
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
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "focus", Value: key, Choices: choices, Action: &wire.Action{ID: "focus-filter"}})
	} else {
		for _, opt := range options {
			actionID := "focus-filter"
			if r != nil && r.UIVersion < minActionValuesUIVersion {
				actionID = focusFilterActionPrefix + opt.value
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(opt.title, 200), Action: &wire.Action{ID: actionID, Values: map[string]string{"focus": opt.value}}})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearFocusFilter, Action: &wire.Action{ID: "clear-focus-filter"}})
	}
	return sec
}

func (a *app) createView(ctx context.Context, c *client, workspace string, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	token := ""
	if c != nil {
		token = c.token
	}
	if st.Mode == "review-create" {
		cleanName := sanitizeInlineToken(st.Name, token)
		if cleanName == "" {
			cleanName = "…"
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanName, 1800)}}
		if desc := redactSecretsMultiline(st.Description, token); strings.TrimSpace(desc) != "" {
			items = append(items, textComponents(desc)...)
		}
		metaText := clipText(t.priority+": "+sanitizeInlineToken(st.Priority, token)+" · "+t.due+": "+sanitizeInlineToken(st.TargetDate, token), 1800)
		items = append(items, wire.Component{Type: wire.ComponentText, Text: metaText})
		confirmText := clipText(t.create+"\n"+cleanName, wire.StringMost)
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: confirmText}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: encodeStateForView(st), Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	states, err := c.states(ctx, workspace, st.ProjectID)
	if err != nil {
		return nil, err
	}
	// Form fields keep the draft exactly as typed; only display areas redact.
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.body, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "priority", Label: t.priority, Value: priorityValue(st.Priority), Choices: priorityChoices(t)},
		{Type: wire.ComponentField, Kind: "text", Name: "target_date", Label: t.dueHint, Value: clipText(st.TargetDate, wire.StringMost)},
	}
	if choices := stateChoicesWithToken(states, st.StateID, token); len(choices) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: stateValue(st.StateID, choices), Choices: choices})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: t.create, State: encodeStateForView(st), Sections: []wire.Section{{Items: items}}}, nil
}

func editView(r *ext.UIRequest, st pageState, states []workflowState) *wire.View {
	return editViewWithToken(r, st, states, "")
}

func editViewWithToken(r *ext.UIRequest, st pageState, states []workflowState, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	if st.Mode == "review-edit" {
		items := make([]wire.Component, 0, 4)
		confirmLines := []string{t.save}
		if st.StateID != "" {
			stateName := sanitizeInlineToken(st.StateID, token)
			for _, state := range states {
				if state.ID == st.StateID {
					if clean := sanitizeInlineToken(state.Name, token); clean != "" {
						stateName = clean
						break
					}
				}
			}
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.state+": "+stateName, 1800)})
			confirmLines = append(confirmLines, t.state+": "+clipText(stateName, 200))
		}
		if cleanPriority := sanitizeInlineToken(st.Priority, token); cleanPriority != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.priority+": "+cleanPriority, 1800)})
			confirmLines = append(confirmLines, t.priority+": "+clipText(cleanPriority, 40))
		}
		confirmText := clipText(strings.Join(confirmLines, "\n"), wire.StringMost)
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-edit", Confirm: confirmText}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "edit"}},
		)
		return &wire.View{Title: t.review, State: encodeStateForView(st), Sections: []wire.Section{{Items: items}}}
	}
	choices := stateChoicesWithToken(states, st.StateID, token)
	items := make([]wire.Component, 0, 4)
	if st.StateID != "" && hasChoice(choices, st.StateID) {
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: st.StateID, Choices: choices})
	} else {
		// Fail closed when the work item's current state cannot be represented in the bounded choice list:
		// omitting state_id allows priority-only edits without silently overwriting the item's state.
		st.StateID = ""
	}
	items = append(items,
		wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "priority", Label: t.priority, Value: priorityValue(st.Priority), Choices: priorityChoices(t)},
		wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-edit", Submit: true}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	return &wire.View{Title: t.edit, State: encodeStateForView(st), Sections: []wire.Section{{Items: items}}}
}

func detailView(r *ext.UIRequest, st pageState, item workItem, link string) *wire.View {
	return detailViewWithToken(r, st, item, link, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item workItem, link, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token)
	}
	stateText := clipText(t.state+": "+clipText(sanitizeInlineToken(item.State.Name, token), 1600)+" · "+t.priority+": "+clipText(sanitizeInlineToken(item.Priority, token), 40), 1800)
	dueText := clipText(t.due+": "+clipText(sanitizeInlineToken(item.TargetDate, token), 100), 1800)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: stateText},
		{Type: wire.ComponentText, Text: dueText},
	}
	if link != "" && httpsLink(link) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	editStateID := ""
	if validID(item.State.ID) == nil {
		editStateID = item.State.ID
	}
	editState := pageState{
		Mode:        "edit",
		ProjectID:   st.ProjectID,
		ProjectName: st.ProjectName,
		Identifier:  st.Identifier,
		WorkItemID:  st.WorkItemID,
		Priority:    priorityValue(item.Priority),
		StateID:     editStateID,
		DraftID:     randomID(),
		FocusFilter: st.FocusFilter,
	}
	editAction := &wire.Action{ID: "edit"}
	if raw, ok := encodeEditPushState(editState); ok {
		editAction = &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: raw}}
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: editAction},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	sections := []wire.Section{{Title: fmt.Sprintf("#%d", item.SequenceID), Items: items}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		sections = append(sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if descText := redactSecretsMultiline(itemDescription(item), token); strings.TrimSpace(descText) != "" {
		remaining := wire.ItemsMost - used
		rawDesc := textComponents(clipText(descText, 60000))
		desc := capComponents(rawDesc, remaining)
		if len(desc) > 0 {
			sections = append(sections, wire.Section{Title: t.description, Items: desc})
			used += len(desc)
		}
	} else {
		sections = append(sections, wire.Section{Title: t.description, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noDescription, Style: wire.TextStyleSecondary}}})
		used++
	}
	return &wire.View{Title: clipText(workItemTitleWithToken(item, token), 1800), State: encodeStateForView(st), Sections: sections}
}

// markdownComponent draws the Markdown work item brief with ComponentCode on
// UI version 4 and newer, and as code-styled text on older apps.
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

// hasMarkdownBriefContent checks whether the work item has visible title or
// description text without building or redacting the full brief.
func hasMarkdownBriefContent(item workItem) bool {
	return hasVisibleBriefText(item.Name) || hasVisibleBriefText(itemDescription(item))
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

// buildMarkdownBrief renders a copyable Markdown brief for one work item. All
// work item text is normalized and redacted before line assembly, the
// description keeps its line breaks, and whole lines are included only while
// the text stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item workItem, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	title := strings.TrimSpace(redactSecrets(item.Name, token))
	description := strings.TrimSpace(redactSecretsMultiline(itemDescription(item), token))
	if title == "" && description == "" {
		return markdownBrief{}
	}
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	if headerTitle != "" {
		w.add(fmt.Sprintf(t.markdownHeader, item.SequenceID, headerTitle))
	} else {
		w.add(fmt.Sprintf(t.markdownHeaderUntitled, item.SequenceID))
	}
	w.add(fmt.Sprintf(t.markdownSequence, item.SequenceID))
	stateName := strings.TrimSpace(redactSecrets(item.State.Name, token))
	if stateName == "" {
		stateName = t.markdownNone
	} else {
		stateName = clipRunesBytes(stateName, 200, 400)
	}
	w.add(fmt.Sprintf(t.markdownState, stateName))
	priority := strings.TrimSpace(redactSecrets(item.Priority, token))
	if priority == "" {
		priority = t.markdownNone
	} else {
		priority = clipRunesBytes(priority, 100, 200)
	}
	w.add(fmt.Sprintf(t.markdownPriority, priority))
	due := t.markdownNone
	if dt := dueItemInfo(item); dt.hasDate {
		if cleaned := strings.TrimSpace(redactSecrets(item.TargetDate, token)); cleaned != "" {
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
	return markdownBrief{Text: w.b.String(), Shown: w.shown, Total: w.total, Truncated: w.shown < w.total || titleClipped, HasContent: true}
}

const maxStateChoices = 50

func stateChoices(states []workflowState, selected string) []wire.Choice {
	return stateChoicesWithToken(states, selected, "")
}

func stateChoicesWithToken(states []workflowState, selected, token string) []wire.Choice {
	out := make([]wire.Choice, 0, min(len(states), maxStateChoices))
	seen := make(map[string]bool, min(len(states), maxStateChoices))
	selectedIncluded := false
	for _, state := range states {
		if len(out) >= maxStateChoices {
			break
		}
		if validID(state.ID) != nil || seen[state.ID] {
			continue
		}
		name := sanitizeInlineToken(state.Name, token)
		if name == "" {
			continue
		}
		seen[state.ID] = true
		if state.ID == selected {
			selectedIncluded = true
		}
		out = append(out, wire.Choice{Value: state.ID, Title: clipText(name, 100)})
	}
	if selected != "" && !selectedIncluded && validID(selected) == nil {
		for _, state := range states {
			if state.ID != selected {
				continue
			}
			name := sanitizeInlineToken(state.Name, token)
			if name == "" {
				continue
			}
			choice := wire.Choice{Value: state.ID, Title: clipText(name, 100)}
			if len(out) < maxStateChoices {
				out = append(out, choice)
			} else {
				out[maxStateChoices-1] = choice
			}
			break
		}
	}
	return out
}

func hasChoice(choices []wire.Choice, value string) bool {
	for _, choice := range choices {
		if choice.Value == value {
			return true
		}
	}
	return false
}

func stateValue(selected string, choices []wire.Choice) string {
	for _, choice := range choices {
		if choice.Value == selected {
			return selected
		}
	}
	if len(choices) > 0 {
		return choices[0].Value
	}
	return ""
}

func priorityValue(value string) string {
	if validPriority(value) {
		return value
	}
	return "none"
}

func priorityChoices(t *texts) []wire.Choice {
	return []wire.Choice{{Value: "urgent", Title: t.urgent}, {Value: "high", Title: t.high}, {Value: "medium", Title: t.medium}, {Value: "low", Title: t.low}, {Value: "none", Title: t.none}}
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

func textComponents(text string) []wire.Component {
	var out []wire.Component
	lines := strings.Split(text, "\n")
	for lineIndex, line := range lines {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 240 {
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
