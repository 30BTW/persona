package main

import (
	"bytes"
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

const (
	uiCreatePrefix    = "ui-create:"
	maxDraftIDBytes   = maxRequestIDBytes - len(uiCreatePrefix)
	maxDraftTextBytes = 5000
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	// statusAllValue is the non-empty sentinel for the all-documents segmented
	// choice, because the wire omits an empty segmented value.
	statusAllValue           = "__all__"
	statusFilterActionPrefix = "status-filter:"
	// minActionValuesUIVersion is the first UI version whose app sends
	// Action.Values; older apps get the value in a colon-suffixed action ID.
	minActionValuesUIVersion = 4
	moreActionPrefix         = "more:"
	detailActionPrefix       = "detail:"
	createActionPrefix       = "create:"
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown export in both
	// bytes and characters; wire.StringMost is 2000.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
)

type pageState struct {
	Mode         string `json:"m,omitempty"`
	Query        string `json:"q,omitempty"`
	Offset       int    `json:"o,omitempty"`
	DocumentID   string `json:"i,omitempty"`
	CollectionID string `json:"c,omitempty"`
	Title        string `json:"t,omitempty"`
	Text         string `json:"b,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Status       string `json:"s,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func parseStatusFilter(raw string) (string, bool) {
	switch raw {
	case "all", statusAllValue:
		return "", true
	case "published", "draft":
		return raw, true
	default:
		return "", false
	}
}

func validDraftID(id string) bool {
	return len(id) > 0 && len(id) <= maxDraftIDBytes && strings.TrimSpace(id) != "" && !strings.ContainsFunc(id, isForbiddenSingleLineRune)
}

func encodePageState(st pageState) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictJSONObject([]byte(r.State), &st, strictJSONOptions{}); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Offset < 0 || st.Offset > maxPaginationOffset ||
		len([]rune(st.Query)) > maxQueryChars ||
		(st.DocumentID != "" && !validDocumentID(st.DocumentID)) ||
		(st.CollectionID != "" && st.CollectionID != "personal" && !uuidPattern.MatchString(st.CollectionID)) ||
		len([]rune(st.Title)) > 150 ||
		len(st.Text) > 11000 ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) ||
		!validStatusFilter(st.Status) ||
		len(encodePageState(st)) > wire.StateMost {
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
	if strings.HasPrefix(r.Action, moreActionPrefix) {
		offset, err := parsePositiveOffset(strings.TrimPrefix(r.Action, moreActionPrefix))
		if err != nil {
			return nil, errors.New("invalid next page")
		}
		st.Offset = offset
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) {
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if !validDocumentID(id) {
			return nil, errors.New("invalid document ID")
		}
		st.Mode, st.DocumentID, st.ShowMarkdown = "detail", id, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, createActionPrefix) {
		colID := strings.TrimPrefix(r.Action, createActionPrefix)
		if colID != "personal" && !uuidPattern.MatchString(colID) {
			return nil, errors.New("invalid collection ID")
		}
		st = pageState{Mode: "create", CollectionID: colID, DraftID: randomID()}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == "status-filter" || strings.HasPrefix(r.Action, statusFilterActionPrefix) {
		if st.Mode != "" {
			return nil, errors.New("status filter is only available in the search results view")
		}
		raw := r.Values["status"]
		if r.Action != "status-filter" {
			raw = strings.TrimPrefix(r.Action, statusFilterActionPrefix)
		}
		filter, ok := parseStatusFilter(raw)
		if !ok {
			return nil, errors.New("invalid status filter")
		}
		st.Status = filter
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == "clear-status-filter" {
		if st.Mode != "" {
			return nil, errors.New("status filter is only available in the search results view")
		}
		st.Status = ""
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		st = pageState{Query: strings.TrimSpace(clipText(r.Values["q"], maxQueryChars)), Status: st.Status}
	case "more":
		offset, err := parsePositiveOffset(r.Values["offset"])
		if err != nil {
			return nil, errors.New("invalid next page")
		}
		st.Offset = offset
		st.ShowMarkdown = false
	case "detail":
		if !validDocumentID(r.Values["id"]) {
			return nil, errors.New("invalid document ID")
		}
		st.Mode, st.DocumentID, st.ShowMarkdown = "detail", r.Values["id"], false
	case "back":
		st.Mode, st.DocumentID, st.ShowMarkdown = "", "", false
	case "markdown":
		if st.Mode != "detail" || !validDocumentID(st.DocumentID) {
			return nil, errors.New("document is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "collections":
		st.Mode, st.DocumentID, st.ShowMarkdown = "collections", "", false
		st.Title, st.Text, st.DraftID, st.CollectionID = "", "", "", ""
	case "create":
		if st.Mode != "review-create" {
			colID := r.Values["collection_id"]
			if colID != "personal" && !uuidPattern.MatchString(colID) {
				return nil, errors.New("invalid collection ID")
			}
			st = pageState{Mode: "create", CollectionID: colID, DraftID: randomID()}
		} else {
			st.Mode = "create"
		}
	case "personal":
		st = pageState{Mode: "create", CollectionID: "personal", DraftID: randomID()}
	case "review-create":
		in := createArgs{CollectionID: st.CollectionID, Title: strings.TrimSpace(r.Values["title"]), Text: strings.TrimSpace(r.Values["text"])}
		if err := in.validate(); err != nil || !validDraftID(st.DraftID) || len(in.Text) > maxDraftTextBytes {
			return nil, errors.New("the Web draft must be valid and at most 5000 UTF-8 bytes")
		}
		st.Title, st.Text, st.Mode = in.Title, in.Text, "review-create"
		if len(encodePageState(st)) > wire.StateMost {
			return nil, errors.New("the Web draft exceeds the page state size limit")
		}
	case "confirm-create":
		in := createArgs{CollectionID: st.CollectionID, Title: st.Title, Text: st.Text}
		if err := in.validate(); err != nil || !validDraftID(st.DraftID) || st.Mode != "review-create" || len(st.Text) > maxDraftTextBytes {
			return nil, errors.New("a valid reviewed document draft is required")
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiCreatePrefix+st.DraftID, "outline_create_document", raw)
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

// maxViewRecords is half the SDK's component limit: a result renders a row and a context line.
const (
	maxViewRecords = 125
	maxViewPages   = 10
)

func documentKey(id string) string {
	key := "document-" + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return "document-" + hex.EncodeToString(sum[:])
}

func documentTitle(item document) string {
	return documentTitleFor(item, textsFor("en"))
}

func documentTitleFor(item document, t *texts) string {
	for _, candidate := range []string{item.Title, item.ID} {
		if s := cleanSingleLine(candidate); s != "" {
			return s
		}
	}
	if t == nil {
		t = textsFor("en")
	}
	return t.untitledDocument
}

// encodeListState writes the list page state within wire.StateMost, dropping
// non-list fields first so an oversized state never rides on a view.
func encodeListState(st pageState) string {
	if raw := encodePageState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	clean := pageState{Query: st.Query, Offset: st.Offset, Status: st.Status}
	if raw := encodePageState(clean); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return encodePageState(pageState{})
}

// encodeCollectionsState writes the collections page state within
// wire.StateMost, degrading from the full state to the collections mode with
// its status and then to the collections mode alone.
func encodeCollectionsState(st pageState) string {
	if raw := encodePageState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	clean := pageState{Mode: "collections", Status: st.Status}
	if raw := encodePageState(clean); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return encodePageState(pageState{Mode: "collections"})
}

type resultScan struct {
	Results      []searchResult
	Next         int
	More         bool
	HasUnscanned bool
	Truncated    bool
}

// collectResults reads the batches from the start through the one at offset so that Load more answers the whole list,
// longer. It stops at maxViewRecords to keep the view within the SDK's component limit, and reports whether another
// batch can be loaded, where it starts, whether unscanned server pages remain and whether the loaded set was capped.
func (a *app) collectResults(ctx context.Context, c *client, query string, offset int) (resultScan, error) {
	var out []searchResult
	seenIDs := map[string]bool{}
	seenOffsets := map[int]bool{}
	next, more, pages := 0, false, 0
	droppedInPage := false
	pos := 0
	for len(out) < maxViewRecords && pages < maxViewPages {
		if seenOffsets[pos] {
			more = false
			break
		}
		seenOffsets[pos] = true
		pages++
		page, err := c.search(ctx, query, pos)
		if err != nil {
			return resultScan{}, err
		}
		for _, result := range page.Data {
			item := result.Document
			if !validDocumentID(item.ID) || cleanSingleLine(item.Title) == "" || item.ArchivedAt != "" || item.DeletedAt != "" || seenIDs[item.ID] {
				continue
			}
			if len(out) >= maxViewRecords {
				droppedInPage = true
				break
			}
			seenIDs[item.ID] = true
			out = append(out, result)
		}
		if next, more, err = nextOffset(page.Pagination, pos); err != nil {
			return resultScan{}, err
		}
		if len(out) >= maxViewRecords || pages >= maxViewPages || !more || pos >= offset {
			break
		}
		pos = next
	}
	hasUnscanned := more || droppedInPage
	return resultScan{
		Results:      out,
		Next:         next,
		More:         more && len(out) < maxViewRecords && pages < maxViewPages && !seenOffsets[next],
		HasUnscanned: hasUnscanned,
		Truncated:    hasUnscanned && (len(out) >= maxViewRecords || pages >= maxViewPages),
	}, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("invalid UI request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || c.base == "" || c.token == "" || c.tokenInvalid {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{emptyComponent(r, t.missingConfig)}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return createView(r, st), nil
	}
	token := c.token
	if st.Mode == "collections" {
		page, err := c.collections(ctx, 0)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		section := wire.Section{Title: t.collections}
		seenCol := map[string]bool{}
		for _, item := range page.Data {
			if item.ID == "" || item.ArchivedAt != "" || item.DeletedAt != "" || !uuidPattern.MatchString(item.ID) || seenCol[item.ID] {
				continue
			}
			seenCol[item.ID] = true
			name := redactInline(item.Name, token)
			if name == "" {
				name = item.ID
			}
			createAction := &wire.Action{ID: "create", Values: map[string]string{"collection_id": item.ID}}
			if r != nil && r.UIVersion < minActionValuesUIVersion && len(createActionPrefix)+len(item.ID) <= 128 {
				createAction.ID = createActionPrefix + item.ID
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: "collection-" + item.ID, Title: clipText(name, 1800), Subtitle: clipText(redactInline(item.Permission, token), 200), Action: createAction})
			if len(section.Items) >= maxViewRecords {
				break
			}
		}
		if len(section.Items) == 0 {
			section.Items = append(section.Items, emptyComponent(r, t.noCollections))
		}
		return &wire.View{Title: t.collections, State: encodeCollectionsState(st), Sections: []wire.Section{section, {Items: []wire.Component{{Type: wire.ComponentButton, Title: t.personal, Action: &wire.Action{ID: "personal"}}, {Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}}}}, nil
	}
	if st.Mode == "detail" {
		item, err := c.document(ctx, st.DocumentID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, c.token), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid knowledge view")
	}
	var v *wire.View
	section := wire.Section{Title: t.results}
	var filterSection *wire.Section
	if st.Query == "" {
		section.Items = append(section.Items, emptyComponent(r, t.searchHint))
		v = &wire.View{Title: t.knowledge, State: encodeListState(st), Search: &wire.Search{Placeholder: t.search, Action: wire.Action{ID: "search"}}}
	} else {
		scan, err := a.collectResults(ctx, c, st.Query, st.Offset)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		loaded := make([]searchResult, 0, len(scan.Results))
		for _, result := range scan.Results {
			item := result.Document
			title := redactInline(item.Title, token)
			if !validDocumentID(item.ID) || title == "" || item.ArchivedAt != "" || item.DeletedAt != "" {
				continue
			}
			loaded = append(loaded, result)
		}
		loadedTotal := len(loaded)
		matched := 0
		for _, result := range loaded {
			item := result.Document
			published := documentIsPublished(item)
			if st.Status == "published" && !published {
				continue
			}
			if st.Status == "draft" && published {
				continue
			}
			title := redactInline(item.Title, token)
			rowAction := &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
			if r != nil && r.UIVersion < minActionValuesUIVersion && len(detailActionPrefix)+len(item.ID) <= 128 {
				rowAction.ID = detailActionPrefix + item.ID
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: documentKey(item.ID), Title: clipText(title, 1800), Subtitle: clipText(redactInline(item.UpdatedAt, token), 200), Action: rowAction})
			if snippet := redactInline(result.Context, token); snippet != "" {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(snippet, 1800), Style: wire.TextStyleSecondary})
			}
			matched++
		}
		if matched == 0 {
			emptyTitle := t.noDocuments
			if st.Status != "" {
				if scan.HasUnscanned {
					emptyTitle = t.noFilteredWithMore
				} else {
					emptyTitle = t.noFilteredDocuments
				}
			}
			section.Items = append(section.Items, emptyComponent(r, emptyTitle))
		}
		if scan.Truncated && loadedTotal > 0 {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, loadedTotal), 1800)
		}
		if scan.More && scan.Next > 0 {
			nextState := st
			nextState.Offset = scan.Next
			nextRaw := encodePageState(nextState)
			if nextRaw != "" && len(nextRaw) <= wire.StateMost {
				moreAction := wire.Action{ID: "more", Values: map[string]string{"offset": fmt.Sprint(scan.Next)}}
				if r != nil && r.UIVersion < minActionValuesUIVersion {
					moreAction.ID = moreActionPrefix + fmt.Sprint(scan.Next)
				}
				section.More = &wire.More{Title: t.more, Action: moreAction}
			}
		}
		v = &wire.View{Title: t.knowledge, State: encodeListState(st), Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
		fs := statusFilterSection(r, t, st.Status, matched)
		filterSection = &fs
	}
	sections := []wire.Section{section}
	if filterSection != nil {
		sections = append(sections, *filterSection)
	}
	collectionsState := pageState{Mode: "collections", Query: st.Query, Offset: st.Offset, Status: st.Status}
	collectionsPush := encodeCollectionsState(collectionsState)
	sections = append(sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "collections", Push: &wire.Push{Title: t.collections, State: collectionsPush}}}}})
	v.Sections = sections
	return v, nil
}

