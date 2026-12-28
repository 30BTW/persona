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
	View         string `json:"v,omitempty"`
	Query        string `json:"q,omitempty"`
	Offset       int    `json:"o,omitempty"`
	LinkID       string `json:"i,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Tag          string `json:"t,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || st.Offset < 0 || st.Offset > maxStateOffset ||
		len(st.LinkID) > 256 || !validDraftID(st.DraftID) || len([]rune(st.Query)) > maxQueryChars {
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
// oversized state first drops list-only filters (and leaves search when its
// query is gone), then falls back to the default unread list, so an oversized
// or unencodable state never rides on a view or mixes another page's state.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Query, st.Tag, st.Offset, st.ShowMarkdown = "", "", 0, false
	if st.View == "search" {
		st.View = "unread"
	}
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{View: "unread"})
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
	if strings.HasPrefix(r.Action, tagActionPrefix) && r.Action != "tag" {
		// Apps before UI version 4 drop Action.Values, so tag buttons carry
		// their tag in the action id.
		if st.Mode != "" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		clean, ok := normalizeTagFilter(strings.TrimPrefix(r.Action, tagActionPrefix))
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		st.Tag = clean
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailIndexPrefix) && r.Action != "detail-idx:" {
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the list view")
		}
		id, err := a.resolveIndexedRow(ctx, st, strings.TrimPrefix(r.Action, detailIndexPrefix))
		if err != nil {
			return nil, err
		}
		st.Mode, st.LinkID, st.DraftID = "detail", id, ""
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the list view")
		}
		// Apps before UI version 4 drop Action.Values, so list rows carry the
		// link id in the action id.
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if err := validLinkID(id); err != nil {
			return nil, err
		}
		st.Mode, st.LinkID, st.DraftID = "detail", id, ""
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, starActionPrefix) && r.Action != "star" {
		if st.Mode != "detail" || validLinkID(st.LinkID) != nil || st.DraftID == "" || !validDraftID(st.DraftID) {
			return nil, errors.New("link and draft are required")
		}
		starred, err := strconv.ParseBool(strings.TrimPrefix(r.Action, starActionPrefix))
		if err != nil {
			return nil, errors.New("invalid starred flag")
		}
		return a.starAction(ctx, st, starred)
	}
	switch r.Action {
	case "search":
		st.Query, st.Offset = clipText(r.Values["q"], maxQueryChars), 0
		st.Mode, st.LinkID, st.DraftID = "", "", ""
		st.Tag, st.ShowMarkdown = "", false
		if strings.TrimSpace(st.Query) != "" {
			st.View = "search"
		} else {
			st.View = "unread"
		}
	case "view":
		if r.Values["view"] != "unread" && r.Values["view"] != "starred" {
			return nil, errors.New("invalid reading view")
		}
		st.View, st.Query, st.Offset = r.Values["view"], "", 0
		st.Mode, st.LinkID, st.DraftID = "", "", ""
		st.Tag, st.ShowMarkdown = "", false
	case "more":
		if st.Mode != "" || st.Offset > maxStateOffset-50 {
			return nil, errors.New("page limit reached")
		}
		st.Offset += 50
		st.ShowMarkdown = false
	case "detail":
		if err := validLinkID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.LinkID, st.DraftID = "detail", r.Values["id"], ""
		st.ShowMarkdown = false
	case "back":
		st.Mode, st.LinkID, st.DraftID = "", "", ""
		st.ShowMarkdown = false
	case "tag":
		if st.Mode != "" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		clean, ok := tagActionValue(r.Values["tag"])
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		st.Tag = clean
	case "markdown":
		if st.Mode != "detail" || validLinkID(st.LinkID) != nil {
			return nil, errors.New("link is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "read":
		if st.Mode != "detail" || validLinkID(st.LinkID) != nil || st.DraftID == "" || !validDraftID(st.DraftID) {
			return nil, errors.New("link and draft are required")
		}
		requestID := uiReadPrefix + st.DraftID
		if err := validRequestID(requestID); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(readArgs{LinkID: st.LinkID})
		out, err := a.doAction(ctx, requestID, "goodlinks_mark_read", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "star":
		if st.Mode != "detail" || validLinkID(st.LinkID) != nil || st.DraftID == "" || !validDraftID(st.DraftID) {
			return nil, errors.New("link and draft are required")
		}
		starred, err := strconv.ParseBool(r.Values["starred"])
		if err != nil {
			return nil, errors.New("invalid starred flag")
		}
		return a.starAction(ctx, st, starred)
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) starAction(ctx context.Context, st pageState, starred bool) (*wire.ActionResult, error) {
	requestID := uiStarPrefix + st.DraftID
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(starArgs{LinkID: st.LinkID, Starred: &starred})
	out, err := a.doAction(ctx, requestID, "goodlinks_toggle_star", raw)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
}

// resolveIndexedRow resolves an old-app row action that could not carry a
// long link id in its 128-rune action id. It re-reads the same bounded list
// and checks a short id hash so a changed list fails closed instead of opening
// the wrong link.
func (a *app) resolveIndexedRow(ctx context.Context, st pageState, spec string) (string, error) {
	idxPart, hash, ok := strings.Cut(spec, ":")
	if !ok || len(hash) != 8 {
		return "", errors.New("invalid row reference")
	}
	idx, err := strconv.Atoi(idxPart)
	if err != nil || idx < 0 || idx >= maxViewLinks {
		return "", errors.New("invalid row reference")
	}
	c, _, _ := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return "", errNotConfigured
	}
	view := st.View
	if view == "" {
		view = "unread"
	}
	if view != "unread" && view != "starred" && view != "search" {
		return "", errors.New("invalid reading view")
	}
	links, _, _, err := a.collectLinks(ctx, c, view, st.Query, st.Offset)
	a.record(c, err)
	if err != nil {
		return "", err
	}
	row := 0
	for _, item := range links {
		if item.ID == "" || item.Title == "" {
			continue
		}
		if st.Tag != "" && !linkHasTag(item, st.Tag) {
			continue
		}
		if row == idx {
			if shortIDHash(item.ID) != hash {
				return "", errors.New("link list changed; reload the page")
			}
			return item.ID, nil
		}
		row++
	}
	return "", errors.New("link list changed; reload the page")
}

func shortIDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig, "")}}}}, nil
	}
	if st.Mode == "detail" {
		if err := validLinkID(st.LinkID); err != nil {
			return nil, err
		}
		item, err := c.link(ctx, st.LinkID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		text, contentErr := c.content(ctx, st.LinkID)
		if contentErr != nil && !errors.Is(contentErr, errNotFound) {
			return nil, contentErr
		}
		highlights, err := c.highlights(ctx, st.LinkID, 0)
		if err != nil {
			return nil, err
		}
		hs := highlights.Data
		morePages := false
		if st.ShowMarkdown && highlights.HasMore && len(hs) > 0 {
			hs, morePages, err = a.collectHighlightPages(ctx, c, st.LinkID, item, hs, t)
			if err != nil {
				return nil, err
			}
		}
		if !hasMarkdownHighlights(hs) {
			st.ShowMarkdown = false
		}
		st.DraftID = randomID()
		return detailViewWithMore(r, st, item, text, hs, morePages), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid reading view")
	}
	if st.View == "" {
		st.View = "unread"
	}
	if st.View != "unread" && st.View != "starred" && st.View != "search" {
		return nil, errors.New("invalid reading view")
	}
	links, more, truncated, err := a.collectLinks(ctx, c, st.View, st.Query, st.Offset)
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.reading, State: encodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Filter: &wire.Filter{
		Name: "view", Title: t.reading, Value: st.View, Action: wire.Action{ID: "view"},
		Choices: []wire.Choice{{Value: "unread", Title: t.unread}, {Value: "starred", Title: t.starred}},
	}}
	if st.View == "search" {
		v.Filter.Value = "unread"
	}
	rows := make([]wire.Component, 0, len(links))
	matched := 0
	for _, item := range links {
		if item.ID == "" || item.Title == "" {
			continue
		}
		if st.Tag != "" && !linkHasTag(item, st.Tag) {
			continue
		}
		rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			if utf8.RuneCountInString(detailActionPrefix+item.ID) <= 128 {
				rowAction = &wire.Action{ID: detailActionPrefix + item.ID, Values: map[string]string{"id": item.ID}}
			} else {
				rowAction = &wire.Action{ID: fmt.Sprintf("%s%d:%s", detailIndexPrefix, matched, shortIDHash(item.ID)), Values: map[string]string{"id": item.ID}}
			}
		}
		rows = append(rows, wire.Component{Type: wire.ComponentRow, Key: boundedKey("link-", item.ID), Title: clipText(item.Title, 1800), Subtitle: clipText(item.Author+" · "+strings.Join(item.Tags, ", "), 1800), Action: rowAction})
		matched++
	}
	// Record the real row count before adding the empty-state component so the
	// count disclosure never treats the placeholder as a row.
	shown := len(rows)
	if shown == 0 {
		emptyTitle := t.noLinks
		if st.Tag != "" {
			emptyTitle = t.noTagLinks
		}
		rows = append(rows, emptyComponent(r, emptyTitle, ""))
	}
	section := wire.Section{Title: fmt.Sprintf(t.results, shown), Items: rows}
	if truncated {
		if shown > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			section.Footer = clipText(t.listTruncatedEmpty, 1800)
		}
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	v.Sections = []wire.Section{section}
	if tagSection := listTagSection(r, t, links, st.Tag, matched); tagSection != nil {
		v.Sections = append(v.Sections, *tagSection)
	}
	return v, nil
}

