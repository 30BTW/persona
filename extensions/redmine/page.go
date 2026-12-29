package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxProjectNameChars = 500
	maxViewRecords      = 250
	maxCollectPages     = 20
	maxViewOffset       = (maxCollectPages - 1) * 50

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
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown issue brief to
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

type pageState struct {
	Mode         string `json:"m,omitempty"`
	IssueID      int64  `json:"i,omitempty"`
	Offset       int    `json:"o,omitempty"`
	ProjectID    int64  `json:"p,omitempty"`
	ProjectName  string `json:"n,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Subject      string `json:"a,omitempty"`
	Description  string `json:"b,omitempty"`
	DueFilter    string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "projects", "detail", "create", "review-create":
		return true
	default:
		return false
	}
}

func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "":
		return pageState{Offset: st.Offset, DueFilter: st.DueFilter}
	case "projects":
		return pageState{Mode: "projects", Offset: st.Offset, DueFilter: st.DueFilter}
	case "detail":
		return pageState{Mode: "detail", IssueID: st.IssueID, Offset: st.Offset, DueFilter: st.DueFilter, ShowMarkdown: st.ShowMarkdown}
	case "create", "review-create":
		return pageState{
			Mode:        st.Mode,
			Offset:      st.Offset,
			ProjectID:   st.ProjectID,
			ProjectName: st.ProjectName,
			DraftID:     st.DraftID,
			Subject:     st.Subject,
			Description: st.Description,
			DueFilter:   st.DueFilter,
		}
	default:
		return pageState{}
	}
}

func encodePageState(st pageState) (string, error) {
	encoded := ext.EncodeState(stateForMode(st))
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds limit")
	}
	return encoded, nil
}

// stateSafeForMode reports whether a state carries the fields its mode
// requires, so a degraded state never renders a detail view without its issue
// ID or a create view without its project ID and draft ID.
func stateSafeForMode(st pageState) bool {
	switch st.Mode {
	case "":
		return st.Offset >= 0 && st.Offset <= maxViewOffset
	case "projects":
		return st.Offset >= 0 && st.Offset <= maxViewOffset
	case "detail":
		return st.IssueID > 0 && st.Offset >= 0 && st.Offset <= maxViewOffset
	case "create":
		return st.ProjectID > 0
	case "review-create":
		return st.ProjectID > 0 && strings.TrimSpace(st.Subject) != "" && validDraftID(st.DraftID) == nil
	default:
		return false
	}
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost. Only optional navigation and presentation fields are
// dropped; core draft payloads (ProjectID, Subject, Description and DraftID)
// are never stripped from create or review-create states, and an over-limit
// state falls back directly to the safe root page state.
func boundStateForView(st pageState) (pageState, string) {
	try := func(c pageState) (pageState, string, bool) {
		c = stateForMode(c)
		if !stateSafeForMode(c) {
			return pageState{}, "", false
		}
		raw := ext.EncodeState(c)
		if len(raw) <= wire.StateMost {
			return c, raw, true
		}
		return pageState{}, "", false
	}
	if c, raw, ok := try(st); ok {
		return c, raw
	}
	c := st
	c.ShowMarkdown = false
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.ProjectName = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.DueFilter = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Offset = 0
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	fallback := pageState{}
	return fallback, ext.EncodeState(fallback)
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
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
	if !validMode(st.Mode) ||
		st.IssueID < 0 ||
		st.Offset < 0 || st.Offset > maxViewOffset ||
		st.ProjectID < 0 ||
		validText(st.ProjectName, maxProjectNameChars, false) != nil ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		validText(st.Subject, maxSubjectChars, false) != nil ||
		validText(st.Description, maxDescriptionChars, true) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !stateSafeForMode(st) {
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
	if _, err := encodePageState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func localeOf(r *ext.UIRequest) string {
	if r != nil {
		return r.Locale
	}
	return ""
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

func detailRowAction(r *ext.UIRequest, id int64) wire.Action {
	idText := strconv.FormatInt(id, 10)
	act := wire.Action{ID: "detail", Values: map[string]string{"id": idText}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		act.ID = detailActionPrefix + idText
	}
	return act
}

func moreActionFor(r *ext.UIRequest, offset int) wire.Action {
	offsetText := strconv.Itoa(offset)
	act := wire.Action{ID: "more", Values: map[string]string{"offset": offsetText}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		act.ID = moreActionPrefix + offsetText
	}
	return act
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, dueFilterActionPrefix) && r.Action != "due-filter" {
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the issue list")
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
			return nil, errors.New("detail is only available in the issue list")
		}
		id, err := parseID(strings.TrimPrefix(r.Action, detailActionPrefix))
		if err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", IssueID: id, Offset: st.Offset, DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" {
			return nil, errors.New("cannot paginate outside the issue list")
		}
		parsed, err := strconv.Atoi(strings.TrimPrefix(r.Action, moreActionPrefix))
		if err != nil || parsed <= st.Offset || parsed > maxViewOffset {
			return nil, errors.New("invalid pagination offset")
		}
		st.Offset = parsed
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "more":
		if st.Mode != "" {
			return nil, errors.New("cannot paginate outside the issue list")
		}
		nextOffset := st.Offset + 50
		if rawOffset := strings.TrimSpace(r.Values["offset"]); rawOffset != "" {
			parsed, err := strconv.Atoi(rawOffset)
			if err != nil || parsed <= st.Offset || parsed > maxViewOffset {
				return nil, errors.New("invalid pagination offset")
			}
			nextOffset = parsed
		}
		if nextOffset > maxViewOffset {
			return nil, errors.New("pagination offset exceeds view limit")
		}
		st.Offset = nextOffset
	case "detail":
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the issue list")
		}
		id, err := parseID(r.Values["id"])
		if err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", IssueID: id, Offset: st.Offset, DueFilter: st.DueFilter}
	case "due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the issue list")
		}
		filter, ok := dueFilterValue(r.Values["due"])
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
	case "clear-due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the issue list")
		}
		st.DueFilter, st.ShowMarkdown = "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.IssueID <= 0 {
			return nil, errors.New("issue detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "projects":
		st = pageState{Mode: "projects", Offset: st.Offset, DueFilter: st.DueFilter}
	case "create":
		if st.ProjectID <= 0 {
			return nil, errors.New("project ID must be positive")
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", Offset: st.Offset, ProjectID: st.ProjectID, ProjectName: st.ProjectName, DraftID: randomID(), DueFilter: st.DueFilter}
		} else {
			st.Mode = "create"
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		}
	case "back":
		st = pageState{Offset: st.Offset, DueFilter: st.DueFilter}
	case "review-create":
		in := createArgs{ProjectID: st.ProjectID, Subject: r.Values["subject"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		st.Subject, st.Description, st.Mode = in.Subject, in.Description, "review-create"
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" {
			return nil, errors.New("issue draft exceeds page state limit")
		}
		st = bounded
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(createArgs{ProjectID: st.ProjectID, Subject: st.Subject, Description: st.Description})
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "redmine_create_issue", raw)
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

// collectIssues reads the batches from the start through the one at offset so that Load more answers the whole list,
// longer. It deduplicates and filters invalid rows while collecting, stops immediately on an empty server batch or
// after maxCollectPages fetches, caps at maxViewRecords, and reports whether another batch can be loaded or whether
// more server items were omitted by the view cap.
func (a *app) collectIssues(ctx context.Context, offset int) ([]issue, bool, bool, int, error) {
	c, _, _, _ := a.snapshot()
	return collectIssuesWithClient(ctx, c, offset)
}

func collectIssuesWithClient(ctx context.Context, c *client, offset int) ([]issue, bool, bool, int, error) {
	items, _, canLoadMore, capped, totalCount, err := collectIssuesPage(ctx, c, offset)
	return items, canLoadMore, capped, totalCount, err
}

func collectIssuesPage(ctx context.Context, c *client, offset int) ([]issue, int, bool, bool, int, error) {
	if offset < 0 {
		offset = 0
	}
	if offset > maxViewOffset {
		offset = maxViewOffset
	}
	var out []issue
	seen := map[int64]bool{}
	more := false
	totalCount := 0
	fetched := 0
	hitCap := false
	nextOffset := 0
	for pos := 0; pos <= offset && len(out) < maxViewRecords && fetched < maxCollectPages; {
		fetched++
		page, err := c.issues(ctx, pos)
		if err != nil {
			return nil, 0, false, false, 0, err
		}
		if page.TotalCount > totalCount {
			totalCount = page.TotalCount
		}
		if len(page.Issues) == 0 {
			more = false
			break
		}
		for _, item := range page.Issues {
			if item.ID <= 0 || sanitizeInline(item.Subject) == "" || seen[item.ID] {
				continue
			}
			if len(out) >= maxViewRecords {
				hitCap = true
				break
			}
			seen[item.ID] = true
			out = append(out, item)
		}
		step := page.Offset + len(page.Issues)
		if step <= pos {
			step = pos + len(page.Issues)
		}
		nextOffset = step
		more = step < page.TotalCount
		if !more {
			break
		}
		pos = step
	}
	canLoadMore := more && len(out) < maxViewRecords && fetched < maxCollectPages && nextOffset > offset && nextOffset <= maxViewOffset
	capped := !canLoadMore && (more || hitCap || totalCount > len(out)) && (len(out) >= maxViewRecords || fetched >= maxCollectPages || hitCap || nextOffset > maxViewOffset)
	return out, nextOffset, canLoadMore, capped, totalCount, nil
}

func truncationNotice(shown, total int, withTotal, withoutTotal string) string {
	if total > shown {
		return fmt.Sprintf(withTotal, shown, total)
	}
	return fmt.Sprintf(withoutTotal, shown)
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	c, _, _, gen := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(r, st), nil
	}
	if st.Mode == "projects" {
		page, err := c.projects(ctx, 0)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		token := clientToken(c)
		st, encoded := boundStateForView(st)
		section := wire.Section{Title: t.projects}
		seen := map[int64]bool{}
		hitCap := false
		for _, item := range page.Projects {
			cleanName := redactedInline(item.Name, token)
			if item.ID <= 0 || cleanName == "" || seen[item.ID] {
				continue
			}
			if len(section.Items) >= maxViewRecords {
				hitCap = true
				break
			}
			seen[item.ID] = true
			pushState := encodeStateForView(pageState{
				Mode:        "create",
				Offset:      st.Offset,
				ProjectID:   item.ID,
				ProjectName: clipText(cleanName, maxProjectNameChars),
				DraftID:     randomID(),
				DueFilter:   st.DueFilter,
			})
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "project-" + strconv.FormatInt(item.ID, 10),
				Title:    clipText(cleanName, 1800),
				Subtitle: strconv.FormatInt(item.ID, 10),
				Action: &wire.Action{
					ID:   "create",
					Push: &wire.Push{Title: t.create, State: pushState},
				},
			})
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		footerItems := []wire.Component{}
		moreProjects := hitCap || (len(page.Projects) > 0 && page.Offset+len(page.Projects) < page.TotalCount)
		if moreProjects {
			footerItems = append(footerItems, wire.Component{
				Type:  wire.ComponentText,
				Text:  clipText(truncationNotice(len(seen), page.TotalCount, t.projectsCapped, t.projectsCappedMore), 1800),
				Style: wire.TextStyleSecondary,
			})
		}
		footerItems = append(footerItems, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		return &wire.View{Title: t.projects, State: encoded, Sections: []wire.Section{section, {Items: footerItems}}}, nil
	}
	if st.Mode == "detail" {
		item, err := c.issue(ctx, st.IssueID)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, clientToken(c)), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid issue view")
	}
	return a.listView(ctx, r, st)
}

func (a *app) listView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(localeOf(r))
	c, _, _, gen := a.snapshot()
	issues, nextOffset, more, capped, totalCount, err := collectIssuesPage(ctx, c, st.Offset)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	now := a.nowTime()
	st, encoded := boundStateForView(st)
	token := clientToken(c)
	section := wire.Section{Title: t.issues}
	matched := 0
	for _, item := range issues {
		if !issueMatchesDueFilter(dueIssueInfo(item), st.DueFilter, now) {
			continue
		}
		matched++
		title := clipText(redactedInline(item.Subject, token), 1800)
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("#%d", item.ID)
		}
		subtitle := clipText(joinNonEmpty(
			redactedInline(item.Project.Name, token),
			redactedInline(item.Status.Name, token),
			redactedInline(item.Priority.Name, token),
			redactedInline(item.DueDate, token),
		), 1800)
		act := detailRowAction(r, item.ID)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "issue-" + strconv.FormatInt(item.ID, 10),
			Title:    title,
			Subtitle: subtitle,
			Action:   &act,
		})
	}
	if len(section.Items) == 0 {
		emptyTitle := t.noIssues
		if st.DueFilter != "" {
			emptyTitle = t.noDueMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if st.DueFilter != "" && matched == 0 && more {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(t.noDueMatchesMore, 1800), Style: wire.TextStyleSecondary})
	}
	if more {
		act := moreActionFor(r, nextOffset)
		section.More = &wire.More{Title: t.more, Action: act}
	}
	actionItems := []wire.Component{}
	if capped {
		actionItems = append(actionItems, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(truncationNotice(len(issues), totalCount, t.issuesCapped, t.issuesCappedMore), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	pushState := encodeStateForView(pageState{Mode: "projects", Offset: st.Offset, DueFilter: st.DueFilter})
	actionItems = append(actionItems, wire.Component{
		Type:   wire.ComponentButton,
		Title:  t.create,
		Action: &wire.Action{ID: "projects", Push: &wire.Push{Title: t.projects, State: pushState}},
	})
	sections := []wire.Section{section, {Title: t.issues, Items: actionItems}}
	if filterSection := dueFilterSection(r, t, st.DueFilter, matched); filterSection != nil {
		sections = append(sections, *filterSection)
	}
	return &wire.View{Title: t.issues, State: encoded, Sections: sections}, nil
}

// dueFilterSection builds the issue list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit (the all option uses the non-empty all sentinel); older
// apps and longer titles get buttons instead. Clearing the filter uses the
// dedicated clear-due-filter action id.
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

func (a *app) createView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(localeOf(r))
	c, _, _, _ := a.snapshot()
	token := clientToken(c)
	st, encoded := boundStateForView(st)
	if st.Mode == "review-create" {
		in := createArgs{ProjectID: st.ProjectID, Subject: st.Subject, Description: st.Description}
		if err := in.validate(); err != nil {
			return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: err.Error()}}}}}
		}
		cleanSubject := redactedInline(st.Subject, token)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanSubject, 1800)}}
		if desc := redactedMultiline(st.Description, token); desc != "" {
			items = append(items, capComponents(textComponents(desc), maxViewItems-3)...)
		}
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanSubject, wire.StringMost)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	if st.Mode != "create" || st.ProjectID <= 0 {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "project ID must be positive"}}}}}
	}
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Title: clipText(redactedInline(st.ProjectName, token), 1800), Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "subject", Label: t.subject, Value: clipText(st.Subject, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item issue) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item issue, token string) *wire.View {
	t := textsFor(localeOf(r))
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encoded := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encoded = boundStateForView(st)
		}
	}
	meta := clipText(t.project+": "+redactedInline(item.Project.Name, token)+" · "+redactedInline(item.Status.Name, token)+" · "+redactedInline(item.Priority.Name, token), 1800)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: meta},
	}
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(redactedInline(item.Subject, token), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	v := &wire.View{Title: title, State: encoded, Sections: []wire.Section{{Title: t.issues, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if desc := redactedMultiline(item.Description, token); strings.TrimSpace(desc) != "" {
		budget := min(maxDescriptionItems, max(0, maxViewItems-used-1))
		if budget > 0 {
			comps := capComponents(textComponents(clipText(desc, 60000)), budget)
			used += len(comps)
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: comps})
		}
	}
	budget := maxViewItems - viewItemCount(v)
	section := wire.Section{Title: t.journals}
	for _, entry := range item.Journals {
		notes := redactedMultiline(entry.Notes, token)
		if strings.TrimSpace(notes) == "" {
			continue
		}
		if len(section.Items) > budget {
			break
		}
		section.Items = append(section.Items, wire.Component{
			Type:  wire.ComponentText,
			Text:  clipText(redactedInline(entry.User.Name, token)+" · "+redactedInline(entry.CreatedOn, token), 1800),
			Style: wire.TextStyleSecondary,
		})
		if len(section.Items) > budget {
			break
		}
		section.Items = append(section.Items, textComponents(clipText(notes, 12000))...)
	}
	section.Items = capComponents(section.Items, budget)
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noJournals, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

const (
	// maxViewItems keeps the issue view within the hub's 300 component limit, whatever the journals hold.
	maxViewItems = 250
	// maxDescriptionItems leaves the journals room in it.
	maxDescriptionItems = 100
)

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

func viewItemCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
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

func parseID(value string) (int64, error) {
	if len(value) == 0 || len(value) > 19 {
		return 0, errors.New("invalid issue ID")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, errors.New("invalid issue ID")
		}
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid issue ID")
	}
	return id, nil
}

// joinNonEmpty joins the non-blank fragments with " · ". Blank fragments are
// dropped so an unset field never leaves a dangling separator. Non-blank
// fragments are kept byte-for-byte.
func joinNonEmpty(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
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

// hasMarkdownBriefContent checks whether the issue has a visible subject,
// description or returned journal note without building or redacting the full
// brief. Journals come from the issue response (include=journals), so no
// separate request is made.
func hasMarkdownBriefContent(item issue) bool {
	if hasVisibleBriefText(item.Subject) || hasVisibleBriefText(item.Description) {
		return true
	}
	for _, entry := range item.Journals {
		if hasVisibleBriefText(entry.Notes) {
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

// briefLineWriter adds whole lines while the text stays within the brief's
// character and byte limits. It writes a leading newline only after the first
// shown line, so the last line never wastes a byte on a separator.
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

// buildMarkdownBrief renders a copyable Markdown brief for one issue. The
// subject, localized metadata labels (project, tracker, status, priority,
// progress and due date), description and returned journal notes are
// normalized and redacted first; whole lines are included only while the text
// stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item issue, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Subject, token)
	description := redactedMultiline(item.Description, token)
	var w briefLineWriter
	id := strconv.FormatInt(item.ID, 10)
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
	nameOrNone := func(v string) string {
		if v == "" {
			return t.markdownNone
		}
		return clipRunesBytes(v, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownProject, nameOrNone(redactedInline(item.Project.Name, token))))
	w.add(fmt.Sprintf(t.markdownTracker, nameOrNone(redactedInline(item.Tracker.Name, token))))
	w.add(fmt.Sprintf(t.markdownStatus, nameOrNone(redactedInline(item.Status.Name, token))))
	w.add(fmt.Sprintf(t.markdownPriority, nameOrNone(redactedInline(item.Priority.Name, token))))
	w.add(fmt.Sprintf(t.markdownProgress, item.DoneRatio))
	deadline := t.markdownNone
	if dt := dueIssueInfo(item); dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			deadline = clipRunesBytes(cleaned, maxMarkdownDueRunes, maxMarkdownDueBytes)
		}
	}
	w.add(fmt.Sprintf(t.markdownDeadline, deadline))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	var journalLines []string
	for _, entry := range item.Journals {
		text := redactedMultiline(entry.Notes, token)
		if !hasVisibleBriefText(text) {
			continue
		}
		author := redactedInline(entry.User.Name, token)
		created := redactedInline(entry.CreatedOn, token)
		label := author
		if label != "" && created != "" {
			label = author + " (" + created + ")"
		} else if label == "" {
			label = created
		}
		lines := strings.Split(text, "\n")
		first := "- " + lines[0]
		if label != "" {
			first = "- " + label + ": " + lines[0]
		}
		journalLines = append(journalLines, first)
		for _, extra := range lines[1:] {
			journalLines = append(journalLines, "  "+extra)
		}
	}
	if len(journalLines) > 0 {
		w.add("")
		w.add(t.markdownJournals)
		w.add("")
		for _, line := range journalLines {
			w.add(line)
		}
	}
	return markdownBrief{
		Text:       w.b.String(),
		Shown:      w.shown,
		Total:      w.total,
		Truncated:  w.shown < w.total || titleClipped,
		HasContent: true,
	}
}
