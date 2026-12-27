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
	Mode    string `json:"m,omitempty"`
	Query   string `json:"q,omitempty"`
	Page    int    `json:"p,omitempty"`
	Slug    string `json:"s,omitempty"`
	DraftID string `json:"d,omitempty"`
	URL     string `json:"u,omitempty"`
}

var allowedModes = map[string]struct{}{
	"":              {},
	"import":        {},
	"review-import": {},
	"detail":        {},
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Page < 0 || st.Page > maxViewPages ||
		len([]rune(st.Query)) > maxQueryChars || !utf8.ValidString(st.Query) || hasControlOrBiDi(st.Query) ||
		len(st.Slug) > 260 || (st.Slug != "" && !validRecipeSlug(st.Slug)) ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) ||
		len(st.URL) > 2100 || !utf8.ValidString(st.URL) || (st.URL != "" && hasControlOrBiDi(st.URL)) {
		return pageState{}, errors.New("invalid page state")
	}
	if _, ok := allowedModes[st.Mode]; !ok {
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
		q := r.Values["q"]
		if !utf8.ValidString(q) || hasControlOrBiDi(q) {
			return nil, errors.New("invalid search query")
		}
		st.Query, st.Page = strings.TrimSpace(clipText(q, maxQueryChars)), 1
	case "more":
		st.Page, err = strconv.Atoi(r.Values["page"])
		if err != nil || st.Page < 2 || st.Page > maxViewPages {
			return nil, errors.New("invalid next page")
		}
	case "detail":
		if !validRecipeSlug(r.Values["slug"]) {
			return nil, errors.New("invalid recipe slug")
		}
		st.Mode, st.Slug = "detail", r.Values["slug"]
	case "back":
		st.Mode, st.Slug, st.DraftID, st.URL = "", "", "", ""
	case "import":
		if st.Mode == "review-import" {
			st.Mode = "import"
		} else {
			st = pageState{Mode: "import", DraftID: randomID()}
		}
	case "review-import":
		st.URL, err = publicImportURL(r.Values["url"])
		if err != nil {
			return nil, err
		}
		st.Mode = "review-import"
	case "confirm-import":
		clean, err := publicImportURL(st.URL)
		if err != nil || st.Mode != "review-import" || !validDraftID(st.DraftID) {
			return nil, errors.New("a valid reviewed import URL and draft are required")
		}
		raw, _ := json.Marshal(map[string]string{"url": clean})
		out, err := a.doAction(ctx, "ui-import:"+st.DraftID, "mealie_import_recipe", raw)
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

const (
	maxViewRecords      = 250
	maxViewItems        = 250
	maxDescriptionItems = 80
	maxIngredientItems  = 100
	recipesPerPage      = 30
	maxViewPages        = (maxViewRecords + recipesPerPage - 1) / recipesPerPage
)

// recipeList is the collected view of pages 1..current plus whether the hard
// caps or an early stop hid recipes the server still reports.
type recipeList struct {
	page      recipePage
	more      bool
	truncated bool
}

// collectRecipes reads page 1 through the current page so that Load more answers the whole list. The page it returns
// holds every recipe read and the paging fields of the last page. It stops at maxViewRecords and maxViewPages, and
// early-stops on an empty or fully repeated page, reporting whether another page can be loaded.
func (a *app) collectRecipes(ctx context.Context, c *client, query string, current int) (recipeList, error) {
	var out recipePage
	seen := map[string]bool{}
	fetched := 0
	stoppedEarly := false
	for pageNumber := 1; pageNumber <= current && pageNumber <= maxViewPages && len(out.Items) < maxViewRecords; pageNumber++ {
		batch, err := c.recipes(ctx, query, pageNumber)
		if err != nil {
			return recipeList{}, err
		}
		fetched = pageNumber
		out.Page, out.PerPage, out.Total, out.TotalPages = batch.Page, batch.PerPage, batch.Total, batch.TotalPages
		if len(batch.Items) == 0 {
			stoppedEarly = true
			break
		}
		added := 0
		for _, item := range batch.Items {
			if item.Slug != "" && seen[item.Slug] {
				continue
			}
			if item.Slug != "" {
				seen[item.Slug] = true
			}
			out.Items = append(out.Items, item)
			added++
		}
		if batch.Page >= batch.TotalPages {
			break
		}
		if added == 0 {
			stoppedEarly = true
			break
		}
	}
	truncated := false
	if len(out.Items) > maxViewRecords {
		out.Items = out.Items[:maxViewRecords]
		truncated = true
	}
	serverHasMore := out.Page < out.TotalPages
	if serverHasMore && (stoppedEarly || fetched >= maxViewPages || len(out.Items) >= maxViewRecords) {
		truncated = true
	}
	more := !stoppedEarly && fetched < maxViewPages && len(out.Items) < maxViewRecords && serverHasMore
	return recipeList{page: out, more: more, truncated: truncated}, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _, _, gen := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "import" || st.Mode == "review-import" {
		return importView(r, st), nil
	}
	if st.Mode == "detail" {
		item, err := c.recipe(ctx, st.Slug)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		return detailView(r, st, item), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid recipe view")
	}
	if st.Page == 0 {
		st.Page = 1
	}
	pageList, err := a.collectRecipes(ctx, c, st.Query, st.Page)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	page := pageList.page
	v := &wire.View{Title: t.recipes, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	section := wire.Section{}
	seen := make(map[string]bool, len(page.Items))
	shown := 0
	for _, item := range page.Items {
		if !validRecipeSlug(item.Slug) || item.Name == "" || seen[item.Slug] {
			continue
		}
		seen[item.Slug] = true
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: boundedKey("recipe-", item.Slug), Title: clipText(item.Name, 1800), Subtitle: clipText(fmt.Sprintf("%s · %g %s", item.TotalTime, item.RecipeServings, t.servings), 1800), Action: &wire.Action{ID: "detail", Values: map[string]string{"slug": item.Slug}}})
		shown++
	}
	section.Title = fmt.Sprintf(t.results, shown)
	if pageList.truncated {
		if shown > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			section.Footer = clipText(t.listTruncatedEmpty, 1800)
		}
	}
	if shown == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noRecipes})
	}
	if pageList.more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"page": fmt.Sprint(page.Page + 1)}}}
	}
	v.Sections = []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.importRecipe, Action: &wire.Action{ID: "import", Push: &wire.Push{Title: t.importRecipe, State: ext.EncodeState(pageState{Mode: "import", DraftID: randomID()})}}}}}}
	return v, nil
}

