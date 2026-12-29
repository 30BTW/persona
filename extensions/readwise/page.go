package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Location     string `json:"l,omitempty"`
	Cursor       string `json:"c,omitempty"`
	Page         int    `json:"p,omitempty"`
	Query        string `json:"q,omitempty"`
	DocumentID   string `json:"d,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"r,omitempty"`
	SaveURL      string `json:"u,omitempty"`
	Progress     string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const maxQueryChars = 200
const maxViewPages = 3

const (
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions
	// that know the segmented and code components. Older apps get buttons or
	// code-styled text instead.
	minSegmentedUIVersion = 2
	minCodeUIVersion      = 4
	// progressAllValue is the non-empty sentinel for the "all progress"
	// segmented choice, because the wire omits an empty segmented value. Its
	// trailing space cannot occur in a stored filter.
	progressAllValue           = "__all__ "
	progressFilterActionPrefix = "progress-filter:"
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown export to the
	// view's per-string limit in both bytes and characters.
	maxMarkdownRunes       = 2000
	maxMarkdownBytes       = 2000
	maxMarkdownTitleRunes  = 200
	maxMarkdownTitleBytes  = 400
	maxMarkdownAuthorRunes = 200
	maxMarkdownAuthorBytes = 400
	maxMarkdownURLLen      = 1000
)

func validProgressFilter(filter string) bool {
	switch filter {
	case "", "in_progress", "unread":
		return true
	default:
		return false
	}
}

func parseProgressFilter(raw string) (string, bool) {
	switch raw {
	case "", "all", progressAllValue:
		return "", true
	case "in_progress", "unread":
		return raw, true
	default:
		return "", false
	}
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || st.Page < 0 || st.Page > maxViewPages ||
		!validCursor(st.Cursor) || len([]rune(st.Query)) > maxQueryChars ||
		!validProgressFilter(st.Progress) ||
		len(st.DocumentID) > 128 || !utf8.ValidString(st.DocumentID) ||
		len(st.DraftID) > maxDraftIDBytes || !utf8.ValidString(st.DraftID) ||
		strings.ContainsFunc(st.DraftID, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) ||
		len(st.SaveURL) > 8192 || !utf8.ValidString(st.SaveURL) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Location != "" && validLocation(st.Location) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode != "" && st.Mode != "list" && st.Mode != "detail" && st.Mode != "save" && st.Mode != "review-save" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.SaveURL != "" {
		if _, err := validHTTPURL(st.SaveURL); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

func encodeStateStrict(st pageState) (string, bool) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", false
	}
	return raw, true
}

// encodeState writes the page state within the wire's 16 KB limit. An
// oversized state first drops the Markdown toggle, then list-only filters,
// then keeps only the page's own identity, and finally falls back to a clean
// list state, so an oversized state never rides on a view or mixes another
// page's fields.
func encodeState(st pageState) string {
	if raw, ok := encodeStateStrict(st); ok {
		return raw
	}
	clean := st
	clean.ShowMarkdown = false
	if raw, ok := encodeStateStrict(clean); ok {
		return raw
	}
	if clean.Mode != "review-save" {
		clean.SaveURL = ""
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
	}
	clean.Query, clean.Cursor, clean.Page = "", "", 0
	if raw, ok := encodeStateStrict(clean); ok {
		return raw
	}
	clean.Progress = ""
	if raw, ok := encodeStateStrict(clean); ok {
		return raw
	}
	switch st.Mode {
	case "detail":
		clean = pageState{Mode: "detail", DocumentID: st.DocumentID, DraftID: st.DraftID}
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
		clean.DraftID = ""
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
	case "save":
		clean = pageState{Mode: "save", DraftID: st.DraftID}
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
		clean.DraftID = ""
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
	case "review-save":
		clean = pageState{Mode: "review-save", DraftID: st.DraftID, SaveURL: st.SaveURL}
		if raw, ok := encodeStateStrict(clean); ok {
			return raw
		}
		return ""
	}
	clean = pageState{Mode: st.Mode, Location: st.Location}
	if raw, ok := encodeStateStrict(clean); ok {
		return raw
	}
	clean = pageState{Mode: st.Mode}
	if raw, ok := encodeStateStrict(clean); ok {
		return raw
	}
	return ext.EncodeState(pageState{})
}

