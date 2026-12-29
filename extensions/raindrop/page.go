package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Collection   int64    `json:"c,omitempty"`
	Query        string   `json:"q,omitempty"`
	Pages        int      `json:"n,omitempty"`
	Bookmark     int64    `json:"b,omitempty"`
	Mode         string   `json:"m,omitempty"`
	DraftID      string   `json:"d,omitempty"`
	Save         saveArgs `json:"s,omitempty"`
	Tag          string   `json:"t,omitempty"`
	ShowMarkdown bool     `json:"x,omitempty"`
}

const (
	maxQueryChars    = 500
	maxViewBookmarks = 250
	// maxFilterChoices bounds the list page collection filter (two built-in
	// choices plus collections).
	maxFilterChoices = 20
	// maxCollectionChoices is the protocol's option bound for the save form.
	maxCollectionChoices = wire.MultiChoicesMost
	// maxQuickTags bounds the popular tag controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickTags = 4
	// tagAllValue is the non-empty sentinel for the "all tags" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized tag, so no real tag collides with it.
	tagAllValue = "__raindrop_all_tags__ "
	// tagActionPrefix and detailActionPrefix carry values in action ids for
	// apps before UI version 4, which drop Action.Values. Bookmark IDs are
	// int64 decimals and tags are at most 60 runes, so both ids stay well
	// under the 128-rune action id limit.
	tagActionPrefix    = "tag:"
	detailActionPrefix = "detail:"
	// clearTagActionID is a dedicated action so clearing the filter never
	// shares the segmented control's "tag" action on UI versions 2 and 3.
	clearTagActionID = "clear-tag"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	// Older apps get buttons, text, or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown highlight
	// export to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownURLBytes   = 1000
)

func (a *app) readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	if err := r.DecodeState(&st); err != nil || st.Collection < -1 || st.Bookmark < 0 || st.Pages < 0 || st.Pages > searchPagesMost-1 || len([]rune(st.Query)) > maxQueryChars || !validDraftIDOrEmpty(st.DraftID) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode != "" && st.Mode != "list" && st.Mode != "detail" && st.Mode != "form" && st.Mode != "review" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Tag != "" {
		clean, ok := normalizeTagFilter(st.Tag)
		if !ok || clean != st.Tag || redactSecrets(st.Tag, a.token()) != st.Tag || strings.Contains(st.Tag, "[REDACTED]") {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

// validPageTag validates a tag filter value and rejects values that would
// echo a credential back through page state or tag controls.
func validPageTag(raw, token string) (string, bool) {
	clean, ok := normalizeTagFilter(raw)
	if !ok || redactSecrets(clean, token) != clean || strings.Contains(clean, "[REDACTED]") {
		return "", false
	}
	return clean, true
}

// encodeState writes the page state within the wire's 16 KB limit. An
// oversized state first drops display-only fields and list filters, then the
// draft, so an oversized state never rides on a view or mixes another page's
// state.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.ShowMarkdown, st.Tag = false, ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Query, st.Pages = "", 0
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Save = saveArgs{}
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Bookmark, st.Mode, st.DraftID = 0, "", ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{Collection: st.Collection})
}

// stateFits reports whether the complete state encodes within the wire limit.
func stateFits(st pageState) bool {
	raw := ext.EncodeState(st)
	return raw != "" && len(raw) <= wire.StateMost
}

