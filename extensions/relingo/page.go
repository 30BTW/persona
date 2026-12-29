package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewHits  = 100
	maxViewSaved = 100
	// minEmptyUIVersion and minCodeUIVersion are the first UI versions that know
	// the empty and code components. Older clients get text components instead.
	minEmptyUIVersion = 3
	minCodeUIVersion  = 4
)

const (
	noticeCustomEmpty   = "custom_empty"
	noticeCustomTooLong = "custom_too_long"
	noticeSaveFailed    = "save_failed"
)

type app struct {
	mu             sync.RWMutex
	logf           func(string, ...any)
	tr             translator
	store          *store
	underlineSaved bool
}

func newApp(logf func(string, ...any)) *app {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &app{
		logf:  logf,
		tr:    myMemory{client: nil},
		store: openStore("", logf),
	}
}

func (a *app) currentStore() *store {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.store
}

func (a *app) currentUnderlineSaved() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.underlineSaved
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	st := openStore(in.Info().DataDir, a.logf)
	var cfg settings
	_ = in.Config(&cfg)
	a.mu.Lock()
	a.store = st
	a.underlineSaved = cfg.UnderlineSaved
	a.mu.Unlock()
	return nil, nil
}

type pageState struct {
	Word    string `json:"w,omitempty"`
	Filter  string `json:"f,omitempty"`
	Query   string `json:"q,omitempty"`
	ShowCSV bool   `json:"csv,omitempty"`
	Notice  string `json:"n,omitempty"`
}

func knownNotice(code string) bool {
	return code == noticeCustomEmpty || code == noticeCustomTooLong || code == noticeSaveFailed
}

