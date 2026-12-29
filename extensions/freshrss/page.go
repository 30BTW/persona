package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode         string   `json:"m,omitempty"`
	View         string   `json:"v,omitempty"`
	Continuation string   `json:"c,omitempty"`
	Pages        []string `json:"p,omitempty"`
	ArticleID    string   `json:"i,omitempty"`
	DraftID      string   `json:"d,omitempty"`
	Feed         string   `json:"f,omitempty"`
	ShowOPML     bool     `json:"x,omitempty"`
}

// maxDraftIDBytes keeps "ui-read:" + DraftID within maxRequestIDBytes, since the
// page action bypasses the connector's request_id validation.
const maxDraftIDBytes = maxRequestIDBytes - len("ui-read:")

const (
	// maxQuickFeeds bounds the popular feed controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickFeeds = 4
	// feedAllValue is the non-empty sentinel for the "all feeds" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a validated feed stream ID, so no real feed collides.
	feedAllValue = "__freshrss_all_feeds__ "
	// feedActionPrefix and feedIndexPrefix carry values in action ids for apps
	// before UI version 4, which drop Action.Values. feedIndexPrefix references
	// a long stream ID by popular-feed index and short hash.
	feedActionPrefix   = "feed:"
	feedIndexPrefix    = "feed-idx:"
	detailActionPrefix = "detail:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	// Older apps get buttons, text, or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
)

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || len(st.Continuation) > maxContinuationBytes ||
		len(st.Pages) >= maxViewPages || len(st.ArticleID) > 128 || len(st.DraftID) > maxDraftIDBytes ||
		len(st.View) > 30 || len(st.Mode) > 30 {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Feed != "" && !validFeedStreamID(st.Feed) {
		return pageState{}, errors.New("invalid page state")
	}
	for _, continuation := range st.Pages {
		if len(continuation) > maxContinuationBytes {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

// encodeState writes the page state within the wire's 16 KB limit. An oversized
// state first drops list-only controls (feed filter and OPML export), then
// falls back to the default unread list, so an oversized or unencodable state
// never rides on a view or mixes another page's state.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Feed, st.ShowOPML = "", false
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
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		// Apps before UI version 4 drop Action.Values, so list rows carry the
		// article ID in the action id.
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the list view")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if !validItemID(id) {
			return nil, errors.New("invalid article ID")
		}
		st.Mode, st.ArticleID = "detail", id
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, feedIndexPrefix) && r.Action != "feed" {
		// Apps before UI version 4 drop Action.Values, so long feed stream IDs
		// ride in an indexed, short-hash action id instead.
		if st.Mode != "" {
			return nil, errors.New("feed filter is only available in the list view")
		}
		streamID, err := a.resolveFeedIndex(ctx, st, strings.TrimPrefix(r.Action, feedIndexPrefix))
		if err != nil {
			return nil, err
		}
		st.Feed = streamID
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, feedActionPrefix) && r.Action != "feed" {
		// Apps before UI version 4 drop Action.Values, so feed buttons carry
		// their stream ID in the action id.
		if st.Mode != "" {
			return nil, errors.New("feed filter is only available in the list view")
		}
		streamID := strings.TrimPrefix(r.Action, feedActionPrefix)
		if !validFeedStreamID(streamID) {
			return nil, errors.New("invalid feed filter")
		}
		st.Feed = streamID
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "view":
		if r.Values["view"] != "unread" && r.Values["view"] != "starred" {
			return nil, errors.New("invalid reading view")
		}
		st.View, st.Continuation, st.Pages = r.Values["view"], "", nil
	case "more":
		if len(st.Pages) >= maxViewPages-1 {
			return nil, errors.New("too many pages; refine the view")
		}
		if r.Values["continuation"] == "" || r.Values["continuation"] != st.Continuation {
			return nil, errors.New("invalid continuation")
		}
		st.Pages = append(st.Pages, st.Continuation)
	case "detail":
		if !validItemID(r.Values["id"]) {
			return nil, errors.New("invalid article ID")
		}
		st.Mode, st.ArticleID = "detail", r.Values["id"]
	case "back":
		st.Mode, st.ArticleID, st.DraftID = "", "", ""
	case "read":
		if st.Mode != "detail" || !validItemID(st.ArticleID) || st.DraftID == "" {
			return nil, errors.New("a read draft is required")
		}
		raw, _ := json.Marshal(readArgs{ItemID: st.ArticleID})
		out, err := a.doAction(ctx, "ui-read:"+st.DraftID, "freshrss_mark_read", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "feed":
		if st.Mode != "" {
			return nil, errors.New("feed filter is only available in the list view")
		}
		value := r.Values["feed"]
		if value == "" || value == feedAllValue {
			st.Feed = ""
		} else {
			if !validFeedStreamID(value) {
				return nil, errors.New("invalid feed filter")
			}
			st.Feed = value
		}
	case "opml":
		if st.Mode != "" {
			return nil, errors.New("OPML export is only available in the list view")
		}
		st.ShowOPML = !st.ShowOPML
	case "subscriptions":
		st = pageState{Mode: "subscriptions"}
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c := a.api()
	if c == nil || c.base == "" || c.username == "" || c.password == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig, "")}}}}, nil
	}
	if st.Mode == "detail" {
		items, _, _, err := a.collectArticles(ctx, c, st.View, st.Pages)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.ID == st.ArticleID {
				st.DraftID = randomID()
				return detailView(r, st, c.sanitizeArticle(item)), nil
			}
		}
		return nil, errors.New("the article is not in the current reading view")
	}
	if st.Mode == "subscriptions" {
		items, err := c.subscriptions(ctx)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.subscriptions}
		for _, item := range items {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(c.redactDisplay(item.Title)+" · "+c.redact(item.ID), 1800)})
		}
		truncated := len(section.Items) > maxViewSubscriptions
		if truncated {
			section.Items = section.Items[:maxViewSubscriptions]
			section.Items[maxViewSubscriptions-1].Text = clipText(section.Items[maxViewSubscriptions-1].Text, 1700) + " […]"
		}
		shown := len(section.Items)
		if truncated {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, emptyComponent(r, t.noSubscriptions, ""))
		}
		return &wire.View{Title: t.subscriptions, State: encodeState(st), Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}}}}, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid reading view")
	}
	if st.View == "" {
		st.View = "unread"
	}
	items, next, truncated, err := a.collectArticles(ctx, c, st.View, st.Pages)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	st.Continuation = next
	v := &wire.View{Title: t.reading, State: encodeState(st), Filter: &wire.Filter{Name: "view", Title: t.reading, Value: st.View, Action: wire.Action{ID: "view"}, Choices: []wire.Choice{{Value: "unread", Title: t.unread}, {Value: "starred", Title: t.starred}}}}
	section := wire.Section{Title: t.articles}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !validItemID(item.ID) || item.Title == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if st.Feed != "" && cleanFeedStreamID(item.Origin.StreamID) != st.Feed {
			continue
		}
		rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			rowAction = &wire.Action{ID: detailActionPrefix + item.ID, Values: map[string]string{"id": item.ID}}
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: "article-" + item.ID, Title: clipText(c.redactDisplay(item.Title), 1800), Subtitle: clipText(c.redactDisplay(item.Origin.Title+" · "+item.Author), 1800), Action: rowAction})
	}
	shown := len(section.Items)
	if truncated {
		if shown > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			// Every loaded item was filtered out, but the server still has more:
			// keep a disclosure instead of presenting a silently empty list.
			section.Footer = clipText(t.listTruncatedEmpty, 1800)
		}
	}
	if shown == 0 {
		emptyTitle := t.noArticles
		if st.Feed != "" {
			emptyTitle = t.noFeedArticles
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle, ""))
	}
	if next != "" {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"continuation": next}}}
	}
	v.Sections = []wire.Section{section}
	if feedSection := listFeedSection(r, t, items, st.Feed, shown, c.redactDisplay); feedSection != nil {
		v.Sections = append(v.Sections, *feedSection)
	}
	if st.ShowOPML {
		subs, err := c.subscriptions(ctx)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		exp := buildOPML(c.sanitizeSubscriptions(subs))
		opmlSection := wire.Section{Title: t.opmlTitle}
		if exp.Total == 0 {
			opmlSection.Items = append(opmlSection.Items, emptyComponent(r, t.noOPMLSubscriptions, ""))
		} else {
			opmlSection.Items = append(opmlSection.Items, opmlComponent(r, exp.XML))
			if exp.Truncated {
				opmlSection.Items = append(opmlSection.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.opmlTruncated, exp.Shown, exp.Total), 1800)})
			}
		}
		if exp.Skipped > 0 {
			opmlSection.Items = append(opmlSection.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.opmlSkipped, exp.Skipped), 1800)})
		}
		v.Sections = append(v.Sections, opmlSection)
	}
	opmlTitle := t.showOPML
	if st.ShowOPML {
		opmlTitle = t.hideOPML
	}
	v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{
		{Type: wire.ComponentButton, Title: opmlTitle, Action: &wire.Action{ID: "opml"}},
		{Type: wire.ComponentButton, Title: t.subscriptions, Action: &wire.Action{ID: "subscriptions", Push: &wire.Push{Title: t.subscriptions, State: encodeState(pageState{Mode: "subscriptions"})}}},
	}})
	return v, nil
}