// encodeReviewSaveState keeps the review state, including SaveURL and
// DraftID, within the wire limit. A URL whose state does not fit is rejected
// rather than entering a confirmation page that could not save it.
func encodeReviewSaveState(st pageState) (string, error) {
	raw := encodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("the review URL is too long for the page state")
	}
	var decoded pageState
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded.Mode != "review-save" ||
		decoded.SaveURL != st.SaveURL || decoded.DraftID != st.DraftID {
		return "", errors.New("the review URL is too long for the page state")
	}
	return raw, nil
}

// pushSaveState builds the pushed save-form state from the list context. Every
// field is bounded before encoding and the result always fits StateMost.
func pushSaveState(st pageState) string {
	push := pageState{Mode: "save", DraftID: randomID()}
	if validLocation(st.Location) == nil {
		push.Location = st.Location
	}
	if validProgressFilter(st.Progress) {
		push.Progress = st.Progress
	}
	if st.Query != "" {
		push.Query = clipText(st.Query, maxQueryChars)
	}
	if st.Page >= 0 && st.Page <= maxViewPages {
		push.Page = st.Page
	}
	if validCursor(st.Cursor) {
		push.Cursor = st.Cursor
	}
	raw := encodeState(push)
	if len(raw) > wire.StateMost {
		return ""
	}
	return raw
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
	if r.Action == "progress-filter" || strings.HasPrefix(r.Action, progressFilterActionPrefix) {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("progress filter is only available in the list view")
		}
		var raw string
		if r.Action == "progress-filter" {
			raw = r.Values["progress"]
		} else {
			raw = strings.TrimPrefix(r.Action, progressFilterActionPrefix)
		}
		if raw == "" {
			return nil, errors.New("invalid progress filter")
		}
		filter, ok := parseProgressFilter(raw)
		if !ok {
			return nil, errors.New("invalid progress filter")
		}
		st.Progress = filter
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == "clear-progress-filter" {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("progress filter is only available in the list view")
		}
		st.Progress = ""
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st.Query, st.Cursor, st.Page, st.Mode = clipText(strings.TrimSpace(cleanInlineText(r.Values["q"])), maxQueryChars), "", 0, "list"
		st.ShowMarkdown = false
	case "location":
		if err := validLocation(r.Values["location"]); err != nil {
			return nil, err
		}
		st.Location, st.Cursor, st.Mode = r.Values["location"], "", "list"
		st.Page, st.Query = 0, ""
		st.ShowMarkdown = false
	case "more":
		if st.Cursor == "" {
			return nil, errors.New("no further reading page")
		}
		st.Page = min(st.Page+1, maxViewPages)
		st.ShowMarkdown = false
	case "detail":
		if err := validDocumentID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.DocumentID, st.Mode = r.Values["id"], "detail"
		st.DraftID = randomID()
		st.ShowMarkdown = false
	case "back":
		st.Mode, st.DocumentID = "list", ""
		st.ShowMarkdown = false
	case "markdown":
		if st.Mode != "detail" || validDocumentID(st.DocumentID) != nil {
			return nil, errors.New("document is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "save-form":
		st.Mode, st.DraftID = "save", randomID()
		st.ShowMarkdown = false
	case "review-save":
		u, err := validHTTPURL(r.Values["url"])
		if err != nil {
			return nil, err
		}
		next := st
		next.SaveURL, next.Mode, next.ShowMarkdown = u, "review-save", false
		if _, err := encodeReviewSaveState(next); err != nil {
			return nil, err
		}
		st.SaveURL, st.Mode, st.ShowMarkdown = u, "review-save", false
	case "save":
		if st.DraftID == "" {
			return nil, errors.New("the save form expired; reopen it")
		}
		out, err := a.doAction(ctx, "ui-save:"+st.DraftID, "readwise_save", []byte(`{"url":`+quote(st.SaveURL)+`}`))
		if err != nil {
			return nil, err
		}
		return a.listAfterWrite(ctx, r, st, out["text"].(string))
	case "shortlist":
		if err := validDocumentID(st.DocumentID); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			return nil, errors.New("the document view expired; reopen it")
		}
		out, err := a.doAction(ctx, "ui-move:"+st.DraftID, "readwise_update", []byte(`{"id":`+quote(st.DocumentID)+`,"location":"shortlist"}`))
		if err != nil {
			return nil, err
		}
		return a.listAfterWrite(ctx, r, st, out["text"].(string))
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

// listAfterWrite returns the previous filtered list for UI versions before 3,
// which have no pushed-page stack: the SDK answers Pop there by re-rendering
// with empty state, which would drop the queue and progress filter. Newer
// apps keep the Pop behavior.
func (a *app) listAfterWrite(ctx context.Context, r *ext.UIRequest, st pageState, toast string) (*wire.ActionResult, error) {
	if r != nil && r.UIVersion > 0 && r.UIVersion < 3 {
		listState := st
		listState.Mode, listState.DocumentID, listState.DraftID, listState.SaveURL, listState.ShowMarkdown = "list", "", "", "", false
		v, err := a.page(ctx, r, listState)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v, Toast: toast}, nil
	}
	return &wire.ActionResult{Toast: toast, Pop: true}, nil
}

func progressMatchesFilter(progress float64, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "unread":
		return digestClass(progress) == "unread"
	case "in_progress":
		return digestClass(progress) == "in_progress"
	}
	return true
}

