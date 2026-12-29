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
	View    string `json:"v,omitempty"`
	Query   string `json:"q,omitempty"`
	Offset  int    `json:"o,omitempty"`
	EntryID int64  `json:"i,omitempty"`
	Mode    string `json:"m,omitempty"`
	DraftID string `json:"d,omitempty"`
	FeedID  int64  `json:"f,omitempty"`
	OPML    bool   `json:"x,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	if err := r.DecodeState(&st); err != nil || st.Offset < 0 || st.Offset > maxStateOffset || st.EntryID < 0 || st.FeedID < 0 ||
		len(st.DraftID) > maxDraftIDBytes || !validDraftID(st.DraftID) || len([]rune(st.Query)) > maxQueryChars ||
		(st.View != "" && st.View != "unread" && st.View != "starred" && st.View != "search") ||
		(st.Mode != "" && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

// encodeState keeps page state within the wire limit. When a state is too
// large, optional fields are dropped in a fixed order and the result is always
// a fresh, valid JSON state rather than a truncated or mixed one.
func encodeState(st pageState) string {
	if raw := ext.EncodeState(st); len(raw) <= wire.StateMost {
		return raw
	}
	if st.Query != "" {
		st.Query = ""
		if st.View == "search" {
			st.View = "unread"
		}
		if raw := ext.EncodeState(st); len(raw) <= wire.StateMost {
			return raw
		}
	}
	if st.FeedID != 0 || st.OPML {
		st.FeedID, st.OPML = 0, false
		if raw := ext.EncodeState(st); len(raw) <= wire.StateMost {
			return raw
		}
	}
	if st.DraftID != "" {
		st.DraftID = ""
		if raw := ext.EncodeState(st); len(raw) <= wire.StateMost {
			return raw
		}
	}
	st.Mode, st.EntryID, st.Offset = "", 0, 0
	if st.View != "unread" && st.View != "starred" && st.View != "search" {
		st.View = ""
	}
	if raw := ext.EncodeState(st); len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{})
}

func uiVersion(r *ext.UIRequest) int {
	if r == nil || r.UIVersion <= 0 {
		return 1
	}
	return r.UIVersion
}

func parseFeedFilterValue(raw string) (int64, error) {
	if raw == "" || len(raw) > 19 {
		return 0, errors.New("invalid feed ID")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("invalid feed ID")
		}
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, errors.New("invalid feed ID")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid feed ID")
	}
	return id, nil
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
	switch {
	case r.Action == "search":
		st.Mode, st.EntryID, st.DraftID = "", 0, ""
		st.Query, st.Offset = clipText(r.Values["q"], maxQueryChars), 0
		if strings.TrimSpace(st.Query) != "" {
			st.View = "search"
		} else {
			st.View = "unread"
		}
	case r.Action == "view":
		if r.Values["view"] != "unread" && r.Values["view"] != "starred" {
			return nil, errors.New("invalid reading view")
		}
		st.Mode, st.EntryID, st.DraftID = "", 0, ""
		st.View, st.Query, st.Offset = r.Values["view"], "", 0
	case r.Action == "more":
		if st.Mode != "" || st.Offset+50 > maxStateOffset {
			return nil, errors.New("invalid page state")
		}
		st.Offset += 50
	case r.Action == "detail" || strings.HasPrefix(r.Action, "detail:"):
		rawID := r.Values["id"]
		if suffix, ok := strings.CutPrefix(r.Action, "detail:"); ok {
			if rawID != "" && rawID != suffix {
				return nil, errors.New("invalid entry ID")
			}
			rawID = suffix
		}
		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid entry ID")
		}
		st.EntryID, st.Mode, st.DraftID = id, "detail", ""
	case r.Action == "back":
		st.Mode, st.EntryID, st.DraftID = "", 0, ""
	case r.Action == "feed" || strings.HasPrefix(r.Action, "feed:"):
		if st.Mode != "" {
			return nil, errors.New("invalid page state")
		}
		value := r.Values["feed"]
		if suffix, ok := strings.CutPrefix(r.Action, "feed:"); ok {
			if value != "" && value != suffix {
				return nil, errors.New("invalid feed filter")
			}
			value = suffix
		}
		var id int64
		if r.Action == "feed" && value == "all" {
			id = 0
		} else {
			var err error
			id, err = parseFeedFilterValue(value)
			if err != nil {
				return nil, err
			}
		}
		st.DraftID = ""
		st.FeedID = id
	case r.Action == "feed_clear":
		if st.Mode != "" {
			return nil, errors.New("invalid page state")
		}
		st.DraftID = ""
		st.FeedID = 0
	case r.Action == "opml":
		if st.Mode != "" {
			return nil, errors.New("invalid page state")
		}
		st.DraftID = ""
		st.OPML = !st.OPML
	case r.Action == "read", r.Action == "bookmark":
		if st.Mode != "detail" || st.EntryID <= 0 || st.DraftID == "" {
			return nil, errors.New("entry and draft are required")
		}
		raw, _ := json.Marshal(entryArgs{EntryID: st.EntryID})
		name := "miniflux_mark_read"
		if r.Action == "bookmark" {
			name = "miniflux_toggle_bookmark"
		}
		out, err := a.doAction(ctx, "ui-"+r.Action+":"+st.DraftID, name, raw)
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

// maxViewEntries keeps the accumulated list within the SDK's component limit.
const maxViewEntries = 250
const maxViewPages = 10
const maxStateOffset = (maxViewPages - 1) * 50

// maxDraftIDBytes keeps the longest UI request id prefix ("ui-bookmark:") plus
// the draft within maxRequestIDBytes, because page actions bypass the
// connector's request_id validation. An over-long id used to be persisted and
// then made openWriteStore reject the whole receipt file on restart.
const maxDraftIDBytes = maxRequestIDBytes - len("ui-bookmark:")

// collectEntries reads batches from offset 0 through offset so that Load more extends the list instead of
// replacing it, and reports whether another batch exists within the view and offset caps. truncated is true
// when the server still has more entries but the hard entry or page-depth cap hides the next page.
func (a *app) collectEntries(ctx context.Context, cli *client, view, query string, offset int) (entries []entry, more, truncated bool, err error) {
	var out []entry
	seen := map[int64]bool{}
	serverMore := false
	for pos := 0; pos <= offset && len(out) < maxViewEntries; pos += 50 {
		batch, err := cli.entries(ctx, view, query, pos, 0)
		if err != nil {
			return nil, false, false, err
		}
		for _, item := range batch.Entries {
			if item.ID > 0 {
				if seen[item.ID] {
					continue
				}
				seen[item.ID] = true
			}
			out = append(out, item)
		}
		serverMore = len(batch.Entries) == 50 && (batch.Total <= 0 || pos+len(batch.Entries) < batch.Total)
		if !serverMore {
			break
		}
	}
	if len(out) > maxViewEntries {
		out = out[:maxViewEntries]
	}
	more = serverMore && len(out) < maxViewEntries && offset+50 <= maxStateOffset
	return out, more, serverMore && !more, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	cli, _, _ := a.snapshot()
	t := textsFor(r.Locale)
	if cli.base == "" || cli.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig, "")}}}}, nil
	}
	if st.Mode == "detail" {
		if st.EntryID <= 0 {
			return nil, errors.New("entry ID is required")
		}
		item, err := cli.entry(ctx, st.EntryID)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		text, err := articleText(item.Content)
		if err != nil {
			return nil, errors.New("article HTML could not be converted to text")
		}
		item = redactEntryMeta(item, cli.token)
		text = redactSecrets(text, cli.token)
		st.DraftID = randomID()
		return detailView(r, st, item, text), nil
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
	entries, more, truncated, err := a.collectEntries(ctx, cli, st.View, st.Query, st.Offset)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	entries = redactEntryList(entries, cli.token)
	popular := popularFeedsFromEntries(entries)
	filtered := filterEntriesByFeed(entries, st.FeedID)
	v := &wire.View{Title: t.reading, State: encodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Filter: &wire.Filter{
		Name: "view", Title: t.reading, Value: st.View, Action: wire.Action{ID: "view"},
		Choices: []wire.Choice{{Value: "unread", Title: t.unread}, {Value: "starred", Title: t.starred}},
	}}
	if st.View == "search" {
		v.Filter.Value = "unread"
	}
	rows := make([]wire.Component, 0, len(filtered))
	for _, item := range filtered {
		if item.ID <= 0 || item.Title == "" {
			continue
		}
		rows = append(rows, wire.Component{Type: wire.ComponentRow, Key: "entry-" + strconv.FormatInt(item.ID, 10), Title: clipText(item.Title, 1800), Subtitle: clipText(item.Feed.Title+" · "+item.Author+" · "+item.PublishedAt, 1800), Action: &wire.Action{ID: "detail:" + strconv.FormatInt(item.ID, 10), Values: map[string]string{"id": strconv.FormatInt(item.ID, 10)}}})
	}
	// Record the real rendered count before appending the empty-state component
	// so the section title and any notice never count that placeholder as a row.
	shown := len(rows)
	section := wire.Section{Title: fmt.Sprintf(t.results, shown), Items: rows}
	if truncated && shown > 0 {
		if len(entries) >= maxViewEntries {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, shown), 1800)
		} else {
			section.Footer = clipText(t.pageLimit, 1800)
		}
	}
	if shown == 0 {
		emptyTitle := t.noEntries
		if truncated {
			emptyTitle = t.noEntriesTruncated
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle, ""))
	}
	if more {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	v.Sections = []wire.Section{section}
	toolItems := make([]wire.Component, 0, 8)
	if st.OPML {
		toolItems = append(toolItems, wire.Component{Type: wire.ComponentButton, Title: t.opmlHide, Action: &wire.Action{ID: "opml"}})
	} else {
		toolItems = append(toolItems, wire.Component{Type: wire.ComponentButton, Title: t.opmlShow, Action: &wire.Action{ID: "opml"}})
	}
	if len(popular) > 0 || st.FeedID > 0 {
		toolItems = append(toolItems, feedFilterComponents(r, t, st, popular, entries, shown)...)
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.feedTools, Items: toolItems})
	if st.OPML {
		feeds, err := cli.feeds(ctx)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		feeds = redactFeedList(feeds, cli.token)
		v.Sections = append(v.Sections, opmlSection(r, t, feeds))
	}
	return v, nil
}

func emptyComponent(r *ext.UIRequest, title, detail string) wire.Component {
	if uiVersion(r) >= 3 {
		return wire.Component{Type: wire.ComponentEmpty, Title: clipText(title, 2000), Detail: clipText(detail, 2000)}
	}
	text := title
	if detail != "" {
		text += "\n" + detail
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(text, 2000), Style: wire.TextStyleSecondary}
}

func feedFilterComponents(r *ext.UIRequest, t *texts, st pageState, popular []popularFeed, entries []entry, shown int) []wire.Component {
	var items []wire.Component
	activeValue := "all"
	if st.FeedID > 0 {
		activeValue = strconv.FormatInt(st.FeedID, 10)
	}
	if uiVersion(r) >= 2 {
		choices := []wire.Choice{{Value: "all", Title: t.feedFilterAll}}
		seen := map[int64]bool{}
		for _, p := range popular {
			choices = append(choices, wire.Choice{Value: strconv.FormatInt(p.ID, 10), Title: p.Title})
			seen[p.ID] = true
		}
		activeInChoices := st.FeedID == 0
		if st.FeedID > 0 {
			if seen[st.FeedID] {
				activeInChoices = true
			} else if len(choices) < 5 {
				choices = append(choices, wire.Choice{Value: activeValue, Title: feedTitleForID(entries, popular, st.FeedID)})
				activeInChoices = true
			}
		}
		fits := activeInChoices && len(choices) >= 2 && len(choices) <= 5 && utf8.RuneCountInString("feed") <= segmentedMaxRunes
		for _, c := range choices {
			if utf8.RuneCountInString(c.Title) > segmentedMaxRunes {
				fits = false
				break
			}
		}
		if fits {
			items = append(items, wire.Component{Type: wire.ComponentSegmented, Name: "feed", Value: activeValue, Choices: choices, Action: &wire.Action{ID: "feed"}})
		} else {
			items = append(items, feedFilterFallback(r, popular)...)
		}
	} else {
		items = append(items, feedFilterFallback(r, popular)...)
	}
	if st.FeedID > 0 {
		title := feedTitleForID(entries, popular, st.FeedID)
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.feedFilterActive, clipText(title, 120), shown), 1800)})
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.clearFeedFilter, Action: &wire.Action{ID: "feed_clear"}})
	}
	return items
}

func feedFilterFallback(r *ext.UIRequest, popular []popularFeed) []wire.Component {
	items := make([]wire.Component, 0, len(popular))
	for _, p := range popular {
		idStr := strconv.FormatInt(p.ID, 10)
		act := &wire.Action{ID: "feed:" + idStr}
		if uiVersion(r) >= 4 {
			act.Values = map[string]string{"feed": idStr}
		}
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: clipText(p.Title, 1800), Action: act})
	}
	return items
}

func opmlSection(r *ext.UIRequest, t *texts, feeds []feed) wire.Section {
	exp := buildOPMLWith(feeds, t.opmlDocTitle, t.opmlUncategorized)
	sec := wire.Section{Title: t.opmlTitle}
	if exp.Total == 0 {
		detail := ""
		if exp.Skipped > 0 {
			detail = fmt.Sprintf(t.opmlSkipped, exp.Skipped)
		}
		sec.Items = append(sec.Items, emptyComponent(r, t.opmlEmpty, detail))
		return sec
	}
	var status string
	if exp.Truncated {
		status = fmt.Sprintf(t.opmlTruncated, exp.Exported, exp.Total)
	} else {
		status = fmt.Sprintf(t.opmlSummary, exp.Exported, exp.Total)
	}
	if exp.Skipped > 0 {
		status += " " + fmt.Sprintf(t.opmlSkipped, exp.Skipped)
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: clipText(status, 1800)})
	key := ""
	if uiVersion(r) >= 3 {
		key = "opml"
	}
	if uiVersion(r) >= 4 {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentCode, Key: key, Language: "xml", Text: exp.XML})
	} else {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Key: key, Text: exp.XML, Style: wire.TextStyleCode})
	}
	return sec
}

func detailView(r *ext.UIRequest, st pageState, item entry, text string) *wire.View {
	t := textsFor(r.Locale)
	title := clipText(strings.TrimSpace(item.Title), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	items := []wire.Component{{Type: wire.ComponentText, Text: clipText(t.feed+": "+item.Feed.Title+" · "+t.author+": "+item.Author, 1800)}}
	if link := safeArticleLink(item.URL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if item.Status != "read" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.markRead, Action: &wire.Action{ID: "read", Confirm: clipText(t.markRead+"\n"+title, 1800)}})
	}
	bookmarkTitle := t.bookmark
	if item.Starred {
		bookmarkTitle = t.unbookmark
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: bookmarkTitle, Action: &wire.Action{ID: "bookmark", Confirm: clipText(bookmarkTitle+"\n"+title, 1800)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: encodeState(st), Sections: []wire.Section{{Title: t.reading, Items: items}}}
	if text != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: textComponents(text)})
	} else {
		v.Sections = append(v.Sections, wire.Section{Title: t.article, Items: []wire.Component{{Type: wire.ComponentText, Text: t.noContent, Style: wire.TextStyleSecondary}}})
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
