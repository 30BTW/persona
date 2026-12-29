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
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewRecords  = 250
	maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")
	// kindAllValue is the segmented choice for the unfiltered list. The page
	// state stores "" for all kinds, while the wire needs a non-empty choice.
	kindAllValue     = "all"
	kindActionPrefix = "kind:"
	clearKindAction  = "clear-kind-filter"
	// minSegmentedUIVersion, minActionValuesUIVersion and minCodeUIVersion are
	// the first UI versions that know the segmented and code components and
	// that send Action.Values. Older apps get buttons and code-styled text.
	minSegmentedUIVersion    = 2
	minActionValuesUIVersion = 4
	minCodeUIVersion         = 4
	maxActionIDRunes         = 128
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown excerpt export
	// to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes = 2000
	maxMarkdownRunes = 2000
	queryRefBytes    = 8
	maxQueryRefBytes = 64
)

func boundedKey(prefix, raw string) string {
	key := prefix + raw
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + hex.EncodeToString(sum[:])
}

func fileTitle(displayName, relPath string) string {
	return fileTitleFor(locales["en"], displayName, relPath)
}

func fileTitleFor(t *texts, displayName, relPath string) string {
	if s := sanitizeSingleLine(displayName); s != "" {
		return s
	}
	if base := sanitizeSingleLine(path.Base(relPath)); base != "" && base != "." && base != "/" {
		return base
	}
	if s := sanitizeSingleLine(relPath); s != "" {
		return s
	}
	if t != nil && t.fileFallback != "" {
		return t.fileFallback
	}
	return "File"
}