// emptyComponent draws an empty state with ComponentEmpty on UI version 3 and
// newer, and as a plain secondary text paragraph on older apps.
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

// opmlComponent draws the OPML export with ComponentCode on UI version 4 and
// newer, and as code-styled text on older apps.
func opmlComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "xml", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

// feedPopularity is one feed's article count among the currently loaded list.
type feedPopularity struct {
	streamID string
	title    string
	count    int
}

// popularFeeds extracts at most maxQuickFeeds popular feeds from the loaded
// article list, counted once per renderable article and ordered by count
// descending, then title and stream ID ascending.
func popularFeeds(items []article, redact func(string) string) []feedPopularity {
	display := func(s string) string {
		if redact != nil {
			return redact(s)
		}
		return s
	}
	byID := map[string]*feedPopularity{}
	seen := map[string]bool{}
	for _, item := range items {
		if !validItemID(item.ID) || item.Title == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		streamID := cleanFeedStreamID(item.Origin.StreamID)
		if !validFeedStreamID(streamID) {
			continue
		}
		p := byID[streamID]
		if p == nil {
			p = &feedPopularity{streamID: streamID}
			byID[streamID] = p
		}
		p.count++
		if p.title == "" {
			p.title = display(cleanFeedTitle(item.Origin.Title))
		}
	}
	out := make([]feedPopularity, 0, len(byID))
	for _, p := range byID {
		if p.title == "" {
			p.title = display(p.streamID)
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		li, lj := strings.ToLower(out[i].title), strings.ToLower(out[j].title)
		if li != lj {
			return li < lj
		}
		return out[i].streamID < out[j].streamID
	})
	if len(out) > maxQuickFeeds {
		out = out[:maxQuickFeeds]
	}
	return out
}

