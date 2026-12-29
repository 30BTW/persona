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
	BookID       int64  `json:"b,omitempty"`
	BookName     string `json:"n,omitempty"`
	PageID       int64  `json:"i,omitempty"`
	Offset       int    `json:"o,omitempty"`
	Search       string `json:"q,omitempty"`
	SearchPage   int    `json:"s,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Name         string `json:"a,omitempty"`
	Markdown     string `json:"c,omitempty"`
	PageFilter   string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

// maxBookNameChars is the longest book name BookStack accepts; the page checks the name of a book it opens and keeps in
// its state against it.
const maxBookNameChars = 255

const (
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the first UI versions that know the segmented,
	// empty and code components. Older apps get buttons, secondary text or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	// pageFilterAllValue is the non-empty sentinel for the "all pages" segmented choice, because the wire omits an empty
	// segmented value. Its trailing space cannot occur in a stored filter, so no real filter collides with it.
	pageFilterAllValue     = "__all__ "
	pageFilterActionPrefix = "page-filter:"
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown source export in both bytes and characters.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownURLBytes   = 1000
)

func validPageFilter(filter string) bool {
	switch filter {
	case "", "published", "draft":
		return true
	default:
		return false
	}
}

func parsePageFilter(raw string) (string, bool) {
	switch raw {
	case "", "all", pageFilterAllValue:
		return "", true
	case "published", "draft":
		return raw, true
	default:
		return "", false
	}
}

func validMode(mode string) bool {
	switch mode {
	case "", "pages", "detail", "search", "create", "review-create", "edit", "review-edit":
		return true
	default:
		return false
	}
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page request")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if strings.TrimSpace(r.State) != "" {
		if err := decodeStrictJSONObject([]byte(r.State), &st, strictJSONOptions{
			allowUnknown:    false,
			exactStructKeys: true,
		}); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		st.BookID < 0 || st.PageID < 0 ||
		st.Offset < 0 || st.Offset > maxPaginationOffset ||
		st.SearchPage < 0 || st.SearchPage > maxSearchPage ||
		!validPageFilter(st.PageFilter) ||
		utf8.RuneCountInString(st.BookName) > maxBookNameChars || strings.ContainsFunc(st.BookName, isForbiddenSingleLineRune) ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) ||
		utf8.RuneCountInString(st.Name) > maxTitleChars || strings.ContainsFunc(st.Name, isForbiddenSingleLineRune) ||
		utf8.RuneCountInString(st.Markdown) > maxMarkdownChars || strings.ContainsFunc(st.Markdown, isForbiddenMarkdownRune) ||
		utf8.RuneCountInString(st.Search) > maxQueryChars || strings.ContainsFunc(st.Search, isForbiddenSingleLineRune) {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func encodeBoundedState(st pageState) (string, error) {
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return "", errors.New("page draft exceeds page state limit")
	}
	return encoded, nil
}

func encodeStateStrict(st pageState) (string, bool) {
	encoded := ext.EncodeState(st)
	if encoded == "" || len(encoded) > wire.StateMost {
		return "", false
	}
	return encoded, true
}

// encodeState writes the page state within the wire's 16 KB limit. An oversized state first drops page-only draft and
// display fields while keeping navigation identity, then drops optional context, and finally falls back to a clean
// default state, so an oversized or unencodable state never rides on a view or mixes another page's fields.
func encodeState(st pageState) string {
	if encoded, ok := encodeStateStrict(st); ok {
		return encoded
	}
	switch st.Mode {
	case "detail":
		clean := pageState{
			Mode: "detail", BookID: st.BookID, BookName: st.BookName, PageID: st.PageID,
			PageFilter: st.PageFilter, ShowMarkdown: st.ShowMarkdown,
		}
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
		clean.BookName = ""
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
		clean.PageFilter, clean.ShowMarkdown = "", false
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
	case "pages":
		clean := pageState{
			Mode: "pages", BookID: st.BookID, BookName: st.BookName, Offset: st.Offset, PageFilter: st.PageFilter,
		}
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
		clean.BookName = ""
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
		clean.PageFilter, clean.Offset = "", 0
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
	case "search":
		clean := pageState{Mode: "search", Search: st.Search, SearchPage: st.SearchPage}
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
		clean.SearchPage = 1
		if encoded, ok := encodeStateStrict(clean); ok {
			return encoded
		}
	}
	clean := pageState{Mode: st.Mode, BookID: st.BookID, PageID: st.PageID}
	if !validMode(clean.Mode) {
		clean = pageState{}
	}
	if encoded, ok := encodeStateStrict(clean); ok {
		return encoded
	}
	return ext.EncodeState(pageState{})
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a == nil {
		return nil, errors.New("BookStack connector is unavailable")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a == nil {
		return nil, errors.New("BookStack connector is unavailable")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, pageFilterActionPrefix) {
		// Apps before UI version 4 drop Action.Values, so filter buttons carry their status in the action id.
		if st.Mode != "pages" {
			return nil, errors.New("page filter is only available in the page list")
		}
		suffix := strings.TrimPrefix(r.Action, pageFilterActionPrefix)
		if suffix == "" {
			return nil, errors.New("invalid page filter")
		}
		filter, ok := parsePageFilter(suffix)
		if !ok {
			return nil, errors.New("invalid page filter")
		}
		st.PageFilter = filter
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		q := sanitizeSingleLine(r.Values["q"])
		if q == "" {
			st = pageState{}
		} else {
			st = pageState{Mode: "search", Search: clipText(q, maxQueryChars), SearchPage: 1}
		}
	case "more-search":
		if st.Mode != "search" || strings.TrimSpace(st.Search) == "" {
			return nil, errors.New("invalid search state")
		}
		if st.SearchPage < 1 {
			st.SearchPage = 1
		}
		if st.SearchPage < maxViewRecords/50 {
			st.SearchPage++
		}
		st.ShowMarkdown = false
	case "page-filter":
		if st.Mode != "pages" {
			return nil, errors.New("page filter is only available in the page list")
		}
		rawStatus := r.Values["status"]
		if rawStatus == "" {
			return nil, errors.New("invalid page filter")
		}
		filter, ok := parsePageFilter(rawStatus)
		if !ok {
			return nil, errors.New("invalid page filter")
		}
		st.PageFilter = filter
	case "clear-page-filter":
		if st.Mode != "pages" {
			return nil, errors.New("page filter is only available in the page list")
		}
		st.PageFilter = ""
	case "markdown":
		if st.Mode != "detail" || validID(st.PageID) != nil {
			return nil, errors.New("page is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "book":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		c, _, _ := a.snapshot()
		tokenID, tokenSecret := "", ""
		if c != nil {
			tokenID, tokenSecret = c.tokenID, c.tokenSecret
		}
		name := redactSecrets(r.Values["name"], tokenID, tokenSecret)
		if err != nil || id <= 0 || name == "" || utf8.RuneCountInString(name) > maxBookNameChars {
			return nil, errors.New("invalid book")
		}
		st = pageState{Mode: "pages", BookID: id, BookName: name}
	case "books":
		st = pageState{}
	case "more":
		if st.Mode != "" && st.Mode != "pages" {
			return nil, errors.New("invalid list state")
		}
		if st.Offset <= maxPaginationOffset-50 && st.Offset < maxViewRecords-50 {
			st.Offset += 50
		}
		st.ShowMarkdown = false
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid page ID")
		}
		st.Mode, st.PageID, st.DraftID, st.Name, st.Markdown = "detail", id, "", "", ""
		st.ShowMarkdown = false
	case "create":
		if st.BookID <= 0 {
			return nil, errors.New("invalid book")
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", BookID: st.BookID, BookName: st.BookName, Offset: st.Offset, PageFilter: st.PageFilter, DraftID: randomID()}
		} else {
			st.Mode = "create"
		}
	case "edit":
		if st.PageID <= 0 {
			return nil, errors.New("invalid page ID")
		}
		st.Mode = "edit"
		st.ShowMarkdown = false
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		switch {
		case st.BookID > 0:
			st.Mode = "pages"
		case st.Search != "":
			st.Mode = "search"
			st.PageFilter = ""
		default:
			st.Mode = ""
			st.PageFilter = ""
		}
		st.PageID, st.DraftID, st.Name, st.Markdown = 0, "", "", ""
		st.ShowMarkdown = false
	case "review-create":
		if st.Mode != "create" && st.Mode != "review-create" {
			return nil, errors.New("invalid create state")
		}
		in := createArgs{BookID: st.BookID, Name: r.Values["name"], Markdown: r.Values["markdown"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Markdown, st.Mode = in.Name, in.Markdown, "review-create"
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		if _, err := encodeBoundedState(st); err != nil {
			return nil, err
		}
	case "review-edit":
		if st.Mode != "edit" && st.Mode != "review-edit" {
			return nil, errors.New("invalid edit state")
		}
		in := updateArgs{PageID: st.PageID, Name: r.Values["name"], Markdown: r.Values["markdown"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Markdown, st.Mode = in.Name, in.Markdown, "review-edit"
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		if _, err := encodeBoundedState(st); err != nil {
			return nil, err
		}
	case "confirm-create":
		if st.Mode != "review-create" {
			return nil, errors.New("review the page before saving")
		}
		if !validDraftID(st.DraftID) {
			return nil, errors.New("missing draft ID")
		}
		raw, err := json.Marshal(createArgs{BookID: st.BookID, Name: st.Name, Markdown: st.Markdown})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "bookstack_create_page", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "confirm-edit":
		if st.Mode != "review-edit" {
			return nil, errors.New("review the page before saving")
		}
		if !validDraftID(st.DraftID) {
			return nil, errors.New("missing draft ID")
		}
		raw, err := json.Marshal(updateArgs{PageID: st.PageID, Name: st.Name, Markdown: st.Markdown})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-edit:"+st.DraftID, "bookstack_update_page", raw)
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

const maxViewRecords = 250

// collectBatches accumulates a whole UI view through the current batch, capped so extra actions fit the view limit.
func collectBatches[T any](ctx context.Context, start, current, step int, fetch func(int) (listPage[T], error)) ([]T, bool, error) {
	if step <= 0 {
		return nil, false, errors.New("invalid batch step")
	}
	var out []T
	last := 0
	for pos := start; pos <= current && len(out) < maxViewRecords; pos += step {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		page, err := fetch(pos)
		if err != nil {
			return nil, false, err
		}
		last = len(page.Data)
		out = append(out, page.Data...)
		if last < 50 {
			break
		}
		if pos > current-step {
			break
		}
	}
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
	}
	return out, last == 50 && len(out) < maxViewRecords, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if a == nil || r == nil {
		return nil, errors.New("invalid page request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig)}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" || st.Mode == "edit" || st.Mode == "review-edit" {
		return a.editorView(r, st)
	}
	if st.Mode == "search" {
		return a.searchView(ctx, c, r, st)
	}
	if st.Mode == "detail" {
		if err := validID(st.PageID); err != nil {
			return nil, err
		}
		item, err := c.page(ctx, st.PageID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		text := item.Markdown
		if text == "" {
			text, err = c.pageText(ctx, st.PageID)
			a.record(c, err)
			if err != nil {
				return nil, err
			}
		}
		item.URL = pageLink(c.base, st.PageID)
		st.DraftID, st.Name, st.Markdown = "", "", ""
		return detailViewWithTokens(r, st, item, text, c.tokenID, c.tokenSecret), nil
	}
	if st.Mode == "pages" {
		if err := validID(st.BookID); err != nil {
			return nil, err
		}
		if err := validOffset(st.Offset); err != nil {
			return nil, err
		}
		if !validPageFilter(st.PageFilter) {
			return nil, errors.New("invalid page state")
		}
		st.DraftID, st.Name, st.Markdown = "", "", ""
		st.ShowMarkdown = false
		st.BookName = redactSecrets(sanitizeSingleLine(st.BookName), c.tokenID, c.tokenSecret)
		stateStr := encodeState(st)
		items, more, err := collectBatches(ctx, st.Offset%50, st.Offset, 50, func(offset int) (listPage[page], error) {
			return c.pages(ctx, st.BookID, offset)
		})
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{}
		seen := map[int64]bool{}
		matched := 0
		for _, item := range items {
			name := clipText(redactSecrets(sanitizeSingleLine(item.Name), c.tokenID, c.tokenSecret), 1800)
			if item.ID <= 0 || name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if st.PageFilter == "published" && item.Draft {
				continue
			}
			if st.PageFilter == "draft" && !item.Draft {
				continue
			}
			section.Items = append(section.Items, wire.Component{
				Type: wire.ComponentRow, Key: "page-" + fmt.Sprint(item.ID),
				Title: name, Subtitle: clipText(redactSecrets(sanitizeSingleLine(item.UpdatedAt), c.tokenID, c.tokenSecret), 100),
				Action: &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}},
			})
			matched++
		}
		section.Title = fmt.Sprintf(t.pages, matched)
		if matched == 0 {
			emptyTitle := t.noPages
			if st.PageFilter != "" {
				emptyTitle = t.noFilteredPages
			}
			section.Items = append(section.Items, emptyComponent(r, emptyTitle))
		}
		if more {
			currentState := st
			nextState := currentState
			nextState.Offset = st.Offset + 50
			if curRaw, okCur := encodeStateStrict(currentState); okCur {
				if _, okNext := encodeStateStrict(nextState); okNext {
					stateStr = curRaw
					section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
				}
			}
		}
		bookName := clipText(st.BookName, maxBookNameChars)
		createPush, err := encodeBoundedState(pageState{Mode: "create", BookID: st.BookID, BookName: bookName, Offset: st.Offset, PageFilter: st.PageFilter, DraftID: randomID()})
		if err != nil {
			return nil, err
		}
		filterSection := pageFilterSection(r, t, st.PageFilter, matched)
		v := &wire.View{Title: clipText(bookName, 1800), State: stateStr, Sections: []wire.Section{section, filterSection, {Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: createPush}}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "books"}},
		}}}}
		return v, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid knowledge view")
	}
	if err := validOffset(st.Offset); err != nil {
		return nil, err
	}
	st.DraftID, st.Name, st.Markdown = "", "", ""
	st.PageFilter, st.ShowMarkdown = "", false
	stateStr := encodeState(st)
	items, more, err := collectBatches(ctx, st.Offset%50, st.Offset, 50, func(offset int) (listPage[book], error) {
		return c.books(ctx, offset)
	})
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{Title: t.books}
	seenBooks := map[int64]bool{}
	for _, item := range items {
		cleanName := redactSecrets(sanitizeSingleLine(item.Name), c.tokenID, c.tokenSecret)
		if item.ID <= 0 || cleanName == "" || seenBooks[item.ID] {
			continue
		}
		seenBooks[item.ID] = true
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentRow, Key: "book-" + fmt.Sprint(item.ID),
			Title: clipText(cleanName, 1800), Subtitle: clipText(redactSecrets(sanitizeSingleLine(item.Description), c.tokenID, c.tokenSecret), 500),
			Action: &wire.Action{ID: "book", Values: map[string]string{"id": fmt.Sprint(item.ID), "name": clipText(cleanName, maxBookNameChars)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, emptyComponent(r, t.noBooks))
	}
	if more {
		currentState := st
		nextState := currentState
		nextState.Offset = st.Offset + 50
		if curRaw, okCur := encodeStateStrict(currentState); okCur {
			if _, okNext := encodeStateStrict(nextState); okNext {
				stateStr = curRaw
				section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
			}
		}
	}
	v := &wire.View{Title: t.knowledge, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: clipText(sanitizeSingleLine(st.Search), maxQueryChars), Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section}}
	return v, nil
}

func (a *app) searchView(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	if err := validSearchQuery(st.Search); err != nil {
		return nil, err
	}
	if st.SearchPage < 1 {
		st.SearchPage = 1
	}
	if err := validSearchPage(st.SearchPage); err != nil {
		return nil, err
	}
	st.DraftID, st.Name, st.Markdown = "", "", ""
	st.PageFilter, st.ShowMarkdown = "", false
	stateStr := encodeState(st)
	items, more, err := collectBatches(ctx, 1, st.SearchPage, 1, func(pageNumber int) (listPage[searchResult], error) {
		return c.search(ctx, st.Search, pageNumber)
	})
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{}
	seen := map[string]bool{}
	for _, item := range items {
		cleanName := clipText(redactSecrets(sanitizeSingleLine(item.Name), c.tokenID, c.tokenSecret), 1800)
		if item.ID <= 0 || cleanName == "" {
			continue
		}
		cleanType := redactSecrets(sanitizeSingleLine(item.Type), c.tokenID, c.tokenSecret)
		dedupKey := cleanType + ":" + fmt.Sprint(item.ID)
		if seen[dedupKey] {
			continue
		}
		seen[dedupKey] = true
		key := boundedKey(cleanType+"-", fmt.Sprint(item.ID))
		row := wire.Component{Type: wire.ComponentRow, Key: key, Title: cleanName, Subtitle: clipText(cleanType, 200)}
		if item.Type == "page" {
			row.Action = &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}}
		} else if link := safeLinkForBase(c.base, item.URL, c.tokenID, c.tokenSecret); link != "" {
			row = wire.Component{Type: wire.ComponentLink, Key: key, Title: cleanName, URL: link}
		}
		section.Items = append(section.Items, row)
	}
	section.Title = fmt.Sprintf(t.pages, len(section.Items))
	if len(section.Items) == 0 {
		section.Items = append(section.Items, emptyComponent(r, t.noPages))
	}
	if more {
		currentState := st
		nextState := currentState
		nextState.SearchPage = st.SearchPage + 1
		if curRaw, okCur := encodeStateStrict(currentState); okCur {
			if _, okNext := encodeStateStrict(nextState); okNext {
				stateStr = curRaw
				section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more-search"}}
			}
		}
	}
	return &wire.View{Title: t.search, State: stateStr, Search: &wire.Search{Placeholder: t.search, Value: clipText(sanitizeSingleLine(st.Search), maxQueryChars), Action: wire.Action{ID: "search"}}, Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "books"}}}}}}, nil
}

func (a *app) editorView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
	if st.Mode == "review-create" || st.Mode == "review-edit" {
		action := "confirm-create"
		if st.Mode == "review-create" {
			if err := (createArgs{BookID: st.BookID, Name: st.Name, Markdown: st.Markdown}).validate(); err != nil {
				return nil, err
			}
		} else {
			action = "confirm-edit"
			if err := (updateArgs{PageID: st.PageID, Name: st.Name, Markdown: st.Markdown}).validate(); err != nil {
				return nil, err
			}
		}
		var items []wire.Component
		cleanName := clipText(sanitizeSingleLine(st.Name), 1800)
		if cleanName != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: cleanName})
		}
		items = append(items, textComponents(sanitizeMultiline(st.Markdown))...)
		confirm := t.save
		if cleanName != "" {
			confirm = clipText(t.save+"\n"+cleanName, wire.StringMost)
		}
		backAction := "create"
		if st.Mode == "review-edit" {
			backAction = "edit"
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: action, Confirm: confirm}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: backAction}})
		return &wire.View{Title: t.review, State: stateStr, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
	}
	if st.Mode == "create" {
		if err := validID(st.BookID); err != nil {
			return nil, err
		}
	} else if st.Mode == "edit" {
		if err := validID(st.PageID); err != nil {
			return nil, err
		}
	}
	action, title := "review-create", t.create
	if st.Mode == "edit" {
		action, title = "review-edit", t.edit
	}
	return &wire.View{Title: title, State: stateStr, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "markdown", Label: t.content, Value: clipText(st.Markdown, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

// buildMarkdownExport renders the page title, a safe https link and the document body as copyable Markdown. All fields
// are credential-redacted while keeping line breaks, then cleaned of controls and BiDi overrides, and the body is
// included only on whole-line boundaries within the 2000-character and 2000-byte limits.
func buildMarkdownExport(item page, body string, t *texts, tokenID, tokenSecret string) markdownExport {
	title := strings.TrimSpace(redactSecrets(sanitizeSingleLine(item.Name), tokenID, tokenSecret))
	if title == "" {
		title = fmt.Sprintf("%s #%d", t.page, item.ID)
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	if link := safeLink(item.URL, tokenID, tokenSecret); link != "" && len(link) <= maxMarkdownURLBytes {
		if b.Len()+len(link)+2 <= maxMarkdownBytes && utf8.RuneCountInString(b.String())+utf8.RuneCountInString(link)+2 <= maxMarkdownRunes {
			b.WriteString(link)
			b.WriteString("\n\n")
		}
	}
	cleanBody := strings.Trim(cleanMultilineRedacted(body, tokenID, tokenSecret), "\n")
	if strings.TrimSpace(cleanBody) == "" {
		return markdownExport{Text: strings.TrimRight(b.String(), "\n"), HasContent: false}
	}
	lines := strings.Split(cleanBody, "\n")
	shown := 0
	for _, line := range lines {
		piece := line + "\n"
		if b.Len()+len(piece) > maxMarkdownBytes || utf8.RuneCountInString(b.String())+utf8.RuneCountInString(piece) > maxMarkdownRunes {
			break
		}
		b.WriteString(piece)
		shown++
	}
	return markdownExport{
		Text:       b.String(),
		Shown:      shown,
		Total:      len(lines),
		Truncated:  shown < len(lines),
		HasContent: true,
	}
}

func detailView(r *ext.UIRequest, st pageState, item page, text string) *wire.View {
	return detailViewWithTokens(r, st, item, text, "", "")
}

func detailViewWithTokens(r *ext.UIRequest, st pageState, item page, text string, tokenID, tokenSecret string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	md := buildMarkdownExport(item, text, t, tokenID, tokenSecret)
	viewState := st
	viewState.DraftID, viewState.Name, viewState.Markdown = "", "", ""
	viewState.BookName = clipText(redactSecrets(sanitizeSingleLine(viewState.BookName), tokenID, tokenSecret), maxBookNameChars)
	if !md.HasContent {
		viewState.ShowMarkdown = false
	}
	var items []wire.Component
	if updated := clipText(redactSecrets(sanitizeSingleLine(item.UpdatedAt), tokenID, tokenSecret), 100); updated != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: updated})
	}
	if link := safeLink(item.URL, tokenID, tokenSecret); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	cleanMarkdown := cleanMultilineRedacted(item.Markdown, tokenID, tokenSecret)
	if cleanMarkdown != "" && utf8.RuneCountInString(cleanMarkdown) <= 10000 {
		bookID := st.BookID
		if bookID == 0 && st.Search == "" {
			bookID = item.BookID
		}
		pushState := ext.EncodeState(pageState{
			Mode: "edit", BookID: bookID, BookName: clipText(redactSecrets(sanitizeSingleLine(st.BookName), tokenID, tokenSecret), maxBookNameChars),
			Offset: st.Offset, Search: clipText(sanitizeSingleLine(st.Search), maxQueryChars), SearchPage: st.SearchPage,
			PageFilter: viewState.PageFilter,
			PageID:     item.ID, Name: clipText(redactSecrets(sanitizeSingleLine(item.Name), tokenID, tokenSecret), maxTitleChars),
			Markdown: cleanMarkdown, DraftID: randomID(),
		})
		if len(pushState) <= wire.StateMost {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: pushState}}})
		}
	} else if item.Markdown == "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: t.noMarkdown, Style: wire.TextStyleSecondary})
	}
	if md.HasContent {
		mdTitle := t.showMarkdown
		if viewState.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(redactSecrets(sanitizeSingleLine(item.Name), tokenID, tokenSecret), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	v := &wire.View{Title: title, State: encodeState(viewState), Sections: []wire.Section{{Title: t.page, Items: items}}}
	cleanText := cleanMultilineRedacted(text, tokenID, tokenSecret)
	if strings.TrimSpace(cleanText) != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: textComponents(clipText(cleanText, 60000))})
	} else {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: []wire.Component{emptyComponent(r, t.noContent)}})
	}
	if viewState.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	return v
}

// pageFilterSection draws the All / Published / Draft status filter for the current page list. On UI version 2 and
// newer it uses one segmented control when every option title fits the 12-character limit; older apps and long labels
// get buttons whose action ids carry the status for apps before UI version 4 that drop Action.Values.
func pageFilterSection(r *ext.UIRequest, t *texts, active string, matched int) wire.Section {
	sec := wire.Section{Title: t.statusFilter}
	activeTitle := t.allPages
	switch active {
	case "published":
		activeTitle = t.publishedPages
	case "draft":
		activeTitle = t.draftPages
	}
	sec.Items = append(sec.Items, wire.Component{
		Type: wire.ComponentText, Style: wire.TextStyleSecondary,
		Text: clipText(fmt.Sprintf(t.activePageFilter, activeTitle, matched), 1800),
	})
	type option struct{ value, title string }
	options := []option{
		{pageFilterAllValue, t.allPages},
		{"published", t.publishedPages},
		{"draft", t.draftPages},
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
		activeValue := pageFilterAllValue
		if active == "published" || active == "draft" {
			activeValue = active
		}
		choices := make([]wire.Choice, 0, len(options))
		for _, opt := range options {
			choices = append(choices, wire.Choice{Value: opt.value, Title: opt.title})
		}
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentSegmented, Name: "status", Choices: choices, Value: activeValue,
			Action: &wire.Action{ID: "page-filter"},
		})
	} else {
		for _, opt := range options {
			suffix := opt.value
			if suffix == pageFilterAllValue {
				suffix = "all"
			}
			sec.Items = append(sec.Items, wire.Component{
				Type: wire.ComponentButton, Title: opt.title,
				Action: &wire.Action{ID: pageFilterActionPrefix + suffix, Values: map[string]string{"status": suffix}},
			})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentButton, Title: t.clearPageFilter,
			Action: &wire.Action{ID: "clear-page-filter"},
		})
	}
	return sec
}

func emptyComponent(r *ext.UIRequest, title string) wire.Component {
	if r != nil && r.UIVersion >= minEmptyUIVersion {
		return wire.Component{Type: wire.ComponentEmpty, Title: clipText(title, 1800)}
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(title, 1800), Style: wire.TextStyleSecondary}
}

func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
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