func createView(r *ext.UIRequest, st pageState) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	state := encodePageState(st)
	if len(state) > wire.StateMost {
		trimmed := st
		trimmed.Text = ""
		state = encodePageState(trimmed)
	}
	if st.Mode == "review-create" {
		title := clipText(sanitizeSingleLine(st.Title), 1800)
		if title == "" {
			title = t.create
		}
		confirm := clipText(t.create+"\n"+title+"\n"+t.draftNotice, wire.StringMost)
		items := []wire.Component{{Type: wire.ComponentText, Text: title}, {Type: wire.ComponentText, Text: t.draftNotice}}
		items = append(items, textComponents(clipText(sanitizeMultiline(st.Text), 10000))...)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: confirm}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: state, Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	return &wire.View{Title: t.create, State: state, Sections: []wire.Section{{Title: t.draftNotice, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title, Value: clipText(st.Title, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "text", Label: t.text, Value: clipText(st.Text, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
	}}}}
}

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

// buildMarkdownExport renders the document title and body as copyable Markdown.
// Text is normalized (controls, BiDi overrides, U+200B and invisible format
// characters removed) before credential redaction while keeping line breaks,
// and body lines are included only as whole lines within both the 2000-character
// and 2000-byte limits.
func buildMarkdownExport(item document, t *texts, token string) markdownExport {
	title := strings.TrimSpace(redactInline(item.Title, token))
	if title == "" {
		title = strings.TrimSpace(redactInline(documentTitleFor(item, t), token))
	}
	if title == "" && t != nil {
		title = t.untitledDocument
	}
	title = clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes)
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")
	cleanBody := strings.Trim(redactMultiline(item.Text, token), "\n")
	if strings.TrimSpace(cleanBody) == "" {
		return markdownExport{Text: strings.TrimRight(b.String(), "\n"), HasContent: false}
	}
	lines := strings.Split(cleanBody, "\n")
	shown := 0
	runes := utf8.RuneCountInString(b.String())
	bytesLen := b.Len()
	for _, line := range lines {
		piece := line
		if shown > 0 {
			piece = "\n" + line
		}
		pieceRunes := utf8.RuneCountInString(piece)
		if bytesLen+len(piece) > maxMarkdownBytes || runes+pieceRunes > maxMarkdownRunes {
			break
		}
		b.WriteString(piece)
		bytesLen += len(piece)
		runes += pieceRunes
		shown++
	}
	text := b.String()
	if shown == 0 {
		text = strings.TrimRight(text, "\n")
	}
	return markdownExport{
		Text:       text,
		Shown:      shown,
		Total:      len(lines),
		Truncated:  shown < len(lines),
		HasContent: true,
	}
}

