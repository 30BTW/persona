package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewItems    = 250
	maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")

	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components. Older apps get buttons or
	// code-styled text instead.
	minSegmentedUIVersion   = 2
	minCodeUIVersion        = 4
	maxSegmentedChoiceRunes = 12

	timeFilterAllValue     = "all"
	timeFilterActionID     = "time-filter"
	timeFilterActionPrefix = "time-filter:"
	timeFilterClearAction  = "clear-time-filter"
	detailActionPrefix     = "detail:"

	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown note export to
	// the view's per-string limit in both characters and bytes. The title cap
	// leaves room for the "# " prefix on the first line.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = maxMarkdownRunes - 2
	maxMarkdownTitleBytes = maxMarkdownBytes - 2
)

type pageState struct {
	Query        string `json:"q,omitempty"`
	Cursor       string `json:"c,omitempty"`
	PageID       string `json:"p,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Title        string `json:"t,omitempty"`
	Content      string `json:"b,omitempty"`
	ParentID     string `json:"r,omitempty"`
	Kind         string `json:"k,omitempty"`
	TimeFilter   string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "create", "review", "append", "review-append":
		return true
	default:
		return false
	}
}

func validTimeFilter(filter string) bool {
	return filter == "" || filter == "7d" || filter == "30d"
}

func timeFilterDuration(filter string) (time.Duration, bool) {
	switch filter {
	case "7d":
		return 7 * 24 * time.Hour, true
	case "30d":
		return 30 * 24 * time.Hour, true
	}
	return 0, false
}

func parseTimeFilterActionValue(raw string) (string, bool) {
	switch raw {
	case timeFilterAllValue:
		return "", true
	case "7d":
		return "7d", true
	case "30d":
		return "30d", true
	}
	return "", false
}

// pageMatchesTimeFilter reports whether item falls within the active edit-time
// window relative to now. An empty filter matches every page; a parseable
// RFC3339 edit time strictly after now minus the window matches.
func pageMatchesTimeFilter(item notionPage, filter string, now time.Time) bool {
	if filter == "" {
		return true
	}
	window, ok := timeFilterDuration(filter)
	if !ok {
		return false
	}
	at, ok := parseNotionTime(item.LastEditedTime)
	if !ok {
		return false
	}
	return at.After(now.UTC().Add(-window))
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		raw := []byte(r.State)
		if err := checkStrictJSONObject(raw, wire.StateMost, true); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		dec := json.NewDecoder(strings.NewReader(r.State))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if _, err := dec.Token(); err != io.EOF {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		validQuery(st.Query) != nil ||
		!utf8.ValidString(st.Title) || utf8.RuneCountInString(st.Title) > 500 ||
		!utf8.ValidString(st.Content) || utf8.RuneCountInString(st.Content) > 2000 ||
		(st.Cursor != "" && validCursor(st.Cursor) != nil) ||
		(st.PageID != "" && validNotionID(st.PageID) != nil) ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		(st.ParentID != "" && validNotionID(st.ParentID) != nil) ||
		!validTimeFilter(st.TimeFilter) ||
		(st.Kind != "" && st.Kind != "paragraph" && st.Kind != "todo") {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if strings.HasPrefix(r.Action, timeFilterActionPrefix) {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("time filter is only available in the list view")
		}
		raw := strings.TrimPrefix(r.Action, timeFilterActionPrefix)
		clean, ok := parseTimeFilterActionValue(raw)
		if !ok {
			return nil, errors.New("invalid time filter")
		}
		if value, present := r.Values["time"]; present && value != "" && value != raw {
			return nil, errors.New("invalid time filter")
		}
		st.Mode, st.Cursor, st.TimeFilter, st.ShowMarkdown = "list", "", clean, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("page detail is only available in the list view")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if err := validNotionID(id); err != nil {
			return nil, err
		}
		if value, present := r.Values["id"]; present && value != "" && value != id {
			return nil, errors.New("invalid page id")
		}
		st = pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: id, TimeFilter: st.TimeFilter}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		if err := validQuery(r.Values["q"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "list", Query: r.Values["q"], TimeFilter: st.TimeFilter}
	case "more":
		if st.Cursor == "" {
			return nil, errors.New("no further page")
		}
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor, TimeFilter: st.TimeFilter}
	case "detail":
		if err := validNotionID(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: r.Values["id"], TimeFilter: st.TimeFilter}
	case "back":
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor, TimeFilter: st.TimeFilter}
	case timeFilterActionID:
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("time filter is only available in the list view")
		}
		raw := r.Values["time"]
		if raw == "" || strings.TrimSpace(raw) != raw {
			return nil, errors.New("invalid time filter")
		}
		clean, ok := parseTimeFilterActionValue(raw)
		if !ok {
			return nil, errors.New("invalid time filter")
		}
		st.Mode, st.Cursor, st.TimeFilter, st.ShowMarkdown = "list", "", clean, false
	case timeFilterClearAction:
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("time filter is only available in the list view")
		}
		st.Mode, st.Cursor, st.TimeFilter, st.ShowMarkdown = "list", "", "", false
	case "markdown":
		if st.Mode != "detail" || validNotionID(st.PageID) != nil {
			return nil, errors.New("page detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "create":
		st = pageState{Mode: "create", DraftID: randomID(), TimeFilter: st.TimeFilter}
	case "review-create":
		if err := validNotionID(r.Values["parent_id"]); err != nil {
			return nil, err
		}
		if err := validTitle(r.Values["title"], 500); err != nil {
			return nil, err
		}
		if r.Values["content"] != "" {
			if err := validNote(r.Values["content"], 2000); err != nil {
				return nil, err
			}
		}
		st = pageState{
			Mode:       "review",
			DraftID:    st.DraftID,
			ParentID:   r.Values["parent_id"],
			Title:      r.Values["title"],
			Content:    r.Values["content"],
			TimeFilter: st.TimeFilter,
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("page draft exceeds page state limit")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the create form expired")
		}
		raw, err := json.Marshal(createArgs{ParentID: st.ParentID, Title: st.Title, Content: st.Content})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "notion_create", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "append":
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		st = pageState{Mode: "append", PageID: st.PageID, DraftID: randomID(), TimeFilter: st.TimeFilter}
	case "review-append":
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		if r.Values["kind"] != "paragraph" && r.Values["kind"] != "todo" {
			return nil, errors.New("choose paragraph or todo")
		}
		if err := validNote(r.Values["text"], 2000); err != nil {
			return nil, err
		}
		st = pageState{
			Mode:       "review-append",
			PageID:     st.PageID,
			DraftID:    st.DraftID,
			Kind:       r.Values["kind"],
			Content:    r.Values["text"],
			TimeFilter: st.TimeFilter,
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit")
		}
	case "confirm-append":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the note form expired")
		}
		raw, err := json.Marshal(appendArgs{PageID: st.PageID, Kind: st.Kind, Text: st.Content})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-append:"+st.DraftID, "notion_append", raw)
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
	t := textsFor(r.Locale)
	cl, _, _ := a.snapshot()
	if cl == nil || cl.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingToken}}}}}, nil
	}
	if st.Mode == "create" {
		return a.createView(ctx, r, pageState{Mode: "create", DraftID: st.DraftID, TimeFilter: st.TimeFilter}, cl)
	}
	if st.Mode == "append" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		return a.appendView(r, pageState{Mode: "append", PageID: st.PageID, DraftID: st.DraftID, TimeFilter: st.TimeFilter}), nil
	}
	if st.Mode == "review-append" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		if st.Kind != "paragraph" && st.Kind != "todo" {
			return nil, errors.New("choose paragraph or todo")
		}
		if err := validNote(st.Content, 2000); err != nil {
			return nil, err
		}
		clean := pageState{Mode: "review-append", PageID: st.PageID, DraftID: st.DraftID, Kind: st.Kind, Content: st.Content, TimeFilter: st.TimeFilter}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit")
		}
		return a.reviewAppendView(r, clean), nil
	}
	if st.Mode == "review" {
		if err := validNotionID(st.ParentID); err != nil {
			return nil, err
		}
		if err := validTitle(st.Title, 500); err != nil {
			return nil, err
		}
		if st.Content != "" {
			if err := validNote(st.Content, 2000); err != nil {
				return nil, err
			}
		}
		clean := pageState{Mode: "review", DraftID: st.DraftID, ParentID: st.ParentID, Title: st.Title, Content: st.Content, TimeFilter: st.TimeFilter}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("page draft exceeds page state limit")
		}
		return a.reviewView(r, clean), nil
	}
	if st.Mode == "detail" {
		if err := validNotionID(st.PageID); err != nil {
			return nil, err
		}
		page, err := cl.page(ctx, st.PageID)
		if err != nil {
			a.recordFor(cl, err)
			return nil, err
		}
		nodes, err := readBlockNodes(ctx, cl, st.PageID, 0)
		a.recordFor(cl, err)
		if err != nil {
			return nil, err
		}
		if nodes == nil {
			nodes = []blockNode{}
		}
		lines := linesFromNodes(nodes)
		clean := pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: st.PageID, TimeFilter: st.TimeFilter, ShowMarkdown: st.ShowMarkdown}
		return detailViewWith(r, clean, page, lines, nodes, cl.token), nil
	}
	page, err := cl.search(ctx, st.Query, st.Cursor)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	token := cl.token
	listState := pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor, TimeFilter: st.TimeFilter}
	v := &wire.View{Title: t.pages, State: ext.EncodeState(listState), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	uiVersion := 0
	if r != nil {
		uiVersion = r.UIVersion
	}
	maxRows := maxViewItems - 1
	rows := make([]wire.Component, 0, min(len(page.Results), maxRows))
	seen := map[string]bool{}
	seenKeys := map[string]bool{}
	now := a.nowUTC()
	for _, item := range page.Results {
		if len(rows) >= maxRows {
			break
		}
		if validNotionID(item.ID) != nil || seen[item.ID] {
			continue
		}
		key := boundedKey("page-", item.ID)
		if seenKeys[key] {
			continue
		}
		seen[item.ID] = true
		seenKeys[key] = true
		if !pageMatchesTimeFilter(item, st.TimeFilter, now) {
			continue
		}
		title, hasTitle := visiblePageTitle(item, token)
		if !hasTitle {
			title = t.untitled
		}
		title = clipText(title, 2000)
		subtitle := clipText(redactSecrets(item.LastEditedTime, token), 2000)
		actionID := "detail"
		if uiVersion < 4 {
			if prefixed := detailActionPrefix + item.ID; len(prefixed) <= 128 && utf8.RuneCountInString(prefixed) <= 128 {
				actionID = prefixed
			}
		}
		action := &wire.Action{ID: actionID, Values: map[string]string{"id": item.ID}}
		if uiVersion >= 3 {
			// Apps that know push carry the current list cursor into detail,
			// so returning from detail reopens the page the row came from even
			// when a next-page cursor is mounted for More. Older apps keep the
			// colon-suffixed action id and the pushed-less list state.
			action.Push = &wire.Push{State: ext.EncodeState(pageState{Mode: "detail", Query: st.Query, Cursor: st.Cursor, PageID: item.ID, TimeFilter: st.TimeFilter})}
		}
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      key,
			Title:    title,
			Subtitle: subtitle,
			Action:   action,
		})
	}
	displayed := len(rows)
	section := wire.Section{Title: fmt.Sprintf(t.results, displayed), Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "create", DraftID: randomID(), TimeFilter: st.TimeFilter}), Title: t.create}},
	}}}
	section.Items = append(section.Items, rows...)
	if displayed == 0 {
		emptyTitle := t.noPages
		if st.TimeFilter != "" {
			emptyTitle = t.noTimeFilterPages
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if page.HasMore && page.NextCursor != nil && *page.NextCursor != "" && *page.NextCursor != st.Cursor && validCursor(*page.NextCursor) == nil {
		if encoded, ok := listNextState(st, *page.NextCursor); ok {
			v.State = encoded
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
	}
	v.Sections = []wire.Section{section, listTimeFilterSection(r, t, st.TimeFilter, displayed)}
	return v, nil
}

// listNextState encodes the complete next list state for cursor. More is only
// mounted when that whole state, including the cursor and active time filter,
// fits within wire.StateMost.
func listNextState(st pageState, cursor string) (string, bool) {
	nextState := pageState{Mode: "list", Query: st.Query, Cursor: cursor, TimeFilter: st.TimeFilter}
	encoded := ext.EncodeState(nextState)
	return encoded, len(encoded) <= wire.StateMost
}

func timeFilterLabel(filter string, t *texts) string {
	switch filter {
	case "7d":
		return t.last7Days
	case "30d":
		return t.last30Days
	default:
		return t.allTime
	}
}

// listTimeFilterSection builds the "all / last 7 days / last 30 days" quick
// filter for the currently loaded list page. UI version 2 and newer use one
// segmented control when every option title fits the 12-character limit;
// older apps and long labels fall back to buttons whose action IDs carry the
// value after a colon because older apps drop Action.Values. Clearing the
// filter always uses its own clear-time-filter action.
func listTimeFilterSection(r *ext.UIRequest, t *texts, active string, matched int) wire.Section {
	sec := wire.Section{Title: t.timeFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeTimeFilter, timeFilterLabel(active, t), matched), 1800),
		})
	}
	options := []struct{ value, title string }{
		{timeFilterAllValue, t.allTime},
		{"7d", t.last7Days},
		{"30d", t.last30Days},
	}
	segmented := r != nil && r.UIVersion >= minSegmentedUIVersion
	if segmented {
		for _, opt := range options {
			if utf8.RuneCountInString(opt.title) > maxSegmentedChoiceRunes {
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
		value := timeFilterAllValue
		if active != "" {
			value = active
		}
		sec.Items = append(sec.Items, wire.Component{
			Type:    wire.ComponentSegmented,
			Name:    "time",
			Choices: choices,
			Value:   value,
			Action:  &wire.Action{ID: timeFilterActionID},
		})
	} else {
		for _, opt := range options {
			sec.Items = append(sec.Items, wire.Component{
				Type:   wire.ComponentButton,
				Title:  clipText(opt.title, 200),
				Action: &wire.Action{ID: timeFilterActionPrefix + opt.value, Values: map[string]string{"time": opt.value}},
			})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearTimeFilter, Action: &wire.Action{ID: timeFilterClearAction}})
	}
	return sec
}

// visiblePageTitle returns the cleaned and redacted title of page and whether
// a visible title exists.
func visiblePageTitle(page notionPage, token string) (string, bool) {
	for _, name := range []string{"title", "Name", "name"} {
		var prop struct {
			Title []richText `json:"title"`
		}
		if raw, ok := page.Properties[name]; ok && json.Unmarshal(raw, &prop) == nil {
			if title := strings.TrimSpace(redactSecrets(plain(prop.Title), token)); title != "" {
				return title, true
			}
		}
	}
	keys := make([]string, 0, len(page.Properties))
	for k := range page.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var prop struct {
			Title []richText `json:"title"`
		}
		if json.Unmarshal(page.Properties[k], &prop) == nil {
			if title := strings.TrimSpace(redactSecrets(plain(prop.Title), token)); title != "" {
				return title, true
			}
		}
	}
	return "", false
}

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

// markdownDocument renders the untruncated Markdown note for page together with
// whether it has visible content (a visible title or visible block lines).
func markdownDocument(page notionPage, lines []string, nodes []blockNode, t *texts, token string) (string, bool) {
	title, hasTitle := visiblePageTitle(page, token)
	if !hasTitle {
		title = t.pages
	}
	title = clipMarkdownTitle(title)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	if link, ok := safeNotionURL(page.URL, token); ok {
		b.WriteString("\n\n")
		b.WriteString(link)
	}
	body := renderMarkdownBlocks(lines, nodes, token)
	if body != "" {
		b.WriteString("\n\n")
		b.WriteString(body)
	}
	hasContent := hasTitle
	if !hasContent {
		for _, line := range lines {
			if strings.TrimSpace(redactSecretsMultiline(line, token)) != "" {
				hasContent = true
				break
			}
		}
	}
	return redactSecretsMultiline(b.String(), token), hasContent
}

// clipMarkdownTitle fits the title within the first Markdown line budget,
// appending an ellipsis when it must be shortened.
func clipMarkdownTitle(title string) string {
	if utf8.RuneCountInString(title) <= maxMarkdownTitleRunes && len(title) <= maxMarkdownTitleBytes {
		return title
	}
	const ellipsis = "…"
	clipped := clipRunesBytes(title, maxMarkdownTitleRunes-utf8.RuneCountInString(ellipsis), maxMarkdownTitleBytes-len(ellipsis))
	return clipped + ellipsis
}

// buildMarkdownExportWithToken renders the page title, a safe https link and
// the read block tree as Markdown. Every text field is normalized and redacted
// before rendering, and the result is truncated at whole-line boundaries to
// fit within maxMarkdownRunes and maxMarkdownBytes.
func buildMarkdownExportWithToken(page notionPage, lines []string, nodes []blockNode, t *texts, token string) markdownExport {
	raw, hasContent := markdownDocument(page, lines, nodes, t, token)
	allLines := strings.Split(raw, "\n")
	exported := make([]string, 0, len(allLines))
	runes, bytes := 0, 0
	for _, line := range allLines {
		addRunes, addBytes := utf8.RuneCountInString(line), len(line)
		if len(exported) > 0 {
			addRunes++
			addBytes++
		}
		if runes+addRunes > maxMarkdownRunes || bytes+addBytes > maxMarkdownBytes {
			break
		}
		exported = append(exported, line)
		runes += addRunes
		bytes += addBytes
	}
	return markdownExport{
		Text:       strings.Join(exported, "\n"),
		Shown:      len(exported),
		Total:      len(allLines),
		Truncated:  len(exported) < len(allLines),
		HasContent: hasContent,
	}
}

func renderMarkdownBlocks(lines []string, nodes []blockNode, token string) string {
	if nodes == nil {
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			out = append(out, redactSecretsMultiline(line, token))
		}
		return strings.TrimRight(strings.Join(out, "\n"), "\n")
	}
	var b strings.Builder
	writeMarkdownNodes(&b, nodes, 0, token)
	return strings.TrimRight(b.String(), "\n")
}

func writeMarkdownNodes(b *strings.Builder, nodes []blockNode, depth int, token string) {
	for _, node := range nodes {
		rendered := renderMarkdownNode(node, depth, token)
		if rendered != "" {
			b.WriteString(rendered)
			b.WriteString("\n")
		}
		writeMarkdownNodes(b, node.Children, depth+1, token)
	}
}

func renderMarkdownNode(node blockNode, depth int, token string) string {
	indent := strings.Repeat("  ", depth)
	inline := func(s string) string {
		return strings.TrimSpace(redactSecrets(s, token))
	}
	multiline := func(s string) string {
		return redactSecretsMultiline(s, token)
	}
	switch node.Block.Type {
	case markerMoreBlock:
		return indent + moreBlocks
	case "paragraph":
		return indentMarkdownLines(multiline(plain(node.Block.Paragraph.RichText)), indent)
	case "heading_1":
		return indent + "# " + inline(plain(node.Block.Heading1.RichText))
	case "heading_2":
		return indent + "## " + inline(plain(node.Block.Heading2.RichText))
	case "heading_3":
		return indent + "### " + inline(plain(node.Block.Heading3.RichText))
	case "bulleted_list_item":
		return markdownListItem(indent, "- ", multiline(plain(node.Block.Bulleted.RichText)))
	case "numbered_list_item":
		return markdownListItem(indent, "1. ", multiline(plain(node.Block.Numbered.RichText)))
	case "to_do":
		box := "- [ ] "
		if node.Block.Todo.Checked {
			box = "- [x] "
		}
		return markdownListItem(indent, box, multiline(plain(node.Block.Todo.RichText)))
	case "quote":
		return markdownQuote(indent, multiline(plain(node.Block.Quote.RichText)))
	case "callout":
		return indentMarkdownLines(multiline(plain(node.Block.Callout.RichText)), indent)
	case "toggle":
		return indentMarkdownLines(multiline(plain(node.Block.Toggle.RichText)), indent)
	case "code":
		language := inline(node.Block.Code.Language)
		if strings.Contains(language, "`") || len(language) > 32 {
			language = ""
		}
		return markdownCode(indent, language, multiline(plain(node.Block.Code.RichText)))
	case "child_page":
		return indent + "[Subpage: " + inline(childTitle(node.Block.ChildPage.Title)) + "] ID: " + clipText(inline(node.Block.ID), 128)
	case "child_database":
		return indent + "[Database: " + inline(childTitle(node.Block.ChildDB.Title)) + "]"
	case "divider":
		return indent + "---"
	default:
		return indent + "[Notion " + inline(node.Block.Type) + " block]"
	}
}

