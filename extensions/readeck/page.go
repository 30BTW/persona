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
	ID           string `json:"i,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Title        string `json:"t,omitempty"`
	URL          string `json:"u,omitempty"`
	Labels       string `json:"l,omitempty"`
	Progress     int    `json:"p,omitempty"`
	Marked       bool   `json:"f,omitempty"`
	Label        string `json:"g,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

// maxDraftIDBytes keeps "ui-update:" + DraftID within maxRequestIDBytes, since
// the page actions bypass the connector's request_id validation.
const maxDraftIDBytes = maxRequestIDBytes - len("ui-update:")

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || st.Offset < 0 || st.Offset > 1000000 || len(st.ID) > 128 || len(st.DraftID) > maxDraftIDBytes || len([]rune(st.Query)) > maxQueryChars || len([]rune(st.Title)) > maxTitleChars || len(st.URL) > 1100 || len([]rune(st.Labels)) > maxLabelsStateChars || st.Progress < 0 || st.Progress > 100 {
		return pageState{}, errors.New("invalid page state")
	}
	if st.View != "" && st.View != "unread" && st.View != "favorites" && st.View != "search" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Label != "" {
		clean, ok := normalizeLabelFilter(st.Label)
		if !ok || clean != st.Label {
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
	st.Query, st.Label, st.Offset, st.ShowMarkdown = "", "", 0, false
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
	if strings.HasPrefix(r.Action, labelActionPrefix) && r.Action != "label" {
		// Apps before UI version 4 drop Action.Values, so label buttons carry
		// their label in the action id.
		if st.Mode != "" {
			return nil, errors.New("label filter is only available in the list view")
		}
		clean, ok := normalizeLabelFilter(strings.TrimPrefix(r.Action, labelActionPrefix))
		if !ok {
			return nil, errors.New("invalid label filter")
		}
		st.Label = clean
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "" && st.Mode != "review-update" {
			return nil, errors.New("detail is only available in the list view or update review")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if !validBookmarkID(id) {
			return nil, errors.New("invalid bookmark ID")
		}
		st.Mode, st.ID, st.DraftID = "detail", id, ""
		st.ShowMarkdown = false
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
		st.Mode, st.ID, st.DraftID = "detail", id, ""
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		// Apps before UI version 4 drop Action.Values, so Load more carries the
		// next offset in the action id.
		if st.Mode != "" {
			return nil, errors.New("more is only available in the list view")
		}
		st.Offset = intFromString(strings.TrimPrefix(r.Action, moreActionPrefix))
		if st.Offset <= 0 {
			return nil, errors.New("invalid next page")
		}
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Offset = clipText(r.Values["q"], maxQueryChars), 0
		st.Mode, st.ID, st.DraftID = "", "", ""
		st.Label, st.ShowMarkdown = "", false
		if strings.TrimSpace(st.Query) != "" {
			st.View = "search"
		} else {
			st.View = "unread"
		}
	case "view":
		if r.Values["view"] != "unread" && r.Values["view"] != "favorites" {
			return nil, errors.New("invalid reading view")
		}
		st.View, st.Query, st.Offset = r.Values["view"], "", 0
		st.Mode, st.ID, st.DraftID = "", "", ""
		st.Label, st.ShowMarkdown = "", false
	case "more":
		st.Offset = intFromString(r.Values["offset"])
		if st.Offset <= 0 {
			return nil, errors.New("invalid next page")
		}
		st.ShowMarkdown = false
	case "detail":
		id := r.Values["id"]
		if id == "" && st.Mode == "review-update" && validBookmarkID(st.ID) {
			// Old apps drop Action.Values; the update review state still names
			// the bookmark being reviewed.
			id = st.ID
		}
		if !validBookmarkID(id) {
			return nil, errors.New("invalid bookmark ID")
		}
		st.Mode, st.ID, st.DraftID = "detail", id, ""
		st.ShowMarkdown = false
	case "back":
		st.Mode, st.ID, st.DraftID = "", "", ""
		st.ShowMarkdown = false
	case "label":
		if st.Mode != "" {
			return nil, errors.New("label filter is only available in the list view")
		}
		clean, ok := labelActionValue(r.Values["label"])
		if !ok {
			return nil, errors.New("invalid label filter")
		}
		st.Label = clean
	case "label_clear":
		if st.Mode != "" {
			return nil, errors.New("label filter is only available in the list view")
		}
		st.Label = ""
	case "md":
		if st.Mode != "detail" || !validBookmarkID(st.ID) {
			return nil, errors.New("bookmark is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "save":
		if st.Mode == "review-save" {
			st.Mode = "save"
		} else {
			st = pageState{Mode: "save", DraftID: randomID()}
		}
	case "review-save":
		in := saveArgs{URL: strings.TrimSpace(r.Values["url"]), Title: strings.TrimSpace(r.Values["title"]), Labels: splitLabels(r.Values["labels"])}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.URL, st.Title, st.Labels, st.Mode = in.URL, in.Title, strings.Join(in.Labels, ", "), "review-save"
	case "confirm-save":
		in := saveArgs{URL: st.URL, Title: st.Title, Labels: splitLabels(st.Labels)}
		if err := in.validate(); err != nil || st.DraftID == "" {
			return nil, errors.New("a valid save draft is required")
		}
		raw, _ := json.Marshal(in)
		out, err := a.doAction(ctx, "ui-save:"+st.DraftID, "readeck_save_bookmark", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "update":
		if st.Mode != "detail" || !validBookmarkID(st.ID) || st.DraftID == "" {
			return nil, errors.New("bookmark and update draft are required")
		}
		progress, err := strconv.Atoi(r.Values["progress"])
		if err != nil || progress < 0 || progress > 100 {
			return nil, errors.New("reading progress must be between 0 and 100")
		}
		marked, err := strconv.ParseBool(r.Values["marked"])
		if err != nil {
			return nil, errors.New("invalid favorite state")
		}
		st.Mode, st.Progress, st.Marked = "review-update", progress, marked
	case "confirm-update":
		if st.Mode != "review-update" || !validBookmarkID(st.ID) || st.DraftID == "" {
			return nil, errors.New("bookmark and update draft are required")
		}
		progress, marked := st.Progress, st.Marked
		raw, _ := json.Marshal(updateArgs{BookmarkID: st.ID, ReadProgress: &progress, IsMarked: &marked})
		out, err := a.doAction(ctx, "ui-update:"+st.DraftID, "readeck_update_reading", raw)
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

// resolveIndexedRow resolves an old-app row action that could not carry a long
// bookmark id in its 128-rune action id. It re-reads the same bounded list and
// checks a short id hash so a changed list fails closed instead of opening the
// wrong bookmark.
func (a *app) resolveIndexedRow(ctx context.Context, st pageState, spec string) (string, error) {
	idxPart, hash, ok := strings.Cut(spec, ":")
	if !ok || len(hash) != 8 {
		return "", errors.New("invalid row reference")
	}
	idx, err := strconv.Atoi(idxPart)
	if err != nil || idx < 0 || idx >= maxViewRecords {
		return "", errors.New("invalid row reference")
	}
	c, _, _, gen := a.snapshot()
	if c == nil || c.token == "" {
		return "", errors.New("Readeck API token is not configured")
	}
	if c.base == "" {
		return "", errors.New("Readeck instance URL is not configured")
	}
	view := st.View
	if view == "" {
		view = "unread"
	}
	if view != "unread" && view != "favorites" && view != "search" {
		return "", errors.New("invalid reading view")
	}
	if st.Label != "" {
		clean := cleanLibraryLabel(st.Label)
		if redactSecrets(clean, c.token) != clean {
			st.Label = ""
		}
	}
	page, err := collectBookmarksWithClient(ctx, c, view, st.Query, st.Offset)
	a.record(ctx, gen, err)
	if err != nil {
		return "", err
	}
	row := 0
	for _, item := range page.Items {
		if !validBookmarkID(item.ID) || item.Title == "" || item.IsDeleted {
			continue
		}
		if st.Label != "" && !bookmarkHasLabelWithToken(item, st.Label, c.token) {
			continue
		}
		if row == idx {
			if shortIDHash(item.ID) != hash {
				return "", errors.New("bookmark list changed; reload the page")
			}
			return item.ID, nil
		}
		row++
	}
	return "", errors.New("bookmark list changed; reload the page")
}

func shortIDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

const (
	maxViewRecords = 250
	maxViewPages   = 10
	// maxViewItems keeps the bookmark detail view within the SDK's 300 component limit across article, note, and highlights.
	maxViewItems    = 250
	maxArticleItems = 100
	maxNoteItems    = 60
	// maxQuickLabels bounds the popular label controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickLabels = 4
	// labelAllValue is the non-empty sentinel for the "all labels" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized label, so no real label collides with it.
	labelAllValue = "__readeck_all_labels__ "
	// labelActionPrefix, detailActionPrefix and detailIndexPrefix carry values
	// in action ids for apps before UI version 4, which drop Action.Values.
	// detailIndexPrefix references a long bookmark id by row index and short hash.
	labelActionPrefix  = "label:"
	detailActionPrefix = "detail:"
	detailIndexPrefix  = "detail-idx:"
	moreActionPrefix   = "more:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	// Older apps get buttons, text, or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	maxActionIDRunes      = 128
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown highlight
	// export to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownURLBytes   = 1000
)

func bookmarkKey(id string) string {
	key := "bookmark-" + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return "bookmark-" + hex.EncodeToString(sum[:])
}

func bookmarkTitle(item bookmark) string {
	for _, candidate := range []string{item.Title, item.URL, item.ID} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s
		}
	}
	return "Bookmark"
}

func clipLabelsField(raw string, limit int) string {
	if len([]rune(raw)) <= limit {
		return raw
	}
	labels := splitLabels(raw)
	var kept []string
	total := 0
	for _, label := range labels {
		n := len([]rune(label))
		sep := 0
		if len(kept) > 0 {
			sep = 2
		}
		if total+sep+n > limit {
			break
		}
		kept = append(kept, label)
		total += sep + n
	}
	if len(kept) > 0 {
		return strings.Join(kept, ", ")
	}
	return clipText(raw, limit)
}

// collectBookmarks reads the batches from the start through the one at offset, following Readeck's next links, so that
// Load more answers the whole list, longer. It stops at maxViewRecords to keep the view within the SDK's component
// limit, and HasMore (with NextPage) reports whether another batch can be loaded.
func (a *app) collectBookmarks(ctx context.Context, view, query string, offset int) (bookmarkPage, error) {
	c, _, _, _ := a.snapshot()
	return collectBookmarksWithClient(ctx, c, view, query, offset)
}

func collectBookmarksWithClient(ctx context.Context, c *client, view, query string, offset int) (bookmarkPage, error) {
	var out bookmarkPage
	seenIDs := map[string]bool{}
	seenOffsets := map[int]bool{}
	pages := 0
	for pos := 0; len(out.Items) < maxViewRecords && pages < maxViewPages; {
		if seenOffsets[pos] {
			out.HasMore = false
			break
		}
		seenOffsets[pos] = true
		pages++
		batch, err := c.bookmarks(ctx, view, query, pos)
		if err != nil {
			return bookmarkPage{}, err
		}
		for _, item := range batch.Items {
			if !validBookmarkID(item.ID) || item.Title == "" || item.IsDeleted || seenIDs[item.ID] {
				continue
			}
			if len(out.Items) >= maxViewRecords {
				// A further renderable record exists past the component cap. Set
				// the flag even when this is the server's last page so the view
				// discloses the cut instead of silently dropping the remainder.
				out.Truncated = true
				continue
			}
			seenIDs[item.ID] = true
			out.Items = append(out.Items, item)
		}
		out.Total, out.HasMore, out.NextPage = batch.Total, batch.HasMore, batch.NextPage
		if len(out.Items) >= maxViewRecords && batch.HasMore {
			out.Truncated = true
		}
		if !batch.HasMore || pos >= offset {
			break
		}
		pos = batch.NextPage
	}
	if len(out.Items) >= maxViewRecords || pages >= maxViewPages || seenOffsets[out.NextPage] {
		if pages >= maxViewPages && out.HasMore {
			out.Truncated = true
		}
		out.HasMore = false
	}
	return out, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _, _, gen := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig, "")}}}}, nil
	}
	token := c.token
	if st.Label != "" {
		clean := cleanLibraryLabel(st.Label)
		if redactSecrets(clean, token) != clean {
			st.Label = ""
		}
	}
	if st.Mode == "save" || st.Mode == "review-save" {
		return saveView(r, st), nil
	}
	if st.Mode == "review-update" {
		return updateReviewView(r, st), nil
	}
	if st.Mode == "detail" {
		item, err := c.bookmark(ctx, st.ID)
		a.record(ctx, gen, err)
		if err != nil {
			return nil, err
		}
		var article string
		if item.HasArticle {
			article, err = c.article(ctx, item.ID)
			if err != nil && !errors.Is(err, errNotFound) {
				return nil, err
			}
		}
		highlights, err := c.highlights(ctx, item.ID)
		if err != nil {
			return nil, err
		}
		if !hasMarkdownHighlights(highlights) {
			st.ShowMarkdown = false
		}
		st.DraftID = randomID()
		return detailViewWithToken(r, st, item, article, highlights, token), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid reading view")
	}
	if st.View == "" {
		st.View = "unread"
	}
	if st.View != "unread" && st.View != "favorites" && st.View != "search" {
		return nil, errors.New("invalid reading view")
	}
	var page bookmarkPage
	if st.View != "search" || strings.TrimSpace(st.Query) != "" {
		var err error
		page, err = collectBookmarksWithClient(ctx, c, st.View, st.Query, st.Offset)
		a.record(ctx, gen, err)
		if err != nil {
			return nil, err
		}
	}
	filterValue := st.View
	if filterValue == "search" {
		filterValue = "unread"
	}
	v := &wire.View{Title: t.reading, State: encodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Filter: &wire.Filter{
		Name: "view", Title: t.reading, Value: filterValue, Action: wire.Action{ID: "view"},
		Choices: []wire.Choice{{Value: "unread", Title: t.unread}, {Value: "favorites", Title: t.favorites}},
	}}
	section := wire.Section{Title: t.results}
	rowIndex := 0
	for _, item := range page.Items {
		if !validBookmarkID(item.ID) || item.Title == "" || item.IsDeleted {
			continue
		}
		if st.Label != "" && !bookmarkHasLabelWithToken(item, st.Label, token) {
			continue
		}
		rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			if utf8.RuneCountInString(detailActionPrefix+item.ID) <= maxActionIDRunes {
				rowAction = &wire.Action{ID: detailActionPrefix + item.ID, Values: map[string]string{"id": item.ID}}
			} else {
				rowAction = &wire.Action{ID: fmt.Sprintf("%s%d:%s", detailIndexPrefix, rowIndex, shortIDHash(item.ID)), Values: map[string]string{"id": item.ID}}
			}
		}
		rowTitle := clipText(redactSecrets(item.Title, token), 1800)
		rowSubtitle := clipText(redactSecrets(fmt.Sprintf("%s · %d%% · %s", item.SiteName, item.ReadProgress, strings.Join(item.Labels, ", ")), token), 1800)
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: bookmarkKey(item.ID), Title: rowTitle, Subtitle: rowSubtitle, Action: rowAction})
		rowIndex++
	}
	shown := len(section.Items)
	if shown == 0 {
		emptyTitle := t.noBookmarks
		if st.Label != "" {
			emptyTitle = t.noLabelBookmarks
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle, ""))
	}
	if page.Truncated {
		// Use the real row count captured before the empty placeholder is
		// appended, so the notice never counts the placeholder as a bookmark.
		if shown > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			section.Footer = clipText(t.listTruncatedEmpty, 1800)
		}
	}
	if page.HasMore {
		moreID := "more"
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			moreID = moreActionPrefix + fmt.Sprint(page.NextPage)
		}
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: moreID, Values: map[string]string{"offset": fmt.Sprint(page.NextPage)}}}
	}
	v.Sections = []wire.Section{section}
	if labelSection := listLabelSectionWithToken(r, t, page.Items, st.Label, shown, token); labelSection != nil {
		v.Sections = append(v.Sections, *labelSection)
	}
	v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save", Push: &wire.Push{Title: t.save, State: encodeState(pageState{Mode: "save", DraftID: randomID()})}}}}})
	return v, nil
}