func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func emptyComponent(r *ext.UIRequest, title string) wire.Component {
	if r != nil && r.UIVersion >= minEmptyUIVersion {
		return wire.Component{Type: wire.ComponentEmpty, Title: clipText(title, 1800)}
	}
	return wire.Component{Type: wire.ComponentText, Text: clipText(title, 1800), Style: wire.TextStyleSecondary}
}

// statusFilterSection draws the All / Published / Draft filter for the loaded
// search results. On UI version 2 and newer it uses one segmented control when
// every option title fits the 12-character limit; older apps and longer labels
// get buttons whose action ids carry the status for apps before UI version 4
// that drop Action.Values.
func statusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) wire.Section {
	sec := wire.Section{Title: t.statusFilter}
	activeTitle := t.allDocuments
	switch active {
	case "published":
		activeTitle = t.publishedDocuments
	case "draft":
		activeTitle = t.draftDocuments
	}
	sec.Items = append(sec.Items, wire.Component{
		Type: wire.ComponentText, Style: wire.TextStyleSecondary,
		Text: clipText(fmt.Sprintf(t.activeStatusFilter, activeTitle, matched), 1800),
	})
	type option struct{ value, title string }
	options := []option{
		{statusAllValue, t.allDocuments},
		{"published", t.publishedDocuments},
		{"draft", t.draftDocuments},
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
		activeValue := statusAllValue
		if active == "published" || active == "draft" {
			activeValue = active
		}
		choices := make([]wire.Choice, 0, len(options))
		for _, opt := range options {
			choices = append(choices, wire.Choice{Value: opt.value, Title: opt.title})
		}
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentSegmented, Name: "status", Choices: choices, Value: activeValue,
			Action: &wire.Action{ID: "status-filter"},
		})
	} else {
		for _, opt := range options {
			suffix := opt.value
			if suffix == statusAllValue {
				suffix = "all"
			}
			sec.Items = append(sec.Items, wire.Component{
				Type: wire.ComponentButton, Title: opt.title,
				Action: &wire.Action{ID: statusFilterActionPrefix + suffix, Values: map[string]string{"status": suffix}},
			})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentButton, Title: t.clearStatusFilter,
			Action: &wire.Action{ID: "clear-status-filter"},
		})
	}
	return sec
}