func filterDocumentsByProgress(docs []document, filter string) []document {
	if filter == "" || filter == "all" {
		return docs
	}
	out := make([]document, 0, len(docs))
	for _, doc := range docs {
		if progressMatchesFilter(doc.ReadingProgress, filter) {
			out = append(out, doc)
		}
	}
	return out
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	c, _, _, gen := a.snapshot()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingToken}}}}}, nil
	}
	token := c.token
	if st.Query != "" && redactSecrets(st.Query, token) != st.Query {
		st.Query = ""
	}
	if st.Mode == "save" {
		return saveView(r, st), nil
	}
	if st.Mode == "review-save" {
		return reviewSaveViewWithToken(r, st, token)
	}
	if st.Mode == "detail" {
		if err := validDocumentID(st.DocumentID); err != nil {
			return nil, err
		}
		page, err := c.list(ctx, listParams{ID: st.DocumentID, HTML: true})
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		if len(page.Results) == 0 {
			return nil, errNotFound
		}
		item := page.Results[0]
		highlights, err := c.highlights(ctx, item.ID)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, highlights, token)
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid reading view")
	}
	if st.Location == "" {
		st.Location = "new"
	}
	if err := validLocation(st.Location); err != nil {
		return nil, err
	}
	page, err := a.readQueue(ctx, c, st)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	rawCursor := page.Cursor
	loadedTotal := len(page.Results)
	atLoadedCap := loadedTotal > maxViewDocuments || (loadedTotal == maxViewDocuments && rawCursor != "")
	atPageCap := st.Page >= maxViewPages && rawCursor != ""
	truncated := atLoadedCap || atPageCap
	if loadedTotal > maxViewDocuments {
		page.Results = page.Results[:maxViewDocuments]
	}
	loaded := page.Results
	if truncated {
		page.Cursor = ""
	}
	st.Cursor = page.Cursor
	visible := filterDocumentsByProgress(loaded, st.Progress)
	shown := len(visible)
	v := &wire.View{Title: t.new, State: encodeState(st), Search: &wire.Search{Placeholder: t.search, Value: clipText(cleanInlineText(st.Query), maxQueryChars), Action: wire.Action{ID: "search"}}}
	v.Filter = &wire.Filter{Name: "location", Title: t.read, Value: st.Location, Action: wire.Action{ID: "location"}, Choices: []wire.Choice{
		{Value: "new", Title: t.new}, {Value: "later", Title: t.later}, {Value: "shortlist", Title: t.shortlist}, {Value: "archive", Title: t.archive}, {Value: "feed", Title: t.feed},
	}}
	saveAction := &wire.Action{ID: "save-form"}
	if push := pushSaveState(st); push != "" && len(push) <= wire.StateMost {
		saveAction.Push = &wire.Push{State: push, Title: t.save}
	}
	section := wire.Section{Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.save, Action: saveAction,
	}}}
	for _, item := range visible {
		section.Items = append(section.Items, documentRowWithToken(item, token))
	}
	section.Title = fmt.Sprintf(t.results, shown)
	moreAttached := false
	if page.Cursor != "" && st.Page < maxViewPages {
		next := st
		next.Page = min(st.Page+1, maxViewPages)
		next.Cursor = page.Cursor
		if nextRaw, ok := encodeStateStrict(next); ok && len(nextRaw) <= wire.StateMost {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
			moreAttached = true
		}
	}
	if st.Progress != "" {
		atCap := atLoadedCap || atPageCap
		switch {
		case shown == 0 && atCap:
			section.Footer = clipText(fmt.Sprintf(t.progressNoMatchesCap, len(loaded)), 1800)
		case shown == 0 && rawCursor != "" && moreAttached:
			section.Footer = clipText(t.progressNoMatchesMore, 1800)
		case shown == 0 && rawCursor != "":
			section.Footer = clipText(fmt.Sprintf(t.progressNoMatchesCap, len(loaded)), 1800)
		case shown > 0 && truncated:
			section.Footer = clipText(fmt.Sprintf(t.progressLoadedCap, len(loaded)), 1800)
		}
	} else if truncated {
		if shown > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			section.Footer = clipText(t.listTruncatedEmpty, 1800)
		}
	}
	if shown == 0 {
		emptyTitle := t.noDocuments
		if st.Progress != "" {
			emptyTitle = t.noProgressMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	v.Sections = []wire.Section{section, progressFilterSection(r, t, st.Progress, shown, len(loaded))}
	return v, nil
}

// progressFilterSection draws the All / In progress / Unread reading progress
// filter for the current loaded list. On UI version 2 and newer it uses one
// segmented control when every option title fits the 12-character limit;
// older apps and long labels get buttons whose action ids carry the filter
// for apps before UI version 4 that drop Action.Values.
func progressFilterSection(r *ext.UIRequest, t *texts, active string, matched, loaded int) wire.Section {
	sec := wire.Section{Title: t.progressFilter}
	activeTitle := t.allProgress
	switch active {
	case "in_progress":
		activeTitle = t.inProgress
	case "unread":
		activeTitle = t.unreadProgress
	}
	sec.Items = append(sec.Items, wire.Component{
		Type: wire.ComponentText, Style: wire.TextStyleSecondary,
		Text: clipText(fmt.Sprintf(t.activeProgressFilter, activeTitle, matched, loaded), 1800),
	})
	type option struct{ value, title string }
	options := []option{
		{progressAllValue, t.allProgress},
		{"in_progress", t.inProgress},
		{"unread", t.unreadProgress},
	}
	segmented := r != nil && r.UIVersion >= minSegmentedUIVersion
	if segmented {
		for _, opt := range options {
			if utf8.RuneCountInString(opt.title) > 12 {
				segmented = false
				break
			}
		}
	}
	if segmented {
		activeValue := progressAllValue
		if active == "in_progress" || active == "unread" {
			activeValue = active
		}
		choices := make([]wire.Choice, 0, len(options))
		for _, opt := range options {
			choices = append(choices, wire.Choice{Value: opt.value, Title: opt.title})
		}
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentSegmented, Name: "progress", Choices: choices, Value: activeValue,
			Action: &wire.Action{ID: "progress-filter"},
		})
	} else {
		for _, opt := range options {
			suffix := opt.value
			if suffix == progressAllValue {
				suffix = "all"
			}
			sec.Items = append(sec.Items, wire.Component{
				Type: wire.ComponentButton, Title: opt.title,
				Action: &wire.Action{ID: progressFilterActionPrefix + suffix, Values: map[string]string{"progress": suffix}},
			})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentButton, Title: t.clearProgressFilter,
			Action: &wire.Action{ID: "clear-progress-filter"},
		})
	}
	return sec
}