// listTagSection builds the bounded popular-tag filter controls. On UI version
// 2 and newer it uses one segmented control (all tags plus up to four tags,
// each choice title clipped to the segmented 12-character limit); older apps
// get buttons instead. The section is appended after the link list so the
// list stays the first section.
func listTagSection(r *ext.UIRequest, t *texts, links []link, active string, matched int) *wire.Section {
	var popular []tagStat
	for _, ts := range aggregateTags(links) {
		if utf8.RuneCountInString(ts.Name) > maxTagRunes {
			continue
		}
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
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeTag, clipText(active, maxTagRunes), matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := tagAllValue
		if active != "" {
			activeValue = active
		}
		if r != nil && r.UIVersion >= minSegmentedUIVersion {
			choices := []wire.Choice{{Value: tagAllValue, Title: clipText(t.allTags, 12)}}
			activeIn := active == ""
			for _, ts := range popular {
				if len(choices) >= 5 {
					break
				}
				value := ts.Name
				if active != "" && foldJSONKey(ts.Name) == foldJSONKey(active) {
					value = active
					activeIn = true
				}
				choices = append(choices, wire.Choice{Value: value, Title: clipText(ts.Name, 12)})
			}
			if active != "" && !activeIn {
				if len(choices) >= 5 {
					choices = choices[:4]
				}
				choices = append(choices, wire.Choice{Value: activeValue, Title: clipText(active, 12)})
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "tag", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "tag"}})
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
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearTag, Action: &wire.Action{ID: "tag", Values: map[string]string{"tag": ""}}})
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