type pageState struct {
	Mode         string `json:"m,omitempty"`
	Query        string `json:"q,omitempty"`
	QueryRef     string `json:"r,omitempty"`
	QueryRefAlt  string `json:"qr,omitempty"`
	Path         string `json:"p,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Text         string `json:"t,omitempty"`
	Kind         string `json:"k,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func randomQueryRef() string {
	var b [queryRefBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func validQueryRef(ref string) error {
	if len(ref) == 0 || len(ref) > maxQueryRefBytes || strings.TrimSpace(ref) != ref || !utf8.ValidString(ref) {
		return errors.New("invalid query reference")
	}
	for _, r := range ref {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r) {
			return errors.New("invalid query reference")
		}
	}
	return nil
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func normalizePageKind(kind string) (string, bool) {
	switch kind {
	case "", "all":
		return "", true
	case "markdown", "text":
		return kind, true
	default:
		return "", false
	}
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st, "m", "q", "r", "qr", "p", "d", "t", "k", "x"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if len(st.Mode) > 30 || len(st.Path) > 500 || !utf8.ValidString(st.Path) || len(st.Text) > 10000 || !utf8.ValidString(st.Text) {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "detail", "create", "review-create":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.QueryRefAlt != "" {
		if st.QueryRef != "" && st.QueryRef != st.QueryRefAlt {
			return pageState{}, errors.New("invalid page state")
		}
		st.QueryRef = st.QueryRefAlt
	}
	st.QueryRefAlt = ""
	if st.QueryRef != "" {
		if st.Query != "" || validQueryRef(st.QueryRef) != nil {
			return pageState{}, errors.New("invalid page state")
		}
	} else if st.Query != "" {
		if _, err := validQuery(st.Query); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	kind, ok := normalizePageKind(st.Kind)
	if !ok {
		return pageState{}, errors.New("invalid page state")
	}
	st.Kind = kind
	if st.DraftID != "" {
		if err := validDraftID(st.DraftID); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Path != "" {
		for _, rn := range st.Path {
			if hasUnsafeInlineChar(rn) {
				return pageState{}, errors.New("invalid page state")
			}
		}
		if (st.Mode == "detail" || st.Mode == "review-create") && !validRemotePath(st.Path) {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

// encodePageState writes the page state within the wire's 16 KB limit. An
// oversized state first drops display-only fields and list filters, then the
// draft fields, so an oversized state never rides on a view or mixes another
// page's state.
func encodePageState(st pageState) string {
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.ShowMarkdown, st.Kind = false, ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Query, st.QueryRef, st.QueryRefAlt = "", "", ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Text = ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	st.Path, st.DraftID, st.Mode = "", "", ""
	if raw := ext.EncodeState(st); raw != "" && len(raw) <= wire.StateMost {
		return raw
	}
	return ext.EncodeState(pageState{})
}

// queryState returns either the query itself when redaction leaves it
// unchanged, or an opaque short reference for a query that needs redaction.
func (a *app) queryState(raw, username, password string) (string, string) {
	if raw == "" {
		return "", ""
	}
	if redactInline(raw, username, password) == raw {
		return raw, ""
	}
	return "", a.rememberQuery(raw)
}

func (a *app) searchMarkers(username, password string) []string {
	markers := []string{redactedMarker}
	if marker := chooseRedactionMarker(collectSecretSet(username, password)); marker != "" && marker != redactedMarker {
		markers = append(markers, marker)
	}
	return markers
}

func kindActionValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "markdown", "text":
		return raw, true
	}
	return "", false
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if r.Action == "kind" || strings.HasPrefix(r.Action, kindActionPrefix) {
		if st.Mode != "" {
			return nil, errors.New("kind filter is only available in the search results view")
		}
		var clean string
		if r.Action == "kind" {
			var ok bool
			clean, ok = kindActionValue(r.Values["kind"])
			if !ok {
				return nil, errors.New("invalid kind filter")
			}
		} else {
			raw := strings.TrimPrefix(r.Action, kindActionPrefix)
			if raw == "" {
				return nil, errors.New("invalid kind filter")
			}
			if value := r.Values["kind"]; value != "" && value != raw {
				return nil, errors.New("invalid kind filter")
			}
			var ok bool
			clean, ok = kindActionValue(raw)
			if !ok {
				return nil, errors.New("invalid kind filter")
			}
		}
		st.Kind, st.ShowMarkdown = clean, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if r.Action == clearKindAction {
		if st.Mode != "" {
			return nil, errors.New("kind filter is only available in the search results view")
		}
		st.Kind, st.ShowMarkdown = "", false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "search":
		rawQ := r.Values["q"]
		if !utf8.ValidString(rawQ) {
			return nil, errors.New("filename search must be valid UTF-8")
		}
		for _, rn := range rawQ {
			if rn == '%' || hasUnsafeInlineChar(rn) {
				return nil, errors.New("filename search must be at most 100 characters without wildcards")
			}
		}
		rawQuery := clipText(strings.TrimSpace(rawQ), maxQueryChars)
		cl, _, _ := a.snapshot()
		username, password := "", ""
		if cl != nil {
			username, password = cl.username, cl.password
		}
		query, ref := a.queryState(rawQuery, username, password)
		st = pageState{Mode: "", Query: query, QueryRef: ref}
	case "detail":
		if !validRemotePath(r.Values["path"]) {
			return nil, errors.New("invalid file path")
		}
		st = pageState{Mode: "detail", Query: st.Query, QueryRef: st.QueryRef, Path: r.Values["path"], Kind: st.Kind}
	case "back":
		st = pageState{Query: st.Query, QueryRef: st.QueryRef, Kind: st.Kind}
	case "create":
		if st.Mode == "review-create" && validDraftID(st.DraftID) == nil {
			st = pageState{Mode: "create", DraftID: st.DraftID, Path: st.Path, Text: st.Text}
		} else {
			st = pageState{Mode: "create", DraftID: randomID()}
		}
	case "review-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("a valid reviewed note draft is required")
		}
		in := createArgs{Path: strings.TrimSpace(r.Values["path"]), Text: strings.TrimSpace(r.Values["text"])}
		if err := in.validate(); err != nil || len(in.Text) > 10000 {
			return nil, errors.New("the Web note must have a new .md path and at most 10000 UTF-8 bytes")
		}
		st = pageState{Mode: "review-create", DraftID: st.DraftID, Path: in.Path, Text: in.Text}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit; use the nextcloud_create_note action")
		}
	case "confirm-create":
		in := createArgs{Path: st.Path, Text: st.Text}
		if err := in.validate(); err != nil || st.Mode != "review-create" || validDraftID(st.DraftID) != nil || len(st.Text) > 10000 {
			return nil, errors.New("a valid reviewed note draft is required")
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "nextcloud_create_note", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: clipText(out.Text, wire.StringMost), Pop: true}, nil
	case "markdown":
		if st.Mode != "detail" || !validRemotePath(st.Path) {
			return nil, errors.New("a file is required to toggle the Markdown excerpt")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("invalid page request")
	}
	if st.QueryRef == "" && st.QueryRefAlt != "" {
		st.QueryRef = st.QueryRefAlt
	}
	st.QueryRefAlt = ""
	t := textsFor(r.Locale)
	cl, _, _ := a.snapshot()
	if cl == nil || cl.base == "" || cl.username == "" || cl.password == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	kind, ok := normalizePageKind(st.Kind)
	if !ok {
		return nil, errors.New("invalid page state")
	}
	st.Kind = kind
	if st.Mode == "create" || st.Mode == "review-create" {
		if st.Mode == "create" && st.DraftID == "" {
			st.DraftID = randomID()
		}
		if st.Mode == "review-create" {
			if err := (createArgs{Path: st.Path, Text: st.Text}).validate(); err != nil || validDraftID(st.DraftID) != nil || len(st.Text) > 10000 {
				return nil, errors.New("a valid reviewed note draft is required")
			}
		}
		clean := pageState{Mode: st.Mode, DraftID: st.DraftID, Path: st.Path, Text: st.Text}
		if len(ext.EncodeState(clean)) > wire.StateMost {
			return nil, errors.New("note draft exceeds page state limit; use the nextcloud_create_note action")
		}
		return createView(r, clean), nil
	}
	if st.Mode == "detail" {
		if !validRemotePath(st.Path) || redactInline(st.Path, cl.username, cl.password) != st.Path {
			return nil, errors.New("invalid file path")
		}
		item, text, err := cl.file(ctx, cl.username, st.Path)
		a.noteOutcome(cl, err)
		if err != nil {
			return nil, err
		}
		clean := pageState{Mode: "detail", Path: st.Path, Kind: st.Kind, ShowMarkdown: st.ShowMarkdown}
		if st.QueryRef != "" {
			if _, ok := a.lookupQuery(st.QueryRef); ok {
				clean.QueryRef = st.QueryRef
			}
		} else if st.Query != "" {
			clean.Query, clean.QueryRef = a.queryState(st.Query, cl.username, cl.password)
		}
		return detailViewWithCredentials(r, clean, item, text, cl.username, cl.password), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid file view")
	}
	var rawQuery, displayQuery string
	clean := pageState{Kind: st.Kind}
	if st.QueryRef != "" {
		if raw, ok := a.lookupQuery(st.QueryRef); ok {
			rawQuery = raw
			displayQuery = clipText(redactInline(raw, cl.username, cl.password), maxQueryChars)
			clean.QueryRef = st.QueryRef
		} else {
			// An evicted, expired or restarted handle falls back to the empty
			// search state and never searches a redacted placeholder.
			clean = pageState{}
		}
	} else if st.Query != "" {
		markers := a.searchMarkers(cl.username, cl.password)
		containsMarker := false
		for _, marker := range markers {
			if strings.Contains(st.Query, marker) {
				containsMarker = true
				break
			}
		}
		if !containsMarker {
			rawQuery = st.Query
			displayQuery = clipText(redactInline(rawQuery, cl.username, cl.password), maxQueryChars)
			if displayQuery != rawQuery {
				clean.QueryRef = a.rememberQuery(rawQuery)
			} else {
				clean.Query = rawQuery
			}
		} else {
			clean = pageState{}
		}
	}
	v := &wire.View{Title: t.files, State: encodePageState(clean), Search: &wire.Search{Placeholder: t.search, Value: displayQuery, Action: wire.Action{ID: "search"}}}
	section := wire.Section{Title: t.files}
	var kindSection *wire.Section
	if rawQuery == "" {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.searchHint})
	} else {
		items, err := cl.search(ctx, cl.username, rawQuery)
		a.noteOutcome(cl, err)
		if err != nil {
			return nil, err
		}
		prefix := "/remote.php/dav/files/" + cl.username + "/"
		seen := map[string]bool{}
		loaded := make([]digestEntry, 0, len(items))
		for _, item := range items {
			if item.Href == "" || seen[item.Href] {
				continue
			}
			seen[item.Href] = true
			relPath := strings.TrimPrefix(item.Href, prefix)
			if redactInline(relPath, cl.username, cl.password) != relPath || redactInline(item.Href, cl.username, cl.password) != item.Href {
				continue
			}
			loaded = append(loaded, digestEntry{Path: relPath, Item: item, Kind: classifyFileKind(item.ContentType, relPath)})
		}
		visible := loaded
		if clean.Kind != "" {
			visible = make([]digestEntry, 0, len(loaded))
			for _, entry := range loaded {
				if entry.Kind == clean.Kind {
					visible = append(visible, entry)
				}
			}
		}
		rendered := 0
		for _, entry := range visible {
			if rendered >= maxViewRecords {
				break
			}
			relPath := entry.Path
			title := clipText(redactInline(fileTitleFor(t, entry.Item.DisplayName, relPath), cl.username, cl.password), 1800)
			action := &wire.Action{ID: "detail", Values: map[string]string{"path": relPath}}
			if r.UIVersion == 3 {
				// UI version 3 knows Push but not Action.Values, so old apps
				// open the detail page through a pushed page state.
				action.Push = &wire.Push{Title: clipText(title, wire.StringMost), State: encodePageState(pageState{Mode: "detail", Query: clean.Query, QueryRef: clean.QueryRef, Path: relPath, Kind: clean.Kind})}
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("file-", entry.Item.Href),
				Title:    title,
				Subtitle: fileMetadataRedacted(entry.Item, cl.username, cl.password),
				Action:   action,
			})
			rendered++
		}
		if len(visible) == 0 {
			emptyTitle := t.noFiles
			if clean.Kind != "" {
				emptyTitle = t.noKindFiles
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		if len(visible) > rendered {
			section.Footer = clipText(fmt.Sprintf(t.listTruncated, rendered), 1800)
		}
		kindSection = buildKindSection(r, t, clean.Kind, len(visible))
	}
	v.Sections = []wire.Section{section}
	if kindSection != nil {
		v.Sections = append(v.Sections, *kindSection)
	}
	v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: encodePageState(pageState{Mode: "create", DraftID: randomID()})}}}}})
	return v, nil
}