const maxViewDocuments = 250

func (a *app) readQueue(ctx context.Context, c *client, st pageState) (listPage, error) {
	var out listPage
	cursor, seenCursors, seenIDs := "", map[string]bool{}, map[string]bool{}
	query := ""
	if st.Query != "" {
		redacted := strings.TrimSpace(redactSecrets(st.Query, c.token))
		if redacted == strings.TrimSpace(st.Query) {
			query = redacted
		}
	}
	for n := 0; n <= st.Page; n++ {
		page, err := c.list(ctx, listParams{Location: st.Location, Cursor: cursor})
		if err != nil {
			return listPage{}, err
		}
		for _, item := range page.Results {
			if validDocumentID(item.ID) != nil || seenIDs[item.ID] || redactSecrets(item.ID, c.token) != item.ID {
				continue
			}
			if query != "" && !digestMatchesQuery(item, query, c.token) {
				continue
			}
			seenIDs[item.ID] = true
			out.Results = append(out.Results, item)
		}
		out.Count = len(out.Results)
		out.Cursor = page.Cursor
		if page.Cursor == "" {
			return out, nil
		}
		if !validCursor(page.Cursor) || redactSecrets(page.Cursor, c.token) != page.Cursor {
			return listPage{}, errors.New("Readwise returned an invalid pagination cursor")
		}
		if seenCursors[page.Cursor] {
			return listPage{}, errors.New("Readwise repeated its pagination cursor")
		}
		seenCursors[page.Cursor], cursor = true, page.Cursor
	}
	out.Count = len(out.Results)
	return out, nil
}

