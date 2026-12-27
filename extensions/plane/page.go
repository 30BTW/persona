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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode        string   `json:"m,omitempty"`
	ProjectID   string   `json:"p,omitempty"`
	ProjectName string   `json:"n,omitempty"`
	Identifier  string   `json:"r,omitempty"`
	WorkItemID  string   `json:"i,omitempty"`
	Sequence    int64    `json:"s,omitempty"`
	Cursor      string   `json:"c,omitempty"`
	History     []string `json:"h,omitempty"`
	DraftID     string   `json:"d,omitempty"`
	Name        string   `json:"t,omitempty"`
	Description string   `json:"b,omitempty"`
	Priority    string   `json:"y,omitempty"`
	StateID     string   `json:"g,omitempty"`
	TargetDate  string   `json:"e,omitempty"`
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
		if err := validCursor(st.Cursor); err != nil {
			return nil, errors.New("no valid next cursor")
		}
		nextCursor := r.Values["cursor"]
		if err := validCursor(nextCursor); err != nil || nextCursor == "" || nextCursor == st.Cursor || slices.Contains(st.History, nextCursor) {
			return nil, errors.New("invalid next cursor")
		}
		st.History = append(st.History, st.Cursor)
		if len(st.History) > 10 {
			st.History = st.History[len(st.History)-10:]
		}
		st.Cursor = nextCursor
	case "previous":
		if len(st.History) == 0 {
			st.Cursor = ""
		} else {
			st.Cursor = st.History[len(st.History)-1]
			st.History = st.History[:len(st.History)-1]
		}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.WorkItemID = "detail", r.Values["id"]
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, Identifier: st.Identifier, DraftID: randomID()}
		} else {
			st.Mode = "create"
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		}
	case "edit":
		st.Mode = "edit"
		if validDraftID(st.DraftID) != nil {
			st.DraftID = randomID()
		}
	case "back":
		st.Mode, st.WorkItemID, st.DraftID = "items", "", ""
		st.Name, st.Description, st.Priority, st.StateID, st.TargetDate = "", "", "", "", ""
	case "review-create":
		in := createArgs{ProjectID: st.ProjectID, Name: r.Values["name"], Description: r.Values["description"], Priority: r.Values["priority"], StateID: r.Values["state_id"], TargetDate: r.Values["target_date"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Description, st.Priority, st.StateID, st.TargetDate = in.Name, in.Description, in.Priority, in.StateID, in.TargetDate
		st.Mode = "review-create"
		if len(ext.EncodeState(st)) > wire.StateMost {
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
	if s := sanitizeInline(item.Name); s != "" {
		return s
	}
	if item.SequenceID > 0 {
		return fmt.Sprintf("#%d", item.SequenceID)
	}
	if s := sanitizeInline(item.ID); s != "" {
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
}

// collectPages reads the pages the view has gone through, the earlier cursors in History and then the current one, so
// that Load more answers the whole list, longer. Only accepted unique renderable records count toward maxViewRecords.
// When the tail page yields zero accepted records despite a non-empty server batch and a valid unseen next cursor,
// collection continues past filtered pages up to maxCollectPages rather than terminating pagination prematurely; an
// empty server batch stops immediately.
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
		for _, item := range batch.Results {
			if len(out.Results) >= maxViewRecords {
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
			if validID(p.ID) != nil || sanitizeInline(p.Name) == "" || seenProj[p.ID] {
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
		v := &wire.View{Title: t.projects, State: ext.EncodeState(st)}
		section := wire.Section{Title: t.projects}
		for _, proj := range page.Results {
			cleanName := sanitizeInline(proj.Name)
			cleanIdent := sanitizeInline(proj.Identifier)
			identVal := clipBytesUTF8(clipText(cleanIdent, maxProjectIdentChars), maxProjectIdentBytes)
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("project-", proj.ID),
				Title:    clipText(cleanName, 1800),
				Subtitle: clipText(cleanIdent, 200),
				Action: &wire.Action{ID: "project", Values: map[string]string{
					"id":         proj.ID,
					"name":       clipText(cleanName, maxProjectNameChars),
					"identifier": identVal,
				}},
			})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		if page.NextPageResults && page.NextCursor != "" {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"cursor": page.NextCursor}}}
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
			if validID(item.ID) != nil || sanitizeInline(item.Name) == "" || seenItems[item.ID] {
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
		v := &wire.View{Title: clipText(sanitizeInline(st.ProjectName), 1800), State: ext.EncodeState(st)}
		section := wire.Section{}
		seenKeys := map[string]bool{}
		for _, item := range page.Results {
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
			subtitle := clipText(fmt.Sprintf("#%d · %s · %s", item.SequenceID, clipText(sanitizeInline(item.State.Name), 100), clipText(sanitizeInline(item.Priority), 40)), 1800)
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      key,
				Title:    clipText(sanitizeInline(item.Name), 1800),
				Subtitle: subtitle,
				Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}},
			})
		}
		section.Title = fmt.Sprintf(t.items, len(section.Items))
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noItems})
		}
		if page.NextPageResults && page.NextCursor != "" {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"cursor": page.NextCursor}}}
		}
		v.Sections = []wire.Section{section, {Title: t.work, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: ext.EncodeState(pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, Identifier: st.Identifier, DraftID: randomID()})}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "projects"}},
		}}}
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
		return editView(r, st, states), nil
	}
	st.Sequence = item.SequenceID
	if ident := sanitizeInline(item.ProjectIdentifier); ident != "" {
		st.Identifier = clipBytesUTF8(clipText(ident, maxProjectIdentChars), maxProjectIdentBytes)
	}
	return detailView(r, st, item, c.itemURL(item)), nil
}