func (a *app) readState(r *ext.UIRequest) pageState {
	var st pageState
	_ = r.DecodeState(&st)
	if !surfaceOK(st.Word) {
		st.Word = ""
	}
	st.Filter = normalizeFilter(st.Filter)
	st.Query = sanitizeSearchQuery(st.Query)
	if !knownNotice(st.Notice) {
		st.Notice = ""
	}
	return st
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st := a.readState(r)
	// A notice belongs to the action response that produced it; a later render
	// (reopening the page or replaying saved state) starts clean.
	st.Notice = ""
	return a.page(ctx, r, st), nil
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st := a.readState(r)
	store := a.currentStore()
	kind, arg, _ := strings.Cut(r.Action, ":")
	st.Notice = ""
	switch kind {
	case "mode":
		if arg == "" {
			arg = r.Values["mode"]
		}
		store.setMode(arg)
		st.Word = ""
	case "word":
		snap := store.snapshot()
		if w, ok := snap.Words[arg]; ok && w.Lemma == arg {
			st.Word = arg
		} else if lem, _, ok := lookupForView(snap, arg); ok {
			st.Word = lem
		}
	case "saved":
		if w, ok := store.snapshot().Words[arg]; ok && w.Lemma == arg {
			st.Word = arg
		}
	case "save":
		if lem, g, ok := lexicon.lookup(arg, false); ok {
			store.save(lem, g.text(r.Locale))
			st.Word = lem
			if _, saved := store.snapshot().Words[lem]; !saved {
				st.Notice = noticeSaveFailed
			}
		}
	case "mastered":
		if w, ok := store.snapshot().Words[arg]; ok && w.Lemma == arg {
			if store.setMastered(arg, true) {
				st.Word = arg
			} else {
				st.Word = arg
				st.Notice = noticeSaveFailed
			}
		}
	case "learning":
		if w, ok := store.snapshot().Words[arg]; ok && w.Lemma == arg {
			if store.setMastered(arg, false) {
				st.Word = arg
			} else {
				st.Word = arg
				st.Notice = noticeSaveFailed
			}
		}
	case "remove":
		if w, ok := store.snapshot().Words[arg]; ok && w.Lemma == arg {
			store.remove(arg)
			if _, still := store.snapshot().Words[arg]; still {
				st.Word = arg
				st.Notice = noticeSaveFailed
			} else {
				st.Word = ""
			}
		} else {
			st.Word = ""
		}
	case "close":
		st.Word = ""
	case "more":
		store.toggleMore()
		st.Word = ""
	case "filter":
		if arg == "" {
			arg = r.Values["vocab_filter"]
		}
		if validFilter(arg) {
			st.Filter = arg
		}
	case "search":
		st.Query = sanitizeSearchQuery(r.Values["vocab_q"])
	case "clear-search":
		st.Query = ""
	case "csv":
		st.ShowCSV = !st.ShowCSV
	case "set-custom":
		cleaned, status := cleanCustomText(r.Values["custom_text"])
		switch status {
		case customTextEmpty:
			st.Notice = noticeCustomEmpty
		case customTextTooLong:
			st.Notice = noticeCustomTooLong
		default:
			st.Word = ""
			if !store.setCustomText(cleaned) {
				st.Notice = noticeSaveFailed
			}
		}
	case "reset-custom":
		st.Word = ""
		if !store.clearCustomText() {
			st.Notice = noticeSaveFailed
		}
	}
	return &wire.ActionResult{View: a.page(ctx, r, st)}, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	snap := a.currentStore().snapshot()
	mode := snap.Mode
	if mode != modeVocabulary {
		mode = modeTranslation
	}
	src, custom, truncated := articleFor(snap)
	v := &wire.View{Title: t.title, State: ext.EncodeState(st), Sections: []wire.Section{modeSection(r, t, mode)}}

	savedDetail, hasSaved := snap.Words[st.Word]
	var lexLemma string
	var lexGloss gloss
	hasLex := false
	if !hasSaved && st.Word != "" && mode == modeVocabulary {
		if lem, g, ok := lookupForView(snap, st.Word); ok && (lem == st.Word || snap.Words[lem].Lemma == lem) {
			lexLemma, lexGloss, hasLex = lem, g, true
		}
	}
	wordNotice := st.Notice == noticeSaveFailed && (hasSaved || hasLex)
	v.Sections = append(v.Sections, customSection(t, r, st, snap.CustomText != "", wordNotice))

	if hasSaved {
		sec := savedWordSection(t, savedDetail)
		if wordNotice {
			sec.Items = append(sec.Items, noticeComponent(t, st.Notice))
		}
		v.Sections = append(v.Sections, sec)
	} else if hasLex {
		sec := wordSection(t, r.Locale, lexLemma, lexGloss, snap.Words[lexLemma])
		if wordNotice {
			sec.Items = append(sec.Items, noticeComponent(t, st.Notice))
		}
		v.Sections = append(v.Sections, sec)
	}

	paras, _ := blocks(src)
	article := wire.Section{Title: t.reading}
	if mode == modeTranslation {
		_, target := translationLang(r.Locale)
		tctx, cancel := context.WithTimeout(ctx, translationBudget)
		defer cancel()
		for _, para := range paras {
			article.Items = append(article.Items, wire.Component{Type: wire.ComponentText, Text: clipBytes(para, 1800)})
			translated, err := a.translateCached(tctx, para, target)
			line := t.failedBare
			if err == nil && translated != "" {
				line = translated
			} else if err != nil {
				line = fmt.Sprintf(t.failed, oneLine(err))
			}
			article.Items = append(article.Items, wire.Component{Type: wire.ComponentText, Text: clipBytes(line, 1800), Style: wire.TextStyleSecondary})
		}
	} else {
		for _, para := range paras {
			article.Items = append(article.Items, wire.Component{Type: wire.ComponentText, Text: clipBytes(para, 1800)})
		}
	}
	if custom && truncated {
		article.Items = append(article.Items, wire.Component{Type: wire.ComponentText, Text: t.customTruncated, Style: wire.TextStyleSecondary})
	}
	if !custom {
		moreTitle := t.more
		if snap.More {
			moreTitle = t.less
		}
		article.Items = append(article.Items, wire.Component{Type: wire.ComponentButton, Title: moreTitle, Action: &wire.Action{ID: "more"}})
		article.Footer = t.attribution
	}
	v.Sections = append(v.Sections, article)

	if mode == modeVocabulary {
		_, hits, err := apply(src, renderOption{Mode: modeVocabulary, Locale: r.Locale, Saved: savedSet(snap)})
		if err == nil && len(hits) > 0 {
			sec := wire.Section{Title: t.wordsTitle}
			groups := groupHits(hits)
			if len(groups) > maxViewHits {
				groups = groups[:maxViewHits]
			}
			for _, g := range groups {
				title := g.Surface
				if !strings.EqualFold(g.Surface, g.Lemma) {
					title = g.Surface + " · " + g.Lemma
				}
				sub := g.gloss(r.Locale)
				if word, ok := snap.Words[g.Lemma]; ok && word.Gloss != "" {
					sub = word.Gloss
				}
				if g.Count > 1 {
					sub = fmt.Sprintf(t.times, g.Count) + " · " + sub
				}
				row := wire.Component{Type: wire.ComponentRow, Title: clipBytes(title, 300), Subtitle: clipBytes(sub, 300), Action: &wire.Action{ID: "word:" + g.Lemma}}
				if _, ok := snap.Words[g.Lemma]; ok {
					row.Badge = &wire.Badge{Text: t.saved, Tone: wire.TonePositive}
				}
				sec.Items = append(sec.Items, row)
			}
			v.Sections = append(v.Sections, sec)
		}
	}

	if len(snap.Words) > 0 {
		v.Sections = append(v.Sections, vocabSection(r, t, snap, st))
	}
	return v
}

