package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// pageLimit is how many bookmarks one page of the bookmarks view requests.
	pageLimit         = 50
	maxQueryChars     = 200
	maxViewItems      = 250
	maxNoteItems      = 40
	maxTextItems      = 120
	uiSavePrefix      = "ui-save:"
	uiFavouritePrefix = "ui-favourite:"
	uiArchivePrefix   = "ui-archive:"
	maxDraftIDBytes   = maxRequestIDBytes - len(uiFavouritePrefix)
	// maxQuickTags bounds the popular tag controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickTags = 4
	// tagAllValue is the non-empty sentinel for the "all tags" segmented choice,
	// because the wire omits an empty segmented value. Its trailing space cannot
	// occur in a normalized tag, so no real tag collides with it, and its short
	// spelling fits the 12-character segmented choice title limit.
	tagAllValue = "__all__ "
	// tagActionPrefix carries a tag in the action id for apps before UI version
	// 4, which drop Action.Values.
	tagActionPrefix = "tag:"
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	// Older apps get buttons, secondary text, or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown highlight export
	// to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownURLBytes   = 1000
	maxMarkdownNoteRunes  = 250
	maxMarkdownNoteBytes  = 500
)

type pageState struct {
	Query        string `json:"q,omitempty"`
	Cursor       string `json:"c,omitempty"`
	BookmarkID   string `json:"b,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	SaveURL      string `json:"u,omitempty"`
	Tag          string `json:"t,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictNonNullObject([]byte(r.State), wire.StateMost, &st, "q", "c", "b", "m", "d", "u", "t", "x"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	switch st.Mode {
	case "", "list", "detail", "save", "review-save":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if validQuery(st.Query) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Cursor != "" && validCursor(st.Cursor) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.BookmarkID != "" && validID(st.BookmarkID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.SaveURL != "" {
		if _, err := validHTTPURL(st.SaveURL); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Tag != "" {
		clean, ok := normalizeTagFilter(st.Tag)
		if !ok || clean != st.Tag {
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

// encodeState writes the page state within the wire's 16 KB limit. An
// oversized state first drops list-only filters (tag, query, cursor, markdown
// toggle), then falls back to the page's own minimal identity, and finally to
// a clean list state, so an oversized state never rides on a view or mixes
// another page's fields.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	switch st.Mode {
	case "detail":
		if validID(st.BookmarkID) == nil && validDraftID(st.DraftID) == nil {
			clean := pageState{Mode: "detail", BookmarkID: st.BookmarkID, DraftID: st.DraftID}
			if raw := ext.EncodeState(clean); raw != "" && len(raw) <= wire.StateMost {
				return raw
			}
		}
	case "save":
		if validDraftID(st.DraftID) == nil {
			clean := pageState{Mode: "save", DraftID: st.DraftID}
			if raw := ext.EncodeState(clean); raw != "" && len(raw) <= wire.StateMost {
				return raw
			}
		}
	}
	st.Query, st.Cursor, st.Tag, st.ShowMarkdown, st.SaveURL = "", "", "", false, ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{Mode: "list"})
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a == nil {
		return nil, errors.New("Karakeep extension is not initialized")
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
		return nil, errors.New("Karakeep extension is not initialized")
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
	if strings.HasPrefix(r.Action, tagActionPrefix) {
		// Apps before UI version 4 drop Action.Values, so tag buttons carry
		// their tag in the action id. The list view has st.Mode == "" (or the
		// legacy "list" spelling); detail, save and review-save are rejected.
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		clean, ok := normalizeTagFilter(strings.TrimPrefix(r.Action, tagActionPrefix))
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		st.Mode, st.Cursor, st.Tag, st.ShowMarkdown = "list", "", clean, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		q := sanitizeSingleLine(r.Values["q"])
		st = pageState{Mode: "list", Query: clipText(q, maxQueryChars)}
	case "more":
		if (st.Mode != "" && st.Mode != "list") || st.Cursor == "" {
			return nil, errors.New("no further bookmarks")
		}
		st = pageState{Mode: "list", Query: st.Query, Cursor: st.Cursor, Tag: st.Tag}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{Mode: "detail", Query: st.Query, BookmarkID: r.Values["id"], DraftID: randomID(), Tag: st.Tag}
	case "back":
		st = pageState{Mode: "list", Query: st.Query, Tag: st.Tag}
	case "tag":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		clean, ok := tagActionValue(r.Values["tag"])
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		// Changing the filter resets the cursor so the filtered list starts
		// from the first page instead of following the previous next cursor.
		st.Mode, st.Cursor, st.Tag, st.ShowMarkdown = "list", "", clean, false
	case "clear-tag":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("tag filter is only available in the list view")
		}
		st.Mode, st.Cursor, st.Tag, st.ShowMarkdown = "list", "", "", false
	case "markdown":
		if st.Mode != "detail" || validID(st.BookmarkID) != nil {
			return nil, errors.New("bookmark is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "save-form":
		st = pageState{Mode: "save", DraftID: randomID()}
	case "review-save":
		if st.Mode != "save" && st.Mode != "review-save" {
			return nil, errors.New("the save form expired")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(r.Values["url"])
		if err != nil {
			return nil, err
		}
		st = pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: u}
		if _, err := encodeBoundedState(st); err != nil {
			return nil, errors.New("url exceeds page state limit")
		}
	case "save":
		if st.Mode != "review-save" {
			return nil, errors.New("the save form expired")
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(st.SaveURL)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(saveArgs{URL: u})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiSavePrefix+st.DraftID, "karakeep_save", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(out.Text), 500), Pop: true}, nil
	case "favourite", "archive":
		if st.Mode != "detail" {
			return nil, errors.New("the bookmark action form expired")
		}
		if err := validID(st.BookmarkID); err != nil {
			return nil, err
		}
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the bookmark action form expired")
		}
		tVal := true
		args := updateArgs{ID: st.BookmarkID}
		prefix := uiFavouritePrefix
		if r.Action == "archive" {
			args.Archived = &tVal
			prefix = uiArchivePrefix
		} else {
			args.Favourited = &tVal
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, prefix+st.DraftID, "karakeep_update", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(out.Text), 500), Pop: true}, nil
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
	if c.base == "" || c.token == "" || !validAPIKey(c.token) {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig)}}}}, nil
	}
	if st.Mode == "save" {
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		return saveView(r, pageState{Mode: "save", DraftID: st.DraftID}), nil
	}
	if st.Mode == "review-save" {
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("the save form expired")
		}
		u, err := validHTTPURL(st.SaveURL)
		if err != nil {
			return nil, err
		}
		clean := pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: u}
		if _, err := encodeBoundedState(clean); err != nil {
			return nil, errors.New("url exceeds page state limit")
		}
		return reviewSaveView(r, clean), nil
	}
	if st.Mode == "detail" {
		if err := validID(st.BookmarkID); err != nil {
			return nil, err
		}
		item, err := c.bookmark(ctx, st.BookmarkID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		highlights, err := c.bookmarkHighlights(ctx, st.BookmarkID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		if !hasMarkdownContent(item, ownHighlights(item, st.BookmarkID, highlights)) {
			st.ShowMarkdown = false
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		stateTag := ""
		if st.Tag != "" && redactSecrets(cleanInlineText(st.Tag), c.token) == cleanInlineText(st.Tag) {
			stateTag = st.Tag
		}
		clean := pageState{Mode: "detail", Query: st.Query, BookmarkID: st.BookmarkID, DraftID: st.DraftID, Tag: stateTag, ShowMarkdown: st.ShowMarkdown}
		if _, err := encodeBoundedState(clean); err != nil {
			return nil, err
		}
		return detailViewWithToken(r, clean, item, highlights, c.token), nil
	}
	page, err := c.bookmarks(ctx, st.Query, st.Cursor, pageLimit)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	stateTag := ""
	if st.Tag != "" && redactSecrets(cleanInlineText(st.Tag), c.token) == cleanInlineText(st.Tag) {
		stateTag = st.Tag
	}
	listState := pageState{Mode: st.Mode, Query: st.Query, Cursor: st.Cursor, Tag: stateTag}
	stateStr := encodeState(listState)
	v := &wire.View{Title: t.bookmarks, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save-form", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "save", DraftID: randomID()}), Title: t.save}},
	}}}
	seenIDs := make(map[string]bool, len(page.Bookmarks))
	seenKeys := make(map[string]bool, len(page.Bookmarks))
	var loaded []bookmark
	displayed := 0
	for _, item := range page.Bookmarks {
		if len(section.Items) >= maxViewItems {
			break
		}
		if validID(item.ID) != nil || seenIDs[item.ID] {
			continue
		}
		key := boundedKey("bookmark-", item.ID)
		if seenKeys[key] {
			continue
		}
		seenIDs[item.ID] = true
		seenKeys[key] = true
		loaded = append(loaded, item)
		if st.Tag == "" || bookmarkHasTag(item, st.Tag) {
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      key,
				Title:    clipText(redactSecrets(cleanInlineText(item.displayTitle()), c.token), 2000),
				Subtitle: clipText(redactSecrets(cleanInlineText(item.kind()), c.token), 2000),
				Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}},
			})
			displayed++
		}
		if len(loaded) >= maxViewItems {
			break
		}
	}
	section.Title = fmt.Sprintf(t.results, displayed)
	if displayed == 0 {
		emptyTitle := t.noBookmarks
		if st.Tag != "" {
			emptyTitle = t.noTagBookmarks
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle))
	}
	if page.NextCursor != nil && *page.NextCursor != "" && validCursor(*page.NextCursor) == nil {
		nextState := pageState{Mode: listState.Mode, Query: listState.Query, Cursor: *page.NextCursor, Tag: listState.Tag}
		// Only offer Load more when the complete next state, including its
		// cursor, fits the wire limit; a degraded state would drop the cursor.
		if nextStateStr, err := encodeBoundedState(nextState); err == nil {
			v.State = nextStateStr
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
	}
	v.Sections = []wire.Section{section}
	if tagSection := listTagSection(r, t, loaded, st.Tag, displayed, c.token); tagSection != nil {
		v.Sections = append(v.Sections, *tagSection)
	}
	return v, nil
}

