package main

import (
	"context"
	"crypto/rand"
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
	Query        string `json:"q,omitempty"`
	CollectionID int64  `json:"c,omitempty"`
	LinkID       int64  `json:"l,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	SaveURL      string `json:"u,omitempty"`
	Pages        int    `json:"n,omitempty"`
	Tag          string `json:"t,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const maxQueryChars = 200

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil ||
		st.CollectionID < 0 || st.LinkID < 0 ||
		len([]rune(st.Query)) > maxQueryChars ||
		!validDraftIDOrEmpty(st.DraftID) || len(st.SaveURL) > 8192 ||
		st.Pages < 0 || st.Pages >= maxSearchPages {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode != "" && st.Mode != "list" && st.Mode != "detail" && st.Mode != "save" && st.Mode != "review-save" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Tag != "" {
		clean, ok := normalizeTagFilter(st.Tag)
		if !ok || clean != st.Tag {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

// encodeState writes the page state within the wire's 16 KB limit. An
// oversized state first drops list-only filters, then keeps only the page's
// own identity for detail/save views, and finally falls back to a clean list
// state, so an oversized state never rides on a view or mixes another page's
// fields.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	switch st.Mode {
	case "detail":
		clean := pageState{Mode: "detail", LinkID: st.LinkID, DraftID: st.DraftID}
		if raw := ext.EncodeState(clean); raw != "" && len(raw) <= wire.StateMost {
			return raw
		}
	case "save":
		clean := pageState{Mode: "save", DraftID: st.DraftID}
		if raw := ext.EncodeState(clean); raw != "" && len(raw) <= wire.StateMost {
			return raw
		}
	case "review-save":
		// A review page must keep SaveURL to stay confirmable: keep only the
		// page identity and URL when the full state is too large, and reject
		// the state if even that cannot fit.
		clean := pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: st.SaveURL}
		if raw := ext.EncodeState(clean); raw != "" && len(raw) <= wire.StateMost {
			return raw
		}
		return ""
	}
	st.Query, st.Tag, st.SaveURL, st.ShowMarkdown, st.Pages = "", "", "", false, 0
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{Mode: "list"})
}