// listLabelSection builds the bounded popular-label filter controls. On UI
// version 2 and newer it uses one segmented control (all labels plus up to
// four labels, each choice title clipped to the segmented 12-character limit);
// older apps get buttons instead. The section is appended after the bookmark
// list so the list stays the first section.
func listLabelSection(r *ext.UIRequest, t *texts, items []bookmark, active string, matched int) *wire.Section {
	return listLabelSectionWithToken(r, t, items, active, matched, "")
}

func listLabelSectionWithToken(r *ext.UIRequest, t *texts, items []bookmark, active string, matched int, token string) *wire.Section {
	if active != "" {
		clean := cleanLibraryLabel(active)
		if redactSecrets(clean, token) != clean {
			active = ""
		}
	}
	var popular []labelStat
	for _, ls := range aggregateLabels(items) {
		clean := cleanLibraryLabel(ls.Name)
		if clean == "" || utf8.RuneCountInString(clean) > maxLabelRunes || redactSecrets(clean, token) != clean {
			continue
		}
		popular = append(popular, ls)
		if len(popular) >= maxQuickLabels {
			break
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.labelFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeLabel, clipText(active, maxLabelRunes), matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := labelAllValue
		if active != "" {
			activeValue = active
		}
		segmented := false
		if r != nil && r.UIVersion >= minSegmentedUIVersion {
			fit := true
			activeInPopular := false
			for _, ls := range popular {
				if utf8.RuneCountInString(ls.Name) > 12 {
					fit = false
					break
				}
				if active != "" && foldJSONKey(ls.Name) == foldJSONKey(active) {
					activeInPopular = true
				}
			}
			if active != "" && !activeInPopular && utf8.RuneCountInString(active) > 12 {
				fit = false
			}
			if fit {
				choices := []wire.Choice{{Value: labelAllValue, Title: clipText(t.allLabels, 12)}}
				activeIn := active == ""
				for _, ls := range popular {
					value := ls.Name
					if active != "" && foldJSONKey(ls.Name) == foldJSONKey(active) {
						value = active
						activeIn = true
					}
					choices = append(choices, wire.Choice{Value: value, Title: ls.Name})
				}
				if active != "" && !activeIn {
					if len(choices) >= maxQuickLabels+1 {
						choices = choices[:maxQuickLabels]
					}
					choices = append(choices, wire.Choice{Value: active, Title: active})
				}
				if segmentedChoicesFit(choices) {
					sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "label", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "label"}})
					segmented = true
				}
			}
		}
		if !segmented {
			for _, ls := range popular {
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(ls.Name, 200),
					Action: &wire.Action{ID: labelActionPrefix + ls.Name, Values: map[string]string{"label": ls.Name}},
				})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearLabel, Action: &wire.Action{ID: "label_clear", Values: map[string]string{"label": ""}}})
	}
	return sec
}