// listTagSection builds the bounded popular-tag filter controls. On UI version
// 2 and newer it uses one segmented control (all tags plus up to four tags)
// when every choice title fits the segmented 12-character limit; older apps
// and labels that would be truncated get buttons instead. The section is
// appended after the bookmark list so the list stays the first section.
func listTagSection(r *ext.UIRequest, t *texts, loaded []bookmark, active string, matched int, token string) *wire.Section {
	var popular []tagStat
	var popularTitles []string
	for _, ts := range aggregateTags(loaded) {
		if utf8.RuneCountInString(ts.Name) > maxTagRunes {
			continue
		}
		clean := cleanInlineText(ts.Name)
		// Tags carrying credential material are never offered as quick filters,
		// so neither raw nor reversible secret values reach the client.
		if redactSecrets(clean, token) != clean {
			continue
		}
		popular = append(popular, ts)
		popularTitles = append(popularTitles, redactSecrets(clean, token))
		if len(popular) >= maxQuickTags {
			break
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	activeClean := cleanInlineText(active)
	activeSecret := active != "" && redactSecrets(activeClean, token) != activeClean
	activeDisplay := clipText(redactSecrets(activeClean, token), maxTagRunes)
	sec := &wire.Section{Title: t.tagFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeTag, activeDisplay, matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := tagAllValue
		if active != "" && !activeSecret {
			activeValue = active
		}
		// Segmented choice titles are limited to 12 characters. Fall back to
		// buttons when any displayed label would be truncated or the active
		// tag carries a secret, so no secret value reaches a choice.
		segmented := r != nil && r.UIVersion >= minSegmentedUIVersion && !activeSecret &&
			utf8.RuneCountInString(t.allTags) <= 12 && utf8.RuneCountInString(activeDisplay) <= 12
		if segmented {
			for _, title := range popularTitles {
				if utf8.RuneCountInString(title) > 12 {
					segmented = false
					break
				}
			}
		}
		if segmented {
			choices := []wire.Choice{{Value: tagAllValue, Title: t.allTags}}
			activeIn := active == ""
			for i, ts := range popular {
				if len(choices) >= 5 {
					break
				}
				value := ts.Name
				if active != "" && foldJSONKey(ts.Name) == foldJSONKey(active) {
					value = active
					activeIn = true
				}
				choices = append(choices, wire.Choice{Value: value, Title: popularTitles[i]})
			}
			if active != "" && !activeIn {
				if len(choices) >= 5 {
					choices = choices[:4]
				}
				choices = append(choices, wire.Choice{Value: activeValue, Title: activeDisplay})
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "tag", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "tag"}})
		} else {
			for i, ts := range popular {
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(popularTitles[i], 200),
					Action: &wire.Action{ID: tagActionPrefix + ts.Name, Values: map[string]string{"tag": ts.Name}},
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

// boundedKey returns prefix+id when it fits the 128-character key limit, and a
// stable UTF-8-safe hashed key otherwise.
func boundedKey(prefix, id string) string {
	full := prefix + id
	if len(full) <= 128 && utf8.RuneCountInString(full) <= 128 {
		return full
	}
	sum := sha256.Sum256([]byte(id))
	suffix := "-" + hex.EncodeToString(sum[:8])
	keep := max(0, 128-len(prefix)-len(suffix))
	if keep > len(id) {
		keep = len(id)
	}
	for keep > 0 && !utf8.RuneStart(id[keep]) {
		keep--
	}
	return prefix + id[:keep] + suffix
}

// normalizedHTTPSLink validates raw as an https URL safe for wire.ComponentLink
// and normalizes an uppercase scheme to lowercase "https://".
func normalizedHTTPSLink(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) || strings.Contains(trimmed, `\`) {
		return "", false
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return "", false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	if port := u.Port(); port != "" && !validPortString(port) {
		return "", false
	}
	if strings.ToLower(u.Scheme) != "https" {
		return "", false
	}
	u.Scheme = "https"
	out := u.String()
	if !strings.HasPrefix(out, "https://") || wire.CheckHTTPS(out, "link") != nil {
		return "", false
	}
	return out, true
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	_, ok := normalizedHTTPSLink(raw)
	return ok
}

// ownHighlights keeps the highlights that belong to the bookmark, matching the
// earlier detail rule that accepted highlights with an omitted bookmark ID.
func ownHighlights(item bookmark, stateID string, highlights []highlight) []highlight {
	var out []highlight
	for _, h := range highlights {
		if h.BookmarkID != "" && h.BookmarkID != item.ID && h.BookmarkID != stateID {
			continue
		}
		out = append(out, h)
	}
	return out
}

// hasMarkdownContent reports whether the bookmark has visible personal note
// text or a highlight with visible quote or note text for the Markdown export.
func hasMarkdownContent(item bookmark, highlights []highlight) bool {
	if strings.TrimSpace(cleanMultilineText(item.Note)) != "" {
		return true
	}
	for _, h := range highlights {
		if strings.TrimSpace(cleanMultilineText(h.Text)) != "" || strings.TrimSpace(cleanInlineText(h.Note)) != "" {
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
// characters are removed, and highlight blocks are added only when the whole
// block fits within maxMarkdownBytes and maxMarkdownRunes.
func buildMarkdownExport(item bookmark, highlights []highlight, t *texts) markdownExport {
	return buildMarkdownExportWithToken(item, highlights, t, "")
}

func buildMarkdownExportWithToken(item bookmark, highlights []highlight, t *texts, token string) markdownExport {
	title := strings.TrimSpace(redactSecrets(cleanInlineText(item.displayTitle()), token))
	if title == "" {
		title = t.bookmarks
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	if link, ok := safeHTTPSURL(item.link()); ok && len(link) <= maxMarkdownURLBytes {
		if b.Len()+len(link)+2 <= maxMarkdownBytes && utf8.RuneCountInString(b.String())+utf8.RuneCountInString(link)+2 <= maxMarkdownRunes {
			b.WriteString(link)
			b.WriteString("\n\n")
		}
	}
	noteWritten := false
	note := strings.TrimSpace(redactSecretsMultiline(cleanMultilineText(item.Note), token))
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
		content := strings.TrimSpace(redactSecretsMultiline(cleanMultilineText(h.Text), token))
		note := strings.TrimSpace(redactSecrets(cleanInlineText(h.Note), token))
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

func detailView(r *ext.UIRequest, st pageState, item bookmark, highlights []highlight) *wire.View {
	return detailViewWithToken(r, st, item, highlights, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item bookmark, highlights []highlight, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	own := ownHighlights(item, st.BookmarkID, highlights)
	md := buildMarkdownExportWithToken(item, own, t, token)
	if !md.HasContent {
		st.ShowMarkdown = false
	}
	items := []wire.Component{}
	title := clipText(redactSecrets(cleanInlineText(item.displayTitle()), token), 2000)
	confirmTitle := clipText(sanitizeSingleLine(title), 1800)
	if kind := clipText(redactSecrets(cleanInlineText(item.kind()), token), 2000); kind != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: kind, Style: wire.TextStyleSecondary})
	}
	if link, ok := normalizedHTTPSLink(item.link()); ok {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.favourite, Action: &wire.Action{ID: "favourite", Confirm: t.favourite + "\n" + confirmTitle}})
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.archive, Action: &wire.Action{ID: "archive", Confirm: t.archive + "\n" + confirmTitle}})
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
	if note := capComponents(textComponents(redactSecretsMultiline(cleanMultilineText(sanitizeMultilineText(item.Note)), token)), maxNoteItems); len(note) > 0 {
		used += len(note)
		v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: note})
	}
	if body := capComponents(textComponents(redactSecretsMultiline(cleanMultilineText(sanitizeMultilineText(item.Content.Text)), token)), maxTextItems); len(body) > 0 {
		used += len(body)
		v.Sections = append(v.Sections, wire.Section{Title: t.text, Items: body})
	}
	section := wire.Section{Title: t.highlights}
	highlightBudget := maxViewItems - used
	for _, h := range own {
		section.Items = append(section.Items, textComponents(redactSecretsMultiline(cleanMultilineText(sanitizeMultilineText(h.Text)), token))...)
		section.Items = append(section.Items, textComponents(redactSecretsMultiline(cleanMultilineText(sanitizeMultilineText(h.Note)), token))...)
		if len(section.Items) > highlightBudget {
			break
		}
	}
	section.Items = capComponents(section.Items, highlightBudget)
	if len(section.Items) > 0 {
		v.Sections = append(v.Sections, section)
	}
	return v
}

// capComponents keeps the first n components and shows the cut on the last one.
func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 || len(items) == 0 {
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
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	return &wire.View{Title: t.save, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: "URL", Placeholder: "https://example.com/article"},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}},
	}}}}
}

func reviewSaveView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	displayURL := clipText(sanitizeSingleLine(st.SaveURL), 1800)
	if displayURL == "" {
		return saveView(r, pageState{Mode: "save", DraftID: st.DraftID})
	}
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: displayURL},
		{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "save", Confirm: t.save + "\n" + displayURL}},
	}}}}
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