// encodeReviewSaveState keeps the full review state, including SaveURL, within
// the wire limit. A URL whose escaped state does not fit is rejected rather
// than entering a confirmation page that could not save it.
func encodeReviewSaveState(st pageState) (string, error) {
	raw := encodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("the review URL is too long for the page state")
	}
	return raw, nil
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
	c, _, _ := a.snapshot()
	token := ""
	if c != nil {
		token = c.token
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) {
		// Apps before UI version 4 drop Action.Values, so list rows carry the
		// numeric link ID in the action id.
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("detail is only available in the list view")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, detailActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid link ID")
		}
		st.LinkID, st.Mode, st.DraftID, st.ShowMarkdown = id, "detail", randomID(), false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == "tag" || strings.HasPrefix(r.Action, tagActionPrefix) {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		var clean string
		if r.Action == "tag" {
			var ok bool
			clean, ok = tagActionValue(r.Values["tag"])
			if !ok {
				return nil, errors.New("invalid tag filter")
			}
		} else {
			raw := strings.TrimPrefix(r.Action, tagActionPrefix)
			if raw == "" {
				return nil, errors.New("invalid tag filter")
			}
			var ok bool
			clean, ok = normalizeTagFilter(raw)
			if !ok {
				return nil, errors.New("invalid tag filter")
			}
		}
		if clean != "" && tagContainsSecret(clean, token) {
			return nil, errors.New("invalid tag filter")
		}
		st.Mode, st.Tag, st.ShowMarkdown = "list", clean, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == "clear-tag" {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		st.Mode, st.Tag, st.ShowMarkdown = "list", "", false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Mode, st.Pages = clipText(strings.TrimSpace(r.Values["q"]), maxQueryChars), "list", 0
		st.Tag, st.ShowMarkdown = "", false
	case "collection":
		id, err := strconv.ParseInt(r.Values["collection"], 10, 64)
		if err != nil || id < 0 {
			return nil, errors.New("invalid collection ID")
		}
		st.CollectionID, st.Mode, st.Pages = id, "list", 0
		st.Tag, st.ShowMarkdown = "", false
	case "more":
		st.Pages = min(st.Pages+1, maxSearchPages-1)
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid link ID")
		}
		st.LinkID, st.Mode, st.DraftID, st.ShowMarkdown = id, "detail", randomID(), false
	case "back":
		st.Mode, st.LinkID, st.DraftID, st.Pages, st.ShowMarkdown = "list", 0, "", 0, false
	case "markdown":
		if st.Mode != "detail" || st.LinkID <= 0 {
			return nil, errors.New("link is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "save-form":
		st.Mode, st.DraftID = "save", randomID()
	case "review-save":
		u, err := validHTTPURL(r.Values["url"])
		if err != nil {
			return nil, err
		}
		next := st
		next.Mode, next.SaveURL = "review-save", u
		if _, err := encodeReviewSaveState(next); err != nil {
			return nil, err
		}
		st.SaveURL, st.Mode = u, "review-save"
	case "save":
		if st.DraftID == "" {
			return nil, errors.New("the save form expired")
		}
		out, err := a.doAction(ctx, "ui-save:"+st.DraftID, "linkwarden_save", []byte(`{"url":`+quote(st.SaveURL)+`}`))
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "archive":
		if st.LinkID <= 0 {
			return nil, errors.New("invalid link ID")
		}
		if st.DraftID == "" {
			return nil, errors.New("the link view expired; reopen it")
		}
		raw := []byte(`{"id":` + strconv.FormatInt(st.LinkID, 10) + `}`)
		out, err := a.doAction(ctx, "ui-archive:"+st.DraftID, "linkwarden_archive", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || c.base == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig)}}}}, nil
	}
	token := c.token
	if st.Tag != "" && tagContainsSecret(st.Tag, token) {
		st.Tag = ""
	}
	if st.Mode == "save" {
		return saveView(r, st), nil
	}
	if st.Mode == "review-save" {
		return reviewSaveViewChecked(r, st)
	}
	if st.Mode == "detail" {
		if st.LinkID <= 0 {
			return nil, errors.New("invalid link ID")
		}
		item, err := c.link(ctx, st.LinkID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		highlights, err := c.highlights(ctx, st.LinkID)
		if err != nil {
			return nil, err
		}
		if !hasMarkdownContent(item, highlights) {
			st.ShowMarkdown = false
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		return detailViewWithToken(r, st, item, highlights, token), nil
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid links view")
	}
	pagesWanted := st.Pages + 1
	items, serverMore, err := collectSearch(ctx, c, st.Query, st.CollectionID, pagesWanted)
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	listState := pageState{Mode: st.Mode, Query: st.Query, CollectionID: st.CollectionID, Pages: st.Pages, Tag: st.Tag}
	fullState := ext.EncodeState(listState)
	v := &wire.View{Title: t.links, State: encodeState(listState), Search: &wire.Search{Placeholder: t.search, Value: clipText(st.Query, maxQueryChars), Action: wire.Action{ID: "search"}}}

	collectionsTruncated := false
	if collections, err := c.collections(ctx); err == nil {
		// A drop-down has at most maxFilterChoices choices: the first collections,
		// and the one being looked at in the last place when it is beyond them.
		choices := []wire.Choice{{Value: "0", Title: t.all}}
		seenCol := map[int64]bool{0: true}
		selected := st.CollectionID == 0
		validCols := 0
		for _, col := range collections {
			if col.ID <= 0 || seenCol[col.ID] {
				continue
			}
			seenCol[col.ID] = true
			validCols++
			title := redactInline(strings.TrimSpace(col.Name), token)
			if title == "" {
				title = "#" + strconv.FormatInt(col.ID, 10)
			}
			choice := wire.Choice{Value: strconv.FormatInt(col.ID, 10), Title: clipText(title, wire.StringMost)}
			switch {
			case len(choices) < maxFilterChoices:
				choices = append(choices, choice)
			case col.ID == st.CollectionID:
				choices[len(choices)-1] = choice
			}
			selected = selected || col.ID == st.CollectionID
		}
		collectionsTruncated = validCols > maxFilterChoices-1
		if selected && len(choices) >= 2 {
			v.Filter = &wire.Filter{Name: "collection", Title: t.collections, Value: strconv.FormatInt(st.CollectionID, 10), Choices: choices, Action: wire.Action{ID: "collection"}}
		}
	}

	section := wire.Section{Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save-form", Push: &wire.Push{State: encodeState(pageState{Mode: "save", DraftID: randomID()}), Title: t.save}},
	}}}
	seenLinks := map[int64]bool{}
	loaded := make([]link, 0, min(len(items), maxViewLinks))
	rendered := 0
	droppedValid := false
	for _, item := range items {
		if item.ID <= 0 || seenLinks[item.ID] {
			continue
		}
		seenLinks[item.ID] = true
		if len(loaded) >= maxViewLinks {
			// A valid unique row exists beyond the view budget. Remember it even
			// when the server reports no next page, so the footer discloses the
			// drop instead of silently hiding it.
			droppedValid = true
			continue
		}
		loaded = append(loaded, item)
		if st.Tag != "" && !bookmarkHasTag(item, st.Tag, token) {
			continue
		}
		idStr := strconv.FormatInt(item.ID, 10)
		rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": idStr}}
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			rowAction = &wire.Action{ID: detailActionPrefix + idStr, Values: map[string]string{"id": idStr}}
		}
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "link-" + idStr,
			Title:    clipText(linkTitleFor(item, token), 2000),
			Subtitle: clipText(displayURLSubtitle(item.URL, token), 2000),
			Action:   rowAction,
		})
		rendered++
	}

	// Record the real number of bookmark rows before adding the empty state, so
	// the empty component is never counted as a row.
	shown := rendered
	atPageCap := pagesWanted >= maxSearchPages
	atLoadedCap := len(loaded) >= maxViewLinks
	moreOffered := serverMore && !atPageCap && !atLoadedCap
	moreAttached := moreOffered && fullState != "" && len(fullState) <= wire.StateMost
	// Truncation is decided from loaded/scanned entries rather than matched
	// rows: a sparse tag filter can match few or no rows while the loaded cap,
	// the page cap or an omitted Load more leaves unscanned pages behind.
	hardCut := droppedValid || (serverMore && (atPageCap || atLoadedCap || !moreAttached))
	if st.Tag != "" && serverMore && shown == 0 {
		hardCut = true
	}

	switch {
	case shown > 0:
		section.Title = fmt.Sprintf(t.results, shown)
	case serverMore:
		// Every fetched row was filtered out (invalid, duplicate or tag) while
		// the server still has more; use a count-free message rather than "0".
		section.Title = t.links
	default:
		section.Title = fmt.Sprintf(t.results, 0)
	}
	if shown == 0 {
		title := t.noLinks
		if st.Tag != "" {
			title = t.noTagBookmarks
		} else if serverMore {
			title = t.listFiltered
		}
		section.Items = append(section.Items, emptyComponent(r, title))
	}
	if moreAttached {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}

	var footers []string
	if collectionsTruncated && v.Filter != nil {
		footers = append(footers, fmt.Sprintf(t.collectionsTruncated, maxFilterChoices-1))
	}
	if hardCut {
		// The notice lives in the footer so it never consumes the item budget.
		if shown > 0 {
			footers = append(footers, fmt.Sprintf(t.listTruncated, shown))
		} else {
			footers = append(footers, t.listFiltered)
		}
	}
	if len(footers) > 0 {
		section.Footer = clipText(strings.Join(footers, "\n"), 1800)
	}
	v.Sections = []wire.Section{section}
	if tagSection := listTagSection(r, t, loaded, st.Tag, shown, token); tagSection != nil {
		v.Sections = append(v.Sections, *tagSection)
	}
	return v, nil
}

