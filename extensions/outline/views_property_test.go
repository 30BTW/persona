package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const viewsPropertySeeds = 20

func randomPropText(rng *rand.Rand, n int, withSecret bool) string {
	alphabet := []rune{'a', '字', '<', '>', '&', '"', '\n', '\t', '\u202e', '\u2028', '\u2029', ' ', '\u200b', '\u2060'}
	var b strings.Builder
	if withSecret {
		b.WriteString(testToken)
		b.WriteString(" ")
	}
	for range n {
		b.WriteRune(alphabet[rng.Intn(len(alphabet))])
	}
	return b.String()
}

func TestViewsPropertyVersionedBoundedAndLocalized(t *testing.T) {
	localesList := []string{"en", "zh-Hans", "ja"}
	coverage := map[string]int{}
	note := func(k string) { coverage[k]++ }
	checkedViews := 0

	for seed := 0; seed < viewsPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 97)))
		nDocs := 6 + rng.Intn(10)
		if seed%4 == 0 || seed%4 == 2 {
			nDocs = 30
		}
		docs := make([]document, 0, nDocs)
		for i := 0; i < nDocs; i++ {
			id := fmt.Sprintf("doc-%03d", i+1)
			published := ""
			if (i+seed)%2 == 0 {
				published = "2026-01-01T00:00:00Z"
			}
			withSecret := seed%2 == 0 && i%3 == 0
			title := randomPropText(rng, rng.Intn(30), withSecret)
			text := randomPropText(rng, rng.Intn(80), withSecret)
			if i%5 == 0 {
				text = strings.Repeat("long line 字\n", 260)
			} else {
				text += " short body"
			}
			if i%7 == 0 {
				text += "\nBasic setup instructions\nhttps://example.com/@user"
			}
			docs = append(docs, document{
				ID: id, CollectionID: []string{collectionID, "22222222-3333-4444-5555-666666666666"}[i%2],
				Title: title, Text: text, UpdatedAt: "2026-01-01T00:00:00Z", PublishedAt: published,
			})
		}
		pages := map[int][]searchResult{}
		next := map[int]int{}
		for offset := 0; offset < len(docs); offset += 25 {
			end := min(offset+25, len(docs))
			chunk := make([]searchResult, 0, end-offset)
			for _, doc := range docs[offset:end] {
				chunk = append(chunk, searchResult{Context: randomPropText(rng, 12, seed%2 == 0), Document: doc})
			}
			pages[offset] = chunk
			if offset+25 < len(docs) {
				next[offset] = offset + 25
			}
		}
		d := newDigestServer(t, pages, next)
		for _, doc := range docs {
			d.addDoc(doc)
		}
		a := d.appWithToken(testToken)

		status := []string{"", "published", "draft"}[seed%3]
		offset := 0
		if seed%4 == 2 {
			offset = 25
		}

		for ui := 1; ui <= 6; ui++ {
			locale := localesList[(seed+ui)%3]
			tx := textsFor(locale)
			note(fmt.Sprintf("ui_%d", ui))
			note("locale_" + locale)

			listReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, State: ext.EncodeState(pageState{Query: "reading", Status: status, Offset: offset})}}
			v, err := a.render(t.Context(), listReq)
			if err != nil {
				t.Fatalf("seed %d ui %d list render: %v", seed, ui, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d ui %d locale %s list CheckView: %v", seed, ui, locale, err)
			}
			if len(v.State) > wire.StateMost {
				t.Fatalf("seed %d ui %d list state too large: %d", seed, ui, len(v.State))
			}
			checkedViews++
			raw, _ := json.Marshal(v)
			if strings.Contains(string(raw), testToken) {
				t.Fatalf("seed %d ui %d list leaked token", seed, ui)
			}
			if strings.ContainsAny(string(raw), "\u202e\u200b") {
				t.Fatalf("seed %d ui %d list kept invisible format characters", seed, ui)
			}
			if strings.Contains(string(raw), "Basic setup instructions") {
				note("prose_kept")
			}
			sec := findSection(v, tx.statusFilter)
			if sec == nil {
				t.Fatalf("seed %d ui %d missing status filter", seed, ui)
			}
			if ui == 1 {
				if segmentedComponent(sec) != nil {
					t.Fatalf("seed %d ui 1 used segmented filter", seed)
				}
				note("buttons_ui")
			} else {
				if segmentedComponent(sec) == nil {
					t.Fatalf("seed %d ui %d missing segmented filter", seed, ui)
				}
				note("segmented_ui")
			}
			rows := resultKeys(v.Sections[0])
			for _, key := range rows {
				id := strings.TrimPrefix(key, "document-")
				var found *document
				for i := range docs {
					if docs[i].ID == id {
						found = &docs[i]
						break
					}
				}
				if found == nil {
					t.Fatalf("seed %d unknown row %s", seed, key)
				}
				pub := propPublished(*found)
				if status == "published" && !pub {
					t.Fatalf("seed %d published filter rendered draft %s", seed, id)
				}
				if status == "draft" && pub {
					t.Fatalf("seed %d draft filter rendered published %s", seed, id)
				}
			}
			if len(rows) > 0 {
				switch status {
				case "published":
					note("published_rows")
				case "draft":
					note("draft_rows")
				}
			}
			if v.Sections[0].Footer != "" {
				note("footer")
			}
			if v.Sections[0].More != nil {
				note("more_offered")
				moreReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: "more", Values: v.Sections[0].More.Action.Values, State: v.State}}
				moreRes, err := a.action(t.Context(), moreReq)
				if err != nil || moreRes.View == nil {
					t.Fatalf("seed %d ui %d more action: %v", seed, ui, err)
				}
				if err := wire.CheckView(moreRes.View); err != nil {
					t.Fatalf("seed %d ui %d more CheckView: %v", seed, ui, err)
				}
				var mst pageState
				if err := json.Unmarshal([]byte(moreRes.View.State), &mst); err != nil || mst.Status != status {
					t.Fatalf("seed %d ui %d more lost status: %+v %v", seed, ui, mst, err)
				}
				checkedViews++
				note("more_action")
			}

			filterTarget := "published"
			if status == "published" {
				filterTarget = "draft"
			}
			filterReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, State: v.State}}
			if ui < 4 {
				filterReq.Action = statusFilterActionPrefix + filterTarget
			} else {
				filterReq.Action, filterReq.Values = "status-filter", map[string]string{"status": filterTarget}
			}
			filterRes, err := a.action(t.Context(), filterReq)
			if err != nil || filterRes.View == nil {
				t.Fatalf("seed %d ui %d filter action: %v", seed, ui, err)
			}
			if err := wire.CheckView(filterRes.View); err != nil {
				t.Fatalf("seed %d ui %d filter CheckView: %v", seed, ui, err)
			}
			var fst pageState
			if err := json.Unmarshal([]byte(filterRes.View.State), &fst); err != nil || fst.Status != filterTarget {
				t.Fatalf("seed %d ui %d filter state = %+v %v", seed, ui, fst, err)
			}
			checkedViews++
			note("filter_action")

			clearReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: "clear-status-filter", State: filterRes.View.State}}
			clearRes, err := a.action(t.Context(), clearReq)
			if err != nil || clearRes.View == nil {
				t.Fatalf("seed %d ui %d clear action: %v", seed, ui, err)
			}
			if err := wire.CheckView(clearRes.View); err != nil {
				t.Fatalf("seed %d ui %d clear CheckView: %v", seed, ui, err)
			}
			checkedViews++
			note("clear_action")

			showMD := seed%2 == 0
			doc := docs[seed%len(docs)]
			if showMD {
				if seed%4 == 0 {
					for _, cand := range docs {
						if strings.Contains(cand.Text, "long line 字") {
							doc = cand
							break
						}
					}
				} else {
					for _, cand := range docs {
						if !strings.Contains(cand.Text, "long line 字") {
							doc = cand
							break
						}
					}
				}
			}
			detailReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, State: ext.EncodeState(pageState{Mode: "detail", DocumentID: doc.ID, Status: status, ShowMarkdown: showMD})}}
			dv, err := a.render(t.Context(), detailReq)
			if err != nil {
				t.Fatalf("seed %d ui %d detail render: %v", seed, ui, err)
			}
			if err := wire.CheckView(dv); err != nil {
				t.Fatalf("seed %d ui %d locale %s detail CheckView: %v", seed, ui, locale, err)
			}
			if len(dv.State) > wire.StateMost {
				t.Fatalf("seed %d ui %d detail state too large: %d", seed, ui, len(dv.State))
			}
			checkedViews++
			draw, _ := json.Marshal(dv)
			if strings.Contains(string(draw), testToken) {
				t.Fatalf("seed %d ui %d detail leaked token", seed, ui)
			}
			if strings.ContainsAny(string(draw), "\u202e\u200b") {
				t.Fatalf("seed %d ui %d detail kept invisible format characters", seed, ui)
			}
			if strings.Contains(string(draw), "Basic setup instructions") {
				note("prose_kept")
			}
			if seed%2 == 0 && strings.Contains(string(draw), "[REDACTED]") {
				note("secret_checked")
			}
			mdSec := findSection(dv, tx.markdownTitle)
			if showMD {
				if mdSec == nil || len(mdSec.Items) == 0 {
					t.Fatalf("seed %d ui %d missing Markdown section", seed, ui)
				}
				mdText := mdSec.Items[0].Text
				if len([]rune(mdText)) > maxMarkdownRunes || len(mdText) > maxMarkdownBytes || !utf8.ValidString(mdText) {
					t.Fatalf("seed %d ui %d Markdown export bounds: runes=%d bytes=%d", seed, ui, len([]rune(mdText)), len(mdText))
				}
				if ui >= 4 {
					if mdSec.Items[0].Type != wire.ComponentCode || mdSec.Items[0].Language != "markdown" {
						t.Fatalf("seed %d ui %d Markdown component = %+v", seed, ui, mdSec.Items[0])
					}
					note("code_component")
				} else {
					if mdSec.Items[0].Type != wire.ComponentText || mdSec.Items[0].Style != wire.TextStyleCode {
						t.Fatalf("seed %d ui %d Markdown component = %+v", seed, ui, mdSec.Items[0])
					}
					note("code_style")
				}
				if len(mdSec.Items) == 2 {
					note("markdown_truncated")
					if !strings.Contains(mdSec.Items[1].Text, "/") {
						t.Fatalf("seed %d ui %d notice missing N/M: %q", seed, ui, mdSec.Items[1].Text)
					}
				} else {
					note("markdown_untruncated")
				}
				note("markdown_shown")
			} else if mdSec != nil {
				t.Fatalf("seed %d ui %d rendered hidden Markdown section", seed, ui)
			}

			toggleReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: "markdown", State: dv.State}}
			toggleRes, err := a.action(t.Context(), toggleReq)
			if err != nil || toggleRes.View == nil {
				t.Fatalf("seed %d ui %d markdown toggle: %v", seed, ui, err)
			}
			if err := wire.CheckView(toggleRes.View); err != nil {
				t.Fatalf("seed %d ui %d markdown toggle CheckView: %v", seed, ui, err)
			}
			checkedViews++
			note("markdown_toggle")

			if len(rows) > 0 {
				id := strings.TrimPrefix(rows[0], "document-")
				detailAction := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: "detail", Values: map[string]string{"id": id}, State: v.State}}
				dres, err := a.action(t.Context(), detailAction)
				if err != nil || dres.View == nil {
					t.Fatalf("seed %d ui %d detail action: %v", seed, ui, err)
				}
				if err := wire.CheckView(dres.View); err != nil {
					t.Fatalf("seed %d ui %d detail action CheckView: %v", seed, ui, err)
				}
				var dst pageState
				if err := json.Unmarshal([]byte(dres.View.State), &dst); err != nil || dst.Status != status {
					t.Fatalf("seed %d ui %d detail action lost status: %+v %v", seed, ui, dst, err)
				}
				checkedViews++
				note("detail_action")
				backAction := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: "back", State: dres.View.State}}
				bres, err := a.action(t.Context(), backAction)
				if err != nil || bres.View == nil {
					t.Fatalf("seed %d ui %d back action: %v", seed, ui, err)
				}
				if err := wire.CheckView(bres.View); err != nil {
					t.Fatalf("seed %d ui %d back CheckView: %v", seed, ui, err)
				}
				checkedViews++
				note("back_action")
			}
		}
	}

	minViews := viewsPropertySeeds * 6 * 4
	if checkedViews < minViews {
		t.Fatalf("anti-vacuity: checkedViews=%d, want at least %d", checkedViews, minViews)
	}
	for _, key := range []string{
		"ui_1", "ui_2", "ui_3", "ui_4", "ui_5", "ui_6",
		"locale_en", "locale_zh-Hans", "locale_ja",
		"buttons_ui", "segmented_ui", "published_rows", "draft_rows",
		"filter_action", "clear_action", "more_action", "detail_action", "back_action",
		"code_component", "code_style", "markdown_shown", "markdown_truncated", "markdown_untruncated",
		"markdown_toggle", "secret_checked", "prose_kept",
	} {
		if coverage[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, coverage)
		}
	}
}