func documentKey(id string) string {
	key := "document-" + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return "document-" + hex.EncodeToString(sum[:])
}

func clampRatio(value float64) float64 {
	if math.IsNaN(value) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func documentTitle(item document) string {
	return documentTitleFor(item, "")
}

// documentTitleFor redacts the title and omits credential-bearing URL
// fallbacks, using the opaque ID instead.
func documentTitleFor(item document, token string) string {
	if title := redactInline(item.Title, token); title != "" {
		return title
	}
	if raw, ok := safeDisplayURL(item.SourceURL, token); ok {
		return raw
	}
	if id := redactInline(item.ID, token); id != "" {
		return id
	}
	return "Untitled"
}

func documentRow(item document) wire.Component {
	return documentRowWithToken(item, "")
}

func documentRowWithToken(item document, token string) wire.Component {
	var parts []string
	if s := redactInline(item.SiteName, token); s != "" {
		parts = append(parts, s)
	}
	if s := redactInline(item.Author, token); s != "" {
		parts = append(parts, s)
	}
	parts = append(parts, fmt.Sprintf("%.0f%%", clampRatio(item.ReadingProgress)*100))
	return wire.Component{Type: wire.ComponentRow, Key: documentKey(item.ID), Title: clipText(documentTitleFor(item, token), 2000), Subtitle: clipText(strings.Join(parts, " · "), 2000), Action: &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}}
}

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	_, ok := safeHTTPSURL(raw, "")
	return ok
}