func modeSection(r *ext.UIRequest, t *texts, mode string) wire.Section {
	intro := wire.Component{Type: wire.ComponentText, Text: t.intro, Style: wire.TextStyleSecondary}
	if r.UIVersion >= 2 {
		return wire.Section{Items: []wire.Component{intro, {
			Type: wire.ComponentSegmented, Name: "mode", Value: mode,
			Action: &wire.Action{ID: "mode"},
			Choices: []wire.Choice{
				{Value: modeTranslation, Title: t.modeTranslation},
				{Value: modeVocabulary, Title: t.modeVocabulary},
			},
		}}}
	}
	sec := wire.Section{Items: []wire.Component{intro}}
	for _, choice := range []struct{ id, title string }{
		{modeTranslation, t.modeTranslation},
		{modeVocabulary, t.modeVocabulary},
	} {
		row := wire.Component{Type: wire.ComponentRow, Title: choice.title, Action: &wire.Action{ID: "mode:" + choice.id}}
		if choice.id == mode {
			row.Badge = &wire.Badge{Text: t.current, Tone: wire.TonePositive}
		}
		sec.Items = append(sec.Items, row)
	}
	return sec
}

func customSection(t *texts, r *ext.UIRequest, st pageState, active, wordNotice bool) wire.Section {
	kind := wire.FieldKindMultiline
	if r.UIVersion < 6 {
		kind = wire.FieldKindText
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Name: "custom_text", Label: t.customLabel, Kind: kind, Placeholder: t.customPlaceholder},
		{Type: wire.ComponentButton, Title: t.customSubmit, Action: &wire.Action{ID: "set-custom", Submit: true}},
	}
	if active {
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: t.customActive, Style: wire.TextStyleSecondary},
			wire.Component{Type: wire.ComponentButton, Title: t.customRestore, Action: &wire.Action{ID: "reset-custom"}},
		)
	}
	if !wordNotice && st.Notice != "" {
		items = append(items, noticeComponent(t, st.Notice))
	}
	return wire.Section{Title: t.customTitle, Items: items}
}

func noticeComponent(t *texts, code string) wire.Component {
	msg := t.noticeSaveFailed
	switch code {
	case noticeCustomEmpty:
		msg = t.noticeCustomEmpty
	case noticeCustomTooLong:
		msg = t.noticeCustomTooLong
	case noticeSaveFailed:
		msg = t.noticeSaveFailed
	}
	return wire.Component{Type: wire.ComponentText, Text: msg, Style: wire.TextStyleSecondary}
}

func vocabSection(r *ext.UIRequest, t *texts, snap readingState, st pageState) wire.Section {
	sec := wire.Section{Title: fmt.Sprintf(t.savedCount, len(snap.Words))}
	filter := normalizeFilter(st.Filter)
	if r.UIVersion >= 2 {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentSegmented, Name: "vocab_filter", Value: filter,
			Action: &wire.Action{ID: "filter"},
			Choices: []wire.Choice{
				{Value: filterAll, Title: t.filterAll},
				{Value: filterLearning, Title: t.filterLearning},
				{Value: filterMastered, Title: t.filterMastered},
			},
		})
	} else {
		for _, choice := range []struct{ id, title string }{
			{filterAll, t.filterAll},
			{filterLearning, t.filterLearning},
			{filterMastered, t.filterMastered},
		} {
			row := wire.Component{Type: wire.ComponentRow, Title: choice.title, Action: &wire.Action{ID: "filter:" + choice.id}}
			if choice.id == filter {
				row.Badge = &wire.Badge{Text: t.current, Tone: wire.TonePositive}
			}
			sec.Items = append(sec.Items, row)
		}
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentField, Name: "vocab_q", Label: t.searchLabel, Kind: wire.FieldKindText, Value: st.Query, Placeholder: t.searchPlaceholder},
		wire.Component{Type: wire.ComponentButton, Title: t.searchButton, Action: &wire.Action{ID: "search", Submit: true}},
	)
	if st.Query != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearSearch, Action: &wire.Action{ID: "clear-search"}})
	}
	matched := filterWords(snap.Words, filter, st.Query)
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: fmt.Sprintf(t.matchingCount, len(matched), len(snap.Words)), Style: wire.TextStyleSecondary})
	csvTitle := t.showCSV
	if st.ShowCSV {
		csvTitle = t.hideCSV
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: csvTitle, Action: &wire.Action{ID: "csv"}})
	if st.ShowCSV {
		csvText, cut := buildCSV(snap.Words)
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: t.csvHint, Style: wire.TextStyleSecondary})
		if r.UIVersion >= minCodeUIVersion {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentCode, Language: "csv", Text: csvText})
		} else {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: csvText, Style: wire.TextStyleCode})
		}
		if cut {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: t.csvTruncated, Style: wire.TextStyleSecondary})
		}
	}
	if len(matched) == 0 {
		if r.UIVersion >= minEmptyUIVersion {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.emptyTitle, Detail: t.emptyDetail})
		} else {
			sec.Items = append(sec.Items,
				wire.Component{Type: wire.ComponentText, Text: t.emptyTitle, Style: wire.TextStyleBody},
				wire.Component{Type: wire.ComponentText, Text: t.emptyDetail, Style: wire.TextStyleSecondary},
			)
		}
		return sec
	}
	shown := matched
	if len(shown) > maxViewSaved {
		shown = shown[:maxViewSaved]
	}
	for _, word := range shown {
		badge := &wire.Badge{Text: t.statusLearning, Tone: wire.ToneNeutral}
		if word.Mastered {
			badge = &wire.Badge{Text: t.statusMastered, Tone: wire.TonePositive}
		}
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentRow, Title: clipBytes(word.Lemma, 300), Subtitle: clipBytes(word.Gloss, 300),
			Badge: badge, Action: &wire.Action{ID: "saved:" + word.Lemma},
		})
	}
	if len(matched) > maxViewSaved {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: fmt.Sprintf(t.vocabShown, maxViewSaved), Style: wire.TextStyleSecondary})
	}
	return sec
}