const (
	// maxViewLinks keeps the accumulated list within the SDK's component limit.
	maxViewLinks    = 250
	maxViewItems    = 250
	maxArticleItems = 150
	// maxViewPages bounds how many 50-row pages a saved state may request.
	maxViewPages   = 10
	maxStateOffset = (maxViewPages - 1) * 50
	// maxHighlightPages bounds how many 50-highlight pages an open Markdown
	// export may read.
	maxHighlightPages = 5
	// maxQuickTags bounds the popular tag controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickTags = 4
	// tagAllValue is the non-empty sentinel for the "all tags" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized tag, so no real tag collides with it.
	tagAllValue = "__goodlinks_all_tags__ "
	// tagActionPrefix, detailActionPrefix and starActionPrefix carry values in
	// action ids for apps before UI version 4, which drop Action.Values.
	// detailIndexPrefix references a long link id by row index and short hash.
	tagActionPrefix    = "tag:"
	detailActionPrefix = "detail:"
	detailIndexPrefix  = "detail-idx:"
	starActionPrefix   = "star:"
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

// collectLinks reads batches from offset 0 through offset so that Load more extends the list instead of
// replacing it. It stops at maxViewLinks. An empty page stops immediately even if the server claims
// more, so a misbehaving endpoint cannot drive an empty-page loop. The next page is probed only when the
// cap is reached exactly while the server still reports more; an overshoot is already truncated and is
// not probed. A state at maxStateOffset hides More and still discloses truncation when more remains.
func (a *app) collectLinks(ctx context.Context, c *client, view, query string, offset int) ([]link, bool, bool, error) {
	var out []link
	seen := map[string]bool{}
	hasMore := false
	nextOffset := 0
	for pos := 0; pos <= offset && len(out) < maxViewLinks; pos += 50 {
		batch, err := c.links(ctx, view, query, pos)
		if err != nil {
			return nil, false, false, err
		}
		if len(batch.Data) == 0 {
			hasMore = false
			break
		}
		for _, item := range batch.Data {
			if item.ID != "" {
				if seen[item.ID] {
					continue
				}
				seen[item.ID] = true
			}
			out = append(out, item)
		}
		hasMore = batch.HasMore
		nextOffset = pos + 50
		if !hasMore {
			break
		}
	}
	dropped := len(out) > maxViewLinks
	if dropped {
		out = out[:maxViewLinks]
	}
	pageCapped := offset >= maxStateOffset
	truncated := false
	switch {
	case dropped:
		truncated = true
	case len(out) == maxViewLinks && hasMore:
		probe, err := c.linksLimit(ctx, view, query, nextOffset, 1)
		if err != nil {
			return nil, false, false, err
		}
		truncated = len(probe.Data) > 0
	case pageCapped && hasMore:
		truncated = true
	}
	// More is never offered once the row cap or the hard page offset ceiling is reached.
	more := hasMore && len(out) < maxViewLinks && !truncated && !pageCapped && !dropped
	return out, more, truncated, nil
}

func detailView(r *ext.UIRequest, st pageState, item link, text string, highlights []highlight) *wire.View {
	return detailViewWithMore(r, st, item, text, highlights, false)
}

func detailViewWithMore(r *ext.UIRequest, st pageState, item link, text string, highlights []highlight, morePages bool) *wire.View {
	t := textsFor(r.Locale)
	title := clipText(strings.TrimSpace(item.Title), 1800)
	if title == "" {
		title = clipText(strings.TrimSpace(item.ID), 1800)
	}
	if title == "" {
		title = t.reading
	}
	md := buildMarkdownExportWithMore(item, highlights, t, morePages)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(item.Author+" · "+strings.Join(item.Tags, ", "), 1800)}}
	if link := safeArticleURL(item.URL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if item.ReadAt == nil || *item.ReadAt == "" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.markRead, Action: &wire.Action{ID: "read", Confirm: clipText(t.markRead+"\n"+title, 1800)}})
	}
	starTitle := t.star
	starred := true
	if item.Starred {
		starTitle, starred = t.unstar, false
	}
	starID := "star"
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		starID = starActionPrefix + strconv.FormatBool(starred)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: starTitle, Action: &wire.Action{ID: starID, Values: map[string]string{"starred": strconv.FormatBool(starred)}, Confirm: clipText(starTitle+"\n"+title, 1800)}})
	if md.available() {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: encodeState(st), Sections: []wire.Section{{Title: t.reading, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && md.available() {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		switch {
		case md.More:
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownMore, md.Shown), 1800)})
		case md.Truncated:
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if text != "" {
		articleItems := textComponentsLimit(clipText(text, 60000), maxArticleItems)
		used += len(articleItems)
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: articleItems})
	} else {
		used++
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary}}})
	}
	limit := maxViewItems - used
	section := wire.Section{Title: t.highlights}
	for _, h := range highlights {
		if len(section.Items) > limit {
			break
		}
		if h.Content == "" {
			continue
		}
		section.Items = append(section.Items, textComponentsLimit(clipText(h.Content, 12000), limit-len(section.Items)+1)...)
		if h.Note != nil && *h.Note != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(*h.Note, 1800), Style: wire.TextStyleSecondary})
		}
	}
	section.Items = capComponents(section.Items, limit)
	if len(section.Items) == 0 {
		section.Items = append(section.Items, emptyComponent(r, t.noHighlights, ""))
	}
	v.Sections = append(v.Sections, section)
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
	// Loaded is the number of usable highlights loaded from the fetched pages.
	Loaded int
	// Total is the exact usable total when all pages are loaded, and 0 when
	// More is true because unloaded pages make the exact total unknown.
	Total     int
	Truncated bool
	// More reports that highlight pages remain unloaded; the export is
	// truncated and the notice must not claim an exact total.
	More bool
}