// isListMode accepts both the default list mode and the explicit "list" mode
// written by search, collection and back.
func isListMode(st pageState) bool {
	return st.Mode == "" || st.Mode == "list"
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := a.readState(r)
	if err != nil {
		return nil, err
	}
	if st.Mode == "" {
		st.Collection = a.defaultCollectionID()
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := a.readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, tagActionPrefix) {
		// Apps before UI version 4 drop Action.Values, so tag buttons carry
		// their tag in the action id.
		if !isListMode(st) {
			return nil, errors.New("tag filter is only available in the list view")
		}
		raw := strings.TrimPrefix(r.Action, tagActionPrefix)
		if value := r.Values["tag"]; value != "" && value != raw {
			return nil, errors.New("invalid tag filter")
		}
		clean, ok := validPageTag(raw, a.token())
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		st.Tag, st.ShowMarkdown = clean, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) {
		if !isListMode(st) {
			return nil, errors.New("detail is only available in the list view")
		}
		raw := strings.TrimPrefix(r.Action, detailActionPrefix)
		if value := r.Values["id"]; value != "" && value != raw {
			return nil, errors.New("invalid bookmark ID")
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid bookmark ID")
		}
		st.Bookmark, st.Mode, st.ShowMarkdown = id, "detail", false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Pages, st.Bookmark, st.Mode = clipText(strings.TrimSpace(r.Values["q"]), maxQueryChars), 0, 0, "list"
		st.Tag, st.ShowMarkdown = "", false
	case "collection":
		id, err := strconv.ParseInt(r.Values["collection"], 10, 64)
		if err != nil || id < -1 {
			return nil, errors.New("invalid collection")
		}
		st.Collection, st.Pages, st.Bookmark, st.Mode = id, 0, 0, "list"
		st.Tag, st.ShowMarkdown = "", false
	case "more":
		if !isListMode(st) {
			return nil, errors.New("load more is only available in the list view")
		}
		next := st
		next.Pages = min(st.Pages+1, searchPagesMost-1)
		next.ShowMarkdown = false
		// Update state only when the full pagination state still encodes.
		if !stateFits(next) {
			return nil, errors.New("page state exceeds the size limit; narrow the view before loading more")
		}
		st = next
	case "detail":
		if !isListMode(st) {
			return nil, errors.New("detail is only available in the list view")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid bookmark ID")
		}
		st.Bookmark, st.Mode, st.ShowMarkdown = id, "detail", false
	case "back":
		st.Bookmark, st.Mode, st.Save, st.ShowMarkdown = 0, "list", saveArgs{}, false
	case "tag":
		if !isListMode(st) {
			return nil, errors.New("tag filter is only available in the list view")
		}
		raw := r.Values["tag"]
		if raw == "" {
			return nil, errors.New("invalid tag filter")
		}
		if raw == tagAllValue {
			st.Tag = ""
		} else {
			clean, ok := validPageTag(raw, a.token())
			if !ok {
				return nil, errors.New("invalid tag filter")
			}
			st.Tag = clean
		}
		st.ShowMarkdown = false
	case clearTagActionID:
		if !isListMode(st) {
			return nil, errors.New("tag filter is only available in the list view")
		}
		st.Tag, st.ShowMarkdown = "", false
	case "markdown":
		if st.Mode != "detail" || st.Bookmark <= 0 {
			return nil, errors.New("bookmark is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "save-form":
		st.Mode, st.DraftID, st.ShowMarkdown = "form", randomID(), false
	case "review-save":
		id, err := strconv.ParseInt(r.Values["collection"], 10, 64)
		if err != nil || id < -1 {
			return nil, errors.New("choose Unsorted or an existing collection")
		}
		args := saveArgs{URL: r.Values["url"], Title: r.Values["title"], Note: r.Values["note"], Tags: splitTags(r.Values["tags"]), CollectionID: id}
		if err := normalizeSave(&args); err != nil {
			return nil, err
		}
		st.Save, st.Mode, st.ShowMarkdown = args, "review", false
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("bookmark draft exceeds page state limit; use the raindrop_save action")
		}
	case "save":
		return a.saveFromPage(ctx, r, st)
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	c, _, _ := a.snapshot()
	token := ""
	if c != nil {
		token = c.token
	}
	if st.Tag != "" && (redactSecrets(st.Tag, token) != st.Tag || strings.Contains(st.Tag, "[REDACTED]")) {
		st.Tag = ""
	}
	switch st.Mode {
	case "form":
		return a.saveView(ctx, r, st)
	case "review":
		return a.reviewSaveView(ctx, r, st)
	case "detail":
		if st.Bookmark <= 0 {
			return nil, errors.New("invalid bookmark ID")
		}
		item, err := a.read(c, func() (raindrop, error) { return c.bookmark(ctx, st.Bookmark) })
		if err != nil {
			return nil, err
		}
		return a.detailView(r, st, item), nil
	case "", "list":
	default:
		return nil, errors.New("invalid bookmark view")
	}
	if !a.hasToken() {
		return errorView(r, textsFor(r.Locale).missingToken), nil
	}
	t := textsFor(r.Locale)
	result, err := a.read(c, func() (page, error) { return c.search(ctx, st.Collection, st.Query, "-created", 0, st.Pages+1) })
	if err != nil {
		return nil, err
	}
	nextState := st
	nextState.Pages = min(st.Pages+1, searchPagesMost-1)
	nextState.ShowMarkdown = false
	moreStateFits := stateFits(nextState)
	v := &wire.View{Title: t.recent, State: encodeState(st), Search: &wire.Search{Placeholder: t.placeholders.search, Value: clipText(st.Query, maxQueryChars), Action: wire.Action{ID: "search"}}}
	var collectionsTruncated bool
	if cols, err := a.listCollections(ctx); err == nil {
		choices := []wire.Choice{{Value: "0", Title: t.all}, {Value: "-1", Title: t.unsorted}}
		seenCol := map[int64]bool{0: true, -1: true}
		selected := st.Collection <= 0
		validCols := 0
		for _, c := range cols {
			if c.ID <= 0 || seenCol[c.ID] {
				continue
			}
			seenCol[c.ID] = true
			validCols++
			title := strings.TrimSpace(c.Title)
			if title == "" {
				title = "#" + strconv.FormatInt(c.ID, 10)
			}
			choice := wire.Choice{Value: strconv.FormatInt(c.ID, 10), Title: clipText(title, 60)}
			switch {
			case len(choices) < maxFilterChoices:
				choices = append(choices, choice)
			case c.ID == st.Collection:
				// Keep the current selection visible by replacing the last option.
				choices[len(choices)-1] = choice
			}
			selected = selected || c.ID == st.Collection
		}
		collectionsTruncated = validCols > maxFilterChoices-2
		if selected {
			v.Filter = &wire.Filter{Name: "collection", Title: t.collection, Value: strconv.FormatInt(st.Collection, 10), Choices: choices, Action: wire.Action{ID: "collection"}}
		}
	}
	section := wire.Section{Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save-form", Push: &wire.Push{State: encodeState(pageState{Mode: "form", DraftID: randomID()}), Title: t.save}},
	}}}
	filtered := st.Tag != ""
	seenIDs := map[int64]bool{}
	totalValid := 0
	rendered := 0
	for _, item := range result.Items {
		if item.ID <= 0 || seenIDs[item.ID] {
			continue
		}
		seenIDs[item.ID] = true
		totalValid++
		if filtered && !bookmarkHasTag(item, st.Tag, token) {
			continue
		}
		section.Items = append(section.Items, bookmarkRowFor(r, item, token))
		rendered++
		if rendered >= maxViewBookmarks {
			break
		}
	}
	titleCount := result.Count
	if filtered {
		titleCount = rendered
	}
	section.Title = fmt.Sprintf(t.results, titleCount)
	// The page reads st.Pages+1 pages, so Load more is offered only while search can read one more
	// and the complete next pagination state still fits the wire's state limit.
	moreOffered := len(result.Items) == 50*(st.Pages+1) && len(result.Items) < result.Count && st.Pages+1 < searchPagesMost && rendered < maxViewBookmarks && moreStateFits
	if moreOffered {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	if rendered == 0 {
		emptyTitle := t.none
		if filtered {
			emptyTitle = t.noTagBookmarks
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle, ""))
	}
	footerParts := []string{}
	if collectionsTruncated && v.Filter != nil {
		// Options live in the filter; disclose the cut in the section footer so
		// it never consumes the bookmark item budget.
		footerParts = append(footerParts, fmt.Sprintf(t.collectionsTruncated, maxFilterChoices-2))
	}
	switch {
	case totalValid == 0 && !moreOffered && result.Count > 0:
		// Every fetched row was filtered out (invalid or duplicate) while the
		// API still reports matches. State the cut without inventing a count.
		footerParts = append(footerParts, t.listFiltered)
	case !moreOffered && totalValid > 0 && result.Count > totalValid:
		// At the hard page cap the remaining bookmarks are not reachable;
		// disclose the real number of loaded valid rows. Tag filtering alone
		// is not truncation.
		footerParts = append(footerParts, fmt.Sprintf(t.listTruncated, totalValid))
	}
	if len(footerParts) > 0 {
		section.Footer = clipText(strings.Join(footerParts, "\n"), 1800)
	}
	v.Sections = []wire.Section{section}
	if tagSection := listTagSection(r, t, result.Items, token, st.Tag, rendered); tagSection != nil {
		v.Sections = append(v.Sections, *tagSection)
	}
	return v, nil
}