const (
	// maxFilterChoices is the most choices a collection filter offers.
	maxFilterChoices = 50
	// maxSearchPages bounds sequential cursor reads per view/tool call.
	maxSearchPages = 5
	// maxViewLinks and maxViewItems keep the list and detail views within the SDK's 300 component limit.
	maxViewLinks        = 250
	maxViewItems        = 250
	maxNoteItems        = 40
	maxDescriptionItems = 80
)

func fitsSegmentedTitle(s string) bool {
	return utf8.RuneCountInString(s) <= 12
}

// listTagSection builds the bounded popular-tag filter controls. On UI version
// 2 and newer it uses one segmented control (all tags plus up to four tags)
// when every choice title fits the segmented 12-character limit; older apps
// and labels that would be truncated get buttons whose action id carries the
// tag. The section is appended after the bookmark list so the list stays the
// first section.
func listTagSection(r *ext.UIRequest, t *texts, loaded []link, active string, matched int, token string) *wire.Section {
	var popular []tagStat
	for _, ts := range aggregateSafeTags(loaded, token) {
		popular = append(popular, ts)
		if len(popular) >= maxQuickTags {
			break
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.tagFilter}
	if active != "" {
		displayActive := clipText(redactInline(active, token), maxTagRunes)
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeTag, displayActive, matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := tagAllValue
		if active != "" {
			activeValue = active
		}
		segmented := r != nil && r.UIVersion >= minSegmentedUIVersion &&
			fitsSegmentedTitle(t.allTags) && (active == "" || fitsSegmentedTitle(active))
		if segmented {
			for _, ts := range popular {
				if !fitsSegmentedTitle(ts.Name) {
					segmented = false
					break
				}
			}
		}
		if segmented {
			choices := []wire.Choice{{Value: tagAllValue, Title: t.allTags}}
			activeIn := active == ""
			for _, ts := range popular {
				if len(choices) >= 5 {
					break
				}
				value := ts.Name
				if active != "" && foldKey(ts.Name) == foldKey(active) {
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
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "tag", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "tag"}})
		} else {
			for _, ts := range popular {
				actionID := tagActionPrefix + ts.Name
				if utf8.RuneCountInString(actionID) > 128 {
					continue
				}
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(redactInline(ts.Name, token), 200),
					Action: &wire.Action{ID: actionID, Values: map[string]string{"tag": ts.Name}},
				})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearTag, Action: &wire.Action{ID: "clear-tag"}})
	}
	return sec
}