func kindLabel(t *texts, kind string) string {
	switch kind {
	case "markdown":
		return t.kindMarkdown
	case "text":
		return t.kindText
	default:
		return t.allKinds
	}
}

func kindChoices(t *texts) []wire.Choice {
	return []wire.Choice{
		{Value: kindAllValue, Title: t.allKinds},
		{Value: "markdown", Title: t.kindMarkdown},
		{Value: "text", Title: t.kindText},
	}
}

// segmentedChoicesFit reports whether choices meet the wire's segmented limits:
// two to five choices, each title (or value when untitled) at most 12 runes.
func segmentedChoicesFit(choices []wire.Choice) bool {
	if len(choices) < 2 || len(choices) > 5 {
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

// buildKindSection builds the bounded all, markdown and text quick filter for
// the loaded search results. On UI version 2 and newer a segmented control is
// used only when every choice title fits the 12-character limit; older apps
// and long labels get buttons, with the kind carried in the action id below UI
// version 4. A dedicated clear action is offered while a filter is active.
func buildKindSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	if active != "markdown" && active != "text" {
		active = ""
	}
	choices := kindChoices(t)
	sec := &wire.Section{Title: t.kindFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeKind, kindLabel(t, active), matched), 1800),
		})
	}
	activeValue := kindAllValue
	if active != "" {
		activeValue = active
	}
	if r != nil && r.UIVersion >= minSegmentedUIVersion && segmentedChoicesFit(choices) {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "kind", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "kind"}})
	} else {
		for _, ch := range choices {
			action := &wire.Action{ID: "kind", Values: map[string]string{"kind": ch.Value}}
			if r != nil && r.UIVersion < minActionValuesUIVersion {
				action = &wire.Action{ID: kindActionPrefix + ch.Value, Values: map[string]string{"kind": ch.Value}}
			}
			if utf8.RuneCountInString(action.ID) > maxActionIDRunes {
				continue
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(ch.Title, 200), Action: action})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearKind, Action: &wire.Action{ID: clearKindAction}})
	}
	return sec
}