// bookmarkTitleRedacted returns a cleaned, credential-redacted title for
// display, falling back to the link, domain or numeric ID.
func bookmarkTitleRedacted(item raindrop, token string) string {
	if s := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Title), token))); s != "" {
		return s
	}
	if s := safeDisplayLink(item.Link, token); s != "" {
		return s
	}
	if s := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Domain), token))); s != "" {
		return s
	}
	return "#" + strconv.FormatInt(item.ID, 10)
}

func bookmarkRowFor(r *ext.UIRequest, item raindrop, token string) wire.Component {
	domain := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Domain), token)))
	tags := strings.Join(bookmarkTagNames(item.Tags, token), ", ")
	excerpt := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Excerpt), token)))
	subtitle := clipText(domain+" · "+tags+"\n"+clipText(excerpt, 180), 2000)
	id := strconv.FormatInt(item.ID, 10)
	action := &wire.Action{ID: "detail", Values: map[string]string{"id": id}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		// Apps before UI version 4 drop Action.Values, so the row carries the
		// numeric ID in its action id.
		action = &wire.Action{ID: detailActionPrefix + id, Values: map[string]string{"id": id}}
	}
	return wire.Component{Type: wire.ComponentRow, Key: "bookmark-" + id, Title: clipText(bookmarkTitleRedacted(item, token), 2000),
		Subtitle: subtitle, Action: action}
}