func indentMarkdownLines(text, indent string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = indent + line
		}
	}
	return strings.Join(lines, "\n")
}

func markdownListItem(indent, marker, text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var b strings.Builder
	pad := indent + strings.Repeat(" ", len(marker))
	for i, line := range lines {
		if i == 0 {
			b.WriteString(indent + marker + line)
		} else {
			b.WriteString(pad + line)
		}
		if i < len(lines)-1 {
			b.WriteString("\n")
		}
	}
	return b.String()
}

func markdownQuote(indent, text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		if line == "" {
			lines[i] = indent + ">"
		} else {
			lines[i] = indent + "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

// codeFence returns a backtick fence longer than any backtick run in content,
// so a code block whose text documents fence syntax cannot close early.
func codeFence(content string) string {
	longest, run := 0, 0
	for _, r := range content {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	n := 3
	if longest >= n {
		n = longest + 1
	}
	return strings.Repeat("`", n)
}

func markdownCode(indent, language, content string) string {
	content = strings.TrimRight(content, "\n")
	fence := codeFence(content)
	var b strings.Builder
	b.WriteString(indent + fence + language + "\n")
	if content != "" {
		for _, line := range strings.Split(content, "\n") {
			if line == "" {
				b.WriteString("\n")
			} else {
				b.WriteString(indent + line + "\n")
			}
		}
	}
	b.WriteString(indent + fence)
	return b.String()
}

func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func detailView(r *ext.UIRequest, st pageState, page notionPage, lines []string) *wire.View {
	return detailViewWith(r, st, page, lines, nil, "")
}

func detailViewWith(r *ext.UIRequest, st pageState, page notionPage, lines []string, nodes []blockNode, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	md := buildMarkdownExportWithToken(page, lines, nodes, t, token)
	if !md.HasContent {
		st.ShowMarkdown = false
	}
	items := []wire.Component{}
	if link, ok := safeNotionURL(page.URL, token); ok {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items, wire.Component{
		Type: wire.ComponentButton, Title: t.append,
		Action: &wire.Action{ID: "append", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "append", PageID: st.PageID, DraftID: randomID(), TimeFilter: st.TimeFilter}), Title: t.append}},
	})
	if md.HasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	limit := maxViewItems - len(items)
	sanitized := redactSecretPatterns(cleanMultilineText(strings.Join(lines, "\n")), token)
	var body []wire.Component
	for _, line := range strings.Split(sanitized, "\n") {
		if len(body) > limit {
			break
		}
		body = appendTextComponents(body, line, limit+1)
	}
	body = capComponents(body, limit)
	if len(body) == 0 {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary})
	} else {
		items = append(items, body...)
	}
	title, hasTitle := visiblePageTitle(page, token)
	if !hasTitle {
		title = t.untitled
	}
	title = clipText(title, 2000)
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.read, Items: items}}}
	if st.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	return v
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState, cl *client) (*wire.View, error) {
	t := textsFor(r.Locale)
	pages, err := cl.search(ctx, "", "")
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	choices := make([]wire.Choice, 0, min(len(pages.Results), maxViewItems))
	seen := map[string]bool{}
	for _, item := range pages.Results {
		if len(choices) >= maxViewItems {
			break
		}
		if validNotionID(item.ID) != nil || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		title, hasTitle := visiblePageTitle(item, cl.token)
		if !hasTitle {
			title = t.untitled
		}
		title = clipText(title, 2000)
		choices = append(choices, wire.Choice{Value: item.ID, Title: title})
	}
	if len(choices) == 0 {
		return nil, errors.New("no shared Notion page can be a parent")
	}
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "parent_id", Label: t.parent, Value: choices[0].Value, Choices: choices},
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title},
		{Type: wire.ComponentField, Kind: "text", Name: "content", Label: t.content},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
	}}}}, nil
}