// segmentedChoicesFit reports whether choices meet the wire's segmented limits:
// two to five choices, each title (or value when untitled) at most 12 runes.
func segmentedChoicesFit(choices []wire.Choice) bool {
	if len(choices) < 2 || len(choices) > maxQuickLabels+1 {
		return false
	}
	for _, ch := range choices {
		title := ch.Title
		if title == "" {
			title = ch.Value
		}
		if title == "" || utf8.RuneCountInString(title) > 12 {
			return false
		}
	}
	return true
}

// labelActionValue decodes a label filter action value. Empty or the all-labels
// sentinel clears the filter; any other value is validated as a label.
func labelActionValue(raw string) (string, bool) {
	if raw == "" || raw == labelAllValue {
		return "", true
	}
	return normalizeLabelFilter(raw)
}

func updateReviewView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	summary := fmt.Sprintf("%s: %d%%\n%s: %v", t.progress, st.Progress, t.marked, st.Marked)
	backID := "detail"
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+st.ID) <= maxActionIDRunes {
		backID = detailActionPrefix + st.ID
	}
	return &wire.View{Title: t.review, State: encodeState(st), Sections: []wire.Section{{Title: t.update, Items: []wire.Component{
		{Type: wire.ComponentText, Text: clipText(summary, 1800)},
		{Type: wire.ComponentButton, Title: t.update, Action: &wire.Action{ID: "confirm-update", Confirm: t.update + "\n" + summary}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: backID, Values: map[string]string{"id": st.ID}}},
	}}}}
}