// tagActionValue decodes a tag filter action value. Empty or the all-tags
// sentinel clears the filter; any other value is validated as a tag.
func tagActionValue(raw string) (string, bool) {
	if raw == "" || raw == tagAllValue {
		return "", true
	}
	return normalizeTagFilter(raw)
}

func hasMarkdownContent(item link, highlights []highlight) bool {
	if strings.TrimSpace(cleanMultilineText(item.Note)) != "" {
		return true
	}
	for _, h := range highlights {
		if strings.TrimSpace(cleanMultilineText(h.Text)) != "" || strings.TrimSpace(cleanMultilineText(h.Note)) != "" {
			return true
		}
	}
	return false
}

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

// buildMarkdownExport renders the bookmark title, a safe https link, the
// optional personal note and each whole highlight as a blockquote with its
// optional note. Control characters, BiDi overrides and invisible format
// characters are removed, credentials are redacted without flattening line
// breaks, and highlight blocks are added only when the whole block fits
// within maxMarkdownBytes and maxMarkdownRunes.
func buildMarkdownExport(item link, highlights []highlight, t *texts, token string) markdownExport {
	title := strings.TrimSpace(linkTitleFor(item, token))
	if title == "" {
		title = t.links
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	if linkURL, ok := safeHTTPSURL(item.URL, token); ok && len(linkURL) <= maxMarkdownURLBytes {
		if b.Len()+len(linkURL)+2 <= maxMarkdownBytes && utf8.RuneCountInString(b.String())+utf8.RuneCountInString(linkURL)+2 <= maxMarkdownRunes {
			b.WriteString(linkURL)
			b.WriteString("\n\n")
		}
	}
	noteWritten := false
	note := strings.TrimSpace(redactMultiline(item.Note, token))
	if note != "" {
		const prefix, suffix = "Note: ", "\n\n"
		remainingBytes := maxMarkdownBytes - b.Len() - len(prefix) - len(suffix)
		remainingRunes := maxMarkdownRunes - utf8.RuneCountInString(b.String()) - utf8.RuneCountInString(prefix) - utf8.RuneCountInString(suffix)
		noteRunes := min(maxMarkdownNoteRunes, remainingRunes)
		noteBytes := min(maxMarkdownNoteBytes, remainingBytes)
		if clipped := clipMarkdownNote(note, noteRunes, noteBytes); clipped != "" {
			b.WriteString(prefix)
			b.WriteString(clipped)
			b.WriteString(suffix)
			noteWritten = true
		}
	}
	var blocks []string
	for _, h := range highlights {
		content := strings.TrimSpace(redactMultiline(h.Text, token))
		note := strings.TrimSpace(redactMultiline(h.Note, token))
		if content == "" && note == "" {
			continue
		}
		blocks = append(blocks, highlightBlock(content, note))
	}
	out := b.String()
	shown := 0
	for _, block := range blocks {
		if len(out)+len(block) > maxMarkdownBytes || utf8.RuneCountInString(out)+utf8.RuneCountInString(block) > maxMarkdownRunes {
			break
		}
		out += block
		shown++
	}
	return markdownExport{
		Text:       strings.TrimRight(out, "\n"),
		Shown:      shown,
		Total:      len(blocks),
		Truncated:  shown < len(blocks),
		HasContent: noteWritten || len(blocks) > 0,
	}
}

// highlightBlock formats one whole highlight as a Markdown blockquote followed
// by its optional note.
func highlightBlock(content, note string) string {
	var b strings.Builder
	if content != "" {
		lines := strings.Split(content, "\n")
		for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
			lines = lines[1:]
		}
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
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
	}
	if note != "" {
		if content != "" {
			b.WriteString("\n")
		}
		b.WriteString("Note: ")
		b.WriteString(note)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return b.String()
}

// clipMarkdownNote clips a bookmark note to the given rune and byte caps and
// appends an ellipsis when anything is cut.
func clipMarkdownNote(note string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(note) <= maxRunes && len(note) <= maxBytes {
		return note
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes <= 0 || limitBytes <= 0 {
		return clipRunesBytes(note, maxRunes, maxBytes)
	}
	clipped := clipRunesBytes(note, limitRunes, limitBytes)
	if clipped == "" {
		return ""
	}
	return clipped + ellipsis
}

// emptyComponent draws an empty state with ComponentEmpty on UI version 3 and
// newer, and as secondary text on older apps.
func emptyComponent(r *ext.UIRequest, title string) wire.Component {
	if r != nil && r.UIVersion >= minEmptyUIVersion {
		return wire.Component{Type: wire.ComponentEmpty, Title: clipText(title, 1800)}
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(title, 1800), Style: wire.TextStyleSecondary}
}

// markdownComponent draws the Markdown export with ComponentCode on UI version
// 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func detailView(r *ext.UIRequest, st pageState, item link, highlights []highlight) *wire.View {
	return detailViewWithToken(r, st, item, highlights, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item link, highlights []highlight, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	md := buildMarkdownExport(item, highlights, t, token)
	if !md.HasContent {
		st.ShowMarkdown = false
	}
	items := []wire.Component{}
	title := clipText(linkTitleFor(item, token), 2000)
	if linkURL, ok := safeHTTPSURL(item.URL, token); ok {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: linkURL})
	}
	if item.Collection != nil {
		if name := clipText(redactInline(item.Collection.Name, token), wire.StringMost); name != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: name, Style: wire.TextStyleSecondary})
		}
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.archive, Action: &wire.Action{ID: "archive", Confirm: t.archive + "\n" + clipText(title, 500)}})
	if md.HasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: encodeState(st), Sections: []wire.Section{{Title: t.read, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if note := capComponents(textComponents(redactMultiline(item.Note, token)), maxNoteItems); len(note) > 0 {
		used += len(note)
		v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: note})
	}
	if desc := capComponents(textComponents(redactMultiline(item.Description, token)), maxDescriptionItems); len(desc) > 0 {
		used += len(desc)
		v.Sections = append(v.Sections, wire.Section{Title: t.read, Items: desc})
	}
	if len(highlights) > 0 {
		section := wire.Section{Title: t.highlights}
		for _, h := range highlights {
			section.Items = append(section.Items, textComponents(redactMultiline(h.Text, token))...)
			section.Items = append(section.Items, textComponents(redactMultiline(h.Note, token))...)
		}
		section.Items = capComponents(section.Items, maxViewItems-used)
		if len(section.Items) > 0 {
			v.Sections = append(v.Sections, section)
		}
	}
	return v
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