// listTagSection builds the bounded popular-tag filter controls. On UI version
// 2 and newer a segmented control is used only when every option title fits
// the 12-character segmented limit; otherwise the tags become buttons. The
// section is appended after the bookmark list so the list stays first.
func listTagSection(r *ext.UIRequest, t *texts, items []raindrop, token, active string, matched int) *wire.Section {
	seenIDs := map[int64]bool{}
	var bookmarks []tagBookmark
	for _, item := range items {
		if item.ID <= 0 || seenIDs[item.ID] {
			continue
		}
		seenIDs[item.ID] = true
		bookmark := tagBookmark{ID: item.ID, Important: item.Important}
		for _, raw := range item.Tags {
			clean := strings.TrimSpace(cleanInlineText(raw))
			if clean == "" || !tagHasVisibleRune(clean) || tagMatchKey(clean) == "" {
				continue
			}
			// Tags changed by credential redaction are skipped entirely so a
			// secret-bearing tag never becomes a quick filter option.
			if redactSecrets(clean, token) != clean || strings.Contains(clean, "[REDACTED]") {
				continue
			}
			bookmark.Tags = append(bookmark.Tags, clean)
		}
		bookmarks = append(bookmarks, bookmark)
	}
	var popular []tagStat
	for _, ts := range aggregateTags(bookmarks) {
		if utf8.RuneCountInString(ts.Name) > maxTagRunes {
			continue
		}
		popular = append(popular, ts)
		if len(popular) >= maxQuickTags {
			break
		}
	}
	displayActive := ""
	if active != "" {
		displayActive = strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(active), token)))
		if displayActive == "" {
			displayActive = active
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.tagFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeTag, clipText(displayActive, maxTagRunes), matched), 1800),
		})
	}
	if len(popular) > 0 {
		if seg, ok := tagSegmented(r, t, popular, active, displayActive); ok {
			sec.Items = append(sec.Items, seg)
		} else {
			for _, ts := range popular {
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(ts.Name, 200),
					Action: &wire.Action{ID: tagActionPrefix + ts.Name, Values: map[string]string{"tag": ts.Name}},
				})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearTag, Action: &wire.Action{ID: clearTagActionID}})
	}
	return sec
}

// tagSegmented builds the segmented tag picker when the UI version supports it
// and every option title is at most 12 characters. Any longer title returns
// false so the caller falls back to buttons instead of truncating labels.
func tagSegmented(r *ext.UIRequest, t *texts, popular []tagStat, active, displayActive string) (wire.Component, bool) {
	if r == nil || r.UIVersion < minSegmentedUIVersion {
		return wire.Component{}, false
	}
	if utf8.RuneCountInString(t.allTags) > 12 {
		return wire.Component{}, false
	}
	choices := []wire.Choice{{Value: tagAllValue, Title: t.allTags}}
	activeValue := tagAllValue
	activeIn := active == ""
	for _, ts := range popular {
		if len(choices) >= 5 {
			break
		}
		if utf8.RuneCountInString(ts.Name) > 12 {
			return wire.Component{}, false
		}
		value := ts.Name
		if active != "" && tagMatchKey(ts.Name) == tagMatchKey(active) {
			value = active
			activeValue = active
			activeIn = true
		}
		choices = append(choices, wire.Choice{Value: value, Title: ts.Name})
	}
	if active != "" && !activeIn {
		if utf8.RuneCountInString(displayActive) > 12 {
			return wire.Component{}, false
		}
		if len(choices) >= 5 {
			choices = choices[:4]
		}
		activeValue = active
		choices = append(choices, wire.Choice{Value: activeValue, Title: displayActive})
		activeIn = true
	}
	if !activeIn {
		return wire.Component{}, false
	}
	return wire.Component{Type: wire.ComponentSegmented, Name: "tag", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "tag"}}, true
}

