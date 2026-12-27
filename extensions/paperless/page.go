package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode       string `json:"m,omitempty"`
	Query      string `json:"q,omitempty"`
	Page       int    `json:"p,omitempty"`
	DocumentID int64  `json:"i,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if r.State == "" {
		return pageState{}, nil
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := decodeStrictObject([]byte(r.State), &st, wire.StateMost, false); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Page < 0 || st.Page > maxPageNumber || st.DocumentID < 0 || validQuery(st.Query) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "tags", "correspondents":
	case "detail":
		if st.DocumentID <= 0 {
			return pageState{}, errors.New("invalid page state")
		}
	default:
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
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
	switch r.Action {
	case "search":
		st = pageState{Query: clipText(sanitizeSingleLine(r.Values["q"]), maxQueryChars), Page: 1}
	case "more":
		pageNum, err := strconv.Atoi(r.Values["page"])
		if err != nil || pageNum < 2 || pageNum > maxPageNumber {
			return nil, errors.New("invalid next page")
		}
		st.Mode, st.DocumentID, st.Page = "", 0, pageNum
	case "detail":
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid document ID")
		}
		st.Mode, st.DocumentID = "detail", id
	case "back":
		st.Mode, st.DocumentID = "", 0
	case "lookup":
		if r.Values["kind"] != "tags" && r.Values["kind"] != "correspondents" {
			return nil, errors.New("invalid lookup")
		}
		st = pageState{Mode: r.Values["kind"]}
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

const (
	// maxViewRecords is half the SDK's component limit: a document can render a row and a search highlight line.
	maxViewRecords  = 125
	maxViewLookup   = 250
	maxViewItems    = 250
	maxOCRItems     = 180
	maxCollectPages = 20
)

// collectDocuments reads page 1 through the current page (continuing past pages whose items were all filtered out when
// nothing has been collected yet) so that Load more answers the whole list, longer. It stops at an empty server result,
// the end of pagination, maxViewRecords, or maxCollectPages to keep the view and network work bounded, and reports
// whether another page can be loaded (HasMore, NextPage) and the total Paperless-ngx count (Count) as of the last page
// read.
func collectDocuments(ctx context.Context, c *client, query string, current int) (documentPage, error) {
	var out documentPage
	seen := map[int64]bool{}
	fetched := 0
	for pageNumber := 1; (pageNumber <= current || len(out.Items) == 0) && len(out.Items) < maxViewRecords && fetched < maxCollectPages; {
		fetched++
		batch, err := c.documents(ctx, query, pageNumber)
		if err != nil {
			return documentPage{}, err
		}
		for _, item := range batch.Items {
			if item.ID <= 0 || sanitizeSingleLine(item.Title) == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			out.Items = append(out.Items, item)
		}
		out.Count, out.HasMore, out.NextPage = batch.Count, batch.HasMore, batch.NextPage
		if !batch.HasMore || len(batch.Items) == 0 {
			if len(batch.Items) == 0 {
				out.HasMore = false
				out.NextPage = 0
			}
			break
		}
		pageNumber = batch.NextPage
	}
	if len(out.Items) > maxViewRecords {
		out.Items = out.Items[:maxViewRecords]
	}
	if len(out.Items) >= maxViewRecords || fetched >= maxCollectPages {
		out.HasMore = false
		out.NextPage = 0
	}
	return out, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c, gen := a.snapshot()
	if c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "detail" {
		item, err := c.document(ctx, st.DocumentID)
		a.recordDocument(ctx, gen, err)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item, c.originalURL(item.ID)), nil
	}
	if st.Mode == "tags" || st.Mode == "correspondents" {
		page, err := c.named(ctx, st.Mode, 1)
		a.record(ctx, gen, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.lookup(st.Mode)}
		for _, item := range page.Items {
			name := sanitizeSingleLine(item.Name)
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf("%s · %d", name, max(0, item.DocumentCount)), 1800)})
		}
		section.Items = capComponents(section.Items, maxViewLookup)
		if len(section.Items) == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noLookup})
		}
		return &wire.View{Title: t.lookup(st.Mode), State: ext.EncodeState(st), Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}}}}, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid document view")
	}
	if st.Page == 0 {
		st.Page = 1
	}
	if st.Page < 1 || st.Page > maxPageNumber {
		return nil, errors.New("invalid page number")
	}
	st.Query = clipText(sanitizeSingleLine(st.Query), maxQueryChars)
	page, err := collectDocuments(ctx, c, st.Query, st.Page)
	a.record(ctx, gen, err)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.documents, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: fmt.Sprintf(t.results, max(0, page.Count))}
	seen := make(map[int64]bool, len(page.Items))
	for _, item := range page.Items {
		title := sanitizeSingleLine(item.Title)
		if item.ID <= 0 || title == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		created := sanitizeSingleLine(item.Created)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      fmt.Sprintf("document-%d", item.ID),
			Title:    clipText(title, 1800),
			Subtitle: clipText(fmt.Sprintf("%s · %d %s", created, max(0, item.PageCount), t.pages), 1800),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": fmt.Sprint(item.ID)}},
		})
		if hl := plainText(item.SearchHit.Highlights); hl != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(hl, 1800), Style: wire.TextStyleSecondary})
		}
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noDocuments})
	}
	if page.HasMore {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"page": fmt.Sprint(page.NextPage)}}}
	}
	v.Sections = []wire.Section{section, {Items: []wire.Component{
		{Type: wire.ComponentButton, Title: t.tags, Action: &wire.Action{ID: "lookup", Values: map[string]string{"kind": "tags"}, Push: &wire.Push{Title: t.tags, State: ext.EncodeState(pageState{Mode: "tags"})}}},
		{Type: wire.ComponentButton, Title: t.correspondents, Action: &wire.Action{ID: "lookup", Values: map[string]string{"kind": "correspondents"}, Push: &wire.Push{Title: t.correspondents, State: ext.EncodeState(pageState{Mode: "correspondents"})}}},
	}}}
	return v, nil
}

func detailView(r *ext.UIRequest, st pageState, item document, originalURL string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	created := sanitizeSingleLine(item.Created)
	origName := sanitizeSingleLine(item.OriginalFileName)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(fmt.Sprintf("%s · %d %s · %s", created, max(0, item.PageCount), t.pages, origName), 1800)}}
	if originalURL != "" && wire.CheckHTTPS(originalURL, "link") == nil {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.download, URL: originalURL})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(sanitizeSingleLine(item.Title), 1800), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.documents, Items: items}}}
	used := len(items)
	ocr := capComponents(textComponents(clipText(sanitizeMultiline(item.Content), 50000)), maxOCRItems)
	used += len(ocr)
	v.Sections = append(v.Sections, wire.Section{Title: t.ocr, Items: ocr})
	if len(item.Notes) > 0 {
		section := wire.Section{Title: t.notes}
		for _, n := range item.Notes {
			cleanNote := sanitizeMultiline(n.Note)
			if strings.TrimSpace(cleanNote) != "" {
				cleanUser := sanitizeSingleLine(n.User.Username)
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(cleanUser+": "+cleanNote, 1800)})
			}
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

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 220 {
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