func detailView(r *ext.UIRequest, st pageState, item document, highlights []document) (*wire.View, error) {
	return detailViewWithToken(r, st, item, highlights, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item document, highlights []document, token string) (*wire.View, error) {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	text, err := articleText(item.HTMLContent)
	if err != nil {
		return nil, err
	}
	md := buildMarkdownExport(item, highlights, t, token)
	eff := st
	if !md.HasContent {
		eff.ShowMarkdown = false
	}
	stateRaw := encodeState(eff)
	if stateRaw != "" {
		var decoded pageState
		if json.Unmarshal([]byte(stateRaw), &decoded) == nil {
			eff.ShowMarkdown = eff.ShowMarkdown && decoded.ShowMarkdown
		} else {
			eff.ShowMarkdown = false
		}
	} else {
		eff.ShowMarkdown = false
	}
	title := documentTitleFor(item, token)
	ratio := clampRatio(item.ReadingProgress)
	var items []wire.Component
	var meta []string
	if s := redactInline(item.Author, token); s != "" {
		meta = append(meta, s)
	}
	if s := redactInline(item.SiteName, token); s != "" {
		meta = append(meta, s)
	}
	if len(meta) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(strings.Join(meta, " · "), wire.StringMost), Style: wire.TextStyleSecondary})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentProgress, Label: fmt.Sprintf(t.progress, ratio*100), Ratio: &ratio},
		wire.Component{Type: wire.ComponentButton, Title: t.move, Action: &wire.Action{ID: "shortlist", Confirm: t.move + "\n" + clipText(title, 500)}},
	)
	if link, ok := safeHTTPSURL(item.SourceURL, token); ok {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if md.HasContent {
		mdTitle := t.showMarkdown
		if eff.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(title, 2000), State: stateRaw, Sections: []wire.Section{{Title: t.read, Items: items}}}
	used := len(items)
	if eff.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if note := strings.TrimSpace(redactMultiline(item.Notes, token)); note != "" {
		if comps := capComponents(textComponents(note), maxNoteItems); len(comps) > 0 {
			used += len(comps)
			v.Sections = append(v.Sections, wire.Section{Title: t.note, Items: comps})
		}
	}
	if len(highlights) > 0 {
		section := wire.Section{Title: t.highlights}
		for _, h := range highlights {
			section.Items = append(section.Items, textComponents(redactMultiline(h.Content, token))...)
			section.Items = append(section.Items, textComponents(redactMultiline(h.Notes, token))...)
		}
		section.Items = capComponents(section.Items, min(maxHighlightItems, maxViewItems-used))
		if len(section.Items) > 0 {
			used += len(section.Items)
			v.Sections = append(v.Sections, section)
		}
	}
	if body := capComponents(textComponents(redactMultiline(text, token)), maxViewItems-used); len(body) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: t.read, Items: body})
	} else {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentText, Text: t.noText, Style: wire.TextStyleSecondary}}})
	}
	return v, nil
}

const (
	// maxViewItems keeps the document view within the hub's 300 component limit, whatever the document holds.
	maxViewItems = 250
	// maxNoteItems and maxHighlightItems leave the article text room when the notes or the highlights are many.
	maxNoteItems      = 20
	maxHighlightItems = 120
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

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

func splitMarkdownLines(text string) []string {
	return strings.Split(text, "\n")
}

func quoteMarkdownLine(line string) string {
	line = strings.TrimRight(line, " \t")
	if line == "" {
		return ">"
	}
	return "> " + line
}

func quoteMarkdownLines(text string) []string {
	text = strings.TrimRight(text, "\n")
	lines := splitMarkdownLines(text)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, quoteMarkdownLine(line))
	}
	return out
}

// assembleMarkdownLines joins whole lines, adding a leading "\n" only when
// shown > 0, and stops before the first line that would exceed either the rune
// or byte limit. The last line never wastes a trailing newline.
func assembleMarkdownLines(lines []string, maxRunes, maxBytes int) (string, int, int) {
	var b strings.Builder
	shown, runes := 0, 0
	for _, line := range lines {
		addition := line
		addRunes := utf8.RuneCountInString(line)
		if shown > 0 {
			addition = "\n" + line
			addRunes++
		}
		if runes+addRunes > maxRunes || b.Len()+len(addition) > maxBytes {
			break
		}
		b.WriteString(addition)
		runes += addRunes
		shown++
	}
	return b.String(), shown, len(lines)
}