func saveView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	if st.Mode == "review-save" {
		return &wire.View{Title: t.review, State: encodeState(st), Sections: []wire.Section{{Title: t.save, Items: []wire.Component{
			{Type: wire.ComponentText, Text: clipText(st.URL, 1800)},
			{Type: wire.ComponentText, Text: clipText(st.Title+"\n"+st.Labels, 1800)},
			{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-save", Confirm: t.save + "\n" + st.URL}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "save"}},
		}}}}
	}
	return &wire.View{Title: t.save, State: encodeState(st), Sections: []wire.Section{{Title: t.save, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: t.url, Value: st.URL},
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title, Value: st.Title},
		{Type: wire.ComponentField, Kind: "text", Name: "labels", Label: t.labels, Value: clipLabelsField(st.Labels, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item bookmark, article string, highlights []highlight) *wire.View {
	return detailViewWithToken(r, st, item, article, highlights, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item bookmark, article string, highlights []highlight, token string) *wire.View {
	t := textsFor(r.Locale)
	md := buildMarkdownExportWithToken(item, highlights, t, token)
	header := redactSecrets(fmt.Sprintf("%s · %d %s · %s", item.SiteName, item.ReadingTime, t.minutes, strings.Join(item.Labels, ", ")), token)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(header, 1800)}}
	if link := safeArticleURL(item.URL); link != "" && redactSecrets(link, token) == link {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentField, Kind: "text", Name: "progress", Label: t.progress, Value: fmt.Sprint(item.ReadProgress)},
		wire.Component{Type: wire.ComponentField, Kind: "text", Name: "marked", Label: t.marked, Value: strconv.FormatBool(item.IsMarked)},
		wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "update", Submit: true}},
	)
	if md.available() {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "md"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(redactSecrets(bookmarkTitle(item), token), 1800), State: encodeState(st), Sections: []wire.Section{{Title: t.reading, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && md.available() {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if redactedArticle := redactSecrets(article, token); redactedArticle != "" {
		body := capComponents(textComponents(clipText(redactedArticle, 30000)), maxArticleItems)
		used += len(body)
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: body})
	} else {
		used++
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary}}})
	}
	if redactedNote := redactSecrets(item.Note, token); redactedNote != "" {
		note := capComponents(textComponents(clipText(redactedNote, 6000)), maxNoteItems)
		used += len(note)
		v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: note})
	}
	section := wire.Section{Title: t.highlights}
	for _, h := range highlights {
		if text := redactSecrets(h.Text, token); text != "" {
			section.Items = append(section.Items, textComponents(clipText(text, 6000))...)
		}
	}
	section.Items = capComponents(section.Items, maxViewItems-used)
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
	Text      string
	Shown     int
	Loaded    int
	Total     int
	Truncated bool
}