func (a *app) detailView(r *ext.UIRequest, st pageState, item raindrop) *wire.View {
	t := textsFor(r.Locale)
	token := a.token()
	md := buildMarkdownExport(item, token, t)
	if !md.available() {
		st.ShowMarkdown = false
	}
	domain := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Domain), token)))
	excerpt := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(item.Excerpt), token)))
	mainItems := compactComponents(
		textComponent(domain, wire.TextStyleSecondary),
		wire.Component{Type: wire.ComponentLink, Title: t.open, URL: safeDisplayLink(item.Link, token)},
		textComponent(excerpt, ""),
	)
	if md.available() {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		mainItems = append(mainItems, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	mainItems = append(mainItems, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(bookmarkTitleRedacted(item, token), 2000), State: encodeState(st), Sections: []wire.Section{{
		Title: t.detail, Items: mainItems,
	}}}
	cleanTags := bookmarkTagNames(item.Tags, token)
	if len(cleanTags) > 0 {
		v.Sections[0].Items = append(v.Sections[0].Items, wire.Component{Type: wire.ComponentText, Text: clipText(strings.Join(cleanTags, ", "), 2000)})
	}
	used := len(v.Sections[0].Items)
	if st.ShowMarkdown && md.available() {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary,
				Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		if md.NoteTruncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary,
				Text: clipText(t.markdownNoteTruncated, 1800)})
		}
		used += len(mdItems)
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	noteText := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(item.Note), token)))
	if noteText != "" {
		note := textComponentsLimit(noteText, maxNoteItems)
		if len(note) > 0 {
			used += len(note)
			v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: note})
		}
	}
	limit := maxViewItems - used
	var highlightItems []wire.Component
	if limit > 0 {
		for _, h := range item.Highlights {
			if len(highlightItems) >= limit {
				break
			}
			text := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(h.Text), token)))
			if text != "" {
				highlightItems = append(highlightItems, textComponentsLimit(text, limit-len(highlightItems))...)
			}
			if len(highlightItems) >= limit {
				break
			}
			hNote := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(h.Note), token)))
			if hNote != "" {
				highlightItems = append(highlightItems, wire.Component{Type: wire.ComponentText, Text: clipText(hNote, 1800), Style: wire.TextStyleSecondary})
			}
		}
	}
	highlightItems = capComponents(highlightItems, limit)
	if len(highlightItems) == 0 {
		highlightItems = []wire.Component{emptyComponent(r, t.noHighlights, "")}
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.highlights, Items: highlightItems})
	return v
}

// emptyComponent draws an empty state with ComponentEmpty on UI version 3 and
// newer, and as a plain text paragraph on older apps.
func emptyComponent(r *ext.UIRequest, title, detail string) wire.Component {
	if r != nil && r.UIVersion >= minEmptyUIVersion {
		c := wire.Component{Type: wire.ComponentEmpty, Title: clipText(title, 1800)}
		if detail != "" {
			c.Detail = clipText(detail, 1800)
		}
		return c
	}
	text := title
	if detail != "" {
		text = title + "\n" + detail
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(text, 1800), Style: wire.TextStyleSecondary}
}

// markdownComponent draws the Markdown export with ComponentCode on UI
// version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

type markdownExport struct {
	Text  string
	Shown int
	Total int
	// Truncated reports that at least one visible highlight did not fit whole.
	Truncated bool
	// NoteTruncated reports that the personal note was shortened to fit.
	NoteTruncated bool
	// HasContent reports whether the bookmark has a visible note or highlight.
	HasContent bool
}

func (m markdownExport) available() bool { return m.HasContent }