func saveView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	return &wire.View{Title: t.save, State: encodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: "URL", Placeholder: "https://example.com/article"},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}},
	}}}}
}

func reviewSaveView(r *ext.UIRequest, st pageState) *wire.View {
	v, err := reviewSaveViewChecked(r, st)
	if err != nil {
		return nil
	}
	return v
}

func reviewSaveViewChecked(r *ext.UIRequest, st pageState) (*wire.View, error) {
	state, err := encodeReviewSaveState(st)
	if err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	return &wire.View{Title: t.review, State: state, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: clipText(st.SaveURL, 2000)},
		{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "save", Confirm: t.save + "\n" + st.SaveURL}},
	}}}}, nil
}

// linkTitle is what a link is called: its name, else its description, else its address, as Linkwarden shows it. A link
// not named yet, or from a page without a title, has an empty name, and a row needs a title.
func linkTitle(item link) string {
	return linkTitleFor(item, "")
}

// linkTitleFor redacts and cleans the title and omits credential-bearing URL
// fallbacks, using the numeric ID instead.
func linkTitleFor(item link, token string) string {
	if name := redactInline(item.Name, token); name != "" {
		return name
	}
	if desc := redactInline(item.Description, token); desc != "" {
		return desc
	}
	if raw := cleanInlineText(item.URL); raw != "" && redactSecrets(raw, token) == raw {
		return raw
	}
	return "#" + strconv.FormatInt(item.ID, 10)
}

// displayURLSubtitle shows a bookmark address only when it carries no
// credentials or secret that redaction would change.
func displayURLSubtitle(raw, token string) string {
	cleaned := cleanInlineText(raw)
	if strings.TrimSpace(cleaned) == "" {
		return ""
	}
	if redactSecrets(cleaned, token) != cleaned {
		return ""
	}
	return cleaned
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	_, ok := safeHTTPSURL(raw, "")
	return ok
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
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

func quote(text string) string {
	out, _ := json.Marshal(text)
	return string(out)
}