// buildMarkdownExport renders the document title, localized metadata labels
// (author, safe source link, progress), the personal note and every
// associated highlight. Newlines are preserved after normalization and
// redaction. Whole lines are kept only while both the rune and byte limits
// hold.
func buildMarkdownExport(item document, highlights []document, t *texts, token string) markdownExport {
	title := strings.TrimSpace(documentTitleFor(item, token))
	if title == "" {
		title = t.read
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	lines := []string{"# " + title}
	if author := strings.TrimSpace(redactInline(item.Author, token)); author != "" {
		lines = append(lines, t.mdAuthor+clipRunesBytes(author, maxMarkdownAuthorRunes, maxMarkdownAuthorBytes))
	}
	if link, ok := safeHTTPSURL(item.SourceURL, token); ok && len(link) <= maxMarkdownURLLen {
		lines = append(lines, t.mdSource+link)
	}
	ratio := clampRatio(item.ReadingProgress)
	lines = append(lines, t.mdProgress+fmt.Sprintf("%.0f%%", ratio*100))
	note := redactMultiline(item.Notes, token)
	noteWritten := strings.TrimSpace(note) != ""
	if noteWritten {
		lines = append(lines, "", "## "+t.note)
		lines = append(lines, quoteMarkdownLines(note)...)
	}
	var blocks [][]string
	for _, h := range highlights {
		content := redactMultiline(h.Content, token)
		note := redactMultiline(h.Notes, token)
		if strings.TrimSpace(content) == "" && strings.TrimSpace(note) == "" {
			continue
		}
		var block []string
		if strings.TrimSpace(content) != "" {
			block = append(block, quoteMarkdownLines(content)...)
		}
		if strings.TrimSpace(note) != "" {
			noteLines := splitMarkdownLines(strings.TrimRight(note, "\n"))
			for i, line := range noteLines {
				if i == 0 {
					trimmed := strings.TrimRight(line, " \t")
					if trimmed == "" {
						block = append(block, "> "+strings.TrimSpace(t.mdNotePrefix))
					} else {
						block = append(block, "> "+t.mdNotePrefix+trimmed)
					}
					continue
				}
				block = append(block, quoteMarkdownLine(line))
			}
		}
		if len(block) > 0 {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) > 0 {
		lines = append(lines, "", "## "+t.highlights)
		for i, block := range blocks {
			if i > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, block...)
		}
	}
	text, shown, total := assembleMarkdownLines(lines, maxMarkdownRunes, maxMarkdownBytes)
	return markdownExport{
		Text:       text,
		Shown:      shown,
		Total:      total,
		Truncated:  shown < total,
		HasContent: noteWritten || len(blocks) > 0,
	}
}

// markdownComponent draws the Markdown export with ComponentCode on UI
// version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func saveView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	return &wire.View{Title: t.save, State: encodeState(st), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: "URL", Placeholder: "https://example.com/article"},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-save", Submit: true}},
	}}}}
}

func reviewSaveView(r *ext.UIRequest, st pageState) *wire.View {
	v, err := reviewSaveViewWithToken(r, st, "")
	if err != nil {
		return nil
	}
	return v
}

func reviewSaveViewWithToken(r *ext.UIRequest, st pageState, token string) (*wire.View, error) {
	state, err := encodeReviewSaveState(st)
	if err != nil {
		return nil, err
	}
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	shown := clipText(strings.TrimSpace(redactSecrets(st.SaveURL, token)), wire.StringMost)
	if shown == "" {
		shown = t.save
	}
	confirmURL := clipText(strings.TrimSpace(redactSecrets(st.SaveURL, token)), 1000)
	return &wire.View{Title: t.review, State: state, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: shown},
		{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "save", Confirm: t.save + "\n" + confirmURL}},
	}}}}, nil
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