func savedWordSection(t *texts, word savedWord) wire.Section {
	glossText := word.Gloss
	if glossText == "" {
		glossText = word.Lemma
	}
	status := t.statusLearning
	toggleTitle, toggleID := t.markMastered, "mastered:"+word.Lemma
	if word.Mastered {
		status = t.statusMastered
		toggleTitle, toggleID = t.markLearning, "learning:"+word.Lemma
	}
	return wire.Section{Title: t.savedTitle, Items: []wire.Component{
		{Type: wire.ComponentText, Text: clipBytes(word.Lemma, 300), Style: wire.TextStyleBody},
		{Type: wire.ComponentText, Text: clipBytes(glossText, 1800)},
		{Type: wire.ComponentText, Text: t.saved + " · " + status, Style: wire.TextStyleSecondary},
		{Type: wire.ComponentButton, Title: toggleTitle, Action: &wire.Action{ID: toggleID}},
		{Type: wire.ComponentButton, Title: t.removeWord, Action: &wire.Action{ID: "remove:" + word.Lemma}, Role: wire.ButtonRoleDestructive},
		{Type: wire.ComponentButton, Title: t.close, Action: &wire.Action{ID: "close"}},
	}}
}

func wordSection(t *texts, locale, lemma string, g gloss, saved savedWord) wire.Section {
	text := g.text(locale)
	items := []wire.Component{{Type: wire.ComponentText, Text: clipBytes(lemma, 300), Style: wire.TextStyleBody}}
	if saved.Lemma == lemma {
		if saved.Gloss != "" {
			text = saved.Gloss
		}
		if text == "" {
			text = lemma
		}
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: clipBytes(text, 1800)},
			wire.Component{Type: wire.ComponentText, Text: t.saved, Style: wire.TextStyleSecondary},
		)
	} else {
		if text == "" {
			text = lemma
		}
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: clipBytes(text, 1800)},
			wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "save:" + lemma}},
		)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.close, Action: &wire.Action{ID: "close"}})
	return wire.Section{Title: t.wordsTitle, Items: items}
}

func savedSet(s readingState) map[string]bool {
	out := make(map[string]bool, len(s.Words))
	for lemma := range s.Words {
		out[lemma] = true
	}
	return out
}

type hitGroup struct {
	hit
	Count int
}

func (g hitGroup) gloss(locale string) string {
	return (gloss{ZH: g.GlossZH, EN: g.GlossEN}).text(locale)
}

func groupHits(hits []hit) []hitGroup {
	var out []hitGroup
	index := map[string]int{}
	for _, h := range hits {
		if i, ok := index[h.Lemma]; ok {
			out[i].Count++
			continue
		}
		index[h.Lemma] = len(out)
		out = append(out, hitGroup{hit: h, Count: 1})
	}
	return out
}

func sortedWords(words map[string]savedWord) []savedWord {
	out := make([]savedWord, 0, len(words))
	for _, word := range words {
		out = append(out, word)
	}
	// Insertion order is not stable; sort by lemma so the page does not jump.
	sort.Slice(out, func(i, j int) bool { return out[i].Lemma < out[j].Lemma })
	return out
}