// buildMarkdownExport renders the bookmark title, a safe https link, the
// optional personal note and each whole highlight as a blockquote with its
// optional note. Every field is cleaned of control and BiDi characters and
// credential-redacted with line breaks preserved. Whole highlight blocks are
// added only while the export stays within maxMarkdownBytes and
// maxMarkdownRunes.
func buildMarkdownExport(item raindrop, token string, t *texts) markdownExport {
	if t == nil {
		t = locales["en"]
	}
	notePrefix := t.markdownNotePrefix
	if notePrefix == "" {
		notePrefix = locales["en"].markdownNotePrefix
	}
	title := strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Title), token)))
	if title == "" {
		title = strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Domain), token)))
	}
	if title == "" {
		title = "#" + strconv.FormatInt(item.ID, 10)
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var out strings.Builder
	out.WriteString("# ")
	out.WriteString(title)
	out.WriteString("\n\n")
	if link := safeDisplayLink(item.Link, token); link != "" && len(link) <= maxMarkdownURLBytes {
		out.WriteString(link)
		out.WriteString("\n\n")
	}
	note := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(item.Note), token)))
	noteExported := false
	noteTruncated := false
	if note != "" {
		const suffix = "\n\n"
		remRunes := maxMarkdownRunes - utf8.RuneCountInString(out.String()) - utf8.RuneCountInString(notePrefix) - utf8.RuneCountInString(suffix)
		remBytes := maxMarkdownBytes - out.Len() - len(notePrefix) - len(suffix)
		if remRunes > 0 && remBytes > 0 {
			fitted := clipOutput(note, remRunes, remBytes)
			noteTruncated = fitted != note
			out.WriteString(notePrefix)
			out.WriteString(fitted)
			out.WriteString(suffix)
			noteExported = true
		}
	}
	var blocks []string
	for _, h := range item.Highlights {
		content := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(h.Text), token)))
		hNote := strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(h.Note), token)))
		if content == "" {
			if hNote == "" {
				continue
			}
			blocks = append(blocks, notePrefix+hNote+"\n\n")
			continue
		}
		blocks = append(blocks, highlightBlock(content, hNote, notePrefix))
	}
	total := len(blocks)
	shown := 0
	usedBytes := out.Len()
	usedRunes := utf8.RuneCountInString(out.String())
	for _, block := range blocks {
		blockRunes := utf8.RuneCountInString(block)
		if usedBytes+len(block) > maxMarkdownBytes || usedRunes+blockRunes > maxMarkdownRunes {
			break
		}
		out.WriteString(block)
		usedBytes += len(block)
		usedRunes += blockRunes
		shown++
	}
	return markdownExport{
		Text:          strings.TrimRight(out.String(), "\n"),
		Shown:         shown,
		Total:         total,
		Truncated:     shown < total,
		NoteTruncated: noteTruncated,
		HasContent:    noteExported || total > 0,
	}
}