func (m markdownExport) available() bool { return m.Loaded > 0 }

// hasMarkdownHighlights reports whether any highlight has visible content
// after cleaning, matching the blocks buildMarkdownExport can include.
func hasMarkdownHighlights(highlights []highlight) bool {
	for _, h := range highlights {
		if strings.TrimSpace(cleanMultilineText(h.Content)) != "" {
			return true
		}
	}
	return false
}

// collectHighlightPages loads up to maxHighlightPages total pages of
// highlights for an open Markdown export, advancing the offset by the number
// of items actually returned and deduplicating IDs across pages. It stops
// before fetching another page once the loaded export is full or cannot fit
// even the smallest whole highlight, on an empty page, or when the server
// reports no more pages, and returns whether unloaded pages still remain.
func (a *app) collectHighlightPages(ctx context.Context, c *client, linkID string, item link, first []highlight, t *texts) ([]highlight, bool, error) {
	out := make([]highlight, 0, len(first)+tagScanPageSize)
	seen := map[string]bool{}
	add := func(items []highlight) {
		for _, h := range items {
			if h.ID != "" {
				if seen[h.ID] {
					continue
				}
				seen[h.ID] = true
			}
			out = append(out, h)
		}
	}
	add(first)
	pages := 1
	offset := len(first)
	more := true
	for more && pages < maxHighlightPages {
		md := buildMarkdownExportWithMore(item, out, t, false)
		if md.Truncated || !markdownRoomForNext(md) {
			return out, true, nil
		}
		batch, err := c.highlights(ctx, linkID, offset)
		a.record(c, err)
		if err != nil {
			return nil, false, err
		}
		if len(batch.Data) == 0 {
			more = false
			break
		}
		pages++
		add(batch.Data)
		offset += len(batch.Data)
		more = batch.HasMore
	}
	return out, more, nil
}

