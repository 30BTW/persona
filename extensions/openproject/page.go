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
	WorkID       int64  `json:"i,omitempty"`
	Offset       int    `json:"o,omitempty"`
	Next         int    `json:"g,omitempty"`
	ProjectHref  string `json:"p,omitempty"`
	ProjectName  string `json:"n,omitempty"`
	TypeHref     string `json:"t,omitempty"`
	TypeName     string `json:"y,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Subject      string `json:"a,omitempty"`
	Description  string `json:"b,omitempty"`
	StartDate    string `json:"s,omitempty"`
	DueDate      string `json:"e,omitempty"`
	DueFilter    string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const (
	// dueFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop Action.Values.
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
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown work package
	// brief to the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownNameRunes  = 200
	maxMarkdownNameBytes  = 400
	maxMarkdownDueRunes   = 200
	maxMarkdownDueBytes   = 400
	// maxListPages is the number of work package pages one list fetch reads.
	maxListPages = maxViewWorkPackages / workPackagePageSize
	// maxListNextPage bounds the Next pagination pointer in list state. The
	// list view keeps Offset for deep pagination states and writes Next as the
	// following page; allow one page beyond the list fetch cap plus headroom so
	// every legal deep pagination state round-trips through readState.
	maxListNextPage = maxListPages + 2
)

func validMode(mode string) bool {
	switch mode {
	case "", "projects", "detail", "create", "review-create":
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

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// boundStateForView keeps a page state within wire.StateMost by dropping only
// optional navigation and presentation fields in a fixed hierarchy: ShowMarkdown,
// DueFilter, Next and Offset first, then display names. Create and review-create
// states never drop the user's pending Subject, Description, ProjectHref,
// TypeHref, StartDate, DueDate or DraftID payload; only when that core state
// cannot fit does it fall back to the safe empty root state pageState{}.
func boundStateForView(st pageState) (pageState, string) {
	identityOK := func(c pageState) bool {
		switch c.Mode {
		case "detail":
			return c.WorkID > 0
		case "create", "review-create":
			return c.ProjectHref != "" && c.TypeHref != "" && c.DraftID != ""
		default:
			return validMode(c.Mode)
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
	base := st
	base.ShowMarkdown = false
	if st.Mode != "create" && st.Mode != "review-create" {
		base.DraftID, base.Subject, base.Description, base.StartDate, base.DueDate = "", "", "", "", ""
	}
	dropFilter := base
	dropFilter.DueFilter = ""
	dropNext := dropFilter
	dropNext.Next = 0
	dropOffset := dropNext
	dropOffset.Offset = 0
	dropNames := func(in pageState) pageState {
		in.ProjectName, in.TypeName = "", ""
		return in
	}
	switch st.Mode {
	case "detail":
		names := dropNames(dropOffset)
		minimal := pageState{Mode: "detail", WorkID: st.WorkID}
		if c, raw, ok := try(st, base, dropFilter, dropNext, dropOffset, names, minimal); ok {
			return c, raw
		}
	case "create", "review-create":
		names := dropNames(dropOffset)
		core := pageState{
			Mode:        st.Mode,
			ProjectHref: st.ProjectHref,
			TypeHref:    st.TypeHref,
			DraftID:     st.DraftID,
			Subject:     st.Subject,
			Description: st.Description,
			StartDate:   st.StartDate,
			DueDate:     st.DueDate,
		}
		if c, raw, ok := try(st, base, dropFilter, dropNext, dropOffset, names, core); ok {
			return c, raw
		}
	case "projects":
		names := dropNames(dropOffset)
		minimal := pageState{Mode: "projects"}
		if c, raw, ok := try(st, base, dropFilter, dropNext, dropOffset, names, minimal); ok {
			return c, raw
		}
	default:
		names := dropNames(dropOffset)
		minimal := pageState{}
		if c, raw, ok := try(st, base, dropFilter, dropNext, dropOffset, names, minimal); ok {
			return c, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || !validMode(st.Mode) || st.WorkID < 0 || st.Offset < 0 || st.Next < 0 || st.Next > maxListNextPage || len(st.ProjectHref) > 100 || utf8.RuneCountInString(st.ProjectName) > maxSubjectChars || len(st.TypeHref) > 100 || utf8.RuneCountInString(st.TypeName) > maxSubjectChars || len(st.DraftID) > 128 || utf8.RuneCountInString(st.Subject) > maxSubjectChars || utf8.RuneCountInString(st.Description) > maxDescriptionChars || len(st.StartDate) > 20 || len(st.DueDate) > 20 || !validDueFilterState(st.DueFilter) || (st.ShowMarkdown && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodeViewState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) tokenFor(c *client) string {
	if c != nil {
		return c.token
	}
	return ""
}

// sanitizeStateNames redacts display names carried in state (project and type
// names) while leaving user-typed form draft fields untouched.
func sanitizeStateNames(st pageState, token string) pageState {
	st.ProjectName = clipText(redactedInline(st.ProjectName, token), maxSubjectChars)
	st.TypeName = clipText(redactedInline(st.TypeName, token), maxSubjectChars)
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
	expected := max(1, current) + 1
	if err != nil || n != expected {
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
	if strings.HasPrefix(r.Action, dueFilterActionPrefix) && r.Action != "due-filter" {
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the work package list")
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
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the work package list")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, detailActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid work package ID")
		}
		st.Mode, st.WorkID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		st.Subject, st.Description, st.StartDate, st.DueDate = "", "", "", ""
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, createActionPrefix) && r.Action != "create" {
		if st.Mode != "projects" {
			return nil, errors.New("create is only available in the project list")
		}
		parts := strings.Split(strings.TrimPrefix(r.Action, createActionPrefix), ":")
		if len(parts) != 2 {
			return nil, errors.New("invalid project or type")
		}
		projectHref := "/api/v3/projects/" + parts[0]
		typeHref := "/api/v3/types/" + parts[1]
		if !projectHrefPattern.MatchString(projectHref) || !typeHrefPattern.MatchString(typeHref) {
			return nil, errors.New("invalid project or type")
		}
		st = pageState{Mode: "create", ProjectHref: projectHref, TypeHref: typeHref, DraftID: randomID(), Offset: st.Offset, Next: st.Next, DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" {
			return nil, errors.New("more is only available in the work package list")
		}
		next, err := parseMorePage(strings.TrimPrefix(r.Action, moreActionPrefix), st.Offset)
		if err != nil {
			return nil, err
		}
		st.Offset, st.Next, st.ShowMarkdown = next, 0, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "more":
		if st.Mode != "" {
			return nil, errors.New("more is only available in the work package list")
		}
		next := max(1, st.Offset) + 1
		if v := strings.TrimSpace(r.Values["offset"]); v != "" {
			parsed, err := parseMorePage(v, st.Offset)
			if err != nil {
				return nil, err
			}
			next = parsed
		}
		st.Offset, st.Next, st.ShowMarkdown = next, 0, false
	case "projects":
		st = pageState{Mode: "projects", Offset: st.Offset, Next: st.Next, DueFilter: st.DueFilter}
	case "create":
		if st.Mode != "review-create" {
			projectHref, projectName := st.ProjectHref, st.ProjectName
			if r.Values["project_href"] != "" || r.Values["project_name"] != "" {
				projectHref = r.Values["project_href"]
				projectName = clipText(strings.TrimSpace(r.Values["project_name"]), maxSubjectChars)
			}
			typeHref, typeName := st.TypeHref, st.TypeName
			if r.Values["type_href"] != "" || r.Values["type_name"] != "" {
				typeHref = r.Values["type_href"]
				typeName = clipText(strings.TrimSpace(r.Values["type_name"]), maxSubjectChars)
			}
			if !projectHrefPattern.MatchString(projectHref) || !typeHrefPattern.MatchString(typeHref) {
				return nil, errors.New("project and type must be exact numeric HAL links from OpenProject discovery")
			}
			st = pageState{Mode: "create", ProjectHref: projectHref, ProjectName: projectName, TypeHref: typeHref, TypeName: typeName, DraftID: randomID(), Offset: st.Offset, Next: st.Next, DueFilter: st.DueFilter}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
		}
	case "back":
		st = pageState{Offset: st.Offset, Next: st.Next, DueFilter: st.DueFilter}
	case "detail":
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the work package list")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid work package ID")
		}
		st.Mode, st.WorkID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		st.Subject, st.Description, st.StartDate, st.DueDate = "", "", "", ""
	case "due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the work package list")
		}
		filter, ok := dueFilterValue(r.Values["due"])
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
	case "clear-due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the work package list")
		}
		st.DueFilter, st.ShowMarkdown = "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.WorkID <= 0 {
			return nil, errors.New("work package detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "review-create":
		in := createArgs{ProjectHref: st.ProjectHref, TypeHref: st.TypeHref, Subject: r.Values["subject"], Description: r.Values["description"], StartDate: r.Values["start_date"], DueDate: r.Values["due_date"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Subject, st.Description, st.StartDate, st.DueDate, st.Mode = in.Subject, in.Description, in.StartDate, in.DueDate, "review-create"
		st.ShowMarkdown = false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" {
			return nil, errors.New("work package draft exceeds page state limit")
		}
		st = bounded
	case "confirm-create":
		if strings.TrimSpace(st.DraftID) == "" {
			return nil, errors.New("missing draft ID")
		}
		requestID := "ui-create:" + st.DraftID
		if err := validRequestID(requestID); err != nil {
			return nil, errors.New("invalid draft ID")
		}
		raw, _ := json.Marshal(createArgs{ProjectHref: st.ProjectHref, TypeHref: st.TypeHref, Subject: st.Subject, Description: st.Description, StartDate: st.StartDate, DueDate: st.DueDate})
		out, err := a.doAction(ctx, requestID, "openproject_create_work_package", raw)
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

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		r = &ext.UIRequest{}
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	st = sanitizeStateNames(st, token)
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st, token)
	}
	if st.Mode == "projects" {
		page, err := c.projects(ctx, 1)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		types, err := c.types(ctx, 1)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		_, encodedState := boundStateForView(st)
		section := wire.Section{Title: t.projects}
		typeChoice := defaultType(types.Embedded.Elements)
		hasValidType := typeHrefPattern.MatchString(typeChoice.Links.Self.Href)
		seen := map[int64]bool{}
		for _, item := range page.Embedded.Elements {
			if !item.Active || item.ID <= 0 || item.Name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if len(section.Items) >= maxViewWorkPackages {
				break
			}
			name := clipText(redactedInline(item.Name, token), 1800)
			row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("project-", keyIDFor(fmt.Sprint(item.ID), token)), Title: name, Subtitle: clipText(redactedInline(typeChoice.Name, token), 500)}
			if hasValidType && projectHrefPattern.MatchString(item.Links.Self.Href) && !idContainsSecret(item.Links.Self.Href, token) {
				act := wire.Action{ID: "create", Values: map[string]string{"project_href": item.Links.Self.Href, "project_name": clipText(name, maxSubjectChars), "type_href": typeChoice.Links.Self.Href, "type_name": clipText(redactedInline(typeChoice.Name, token), maxSubjectChars)}}
				if r.UIVersion < minActionValuesUIVersion {
					projectID := projectIDFromHref(item.Links.Self.Href)
					typeID := hrefNumericID(typeChoice.Links.Self.Href, "/api/v3/types/")
					if projectID != "" && typeID != "" && utf8.RuneCountInString(createActionPrefix+projectID+":"+typeID) <= maxActionIDRunes {
						act.ID = createActionPrefix + projectID + ":" + typeID
					}
				}
				row.Action = &act
			}
			section.Items = append(section.Items, row)
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		return &wire.View{Title: t.projects, State: encodedState, Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}}}}, nil
	}
	if st.Mode == "detail" {
		item, err := c.workPackage(ctx, st.WorkID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, token), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid work package view")
	}
	me, err := c.currentUser(ctx)
	if err != nil {
		a.record(c, err)
		return nil, err
	}
	loadedPages := max(1, st.Offset)
	items, more, truncated, err := a.collectWorkPackagesWithClient(ctx, c, me.ID, loadedPages)
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	st.Next = 0
	if more && loadedPages+1 <= maxListNextPage {
		st.Next = loadedPages + 1
	}
	viewState, encodedState := boundStateForView(st)
	now := a.nowTime()
	loaded := make([]workPackage, 0, min(len(items), maxViewWorkPackages))
	seen := map[int64]bool{}
	loadedTruncated := false
	for _, item := range items {
		if item.ID <= 0 || item.Subject == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if len(loaded) >= maxViewWorkPackages {
			loadedTruncated = true
			break
		}
		loaded = append(loaded, item)
	}
	section := wire.Section{Title: t.work}
	matched := 0
	for _, item := range loaded {
		if !dueWorkPackageMatchesFilter(dueWorkPackageInfo(item), viewState.DueFilter, now) {
			continue
		}
		matched++
		idText := strconv.FormatInt(item.ID, 10)
		title := clipText(redactedInline(item.Subject, token), 1800)
		if title == "" {
			title = clipText(redactedInline(idText, token), 1800)
		}
		subtitle := clipText(redactedInline(item.Links.Project.Title, token)+" · "+redactedInline(item.Links.Status.Title, token)+" · "+redactedInline(item.DueDate, token), 1800)
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      boundedKey("work-", keyIDFor(idText, token)),
			Title:    title,
			Subtitle: subtitle,
		}
		if !idContainsSecret(idText, token) {
			rowAction := detailRowAction(r, item.ID)
			row.Action = &rowAction
		}
		section.Items = append(section.Items, row)
	}
	shown := len(section.Items)
	truncated = truncated || loadedTruncated
	if shown == 0 {
		if viewState.DueFilter != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noDueMatches})
			if more {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noDueMatchesMorePages, Style: wire.TextStyleSecondary})
			}
			if truncated {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800), Style: wire.TextStyleSecondary})
			}
		} else if truncated {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncatedEmpty, Style: wire.TextStyleSecondary})
		} else {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noWork})
		}
	} else if truncated {
		text := fmt.Sprintf(t.listTruncated, shown)
		if viewState.DueFilter != "" {
			text = fmt.Sprintf(t.filteredTruncated, len(loaded))
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(text, 1800), Style: wire.TextStyleSecondary})
	}
	if more {
		nextOffset := max(1, viewState.Offset) + 1
		next := viewState
		next.Offset, next.Next, next.ShowMarkdown = nextOffset, nextOffset+1, false
		if _, err := encodeViewState(next); err == nil {
			act := moreActionFor(r, nextOffset)
			section.More = &wire.More{Title: t.more, Action: act}
		}
	}
	pushState := encodeStateForView(pageState{Mode: "projects", Offset: viewState.Offset, Next: viewState.Next, DueFilter: viewState.DueFilter})
	sections := []wire.Section{section}
	if filterSection := dueFilterSection(r, t, viewState.DueFilter, matched); filterSection != nil {
		sections = append(sections, *filterSection)
	}
	sections = append(sections, wire.Section{Title: t.work, Items: []wire.Component{
		{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "projects", Push: &wire.Push{Title: t.projects, State: pushState}}},
	}})
	return &wire.View{Title: t.work, State: encodedState, Sections: sections}, nil
}

// maxViewWorkPackages keeps the accumulated list within the SDK's component limit.
const maxViewWorkPackages = 250

// collectWorkPackages reads pages 1 through page so that Load more extends the list instead of replacing it.
// It reports whether OpenProject has more work packages that the cap still leaves room to show (more), and
// whether the item or page cap was reached while the server still links another page (truncated). The number
// of fetched pages is bounded independently of the requested offset so a server that keeps linking empty pages
// cannot drive unbounded requests from a crafted page state.
func (a *app) collectWorkPackages(ctx context.Context, userID int64, page int) (items []workPackage, more bool, truncated bool, err error) {
	c, _, _ := a.snapshot()
	return a.collectWorkPackagesWithClient(ctx, c, userID, page)
}

func (a *app) collectWorkPackagesWithClient(ctx context.Context, c *client, userID int64, page int) (items []workPackage, more bool, truncated bool, err error) {
	if c == nil {
		return nil, false, false, errors.New("OpenProject API token is not configured")
	}
	maxPages := maxListPages
	var next bool
	for pos := 1; pos <= page && pos <= maxPages && len(items) < maxViewWorkPackages; pos++ {
		batch, err := c.workPackages(ctx, userID, pos)
		if err != nil {
			return nil, false, false, err
		}
		items = append(items, batch.Embedded.Elements...)
		next = batch.Links.NextByOffset.Href != ""
		if !next {
			break
		}
		if len(items) >= maxViewWorkPackages || pos >= maxPages {
			truncated = true
			break
		}
	}
	if len(items) > maxViewWorkPackages {
		items = items[:maxViewWorkPackages]
		// Elements were dropped from a final page that carried no next link;
		// disclose the cap even though the server offered no further page.
		truncated = true
	}
	return items, next && !truncated, truncated, nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState, token string) (*wire.View, error) {
	t := textsFor(r.Locale)
	if st.Mode == "review-create" {
		in := createArgs{ProjectHref: st.ProjectHref, TypeHref: st.TypeHref, Subject: st.Subject, Description: st.Description, StartDate: st.StartDate, DueDate: st.DueDate}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st, encodedState := boundStateForView(st)
		subject := redactedInline(st.Subject, token)
		if subject == "" {
			subject = "…"
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(subject, 1800)}}
		if st.Description != "" {
			if desc := redactedMultiline(st.Description, token); desc != "" {
				items = append(items, capComponents(textComponents(clipText(desc, 60000)), max(1, wire.ItemsMost-4))...)
			}
		}
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+redactedInline(st.ProjectName, token)+" · "+t.typeLabel+": "+redactedInline(st.TypeName, token), 1800)}, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+subject, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	st, encodedState := boundStateForView(st)
	return &wire.View{Title: t.create, State: encodedState, Sections: []wire.Section{{Title: clipText(redactedInline(st.ProjectName, token)+" · "+redactedInline(st.TypeName, token), 1800), Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "subject", Label: t.subject, Value: clipText(st.Subject, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "start_date", Label: t.start, Value: clipText(st.StartDate, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "due_date", Label: t.due, Value: clipText(st.DueDate, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item workPackage) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item workPackage, token string) *wire.View {
	if r == nil {
		r = &ext.UIRequest{}
	}
	t := textsFor(r.Locale)
	st = sanitizeStateNames(st, token)
	idText := strconv.FormatInt(item.ID, 10)
	secretID := idContainsSecret(idText, token) || idContainsSecret(st.ProjectHref, token) || idContainsSecret(st.TypeHref, token)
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
		md = buildMarkdownBrief(item, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	head := t.project + ": " + redactedInline(item.Links.Project.Title, token) + " · " + t.typeLabel + ": " + redactedInline(item.Links.Type.Title, token) + " · " + redactedInline(item.Links.Status.Title, token)
	dates := t.start + ": " + redactedInline(item.StartDate, token) + " · " + t.due + ": " + redactedInline(item.DueDate, token)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: clipText(head, 1800)},
		{Type: wire.ComponentText, Text: clipText(dates, 1800)},
	}
	if hasContent && !secretID {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(redactedInline(item.Subject, token), 1800)
	if title == "" {
		title = clipText(redactedInline(idText, token), 1800)
	}
	if title == "" {
		title = t.work
	}
	sections := []wire.Section{{Title: t.work, Items: items}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		sections = append(sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if descText := redactedMultiline(item.Description.Raw, token); descText != "" {
		remaining := wire.ItemsMost - used
		desc := capComponents(textComponents(clipText(descText, 60000)), remaining)
		if len(desc) > 0 {
			sections = append(sections, wire.Section{Title: t.description, Items: desc})
		}
	}
	return &wire.View{Title: clipText(title, 1800), State: encodedState, Sections: sections}
}

// markdownComponent draws the Markdown work package brief with ComponentCode
// on UI version 4 and newer, and as code-styled text on older apps.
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

// hasMarkdownBriefContent checks whether the work package has a visible
// subject or description without building or redacting the full brief.
func hasMarkdownBriefContent(item workPackage) bool {
	return hasVisibleBriefText(item.Subject) || hasVisibleBriefText(item.Description.Raw)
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

// buildMarkdownBrief renders a copyable Markdown brief for one work package.
// The header, localized project, type, status, start and due labels and the
// redacted description keep line breaks; whole lines are included only while
// the text stays within maxMarkdownRunes characters and maxMarkdownBytes
// bytes, adding a separator only after the first shown line.
func buildMarkdownBrief(item workPackage, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Subject, token)
	description := redactedMultiline(item.Description.Raw, token)
	var w briefLineWriter
	id := clipRunesBytes(redactedInline(strconv.FormatInt(item.ID, 10), token), 64, 128)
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
	project := redactedInline(item.Links.Project.Title, token)
	if project == "" {
		project = t.markdownNone
	} else {
		project = clipRunesBytes(project, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownProject, project))
	typeName := redactedInline(item.Links.Type.Title, token)
	if typeName == "" {
		typeName = t.markdownNone
	} else {
		typeName = clipRunesBytes(typeName, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownType, typeName))
	status := redactedInline(item.Links.Status.Title, token)
	if status == "" {
		status = t.markdownNone
	} else {
		status = clipRunesBytes(status, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownStatus, status))
	start := redactedInline(item.StartDate, token)
	if start == "" {
		start = t.markdownNone
	} else {
		start = clipRunesBytes(start, maxMarkdownDueRunes, maxMarkdownDueBytes)
	}
	w.add(fmt.Sprintf(t.markdownStart, start))
	due := redactedInline(item.DueDate, token)
	if due == "" {
		due = t.markdownNone
	} else {
		due = clipRunesBytes(due, maxMarkdownDueRunes, maxMarkdownDueBytes)
	}
	w.add(fmt.Sprintf(t.markdownDue, due))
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

// dueFilterSection builds the work package list quick filter. On UI version 2
// and newer it uses one segmented control when every choice title fits the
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

func moreActionFor(r *ext.UIRequest, nextPage int) wire.Action {
	act := wire.Action{ID: "more", Values: map[string]string{"offset": strconv.Itoa(nextPage)}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+strconv.Itoa(nextPage)) <= maxActionIDRunes {
		act.ID = moreActionPrefix + strconv.Itoa(nextPage)
	}
	return act
}

func detailRowAction(r *ext.UIRequest, id int64) wire.Action {
	raw := strconv.FormatInt(id, 10)
	act := wire.Action{ID: "detail", Values: map[string]string{"id": raw}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+raw) <= maxActionIDRunes {
		act.ID = detailActionPrefix + raw
	}
	return act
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

func defaultType(types []workType) workType {
	for _, item := range types {
		if item.IsDefault && !item.IsMilestone {
			return item
		}
	}
	for _, item := range types {
		if !item.IsMilestone {
			return item
		}
	}
	return workType{}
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
