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
	Mode       string `json:"m,omitempty"`
	BookID     int64  `json:"b,omitempty"`
	BookName   string `json:"n,omitempty"`
	PageID     int64  `json:"i,omitempty"`
	Offset     int    `json:"o,omitempty"`
	Search     string `json:"q,omitempty"`
	SearchPage int    `json:"s,omitempty"`
	DraftID    string `json:"d,omitempty"`
	Name       string `json:"a,omitempty"`
	Markdown   string `json:"c,omitempty"`
}

// maxBookNameChars is the longest book name BookStack accepts; the page checks the name of a book it opens and keeps in
// its state against it.
const maxBookNameChars = 255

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
	case "book":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		name := sanitizeSingleLine(r.Values["name"])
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
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid page ID")
		}
		st.Mode, st.PageID, st.DraftID, st.Name, st.Markdown = "detail", id, "", "", ""
	case "create":
		if st.BookID <= 0 {
			return nil, errors.New("invalid book")
		}
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", BookID: st.BookID, BookName: st.BookName, DraftID: randomID()}
		} else {
			st.Mode = "create"
		}
	case "edit":
		if st.PageID <= 0 {
			return nil, errors.New("invalid page ID")
		}
		st.Mode = "edit"
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		switch {
		case st.BookID > 0:
			st.Mode = "pages"
		case st.Search != "":
			st.Mode = "search"
		default:
			st.Mode = ""
		}
		st.PageID, st.DraftID, st.Name, st.Markdown = 0, "", "", ""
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
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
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
		if _, err := encodeBoundedState(st); err != nil {
			return nil, err
		}
		return detailView(r, st, item, text), nil
	}
	if st.Mode == "pages" {
		if err := validID(st.BookID); err != nil {
			return nil, err
		}
		if err := validOffset(st.Offset); err != nil {
			return nil, err
		}
		st.DraftID, st.Name, st.Markdown = "", "", ""
		stateStr, err := encodeBoundedState(st)
		if err != nil {
			return nil, err
		}
		items, more, err := collectBatches(ctx, st.Offset%50, st.Offset, 50, func(offset int) (listPage[page], error) {
			return c.pages(ctx, st.BookID, offset)
		})
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{}
		seen := map[int64]bool{}
		for _, item := range items {
			name := clipText(sanitizeSingleLine(item.Name), 1800)
			if item.ID <= 0 || name == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			section.Items = append(section.Items, wire.Component{
				Type: wire.ComponentRow, Key: "page-" + fmt.Sprint(item.ID),
				Title: name, Subtitle: clipText(sanitizeSingleLine(item.UpdatedAt), 100),
				Action: &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}},
			})
		}
		section.Title = fmt.Sprintf(t.pages, len(section.Items))
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPages})
		}
		if more {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
		bookName := clipText(sanitizeSingleLine(st.BookName), maxBookNameChars)
		createPush, err := encodeBoundedState(pageState{Mode: "create", BookID: st.BookID, BookName: bookName, DraftID: randomID()})
		if err != nil {
			return nil, err
		}
		v := &wire.View{Title: clipText(bookName, 1800), State: stateStr, Sections: []wire.Section{section, {Items: []wire.Component{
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
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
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
		cleanName := sanitizeSingleLine(item.Name)
		if item.ID <= 0 || cleanName == "" || seenBooks[item.ID] {
			continue
		}
		seenBooks[item.ID] = true
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentRow, Key: "book-" + fmt.Sprint(item.ID),
			Title: clipText(cleanName, 1800), Subtitle: clipText(sanitizeSingleLine(item.Description), 500),
			Action: &wire.Action{ID: "book", Values: map[string]string{"id": fmt.Sprint(item.ID), "name": clipText(cleanName, maxBookNameChars)}},
		})
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noBooks})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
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
	stateStr, err := encodeBoundedState(st)
	if err != nil {
		return nil, err
	}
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
		cleanName := clipText(sanitizeSingleLine(item.Name), 1800)
		if item.ID <= 0 || cleanName == "" {
			continue
		}
		cleanType := sanitizeSingleLine(item.Type)
		dedupKey := cleanType + ":" + fmt.Sprint(item.ID)
		if seen[dedupKey] {
			continue
		}
		seen[dedupKey] = true
		key := boundedKey(cleanType+"-", fmt.Sprint(item.ID))
		row := wire.Component{Type: wire.ComponentRow, Key: key, Title: cleanName, Subtitle: clipText(cleanType, 200)}
		if item.Type == "page" {
			row.Action = &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}}
		} else if link := safePageLinkForBase(c.base, item.URL); link != "" {
			row = wire.Component{Type: wire.ComponentLink, Key: key, Title: cleanName, URL: link}
		}
		section.Items = append(section.Items, row)
	}
	section.Title = fmt.Sprintf(t.pages, len(section.Items))
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noPages})
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more-search"}}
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

func detailView(r *ext.UIRequest, st pageState, item page, text string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	var items []wire.Component
	if updated := clipText(sanitizeSingleLine(item.UpdatedAt), 100); updated != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: updated})
	}
	if link := safePageLink(item.URL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	cleanMarkdown := sanitizeMultiline(item.Markdown)
	if cleanMarkdown != "" && utf8.RuneCountInString(cleanMarkdown) <= 10000 {
		bookID := st.BookID
		if bookID == 0 && st.Search == "" {
			bookID = item.BookID
		}
		pushState := ext.EncodeState(pageState{
			Mode: "edit", BookID: bookID, BookName: clipText(sanitizeSingleLine(st.BookName), maxBookNameChars),
			Search: clipText(sanitizeSingleLine(st.Search), maxQueryChars), SearchPage: st.SearchPage,
			PageID: item.ID, Name: clipText(sanitizeSingleLine(item.Name), maxTitleChars),
			Markdown: cleanMarkdown, DraftID: randomID(),
		})
		if len(pushState) <= wire.StateMost {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: pushState}}})
		}
	} else if item.Markdown == "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: t.noMarkdown, Style: wire.TextStyleSecondary})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(sanitizeSingleLine(item.Name), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	viewState := st
	viewState.DraftID, viewState.Name, viewState.Markdown = "", "", ""
	v := &wire.View{Title: title, State: ext.EncodeState(viewState), Sections: []wire.Section{{Title: t.page, Items: items}}}
	cleanText := sanitizeMultiline(text)
	if cleanText != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: textComponents(clipText(cleanText, 60000))})
	} else {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary}}})
	}
	return v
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