func (a *app) createView(ctx context.Context, c *client, workspace string, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	if st.Mode == "review-create" {
		cleanName := sanitizeInline(st.Name)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanName, 1800)}}
		if desc := sanitizeBody(st.Description); desc != "" {
			items = append(items, textComponents(desc)...)
		}
		metaText := clipText(t.priority+": "+sanitizeInline(st.Priority)+" · "+t.due+": "+sanitizeInline(st.TargetDate), 1800)
		items = append(items, wire.Component{Type: wire.ComponentText, Text: metaText})
		confirmText := clipText(t.create+"\n"+cleanName, wire.StringMost)
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: confirmText}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	states, err := c.states(ctx, workspace, st.ProjectID)
	if err != nil {
		return nil, err
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.body, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "priority", Label: t.priority, Value: priorityValue(st.Priority), Choices: priorityChoices(t)},
		{Type: wire.ComponentField, Kind: "text", Name: "target_date", Label: t.due + " (YYYY-MM-DD)", Value: clipText(st.TargetDate, wire.StringMost)},
	}
	if choices := stateChoices(states, st.StateID); len(choices) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: stateValue(st.StateID, choices), Choices: choices})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func editView(r *ext.UIRequest, st pageState, states []workflowState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	if st.Mode == "review-edit" {
		items := make([]wire.Component, 0, 4)
		confirmLines := []string{t.save}
		if st.StateID != "" {
			stateName := sanitizeInline(st.StateID)
			for _, state := range states {
				if state.ID == st.StateID {
					if clean := sanitizeInline(state.Name); clean != "" {
						stateName = clean
						break
					}
				}
			}
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.state+": "+stateName, 1800)})
			confirmLines = append(confirmLines, t.state+": "+clipText(stateName, 200))
		}
		if cleanPriority := sanitizeInline(st.Priority); cleanPriority != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.priority+": "+cleanPriority, 1800)})
			confirmLines = append(confirmLines, t.priority+": "+clipText(cleanPriority, 40))
		}
		confirmText := clipText(strings.Join(confirmLines, "\n"), wire.StringMost)
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-edit", Confirm: confirmText}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "edit"}},
		)
		return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
	}
	choices := stateChoices(states, st.StateID)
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
	return &wire.View{Title: t.edit, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func detailView(r *ext.UIRequest, st pageState, item workItem, link string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	stateText := clipText(t.state+": "+clipText(sanitizeInline(item.State.Name), 1600)+" · "+t.priority+": "+clipText(sanitizeInline(item.Priority), 40), 1800)
	dueText := clipText(t.due+": "+clipText(sanitizeInline(item.TargetDate), 100), 1800)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: stateText},
		{Type: wire.ComponentText, Text: dueText},
	}
	if link != "" && httpsLink(link) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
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
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: ext.EncodeState(editState)}}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	sections := []wire.Section{{Title: fmt.Sprintf("#%d", item.SequenceID), Items: items}}
	if text := sanitizeBody(itemDescription(item)); strings.TrimSpace(text) != "" {
		sections = append(sections, wire.Section{Title: t.description, Items: textComponents(clipText(text, 60000))})
	} else {
		sections = append(sections, wire.Section{Title: t.description, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noDescription, Style: wire.TextStyleSecondary}}})
	}
	return &wire.View{Title: clipText(workItemTitle(item), 1800), State: ext.EncodeState(st), Sections: sections}
}

const maxStateChoices = 50

func stateChoices(states []workflowState, selected string) []wire.Choice {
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
		name := sanitizeInline(state.Name)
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
			name := sanitizeInline(state.Name)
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