// highlightBlock formats one whole highlight as a Markdown blockquote followed
// by its optional note, preserving line breaks in both. notePrefixes carries
// the localized note label; omitted, it falls back to English.
func highlightBlock(content, note string, notePrefixes ...string) string {
	notePrefix := locales["en"].markdownNotePrefix
	if len(notePrefixes) > 0 && notePrefixes[0] != "" {
		notePrefix = notePrefixes[0]
	}
	lines := strings.Split(content, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	var b strings.Builder
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			b.WriteString(">\n")
		} else {
			b.WriteString("> ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	if note != "" {
		b.WriteString("\n")
		b.WriteString(notePrefix)
		b.WriteString(note)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return b.String()
}

func (a *app) saveView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	cols, err := a.listCollections(ctx)
	if err != nil {
		return nil, err
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: "URL", Value: clipText(st.Save.URL, wire.StringMost), Placeholder: t.placeholders.url},
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.detail, Value: clipText(st.Save.Title, wire.StringMost), Placeholder: t.placeholders.title},
		{Type: wire.ComponentField, Kind: "text", Name: "tags", Label: t.tags, Value: clipText(strings.Join(st.Save.Tags, ", "), wire.StringMost), Placeholder: t.placeholders.tags},
		{Type: wire.ComponentField, Kind: "text", Name: "note", Label: t.note, Value: clipText(st.Save.Note, wire.StringMost), Placeholder: t.placeholders.note},
	}
	selected := st.Save.CollectionID
	if selected == 0 {
		selected = -1
	}
	choices := []wire.Choice{{Value: "-1", Title: t.unsorted}}
	seenCol := map[int64]bool{-1: true}
	selectedFound := selected == -1
	validCols := 0
	for _, c := range cols {
		if c.ID <= 0 || seenCol[c.ID] {
			continue
		}
		seenCol[c.ID] = true
		validCols++
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = "#" + strconv.FormatInt(c.ID, 10)
		}
		choice := wire.Choice{Value: strconv.FormatInt(c.ID, 10), Title: clipText(title, 80)}
		switch {
		case len(choices) < maxCollectionChoices:
			choices = append(choices, choice)
		case c.ID == selected:
			// Keep the current selection visible by replacing the last option.
			choices[len(choices)-1] = choice
		}
		if c.ID == selected {
			selectedFound = true
		}
	}
	if !selectedFound {
		selected = -1
	}
	items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "collection", Label: t.collection, Value: strconv.FormatInt(selected, 10), Choices: choices})
	if validCols > maxCollectionChoices-1 {
		items = append(items, textComponent(fmt.Sprintf(t.collectionsTruncated, maxCollectionChoices-1), ""))
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}})
	return &wire.View{Title: t.save, State: encodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) reviewSaveView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	cols, err := a.listCollections(ctx)
	if err != nil {
		return nil, err
	}
	shownURL := clipText(strings.TrimSpace(st.Save.URL), wire.StringMost)
	if shownURL == "" {
		shownURL = t.save
	}
	items := []wire.Component{
		{Type: wire.ComponentText, Text: shownURL},
		{Type: wire.ComponentText, Text: clipText(t.collection+": "+collectionName(strconv.FormatInt(st.Save.CollectionID, 10), cols, t), wire.StringMost)},
		{Type: wire.ComponentText, Text: clipText(t.tags+": "+strings.Join(st.Save.Tags, ", "), wire.StringMost)},
	}
	if st.Save.Title != "" {
		items = append(items, capComponents(textComponents(st.Save.Title), maxTitleItems)...)
	}
	items = append(items, capComponents(textComponents(st.Save.Note), maxViewItems-len(items)-1)...)
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirmSave, Action: &wire.Action{ID: "save", Submit: true, Confirm: t.save + "\n" + st.Save.URL}})
	return &wire.View{Title: t.review, State: encodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

const (
	// maxViewItems keeps bookmark detail and save-review views within the SDK's 300 component limit.
	maxViewItems  = 250
	maxNoteItems  = 80
	maxTitleItems = 10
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

func textComponent(text, style string) wire.Component {
	return wire.Component{Type: wire.ComponentText, Text: clipText(text, 2000), Style: style}
}

func compactComponents(items ...wire.Component) []wire.Component {
	out := make([]wire.Component, 0, len(items))
	for _, item := range items {
		if item.Type == wire.ComponentText && item.Text == "" {
			continue
		}
		if item.Type == wire.ComponentLink && !httpsLink(item.URL) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, part := range strings.Split(text, "\n") {
		runes := []rune(part)
		for len(runes) > 0 {
			n := min(len(runes), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(runes[:n])})
			runes = runes[n:]
		}
	}
	return out
}

// textComponentsLimit splits text into text components and stops after limit
// components, clipping the last one with an ellipsis only when more content
// would have followed it.
func textComponentsLimit(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	parts := strings.Split(text, "\n")
	var out []wire.Component
	for pi, part := range parts {
		runes := []rune(part)
		for len(runes) > 0 {
			n := min(len(runes), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(runes[:n])})
			runes = runes[n:]
			if len(out) >= limit {
				more := len(runes) > 0
				for _, rest := range parts[pi+1:] {
					if rest != "" {
						more = true
						break
					}
				}
				if more {
					out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				}
				return out
			}
		}
	}
	return out
}

func collectionName(id string, cols []collection, t *texts) string {
	for _, c := range cols {
		if strconv.FormatInt(c.ID, 10) == id {
			return c.Title
		}
	}
	return t.unsorted
}

func collectionLabel(item raindrop, cols []collection, t *texts) string {
	if item.Collection.ID == -1 {
		return t.unsorted
	}
	for _, c := range cols {
		if c.ID == item.Collection.ID {
			return c.Title
		}
	}
	return "Raindrop"
}

func errorView(r *ext.UIRequest, text string) *wire.View {
	return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, text, "")}}}}
}

func (a *app) hasToken() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.api != nil && strings.TrimSpace(a.api.token) != ""
}

// token returns the current API token for redaction, or "" when unconfigured.
func (a *app) token() string {
	if a == nil {
		return ""
	}
	c, _, _ := a.snapshot()
	if c == nil {
		return ""
	}
	return c.token
}