// boundedKey returns prefix+id when it fits the 128-character key limit, and a stable hashed key otherwise.
func boundedKey(prefix, id string) string {
	full := prefix + id
	if len(full) <= 128 {
		return full
	}
	sum := sha256.Sum256([]byte(id))
	suffix := "-" + hex.EncodeToString(sum[:8])
	keep := max(0, 128-len(prefix)-len(suffix))
	return prefix + id[:keep] + suffix
}

func importView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	if st.Mode == "review-import" {
		displayURL := clipText(st.URL, 1800)
		return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.importRecipe, Items: []wire.Component{
			{Type: wire.ComponentText, Text: displayURL},
			{Type: wire.ComponentText, Text: t.importNotice},
			{Type: wire.ComponentButton, Title: t.importRecipe, Action: &wire.Action{ID: "confirm-import", Confirm: t.importRecipe + "\n" + displayURL}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "import"}},
		}}}}
	}
	return &wire.View{Title: t.importRecipe, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.importNotice, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: t.url, Value: st.URL},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-import", Submit: true}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item recipe) *wire.View {
	t := textsFor(r.Locale)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(fmt.Sprintf("%s · %s · %g %s", item.TotalTime, item.PrepTime, item.RecipeServings, t.servings), 1800)}}
	if source := safeSource(item.OriginalURL); source != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.source, URL: source})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(item.Name, 1800), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.recipes, Items: items}}}
	used := len(items)
	if item.Description != "" {
		desc := capComponents(textComponents(clipText(item.Description, 12000)), maxDescriptionItems)
		used += len(desc)
		v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: desc})
	}
	ingredients := wire.Section{Title: t.ingredients}
	for _, ingredient := range item.RecipeIngredient {
		if ingredient.Title != "" {
			ingredients.Items = append(ingredients.Items, wire.Component{Type: wire.ComponentText, Text: clipText(ingredient.Title, 1800)})
		}
		text := ingredient.Display
		if text == "" {
			text = ingredient.OriginalText
		}
		if text != "" {
			ingredients.Items = append(ingredients.Items, wire.Component{Type: wire.ComponentText, Text: clipText(text, 1800)})
		}
	}
	if len(ingredients.Items) == 0 {
		ingredients.Items = append(ingredients.Items, wire.Component{Type: wire.ComponentText, Text: t.noIngredients, Style: wire.TextStyleSecondary})
	} else {
		ingredients.Items = capComponents(ingredients.Items, maxIngredientItems)
	}
	used += len(ingredients.Items)
	v.Sections = append(v.Sections, ingredients)
	steps := wire.Section{Title: t.instructions}
	for i, step := range item.RecipeInstructions {
		if step.Text != "" {
			steps.Items = append(steps.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf("%d. %s", i+1, step.Text), 1800)})
		}
	}
	if len(steps.Items) == 0 {
		steps.Items = append(steps.Items, wire.Component{Type: wire.ComponentText, Text: t.noInstructions, Style: wire.TextStyleSecondary})
	} else {
		steps.Items = capComponents(steps.Items, max(1, maxViewItems-used))
	}
	v.Sections = append(v.Sections, steps)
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

func safeSource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 200 {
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