func detailView(r *ext.UIRequest, st pageState, item document) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item document, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	md := buildMarkdownExport(item, t, token)
	viewState := st
	if !md.HasContent {
		viewState.ShowMarkdown = false
	}
	state := encodePageState(viewState)
	if state == "" || len(state) > wire.StateMost {
		for _, candidate := range []pageState{
			{Mode: "detail", DocumentID: st.DocumentID, Status: st.Status, ShowMarkdown: viewState.ShowMarkdown},
			{Mode: "detail", DocumentID: st.DocumentID, Status: st.Status},
			{Mode: "detail", DocumentID: st.DocumentID},
			{Mode: "detail"},
		} {
			if raw := encodePageState(candidate); raw != "" && len(raw) <= wire.StateMost {
				state = raw
				break
			}
		}
	}
	title := clipText(redactInline(documentTitleFor(item, t), token), 1800)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: clipText(t.updated+": "+redactInline(item.UpdatedAt, token), 1800)},
	}
	if md.HasContent {
		mdTitle := t.showMarkdown
		if viewState.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: state, Sections: []wire.Section{{Title: t.knowledge, Items: items}}}
	body := redactMultiline(item.Text, token)
	v.Sections = append(v.Sections, wire.Section{Title: t.document, Items: textComponents(clipText(body, 50000))})
	if viewState.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	return v
}

func parsePositiveOffset(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, errors.New("empty offset")
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 || n > maxPaginationOffset {
		return 0, errors.New("invalid offset")
	}
	return n, nil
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