// markdownRoomForNext reports whether the export still has room for the
// smallest non-empty highlight block after the loaded content.
func markdownRoomForNext(md markdownExport) bool {
	const minimalBlock = "> x\n\n"
	usedBytes := len(md.Text) + 2
	usedRunes := utf8.RuneCountInString(md.Text) + 2
	return usedBytes+len(minimalBlock) <= maxMarkdownBytes && usedRunes+utf8.RuneCountInString(minimalBlock) <= maxMarkdownRunes
}

// buildMarkdownExport renders the article title, a safe https link and each
// whole highlight as a blockquote with its optional note. Control characters
// and BiDi overrides are removed, and blocks are added only when the whole
// block fits within maxMarkdownBytes and maxMarkdownRunes.
func buildMarkdownExport(item link, highlights []highlight, t *texts) markdownExport {
	return buildMarkdownExportWithMore(item, highlights, t, false)
}

func buildMarkdownExportWithMore(item link, highlights []highlight, t *texts, morePages bool) markdownExport {
	title := strings.TrimSpace(cleanInlineText(item.Title))
	if title == "" {
		title = strings.TrimSpace(cleanInlineText(item.ID))
	}
	if title == "" {
		title = t.reading
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	if url := safeArticleURL(item.URL); url != "" && len(url) <= maxMarkdownURLBytes {
		b.WriteString(url)
		b.WriteString("\n\n")
	}
	var blocks []string
	for _, h := range highlights {
		content := strings.TrimSpace(cleanMultilineText(h.Content))
		if content == "" {
			continue
		}
		blocks = append(blocks, highlightBlock(content, h.Note))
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
	loaded := len(blocks)
	md := markdownExport{Text: strings.TrimRight(out, "\n"), Shown: shown, Loaded: loaded, Total: loaded, Truncated: shown < loaded}
	if morePages {
		md.More = true
		md.Total = 0
		md.Truncated = true
	}
	return md
}

// highlightBlock formats one whole highlight as a Markdown blockquote followed
// by its optional note.
func highlightBlock(content string, note *string) string {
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
	if note != nil {
		if n := strings.TrimSpace(cleanInlineText(*note)); n != "" {
			b.WriteString("\nNote: ")
			b.WriteString(n)
			b.WriteString("\n")
		}
	}
	b.WriteString("\n")
	return b.String()
}

func textComponents(text string) []wire.Component {
	return textComponentsLimit(text, 220)
}

func textComponentsLimit(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= limit {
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

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