func createView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	if st.Mode == "review-create" {
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(st.Path, 1800)}, {Type: wire.ComponentText, Text: t.noOverwrite}}
		items = append(items, textComponents(st.Text)...)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+st.Path+"\n"+t.noOverwrite, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: encodePageState(st), Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	return &wire.View{Title: t.create, State: encodePageState(st), Sections: []wire.Section{{Title: t.noOverwrite, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "path", Label: t.path, Value: clipText(st.Path, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "text", Label: t.text, Value: clipText(st.Text, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func fileMetadata(item fileEntry) string {
	return fileMetadataRedacted(item, "", "")
}

func fileMetadataRedacted(item fileEntry, username, password string) string {
	var parts []string
	if kind := sanitizeSingleLine(item.ContentType); kind != "" {
		parts = append(parts, kind)
	}
	parts = append(parts, fileSize(item.ContentLength))
	if modified := sanitizeSingleLine(item.LastModified); modified != "" {
		parts = append(parts, modified)
	}
	return clipText(redactInline(strings.Join(parts, " · "), username, password), 1800)
}

func fileSize(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size := float64(n) / 1024
	i := 0
	// Promote a rounded 1024 to the next unit.
	for math.Round(size*10) >= 10240 {
		size /= 1024
		i++
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", size), ".0") + " " + units[i]
}

type markdownExport struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
}

func splitExportLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// buildFileMarkdownExport normalizes the text first (control characters, BiDi
// overrides, U+200B and invisible format characters removed; line breaks
// preserved), then redacts credentials. Whole lines are included only while
// the export stays within maxMarkdownRunes and maxMarkdownBytes.
func buildFileMarkdownExport(text, username, password string) markdownExport {
	cleaned := redactMultiline(sanitizeMultilineText(text), username, password)
	if strings.TrimSpace(cleaned) == "" {
		return markdownExport{}
	}
	lines := splitExportLines(cleaned)
	if len(lines) == 0 {
		return markdownExport{}
	}
	total := len(lines)
	var out strings.Builder
	shown := 0
	usedRunes := 0
	usedBytes := 0
	for _, line := range lines {
		addRunes := utf8.RuneCountInString(line)
		addBytes := len(line)
		if shown > 0 {
			addRunes++
			addBytes++
		}
		if usedRunes+addRunes > maxMarkdownRunes || usedBytes+addBytes > maxMarkdownBytes {
			break
		}
		if shown > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		usedRunes += addRunes
		usedBytes += addBytes
		shown++
	}
	return markdownExport{
		Text:       out.String(),
		Shown:      shown,
		Total:      total,
		Truncated:  shown < total,
		HasContent: true,
	}
}

// markdownComponent draws the Markdown excerpt with ComponentCode on UI
// version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func detailView(r *ext.UIRequest, st pageState, item fileEntry, text []byte) *wire.View {
	return detailViewWithCredentials(r, st, item, text, "", "")
}

func detailViewWithCredentials(r *ext.UIRequest, st pageState, item fileEntry, text []byte, username, password string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	md := buildFileMarkdownExport(string(text), username, password)
	if !md.HasContent {
		st.ShowMarkdown = false
	}
	title := clipText(redactInline(fileTitleFor(t, item.DisplayName, st.Path), username, password), 1800)
	items := []wire.Component{{Type: wire.ComponentText, Text: fileMetadataRedacted(item, username, password)}}
	if md.HasContent {
		toggle := t.showMarkdown
		if st.ShowMarkdown {
			toggle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: toggle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: title, State: encodePageState(st), Sections: []wire.Section{{Title: t.files, Items: items}}}
	if st.ShowMarkdown && md.HasContent {
		mdItems := []wire.Component{}
		if md.Text != "" {
			mdItems = append(mdItems, markdownComponent(r, md.Text))
		}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	body := redactMultiline(sanitizeMultilineText(string(text)), username, password)
	v.Sections = append(v.Sections, wire.Section{Title: t.text, Items: textComponents(clipText(body, 40000))})
	return v
}

func textComponents(text string) []wire.Component {
	const maxTextComponents = 200
	parts := strings.Split(text, "\n")
	var out []wire.Component
	for pi, line := range parts {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= maxTextComponents {
				more := len(r) > 0
				if !more {
					for _, rest := range parts[pi+1:] {
						if rest != "" {
							more = true
							break
						}
					}
				}
				if more {
					out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				}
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