// feedTitleFor finds the normalized feed title for streamID among the loaded
// articles, or "" when the feed is not present in the current list.
func feedTitleFor(items []article, streamID string, redact func(string) string) string {
	for _, item := range items {
		if !validItemID(item.ID) || item.Title == "" || cleanFeedStreamID(item.Origin.StreamID) != streamID {
			continue
		}
		if title := cleanFeedTitle(item.Origin.Title); title != "" {
			if redact != nil {
				return redact(title)
			}
			return title
		}
	}
	return ""
}

// listFeedSection builds the bounded popular-feed quick filter. On UI version
// 2 and newer it uses one segmented control (all feeds plus up to four feeds,
// each choice title clipped to the segmented 12-character limit); older apps
// get buttons whose action id carries the stream ID. The section is appended
// after the article list so the list stays the first section.
func listFeedSection(r *ext.UIRequest, t *texts, items []article, active string, matched int, redact func(string) string) *wire.Section {
	display := func(s string) string {
		if redact != nil {
			return redact(s)
		}
		return s
	}
	popular := popularFeeds(items, redact)
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.feedFilter}
	activeTitle := ""
	if active != "" {
		activeTitle = feedTitleFor(items, active, redact)
		if activeTitle == "" {
			activeTitle = display(cleanFeedTitle(active))
		}
		if activeTitle == "" {
			activeTitle = display(active)
		}
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeFeed, clipText(activeTitle, 200), matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := feedAllValue
		if active != "" {
			activeValue = active
		}
		if r != nil && r.UIVersion >= minSegmentedUIVersion {
			choices := []wire.Choice{{Value: feedAllValue, Title: clipText(t.allFeeds, 12)}}
			activeIn := active == ""
			for _, p := range popular {
				if len(choices) >= 5 {
					break
				}
				if active != "" && p.streamID == active {
					activeIn = true
				}
				choices = append(choices, wire.Choice{Value: p.streamID, Title: clipText(p.title, 12)})
			}
			if active != "" && !activeIn {
				if len(choices) >= 5 {
					choices = choices[:4]
				}
				choices = append(choices, wire.Choice{Value: activeValue, Title: clipText(activeTitle, 12)})
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "feed", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "feed"}})
		} else {
			for i, p := range popular {
				actionID := feedActionPrefix + p.streamID
				if utf8.RuneCountInString(actionID) > 128 {
					actionID = fmt.Sprintf("%s%d:%s", feedIndexPrefix, i, shortHash(p.streamID))
				}
				sec.Items = append(sec.Items, wire.Component{
					Type: wire.ComponentButton, Title: clipText(p.title, 200),
					Action: &wire.Action{ID: actionID, Values: map[string]string{"feed": p.streamID}},
				})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearFeed, Action: &wire.Action{ID: "feed", Values: map[string]string{"feed": ""}}})
	}
	return sec
}

func shortHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

// resolveFeedIndex resolves an old-app feed button action that carried an
// index and short hash instead of a long stream ID. It re-reads the same
// bounded list and fails closed if the popular feed list changed.
func (a *app) resolveFeedIndex(ctx context.Context, st pageState, spec string) (string, error) {
	idxPart, hash, ok := strings.Cut(spec, ":")
	if !ok || len(hash) != 8 {
		return "", errors.New("invalid feed filter")
	}
	idx, err := strconv.Atoi(idxPart)
	if err != nil || idx < 0 || idx >= maxQuickFeeds {
		return "", errors.New("invalid feed filter")
	}
	c := a.api()
	if c == nil || c.base == "" || c.username == "" || c.password == "" {
		return "", errors.New("FreshRSS is not configured")
	}
	view := st.View
	if view == "" {
		view = "unread"
	}
	items, _, _, err := a.collectArticles(ctx, c, view, st.Pages)
	a.recordFor(c, err)
	if err != nil {
		return "", err
	}
	popular := popularFeeds(items, c.redactDisplay)
	if idx >= len(popular) || shortHash(popular[idx].streamID) != hash {
		return "", errors.New("feed list changed; reload the page")
	}
	return popular[idx].streamID, nil
}

const (
	maxViewArticles      = 250
	maxViewSubscriptions = 250
	maxViewPages         = 10
	maxContinuationBytes = 64
)

// collectArticles reads the pages the view shows: the first, then the ones pages names by their continuation, so that
// Load more answers the whole list, longer, and an article opened from any page is found. It stops at maxViewArticles to
// keep the view within the SDK's component limit. truncated reports that renderable rows were cut by the cap or that the
// server still had more pages, so the view can disclose the bound instead of silently dropping the remainder.
func (a *app) collectArticles(ctx context.Context, c *client, view string, pages []string) (items []article, next string, truncated bool, err error) {
	var out []article
	seen := map[string]bool{}
	serverMore := false
	for _, continuation := range append([]string{""}, pages...) {
		if len(out) >= maxViewArticles {
			break
		}
		batch, err := c.articles(ctx, view, continuation)
		if err != nil {
			return nil, "", false, err
		}
		for _, item := range batch.Items {
			if item.ID != "" && seen[item.ID] {
				continue
			}
			if item.ID != "" {
				seen[item.ID] = true
			}
			out = append(out, item)
		}
		next = batch.Continuation
		serverMore = batch.Continuation != ""
	}
	cut := len(out) > maxViewArticles
	if cut {
		out = out[:maxViewArticles]
	}
	pageCapped := len(pages)+1 >= maxViewPages
	truncated = cut || (len(out) >= maxViewArticles && serverMore) || (pageCapped && serverMore)
	if len(out) >= maxViewArticles || pageCapped {
		next = ""
	}
	return out, next, truncated, nil
}

func detailView(r *ext.UIRequest, st pageState, item article) *wire.View {
	t := textsFor(r.Locale)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(item.Origin.Title+" · "+item.Author, 1800)}}
	if link := articleLink(item); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	read := false
	for _, category := range item.Categories {
		if category == "user/-/state/com.google/read" {
			read = true
		}
	}
	if !read {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.markRead, Action: &wire.Action{ID: "read", Confirm: t.markRead + "\n" + clipText(item.Title, 1800)}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: clipText(item.Title, 1800), State: encodeState(st), Sections: []wire.Section{{Title: t.reading, Items: items}}}
	if text := plainText(articleText(item)); text != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: textComponents(clipText(text, 40000))})
	} else {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary}}})
	}
	return v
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