func (m markdownExport) available() bool { return m.Loaded > 0 }

// hasMarkdownHighlights reports whether any highlight has visible content
// after cleaning, matching the blocks buildMarkdownExport can include.
func hasMarkdownHighlights(highlights []highlight) bool {
	for _, h := range highlights {
		if strings.TrimSpace(cleanMultilineText(h.Text)) != "" {
			return true
		}
	}
	return false
}

// buildMarkdownExport renders the article title, a safe https link and each
// whole highlight as a blockquote with its optional note. Control characters
// and BiDi overrides are removed, and blocks are added only when the whole
// block fits within maxMarkdownBytes and maxMarkdownRunes.
func buildMarkdownExport(item bookmark, highlights []highlight, t *texts) markdownExport {
	return buildMarkdownExportWithToken(item, highlights, t, "")
}

func buildMarkdownExportWithToken(item bookmark, highlights []highlight, t *texts, token string) markdownExport {
	if t == nil {
		t = textsFor("en")
	}
	title := strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), token))
	if title == "" {
		title = strings.TrimSpace(redactSecrets(cleanInlineText(item.ID), token))
	}
	if title == "" {
		title = t.reading
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	url := safeArticleURL(item.URL)
	if url != "" && redactSecrets(url, token) != url {
		url = ""
	}
	if url != "" && len(url) <= maxMarkdownURLBytes {
		b.WriteString(url)
		b.WriteString("\n\n")
	}
	var blocks []string
	for _, h := range highlights {
		content := strings.TrimSpace(redactSecrets(cleanMultilineText(h.Text), token))
		if content == "" {
			continue
		}
		note := redactSecrets(cleanInlineText(h.Note), token)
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
	loaded := len(blocks)
	return markdownExport{Text: strings.TrimRight(out, "\n"), Shown: shown, Loaded: loaded, Total: loaded, Truncated: shown < loaded}
}

// highlightBlock formats one whole highlight as a Markdown blockquote followed
// by its optional note.
func highlightBlock(content, note string) string {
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
	if n := strings.TrimSpace(cleanInlineText(note)); n != "" {
		// "Note:" is a fixed Markdown export marker, like ">" and "#", independent of the page locale.
		b.WriteString("\nNote: ")
		b.WriteString(n)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return b.String()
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

func safeArticleLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return u.String()
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func splitLabels(raw string) []string {
	var out []string
	for _, label := range strings.Split(raw, ",") {
		if label = strings.TrimSpace(label); label != "" {
			out = append(out, label)
		}
	}
	return out
}

func intFromString(raw string) int {
	value, _ := strconv.Atoi(raw)
	return value
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 100 {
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
