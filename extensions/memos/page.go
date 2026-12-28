package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	View      string   `json:"v,omitempty"`
	Query     string   `json:"q,omitempty"`
	PageToken string   `json:"p,omitempty"`
	NextToken string   `json:"n,omitempty"`
	History   []string `json:"h,omitempty"`
	MemoID    string   `json:"i,omitempty"`
	Mode      string   `json:"m,omitempty"`
	DraftID   string   `json:"d,omitempty"`
	Content   string   `json:"c,omitempty"`
	Tag       string   `json:"t,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictObject([]byte(r.State), &st, strictJSONOpts{
			maxBytes:        wire.StateMost,
			allowNull:       false,
			allowUnknown:    false,
			caseFoldTopKeys: true,
		}); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if len([]rune(st.Content)) > maxContentStateChars ||
		validPageToken(st.PageToken) != nil ||
		validPageToken(st.NextToken) != nil ||
		validQuery(st.Query) != nil ||
		len(st.History) >= maxViewPages {
		return pageState{}, errors.New("invalid page state")
	}
	if st.MemoID != "" && validMemoID(st.MemoID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Tag != "" {
		if canonical, ok := normalizeTagBody(st.Tag); !ok || canonical != st.Tag {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.View != "" && st.View != "recent" && st.View != "pinned" && st.View != "search" {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "detail", "create", "review-create", "edit", "review-edit":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	seen := map[string]bool{}
	for _, tok := range st.History {
		if validPageToken(tok) != nil || seen[tok] {
			return pageState{}, errors.New("invalid page state")
		}
		seen[tok] = true
	}
	if len(st.History) > 0 && seen[st.PageToken] {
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
		q := sanitizeSingleLine(r.Values["q"])
		st.Query, st.PageToken, st.NextToken, st.History = clipText(q, maxQueryChars), "", "", nil
		if strings.TrimSpace(st.Query) != "" {
			st.View = "search"
		} else {
			st.View = "recent"
		}
	case "view":
		if r.Values["view"] != "recent" && r.Values["view"] != "pinned" {
			return nil, errors.New("invalid notes view")
		}
		st.View, st.Query, st.PageToken, st.NextToken, st.History = r.Values["view"], "", "", "", nil
	case "more":
		tok := r.Values["token"]
		if st.NextToken != "" && tok == pageTokenRef(st.NextToken) {
			tok = st.NextToken
		}
		if err := validPageToken(tok); err != nil || tok == "" {
			return nil, errors.New("invalid next page token")
		}
		if len(st.History)+1 >= maxViewPages || tok == st.PageToken || slices.Contains(st.History, tok) {
			return nil, errors.New("invalid next page token")
		}
		st.History = append(st.History, st.PageToken)
		st.PageToken = tok
		st.NextToken = ""
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("page state limit reached")
		}
	case "detail":
		if err := validMemoID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.MemoID, st.NextToken = "detail", r.Values["id"], ""
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", DraftID: randomID(), Tag: st.Tag, View: st.View, Query: st.Query}
		} else {
			st.Mode = "create"
		}
	case "edit":
		if err := validMemoID(st.MemoID); err != nil {
			return nil, err
		}
		st.Mode, st.NextToken = "edit", ""
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		st = fitBoundedState(st)
	case "back":
		st.Mode, st.MemoID, st.DraftID, st.Content = "", "", "", ""
	case "tag":
		raw, ok := r.Values["tag"]
		if !ok {
			return nil, errors.New("invalid tag filter")
		}
		if raw == "" || raw == allTagChoice {
			st.Tag = ""
		} else {
			tag, err := normalizeTagFilter(raw)
			if err != nil {
				return nil, err
			}
			st.Tag = tag
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			st = fitBoundedState(st)
		}
	case "clear-tag":
		st.Tag = ""
	case "review-create":
		if err := validContent(r.Values["content"]); err != nil {
			return nil, err
		}
		st.Content, st.Mode = r.Values["content"], "review-create"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note is too large for the page editor; use the memos_create action")
		}
	case "review-edit":
		if err := validMemoID(st.MemoID); err != nil {
			return nil, err
		}
		if err := validContent(r.Values["content"]); err != nil {
			return nil, err
		}
		st.Content, st.Mode = r.Values["content"], "review-edit"
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note is too large for the page editor; use the memos_update action")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("draft is required")
		}
		raw, _ := json.Marshal(createArgs{Content: st.Content})
		text, err := a.doActionText(ctx, "ui-create:"+st.DraftID, "memos_create", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(text), 500), Pop: true}, nil
	case "confirm-edit":
		if validMemoID(st.MemoID) != nil || validDraftID(st.DraftID) != nil {
			return nil, errors.New("memo and draft are required")
		}
		raw, _ := json.Marshal(updateArgs{MemoID: st.MemoID, Content: st.Content})
		text, err := a.doActionText(ctx, "ui-edit:"+st.DraftID, "memos_update", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(text), 500), Pop: true}, nil
	case "pin":
		if validMemoID(st.MemoID) != nil || validDraftID(st.DraftID) != nil {
			return nil, errors.New("memo and draft are required")
		}
		pinned, err := strconvBool(r.Values["pinned"])
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(pinArgs{MemoID: st.MemoID, Pinned: &pinned})
		text, err := a.doActionText(ctx, "ui-pin:"+st.DraftID, "memos_toggle_pin", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(sanitizeSingleLine(text), 500), Pop: true}, nil
	default:
		if suffix, ok := strings.CutPrefix(r.Action, "tag:"); ok {
			tag, err := normalizeTagFilter(suffix)
			if err != nil {
				return nil, err
			}
			st.Tag = tag
			if len(ext.EncodeState(st)) > wire.StateMost {
				st = fitBoundedState(st)
			}
			break
		}
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

const (
	maxViewRecords       = 250
	maxViewPages         = 10
	maxEditContentChars  = 2000
	maxContentStateChars = 10000
)

func fitBoundedState(st pageState) pageState {
	st.NextToken = ""
	if len(ext.EncodeState(st)) <= wire.StateMost {
		return st
	}
	st.History = nil
	st.PageToken = ""
	if len(ext.EncodeState(st)) <= wire.StateMost {
		return st
	}
	st.Query = ""
	st.View = ""
	if len(ext.EncodeState(st)) <= wire.StateMost {
		return st
	}
	st.Tag = ""
	if len(ext.EncodeState(st)) <= wire.StateMost {
		return st
	}
	st.Content = ""
	return st
}

func normalizeTagFilter(raw string) (string, error) {
	base, subtree, err := parseTagQuery(raw)
	if err != nil || subtree {
		return "", errors.New("invalid tag filter")
	}
	return base, nil
}

func emptyComponent(r *ext.UIRequest, title, detail string) wire.Component {
	title = clipText(title, 1800)
	detail = clipText(detail, 1800)
	if r != nil && r.UIVersion >= 3 {
		return wire.Component{Type: wire.ComponentEmpty, Title: title, Detail: detail}
	}
	text := strings.TrimSpace(title + "\n" + detail)
	if text == "" {
		text = " "
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(text, 1800), Style: wire.TextStyleSecondary}
}

// allTagChoice is the segmented choice value that clears the tag filter.
// Segmented values must be non-empty on the wire, so it cannot be "".
const allTagChoice = "*"

func tagSegmented(r *ext.UIRequest, st pageState, topTags []string, t *texts) *wire.Component {
	if r == nil || r.UIVersion < 2 || len(topTags) == 0 {
		return nil
	}
	if utf8.RuneCountInString(t.allTags) > 12 {
		return nil
	}
	tags := make([]string, 0, 4)
	for _, tag := range topTags {
		if len(tags) >= 4 {
			break
		}
		tags = append(tags, tag)
	}
	if st.Tag != "" && !slices.Contains(tags, st.Tag) {
		if len(tags) >= 4 {
			tags = tags[:3]
		}
		tags = append(tags, st.Tag)
	}
	choices := []wire.Choice{{Value: allTagChoice, Title: t.allTags}}
	for _, tag := range tags {
		title := "#" + tag
		if utf8.RuneCountInString(title) > 12 {
			return nil
		}
		choices = append(choices, wire.Choice{Value: tag, Title: title})
	}
	if len(choices) < 2 {
		return nil
	}
	value := allTagChoice
	if st.Tag != "" {
		value = st.Tag
		found := false
		for _, c := range choices {
			if c.Value == value {
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	return &wire.Component{
		Type:    wire.ComponentSegmented,
		Name:    "tag",
		Value:   value,
		Choices: choices,
		Action:  &wire.Action{ID: "tag"},
	}
}

func tagFilterSection(r *ext.UIRequest, st pageState, topTags []string, counts map[string]int, matchCount int, t *texts) *wire.Section {
	if len(topTags) == 0 && st.Tag == "" {
		return nil
	}
	sec := wire.Section{Title: t.tags}
	if seg := tagSegmented(r, st, topTags, t); seg != nil {
		sec.Items = append(sec.Items, *seg)
	} else {
		for _, tag := range topTags {
			title := fmt.Sprintf("#%s (%d)", tag, counts[tag])
			sec.Items = append(sec.Items, wire.Component{
				Type:   wire.ComponentRow,
				Title:  clipText(title, 1800),
				Action: &wire.Action{ID: "tag:" + tag},
			})
		}
	}
	if st.Tag != "" {
		sec.Items = append(sec.Items,
			wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.activeTag, st.Tag, matchCount), 1800), Style: wire.TextStyleSecondary},
			wire.Component{Type: wire.ComponentButton, Title: t.clearTag, Action: &wire.Action{ID: "clear-tag"}},
		)
	}
	if len(sec.Items) == 0 {
		return nil
	}
	return &sec
}

func pageTokenRef(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func memoTitle(item memo, fallbackID string) string {
	for _, candidate := range []string{item.Snippet, item.Content} {
		if s := sanitizeSingleLine(candidate); s != "" {
			return s
		}
	}
	if fallbackID != "" {
		return "#" + sanitizeSingleLine(fallbackID)
	}
	return "Memo"
}

// collectMemos reads the pages the view has gone through, the tokens in History and then PageToken, so that Load more
// answers the whole list, longer. It stops at maxViewRecords to keep the view within the SDK's component limit, and the
// page it returns carries a NextPageToken only while another page can be loaded.
func (a *app) collectMemos(ctx context.Context, snap appSnapshot, st pageState) (memoPage, error) {
	var out memoPage
	seenIDs := map[string]bool{}
	seenTokens := map[string]bool{}
	tokens := append(slices.Clone(st.History), st.PageToken)
	for _, token := range tokens {
		seenTokens[token] = true
	}
	for _, token := range tokens {
		if len(out.Memos) >= maxViewRecords {
			break
		}
		batch, err := snap.client.memos(ctx, snap.creator, st.View, st.Query, token)
		if err != nil {
			return memoPage{}, err
		}
		for _, item := range batch.Memos {
			id := memoID(item.Name)
			if id == "" || item.Creator != snap.creator || seenIDs[id] {
				continue
			}
			if sanitizeSingleLine(item.Snippet) == "" && sanitizeSingleLine(item.Content) == "" {
				continue
			}
			seenIDs[id] = true
			out.Memos = append(out.Memos, item)
			if len(out.Memos) >= maxViewRecords {
				break
			}
		}
		out.NextPageToken = batch.NextPageToken
	}
	if len(out.Memos) >= maxViewRecords || len(st.History)+1 >= maxViewPages || out.NextPageToken == "" || seenTokens[out.NextPageToken] || validPageToken(out.NextPageToken) != nil {
		out.NextPageToken = ""
	}
	return out, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	snap := a.snapshot()
	t := textsFor(r.Locale)
	if snap.client.base == "" || snap.client.token == "" || snap.creator == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig, "")}}}}, nil
	}
	switch st.Mode {
	case "create", "review-create", "edit", "review-edit":
		return a.editorView(r, st)
	case "detail":
		if err := validMemoID(st.MemoID); err != nil {
			return nil, err
		}
		item, err := snap.client.memo(ctx, st.MemoID)
		a.recordFor(snap.gen, err)
		if err != nil {
			return nil, err
		}
		if item.Creator != snap.creator {
			return nil, errors.New("this note belongs to another user")
		}
		st.DraftID = randomID()
		st = fitBoundedState(st)
		return detailView(r, st, item), nil
	case "":
	default:
		return nil, errors.New("invalid notes view")
	}
	if st.View == "" {
		st.View = "recent"
	}
	if st.View != "recent" && st.View != "pinned" && st.View != "search" {
		return nil, errors.New("invalid notes view")
	}
	var page memoPage
	if st.View != "search" || strings.TrimSpace(st.Query) != "" {
		var err error
		page, err = a.collectMemos(ctx, snap, st)
		a.recordFor(snap.gen, err)
		if err != nil {
			return nil, err
		}
	}
	st.NextToken = ""
	var more *wire.More
	if page.NextPageToken != "" {
		nextSt := st
		nextSt.History = append(slices.Clone(st.History), st.PageToken)
		nextSt.PageToken = page.NextPageToken
		moreVal := page.NextPageToken
		if len([]rune(moreVal)) > wire.StringMost {
			moreVal = pageTokenRef(page.NextPageToken)
			st.NextToken = page.NextPageToken
		}
		if len(ext.EncodeState(st)) <= wire.StateMost && len(ext.EncodeState(nextSt)) <= wire.StateMost {
			more = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"token": moreVal}}}
		} else {
			st.NextToken = ""
		}
	}
	if len(ext.EncodeState(st)) > wire.StateMost {
		st = fitBoundedState(st)
		if st.View == "" {
			st.View = "recent"
		}
	}
	v := &wire.View{Title: t.notes, State: ext.EncodeState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Filter: &wire.Filter{
		Name: "view", Title: t.notes, Value: st.View, Action: wire.Action{ID: "view"},
		Choices: []wire.Choice{{Value: "recent", Title: t.recent}, {Value: "pinned", Title: t.pinned}},
	}}
	if st.View == "search" {
		v.Filter.Value = "recent"
	}
	type listNote struct {
		id   string
		item memo
		tags []string
	}
	budget := maxTagViewBytes
	notes := make([]listNote, 0, len(page.Memos))
	tagCounts := map[string]int{}
	for _, item := range page.Memos {
		id := memoID(item.Name)
		if id == "" || item.Creator != snap.creator {
			continue
		}
		if sanitizeSingleLine(item.Snippet) == "" && sanitizeSingleLine(item.Content) == "" {
			continue
		}
		tags := memoTagsBudget(item, &budget)
		notes = append(notes, listNote{id: id, item: item, tags: tags})
		for _, tag := range tags {
			if _, ok := tagCounts[tag]; ok || len(tagCounts) < maxScanTags {
				tagCounts[tag]++
			}
		}
	}
	topTags := topTagNames(tagCounts, maxTagViewChips)
	matched := notes
	if st.Tag != "" {
		matched = make([]listNote, 0, len(notes))
		for _, note := range notes {
			if slices.Contains(note.tags, st.Tag) {
				matched = append(matched, note)
			}
		}
	}
	if tagSection := tagFilterSection(r, st, topTags, tagCounts, len(matched), t); tagSection != nil {
		v.Sections = append(v.Sections, *tagSection)
	}
	section := wire.Section{}
	for _, note := range matched {
		id, item := note.id, note.item
		title := memoTitle(item, id)
		subtitle := sanitizeSingleLine(item.UpdateTime)
		if item.Pinned {
			subtitle = "📌 " + subtitle
		}
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "memo-" + id,
			Title:    clipText(title, 1800),
			Subtitle: clipText(subtitle, 1800),
			Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": id}},
		})
	}
	section.Title = fmt.Sprintf(t.results, len(section.Items))
	if len(section.Items) == 0 {
		emptyTitle := t.noNotes
		if st.Tag != "" {
			emptyTitle = t.noTagNotes
		}
		section.Items = append(section.Items, emptyComponent(r, emptyTitle, ""))
	}
	if more != nil {
		section.More = more
	}
	createState := pageState{Mode: "create", DraftID: randomID(), Tag: st.Tag, View: st.View, Query: st.Query}
	v.Sections = append(v.Sections, section, wire.Section{Title: t.notes, Items: []wire.Component{{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: ext.EncodeState(createState)}}}}})
	return v, nil
}

func (a *app) editorView(r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	encoded := ext.EncodeState(st)
	if len(encoded) > wire.StateMost {
		return nil, errors.New("page state limit reached")
	}
	if st.Mode == "review-create" || st.Mode == "review-edit" {
		action := "confirm-create"
		backAction := "create"
		if st.Mode == "review-edit" {
			action = "confirm-edit"
			backAction = "edit"
		}
		safeContent := sanitizeMultiline(st.Content)
		items := textComponents(safeContent)
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: action, Confirm: t.save + "\n" + clipText(safeContent, 500)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: backAction}},
		)
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
	}
	action, title := "review-create", t.create
	if st.Mode == "edit" {
		action, title = "review-edit", t.edit
	}
	fieldValue := sanitizeMultiline(st.Content)
	if len([]rune(fieldValue)) > maxEditContentChars {
		fieldValue = clipText(fieldValue, maxEditContentChars)
	}
	return &wire.View{Title: title, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "content", Label: t.content, Value: fieldValue},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item memo) *wire.View {
	t := textsFor(r.Locale)
	st = fitBoundedState(st)
	pinTitle := t.pin
	pinned := true
	if item.Pinned {
		pinTitle, pinned = t.unpin, false
	}
	var items []wire.Component
	if updated := sanitizeSingleLine(item.UpdateTime); updated != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(updated, 100)})
	}
	safeContent := sanitizeMultiline(item.Content)
	if len([]rune(safeContent)) <= maxEditContentChars {
		edit := pageState{Mode: "edit", MemoID: st.MemoID, Content: safeContent, DraftID: randomID(), Tag: st.Tag, View: st.View, Query: st.Query}
		editState := ext.EncodeState(edit)
		if len(editState) > wire.StateMost {
			edit.Tag, edit.View, edit.Query = "", "", ""
			editState = ext.EncodeState(edit)
		}
		if len(editState) <= wire.StateMost {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: editState}}})
		}
	}
	title := memoTitle(item, st.MemoID)
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: pinTitle, Action: &wire.Action{ID: "pin", Values: map[string]string{"pinned": fmt.Sprint(pinned)}, Confirm: pinTitle + "\n" + clipText(title, 500)}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	v := &wire.View{Title: clipText(title, 1800), State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.notes, Items: items}}}
	if safeContent != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.content, Items: textComponents(clipText(safeContent, 60000))})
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

func strconvBool(value string) (bool, error) {
	if value == "true" {
		return true, nil
	}
	if value == "false" {
		return false, nil
	}
	return false, errors.New("invalid pinned flag")
}
