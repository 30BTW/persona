package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxViewObjects keeps the accumulated list within the SDK's component limit.
	maxViewObjects  = 250
	maxCollectPages = 20
	uiCreatePrefix  = "ui-create:"
	maxDraftIDBytes = maxRequestIDBytes - len(uiCreatePrefix)
	// maxQuickTypes bounds the popular type controls on the list page.
	maxQuickTypes = 4
	// typeAllValue is the non-empty sentinel for the "all types" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized type label, so no real type collides.
	typeAllValue = "__anytype_all_types__ "
	// typeActionPrefix carries a type value in the action id for apps before
	// UI version 4, which drop Action.Values.
	typeActionPrefix         = "type:"
	clearTypeFilterAction    = "clear-type-filter"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	// maxMarkdownRunes and maxMarkdownBytes bound the detail Markdown export.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownMetaRunes  = 120
	maxMarkdownMetaBytes  = 240
)

type pageState struct {
	Mode         string `json:"m,omitempty"`
	SpaceID      string `json:"s,omitempty"`
	SpaceName    string `json:"n,omitempty"`
	ObjectID     string `json:"i,omitempty"`
	Offset       int    `json:"o,omitempty"`
	Query        string `json:"q,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Name         string `json:"a,omitempty"`
	Body         string `json:"b,omitempty"`
	TypeKey      string `json:"t,omitempty"`
	TypeFilter   string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if hasUnsafeInlineChar(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func validInlineField(value string, maxRunes int) bool {
	if !utf8.ValidString(value) || len([]rune(value)) > maxRunes {
		return false
	}
	for _, r := range value {
		if hasUnsafeInlineChar(r) {
			return false
		}
	}
	return true
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st, "m", "s", "n", "i", "o", "q", "d", "a", "b", "t", "f", "x"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	switch st.Mode {
	case "", "objects", "detail", "search", "create", "review-create":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if validOffset(st.Offset) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.SpaceID != "" && validObjectID(st.SpaceID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ObjectID != "" && validObjectID(st.ObjectID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.TypeKey != "" && st.TypeKey != "page" && st.TypeKey != "note" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.TypeFilter != "" {
		clean, ok := normalizeTypeFilter(st.TypeFilter)
		if !ok || clean != st.TypeFilter || hasRedactionMarker(st.TypeFilter) {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validInlineField(st.SpaceName, maxNameChars) || !validInlineField(st.Query, maxQueryChars) || !validInlineField(st.Name, maxNameChars) {
		return pageState{}, errors.New("invalid page state")
	}
	if !utf8.ValidString(st.Body) || len([]rune(st.Body)) > maxBodyChars {
		return pageState{}, errors.New("invalid page state")
	}
	for _, rn := range st.Body {
		if hasUnsafeBodyChar(rn) {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

func encodeBoundedState(st pageState) (string, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return encoded, nil
}

// boundedDetailState returns st or a degraded copy that fits wire.StateMost:
// first drop SpaceName, then drop TypeFilter, and finally drop the unused
// Body field so a detail view never fails on an oversized carried state.
func boundedDetailState(st pageState) (pageState, error) {
	candidates := []pageState{st}
	noName := st
	noName.SpaceName = ""
	candidates = append(candidates, noName)
	minimal := noName
	minimal.TypeFilter = ""
	candidates = append(candidates, minimal)
	noBody := minimal
	noBody.Body = ""
	candidates = append(candidates, noBody)
	var lastErr error
	for _, cand := range candidates {
		if _, err := encodeBoundedState(cand); err == nil {
			return cand, nil
		} else {
			lastErr = err
		}
	}
	return st, lastErr
}

// encodeCreatePushState encodes the pushed create state, degrading by
// dropping TypeFilter first and then SpaceName so the objects page still
// renders when the full state would exceed wire.StateMost.
func encodeCreatePushState(spaceID, spaceName, typeFilter string) (string, error) {
	draftID := randomID()
	candidates := []pageState{
		{Mode: "create", SpaceID: spaceID, SpaceName: spaceName, TypeKey: "page", DraftID: draftID, TypeFilter: typeFilter},
		{Mode: "create", SpaceID: spaceID, SpaceName: spaceName, TypeKey: "page", DraftID: draftID},
		{Mode: "create", SpaceID: spaceID, TypeKey: "page", DraftID: draftID},
	}
	var lastErr error
	for _, cand := range candidates {
		if encoded, err := encodeBoundedState(cand); err == nil {
			return encoded, nil
		} else {
			lastErr = err
		}
	}
	return "", lastErr
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a == nil {
		return nil, errors.New("Anytype extension is not initialized")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a == nil {
		return nil, errors.New("Anytype extension is not initialized")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, _, _ := a.deps()
	token := ""
	if c != nil {
		token = c.token
	}
	if st.TypeFilter != "" && typeContainsSecretOrMarker(st.TypeFilter, token) {
		return nil, errors.New("invalid page state")
	}
	if r.Action == "type" || strings.HasPrefix(r.Action, typeActionPrefix) {
		if st.Mode != "objects" {
			return nil, errors.New("type filter is only available in the object list")
		}
		var clean string
		if r.Action == "type" {
			var ok bool
			clean, ok = typeActionValue(r.Values["type"])
			if !ok {
				return nil, errors.New("invalid type filter")
			}
		} else {
			raw := strings.TrimPrefix(r.Action, typeActionPrefix)
			if raw == "" {
				return nil, errors.New("invalid type filter")
			}
			var ok bool
			clean, ok = normalizeTypeFilter(raw)
			if !ok {
				return nil, errors.New("invalid type filter")
			}
		}
		if clean != "" && typeContainsSecretOrMarker(clean, token) {
			return nil, errors.New("invalid type filter")
		}
		st.TypeFilter = clean
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == clearTypeFilterAction {
		if st.Mode != "objects" {
			return nil, errors.New("type filter is only available in the object list")
		}
		st.TypeFilter = ""
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		rawQ := r.Values["q"]
		if strings.TrimSpace(rawQ) == "" {
			st = pageState{}
		} else {
			if !utf8.ValidString(rawQ) {
				return nil, errors.New("search text must be valid UTF-8")
			}
			for _, rn := range rawQ {
				if hasUnsafeInlineChar(rn) {
					return nil, errors.New("search text contains unsupported control characters")
				}
			}
			st = pageState{Mode: "search", Query: clipText(rawQ, maxQueryChars)}
		}
	case "space":
		if err := validObjectID(r.Values["id"]); err != nil {
			return nil, err
		}
		name := r.Values["name"]
		if strings.TrimSpace(name) == "" || !validInlineField(name, maxNameChars) {
			return nil, errors.New("invalid space name")
		}
		st = pageState{Mode: "objects", SpaceID: r.Values["id"], SpaceName: name}
	case "spaces":
		st = pageState{}
	case "more":
		if st.Mode != "" && st.Mode != "objects" && st.Mode != "search" {
			return nil, errors.New("cannot load more in this view")
		}
		if st.Offset > maxOffset-50 {
			return nil, errors.New("offset exceeds limit")
		}
		st.Offset += 50
		st.ShowMarkdown = false
	case "detail":
		if err := validObjectID(r.Values["id"]); err != nil {
			return nil, err
		}
		spaceID := st.SpaceID
		spaceName := st.SpaceName
		if r.Values["space"] != "" {
			if err := validObjectID(r.Values["space"]); err != nil {
				return nil, err
			}
			if r.Values["space"] != spaceID {
				spaceName = ""
			}
			spaceID = r.Values["space"]
		}
		if err := validObjectID(spaceID); err != nil {
			return nil, err
		}
		filter := ""
		if st.Mode == "objects" {
			filter = st.TypeFilter
		}
		st = pageState{Mode: "detail", SpaceID: spaceID, SpaceName: spaceName, ObjectID: r.Values["id"], TypeFilter: filter}
	case "markdown":
		if st.Mode != "detail" || validObjectID(st.SpaceID) != nil || validObjectID(st.ObjectID) != nil {
			return nil, errors.New("object is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "create":
		if err := validObjectID(st.SpaceID); err != nil {
			return nil, err
		}
		if st.Mode == "review-create" && validDraftID(st.DraftID) == nil {
			st = pageState{Mode: "create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: selectedType(st.TypeKey), DraftID: st.DraftID, Name: st.Name, Body: st.Body, TypeFilter: st.TypeFilter}
		} else {
			st = pageState{Mode: "create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: "page", DraftID: randomID(), TypeFilter: st.TypeFilter}
		}
	case "back":
		if st.SpaceID == "" {
			st = pageState{}
		} else {
			filter := ""
			switch st.Mode {
			case "detail", "objects", "create", "review-create":
				filter = st.TypeFilter
			}
			st = pageState{Mode: "objects", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeFilter: filter}
		}
	case "review-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		in := createArgs{SpaceID: st.SpaceID, TypeKey: r.Values["type_key"], Name: r.Values["name"], Body: r.Values["body"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st = pageState{Mode: "review-create", SpaceID: st.SpaceID, SpaceName: st.SpaceName, TypeKey: in.TypeKey, DraftID: st.DraftID, Name: in.Name, Body: in.Body, TypeFilter: st.TypeFilter}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("object draft exceeds page state limit")
		}
	case "confirm-create":
		if st.Mode != "review-create" {
			return nil, errors.New("confirm-create requires a reviewed draft")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		raw, err := json.Marshal(createArgs{SpaceID: st.SpaceID, TypeKey: st.TypeKey, Name: st.Name, Body: st.Body})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiCreatePrefix+st.DraftID, "anytype_create_object", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := out["text"].(string)
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(toast), 500), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if a == nil || r == nil {
		return nil, errors.New("invalid page request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.deps()
	if c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	if st.TypeFilter != "" && typeContainsSecretOrMarker(st.TypeFilter, token) {
		return nil, errors.New("invalid page state")
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st)
	}
	if st.Mode == "search" {
		if strings.TrimSpace(st.Query) == "" {
			st = pageState{}
		} else {
			return a.searchView(ctx, c, r, st)
		}
	}
	if st.Mode == "detail" {
		degraded, err := boundedDetailState(st)
		if err != nil {
			return nil, err
		}
		st = degraded
		item, err := c.object(ctx, st.SpaceID, st.ObjectID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, token), nil
	}
	if st.Mode == "objects" {
		if err := validObjectID(st.SpaceID); err != nil {
			return nil, err
		}
		objects, more, truncated, err := a.collectObjects(ctx, c, st.SpaceID, st.Offset)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{}
		seen := make(map[string]bool, len(objects))
		shown := 0
		for _, item := range objects {
			cleanName := redactInline(item.Name, token)
			if validObjectID(item.ID) != nil || cleanName == "" {
				continue
			}
			if st.TypeFilter != "" && !objectHasType(item, st.TypeFilter) {
				continue
			}
			key := rowKey("object", "object-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			subtitle := clipText(redactInline(item.Type.Name, token)+" · "+redactInline(item.Snippet, token), 1800)
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      key,
				Title:    clipText(cleanName, 1800),
				Subtitle: subtitle,
				Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID, "space": st.SpaceID}},
			})
			shown++
		}
		section.Title = fmt.Sprintf(t.objects, shown)
		if shown == 0 {
			emptyTitle := t.noObjects
			if st.TypeFilter != "" {
				emptyTitle = t.noTypeObjects
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		stateStr, err := encodeBoundedState(st)
		if err != nil {
			return nil, err
		}
		if more && st.Offset <= maxOffset-50 {
			next := st
			next.Offset += 50
			next.ShowMarkdown = false
			if _, err := encodeBoundedState(next); err == nil {
				section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
			}
		}
		if truncated {
			if shown > 0 {
				section.Footer = clipText(fmt.Sprintf(t.listTruncated, len(objects)), 1800)
			} else {
				section.Footer = clipText(t.listTruncatedEmpty, 1800)
			}
		} else if st.TypeFilter != "" && shown == 0 && more {
			section.Footer = clipText(t.noTypeObjectsMore, 1800)
		}
		pushState, err := encodeCreatePushState(st.SpaceID, st.SpaceName, st.TypeFilter)
		if err != nil {
			return nil, err
		}
		sections := []wire.Section{section}
		if typeSection := listTypeSection(r, t, objects, st.TypeFilter, shown, token); typeSection != nil {
			sections = append(sections, *typeSection)
		}
		sections = append(sections, wire.Section{Title: t.actions, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: pushState}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "spaces"}},
		}})
		return &wire.View{Title: clipText(redactInline(st.SpaceName, token), 1800), State: stateStr, Sections: sections}, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid knowledge view")
	}
	spaces, more, err := a.collectSpaces(ctx, c, st.Offset)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{Title: t.spaces}
	seen := make(map[string]bool, len(spaces))
	for _, item := range spaces {
		cleanName := redactInline(item.Name, token)
		if validObjectID(item.ID) != nil || cleanName == "" {
			continue
		}
		key := rowKey("space", "space-"+item.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(cleanName, 1800),
			Subtitle: clipText(redactInline(item.ID, token), 1800),
			Action:   &wire.Action{ID: "space", Values: map[string]string{"id": item.ID, "name": clipText(cleanName, maxNameChars)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noSpaces})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	return &wire.View{Title: t.knowledge, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section}}, nil
}

// collectObjects reads batches from offset 0 through offset so that Load more extends the list instead of
// replacing it. It reports whether Anytype has more objects that the cap still leaves room to show, and whether
// the loaded list itself was capped while the server still had more objects.
func (a *app) collectObjects(ctx context.Context, c *client, spaceID string, offset int) ([]knowledgeObject, bool, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []knowledgeObject
	seen := map[string]bool{}
	hasMore := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, false, err
			}
		}
		pages++
		batch, err := c.objects(ctx, spaceID, pos)
		if err != nil {
			return nil, false, false, err
		}
		if len(batch.Data) == 0 {
			hasMore = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("object", "object-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		hasMore = batch.Pagination.HasMore
		if !hasMore {
			break
		}
	}
	capped := len(out) >= maxViewObjects || pages >= maxCollectPages
	return out, hasMore && !capped, hasMore && capped, nil
}

// collectSpaces reads batches from offset 0 through offset so that Load more extends the spaces list instead of
// replacing it, and reports whether Anytype has more spaces that the cap still leaves room to show.
func (a *app) collectSpaces(ctx context.Context, c *client, offset int) ([]space, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []space
	seen := map[string]bool{}
	more := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		pages++
		batch, err := c.spaces(ctx, pos)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("space", "space-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		more = batch.Pagination.HasMore
		if !more {
			break
		}
	}
	return out, more && len(out) < maxViewObjects && pages < maxCollectPages, nil
}

// collectSearch reads batches from offset 0 through offset so that Load more extends the results instead of
// replacing them, and reports whether Anytype has more matches that the cap still leaves room to show.
func (a *app) collectSearch(ctx context.Context, c *client, query string, offset int) ([]knowledgeObject, bool, error) {
	if err := validOffset(offset); err != nil {
		return nil, false, err
	}
	if c == nil {
		c, _, _ = a.deps()
	}
	var out []knowledgeObject
	seen := map[string]bool{}
	more := false
	pages := 0
	for pos := 0; pos <= offset && len(out) < maxViewObjects && pages < maxCollectPages; pos += 50 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		pages++
		batch, err := c.search(ctx, query, pos)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		for _, item := range batch.Data {
			if validObjectID(item.ID) != nil || validObjectID(item.SpaceID) != nil || sanitizeSingleLine(item.Name) == "" {
				continue
			}
			key := rowKey("object", "object-"+item.SpaceID+"-"+item.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
			if len(out) >= maxViewObjects {
				break
			}
		}
		more = batch.Pagination.HasMore
		if !more {
			break
		}
	}
	return out, more && len(out) < maxViewObjects && pages < maxCollectPages, nil
}

func (a *app) searchView(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	token := c.token
	results, more, err := a.collectSearch(ctx, c, st.Query, st.Offset)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{}
	seen := make(map[string]bool, len(results))
	for _, item := range results {
		cleanName := redactInline(item.Name, token)
		if validObjectID(item.ID) != nil || validObjectID(item.SpaceID) != nil || cleanName == "" {
			continue
		}
		key := rowKey("object", "object-"+item.SpaceID+"-"+item.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		subtitle := clipText(redactInline(item.Type.Name, token)+" · "+redactInline(item.Snippet, token), 1800)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    clipText(cleanName, 1800),
			Subtitle: subtitle,
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID, "space": item.SpaceID}},
		})
	}
	section.Title = fmt.Sprintf(t.objects, len(section.Items))
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noObjects})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	return &wire.View{Title: t.search, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "spaces"}}}}}}, nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	if st.Mode == "review-create" {
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft ID is required")
		}
		in := createArgs{SpaceID: st.SpaceID, TypeKey: st.TypeKey, Name: st.Name, Body: st.Body}
		if err := in.validate(); err != nil {
			return nil, err
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Name, 1800)}}
		items = append(items, textComponents(st.Body)...)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: t.create + "\n" + clipText(st.Name, 1800)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: stateStr, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	if err := validObjectID(st.SpaceID); err != nil {
		return nil, err
	}
	return &wire.View{Title: t.create, State: stateStr, Sections: []wire.Section{{Title: clipText(sanitizeSingleLine(st.SpaceName), 1800), Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "type_key", Label: t.typeLabel, Value: selectedType(st.TypeKey), Choices: []wire.Choice{{Value: "page", Title: t.pageType}, {Value: "note", Title: t.noteType}}},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

// listTypeSection builds the bounded popular-type quick filter controls for
// the objects list. On UI version 2 and newer it uses one segmented control
// when the all-types label and every choice title fit the segmented
// 12-character limit; older apps and long labels get buttons whose action id
// carries the type before UI version 4. The section is appended after the
// object list so the list stays the first section.
func listTypeSection(r *ext.UIRequest, t *texts, objects []knowledgeObject, active string, matched int, token string) *wire.Section {
	var popular []typeStat
	for _, ts := range aggregateFilterTypes(objects, token) {
		popular = append(popular, ts)
		if len(popular) >= maxQuickTypes {
			break
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.typeFilter}
	if active != "" {
		displayActive := clipText(redactSecrets(active, token), maxTypeKeyRunes)
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeType, displayActive, matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := typeAllValue
		if active != "" {
			activeValue = active
		}
		segmented := r != nil && r.UIVersion >= minSegmentedUIVersion &&
			fitsSegmentedTitle(t.allTypes) && (active == "" || fitsSegmentedTitle(active))
		if segmented {
			for _, ts := range popular {
				if !fitsSegmentedTitle(ts.Name) {
					segmented = false
					break
				}
			}
		}
		if segmented {
			choices := []wire.Choice{{Value: typeAllValue, Title: t.allTypes}}
			activeIn := active == ""
			for _, ts := range popular {
				if len(choices) >= 5 {
					break
				}
				value := ts.Name
				if active != "" && canonicalFold(ts.Name) == canonicalFold(active) {
					value = active
					activeIn = true
				}
				choices = append(choices, wire.Choice{Value: value, Title: ts.Name})
			}
			if active != "" && !activeIn {
				if len(choices) >= 5 {
					choices = choices[:4]
				}
				choices = append(choices, wire.Choice{Value: activeValue, Title: active})
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "type", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "type"}})
		} else {
			for _, ts := range popular {
				actionID := "type"
				if r == nil || r.UIVersion < minActionValuesUIVersion {
					actionID = typeActionPrefix + ts.Name
				}
				if utf8.RuneCountInString(actionID) > 128 {
					continue
				}
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(redactSecrets(ts.Name, token), 200),
					Action: &wire.Action{ID: actionID, Values: map[string]string{"type": ts.Name}},
				})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearTypeFilter, Action: &wire.Action{ID: clearTypeFilterAction}})
	}
	return sec
}

func fitsSegmentedTitle(s string) bool {
	return utf8.RuneCountInString(s) <= maxSegmentedTitleRunes
}

// typeActionValue decodes a type filter action value. Empty or the all-types
// sentinel clears the filter; any other value is validated as a type label.
func typeActionValue(raw string) (string, bool) {
	if raw == "" || raw == typeAllValue {
		return "", true
	}
	return normalizeTypeFilter(raw)
}

type markdownExport struct {
	Text      string
	Shown     int
	Total     int
	Truncated bool
}

// markdownComponent draws the Markdown export with ComponentCode on UI version
// 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func detailView(r *ext.UIRequest, st pageState, item knowledgeObject) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item knowledgeObject, token string) *wire.View {
	if degraded, err := boundedDetailState(st); err == nil {
		st = degraded
	}
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	typeText := typeLabel(redactInline(item.Type.Name, token), redactInline(item.Type.TypeKey, token))
	metaParts := make([]string, 0, 2)
	if typeText != "" {
		metaParts = append(metaParts, typeText)
	}
	if snippet := redactInline(item.Snippet, token); snippet != "" {
		metaParts = append(metaParts, snippet)
	}
	meta := clipText(strings.Join(metaParts, " · "), 1800)
	if meta == "" {
		meta = " "
	}
	title := clipText(redactInline(item.Name, token), 1800)
	if title == "" {
		title = clipText(redactInline(st.ObjectID, token), 1800)
	}
	mdTitle := t.showMarkdown
	if st.ShowMarkdown {
		mdTitle = t.hideMarkdown
	}
	items := []wire.Component{
		{Type: wire.ComponentText, Text: meta},
		{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.details, Items: items}}}
	used := len(items)
	if st.ShowMarkdown {
		md := buildObjectMarkdownExport(item, st, t, token)
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if text := redactMultiline(objectText(item), token); text != "" {
		limit := min(240, wire.ItemsMost-used)
		if bodyItems := textComponentsLimit(clipText(text, 60000), limit); len(bodyItems) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.body, Items: bodyItems})
		}
	}
	return v
}

// buildObjectMarkdownExport renders the object title, localized metadata
// labels and the normalized, redacted body lines. Line breaks are preserved
// and lines are added whole while the export stays within maxMarkdownRunes
// and maxMarkdownBytes, so the notice reports the exact exported line count.
func buildObjectMarkdownExport(item knowledgeObject, st pageState, t *texts, token string) markdownExport {
	title := strings.TrimSpace(redactInline(item.Name, token))
	if title == "" {
		title = strings.TrimSpace(redactInline(st.ObjectID, token))
	}
	if title == "" {
		title = t.knowledge
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	var meta []string
	space := strings.TrimSpace(redactInline(st.SpaceName, token))
	if space == "" {
		space = strings.TrimSpace(redactInline(item.SpaceID, token))
	}
	if space == "" {
		space = strings.TrimSpace(redactInline(st.SpaceID, token))
	}
	if space != "" {
		meta = append(meta, "- "+t.mdSpace+": "+clipRunesBytes(space, maxMarkdownMetaRunes, maxMarkdownMetaBytes))
	}
	if typeText := typeLabel(redactInline(item.Type.Name, token), redactInline(item.Type.TypeKey, token)); typeText != "" {
		meta = append(meta, "- "+t.mdType+": "+clipRunesBytes(typeText, maxMarkdownMetaRunes, maxMarkdownMetaBytes))
	}
	if id := strings.TrimSpace(redactInline(item.ID, token)); id != "" {
		meta = append(meta, "- "+t.mdObjectID+": "+clipRunesBytes(id, maxMarkdownMetaRunes, maxMarkdownMetaBytes))
	}
	for _, line := range meta {
		b.WriteString(line)
		b.WriteString("\n")
	}
	if len(meta) > 0 {
		b.WriteString("\n")
	}
	header := b.String()
	if len(header) > maxMarkdownBytes || utf8.RuneCountInString(header) > maxMarkdownRunes {
		header = clipRunesBytes(header, maxMarkdownRunes, maxMarkdownBytes)
	}
	body := redactMultiline(objectText(item), token)
	body = strings.TrimRight(body, "\n")
	var lines []string
	if body != "" {
		lines = strings.Split(body, "\n")
	}
	out := header
	shown := 0
	for _, line := range lines {
		addition := line
		if shown > 0 {
			addition = "\n" + line
		}
		if len(out)+len(addition) > maxMarkdownBytes || utf8.RuneCountInString(out)+utf8.RuneCountInString(addition) > maxMarkdownRunes {
			break
		}
		out += addition
		shown++
	}
	text := out
	if shown == 0 {
		text = strings.TrimRight(out, "\n")
	}
	return markdownExport{Text: text, Shown: shown, Total: len(lines), Truncated: shown < len(lines)}
}

func selectedType(value string) string {
	if value == "note" {
		return "note"
	}
	return "page"
}

func textComponents(text string) []wire.Component {
	return textComponentsLimit(text, 240)
}

func textComponentsLimit(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	lines := strings.Split(text, "\n")
	var out []wire.Component
	for i, line := range lines {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= limit {
				if len(r) > 0 || hasRemainingTextLine(lines[i+1:]) {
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

func hasRemainingTextLine(lines []string) bool {
	for _, line := range lines {
		if line != "" {
			return true
		}
	}
	return false
}

func rowKey(prefix, raw string) string {
	if len(raw) <= 128 && len([]rune(raw)) <= 128 {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + "-" + hex.EncodeToString(sum[:16])
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