func (a *app) appendView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	return &wire.View{Title: t.append, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "kind", Label: t.content, Value: "paragraph", Choices: []wire.Choice{{Value: "paragraph", Title: t.paragraph}, {Value: "todo", Title: t.todo}}},
		{Type: wire.ComponentField, Kind: "text", Name: "text", Label: t.append},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-append", Submit: true}},
	}}}}
}

func (a *app) reviewAppendView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	limit := maxViewItems - 2
	items := capComponents(appendTextComponents(nil, st.Content, limit+1), limit)
	items = append(items,
		wire.Component{Type: wire.ComponentText, Text: clipText(t.parent+": "+st.PageID, 2000)},
		wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-append", Confirm: clipText(t.append+"\n"+st.Content, 1800)}},
	)
	return &wire.View{Title: t.append, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) reviewView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	title := clipText(strings.TrimSpace(st.Title), 2000)
	if title == "" {
		title = t.create
	}
	items := []wire.Component{
		{Type: wire.ComponentText, Text: title},
		{Type: wire.ComponentText, Text: clipText(t.parent+": "+st.ParentID, 2000)},
	}
	limit := maxViewItems - len(items) - 1
	items = append(items, capComponents(appendTextComponents(nil, st.Content, limit+1), limit)...)
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+title, 1800)}})
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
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

func appendTextComponents(out []wire.Component, text string, maxItems int) []wire.Component {
	for _, line := range strings.Split(text, "\n") {
		if len(out) >= maxItems {
			break
		}
		r := []rune(line)
		for len(r) > 0 {
			if len(out) >= maxItems {
				break
			}
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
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
