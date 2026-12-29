package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	typesPropertySeeds     = 20
	viewsPropertySeeds     = 20
	redactionPropertySeeds = 20
)

func TestTypesToolPropertyBoundedAndDeterministic(t *testing.T) {
	clearProxyEnv(t)
	coverage := map[string]int{}
	note := func(k string) { coverage[k]++ }
	scannedRe := regexp.MustCompile(`objects scanned: (\d+)`)
	pagesRe := regexp.MustCompile(`pages scanned: (\d+)`)

	typePool := []struct{ key, name string }{
		{"page", "Page"},
		{"PAGE", "page"},
		{"note", "Note"},
		{"task", "Task"},
		{"idea", "Idea"},
		{"page-extra", "Page extra"},
		{"same1", "Same"},
		{"same2", "Same"},
	}
	for seed := range typesPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		n := 20 + rng.Intn(20)
		if seed%2 == 0 {
			n = 60 + rng.Intn(40)
		}
		if seed%7 == 0 {
			n = 70 + rng.Intn(30)
		}
		objects := make([]knowledgeObject, 0, n)
		for i := 0; i < n; i++ {
			choice := typePool[rng.Intn(len(typePool))]
			if seed%7 == 0 {
				choice = typePool[0]
			}
			key, name := choice.key, choice.name
			if i%13 == 0 && seed%7 != 0 {
				key, name = "secret", "Type "+testToken
			}
			if i%19 == 0 && seed%7 != 0 {
				key, name = "marker", "[REDACTED] type"
			}
			item := knowledgeObject{
				ID:      fmt.Sprintf("s%02d-obj-%03d", seed, i),
				Name:    fmt.Sprintf("Title %d", i),
				Snippet: fmt.Sprintf("snippet %d", i),
				SpaceID: "space-1",
				Type:    objectType{ID: "type-" + key, TypeKey: key, Name: name},
			}
			if i%11 == 0 {
				item.Name = "Title \u202e" + testToken + " \u200bend"
				item.Snippet = "Bearer " + testToken
			}
			if i > 0 && i%17 == 0 {
				item.ID = fmt.Sprintf("s%02d-obj-%03d", seed, i-1)
			}
			if i%23 == 0 {
				item.ID = "bad/id"
			}
			objects = append(objects, item)
		}
		pages := map[int]page[knowledgeObject]{}
		for offset := 0; offset < len(objects); offset += 50 {
			end := min(offset+50, len(objects))
			pages[offset] = pageOf(objects[offset:end], end < len(objects))
		}
		if len(objects) == 0 {
			pages[0] = pageOf([]knowledgeObject{}, false)
		}
		f := newTypesServer(t, pages)
		a := f.app()

		pagesReq := 1 + rng.Intn(maxTypeScanPages)
		if seed%2 == 0 {
			if seed%4 == 0 {
				pagesReq = 1
			} else {
				pagesReq = 2 + rng.Intn(maxTypeScanPages-1)
			}
		}
		limit := 1 + rng.Intn(maxTypeLimit)
		typeKey := ""
		switch {
		case seed%7 == 0:
			limit = maxTypeLimit
			typeKey = "page"
			note("matched")
		case seed%3 == 0:
			note("summary")
		case seed%3 == 1:
			typeKey = "PAGE"
			note("matched")
		default:
			typeKey = "no-such-type"
			note("matched_zero")
		}
		if seed%5 == 0 && seed%7 != 0 {
			limit = 1
		}
		argsMap := map[string]any{"space_id": "space-1", "pages": pagesReq, "limit": limit}
		if typeKey != "" {
			argsMap["type_key"] = typeKey
		}
		rawArgs, _ := json.Marshal(argsMap)
		first, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(rawArgs))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		second, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(rawArgs))
		if err != nil || first != second {
			t.Fatalf("seed %d: output not deterministic: %v\n%q\n%q", seed, err, first, second)
		}
		if !utf8.ValidString(first) || len(first) > maxTypeOutputBytes || utf8.RuneCountInString(first) > maxTypeOutputRunes {
			t.Fatalf("seed %d: output bounds bytes=%d runes=%d", seed, len(first), utf8.RuneCountInString(first))
		}
		for _, leak := range []string{testToken, "\u202e", "\u200b"} {
			if strings.Contains(first, leak) {
				t.Fatalf("seed %d: output leaked %q:\n%s", seed, leak, first)
			}
		}
		if strings.Contains(first, "[REDACTED]") {
			note("redacted")
		}
		if strings.Contains(first, "more pages: yes") {
			note("more_yes")
		}
		if strings.Contains(first, "more pages: no") {
			note("more_no")
		}
		if strings.Contains(first, "raise limit") {
			if limit >= maxTypeLimit {
				t.Fatalf("seed %d: raise limit hint at limit=%d:\n%s", seed, limit, first)
			}
			note("hint_raise")
		}
		if strings.Contains(first, "narrow space_id or type_key") {
			if limit != maxTypeLimit {
				t.Fatalf("seed %d: narrow hint below limit=%d:\n%s", seed, limit, first)
			}
			note("hint_narrow")
		}
		if m := pagesRe.FindStringSubmatch(first); m != nil {
			p, _ := strconv.Atoi(m[1])
			if p < 1 || p > pagesReq {
				t.Fatalf("seed %d: pages scanned %d > requested %d", seed, p, pagesReq)
			}
			if p > 1 {
				note("pages_gt1")
			}
		} else {
			t.Fatalf("seed %d: pages scanned missing:\n%s", seed, first)
		}
		if m := scannedRe.FindStringSubmatch(first); m != nil {
			scanned, _ := strconv.Atoi(m[1])
			if scanned > len(objects) || scanned > pagesReq*50 {
				t.Fatalf("seed %d: scanned %d > raw %d or cap %d", seed, scanned, len(objects), pagesReq*50)
			}
			if scanned < len(objects) && len(objects) > 0 {
				note("dedup_or_invalid_skipped")
			}
		} else {
			t.Fatalf("seed %d: objects scanned missing:\n%s", seed, first)
		}
	}
	for _, key := range []string{
		"summary", "matched", "matched_zero", "hint_raise", "hint_narrow",
		"redacted", "more_yes", "more_no", "pages_gt1", "dedup_or_invalid_skipped",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage is vacuous: %q never exercised (%v)", key, coverage)
		}
	}
}

func TestViewsPropertyVersionedAndBounded(t *testing.T) {
	clearProxyEnv(t)
	coverage := map[string]int{}
	note := func(k string) { coverage[k]++ }
	longLabel := "A very long type label"
	locales := []string{"en", "zh-Hans", "ja"}
	for seed := range viewsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*65537 + 13)))
		locale := locales[seed%len(locales)]
		version := seed%6 + 1
		tx := textsFor(locale)
		n := 8 + rng.Intn(20)
		if seed%2 == 0 {
			n = 60 + rng.Intn(30)
		}
		if seed%5 == 0 {
			n = 300
		}
		shortPool := []struct{ key, name string }{
			{"page", "Page"},
			{"note", "Note"},
			{"task", "Task"},
			{"idea", "Idea"},
			{"extra", "Extra"},
		}
		objects := make([]knowledgeObject, 0, n+1)
		for i := 0; i < n; i++ {
			choice := shortPool[rng.Intn(len(shortPool))]
			key, name := choice.key, choice.name
			switch {
			case i%23 == 0 && seed%3 == 0:
				key, name = "long", longLabel
			case i%29 == 0:
				key, name = "secret", "Page "+testToken
			case i%31 == 0:
				key, name = "marker", "[REDACTED] type"
			}
			item := typedObject(fmt.Sprintf("obj-%03d", i+1), fmt.Sprintf("Object %d", i+1), key, name)
			item.Snippet = fmt.Sprintf("snippet %d", i+1)
			objects = append(objects, item)
		}
		detailItem := sampleObject()
		detailItem.ID = "detail-obj"
		detailItem.Name = "Detail title"
		if seed%2 == 0 {
			detailItem.Markdown = strings.Join(repeatLines("detail line with some text", 150), "\n")
		} else {
			detailItem.Markdown = "short line one\nshort line two"
		}
		objects = append(objects, detailItem)
		f := newFilteredAnytype(t, objects)
		a := f.app()
		r := uiReq(locale, version)

		states := []pageState{
			{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"},
			{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Page"},
			{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "missing"},
			{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: detailItem.ID},
			{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: detailItem.ID, ShowMarkdown: true},
		}
		if seed%5 == 0 {
			states = append(states, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", Offset: 200})
		}
		for _, st := range states {
			v, err := a.page(t.Context(), r, st)
			if err != nil {
				t.Fatalf("seed %d %+v: %v", seed, st, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d v%d %s %+v CheckView: %v", seed, version, locale, st, err)
			}
			if n := viewComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("seed %d: %d components", seed, n)
			}
			again, err := a.page(t.Context(), r, st)
			if err != nil || again.State != v.State || viewComponentCount(again) != viewComponentCount(v) {
				t.Fatalf("seed %d %+v: render not deterministic", seed, st)
			}
			checkViewStrings(t, seed, v)
			switch st.Mode {
			case "objects":
				rows := 0
				for _, c := range v.Sections[0].Items {
					if c.Type == wire.ComponentRow {
						rows++
						if st.TypeFilter == "Page" && !strings.Contains(c.Subtitle, "Page") {
							t.Fatalf("seed %d: filter Page leaked row %q", seed, c.Subtitle)
						}
					}
				}
				if st.TypeFilter == "Page" && rows == 0 && len(objects) > 0 {
					t.Fatalf("seed %d: Page filter matched no rows", seed)
				}
				if st.TypeFilter == "missing" && rows != 0 {
					t.Fatalf("seed %d: missing filter matched %d rows", seed, rows)
				}
				if st.TypeFilter == "missing" && rows == 0 && v.Sections[0].Footer == tx.noTypeObjectsMore {
					note("footer_sparse")
					note("footer_sparse_" + locale)
				}
				if v.Sections[0].Footer == fmt.Sprintf(tx.listTruncated, maxViewObjects) || v.Sections[0].Footer == tx.listTruncatedEmpty {
					note("footer_truncated")
					note("footer_truncated_" + locale)
				}
				if seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); seg != nil {
					note("segmented")
				}
				if btn := findComponentIn(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil &&
						(strings.HasPrefix(c.Action.ID, typeActionPrefix) || c.Action.Values["type"] != "")
				}); btn != nil {
					note("filter_buttons")
					if strings.HasPrefix(btn.Action.ID, typeActionPrefix) {
						note("colon_action")
					}
				}
				if st.TypeFilter != "" {
					note("filter_nonempty")
				}
			case "detail":
				if st.ShowMarkdown {
					note("markdown_shown")
					comp := markdownComponentIn(v)
					if comp == nil || len(comp.Text) > maxMarkdownBytes || utf8.RuneCountInString(comp.Text) > maxMarkdownRunes {
						t.Fatalf("seed %d: markdown export bounds: %+v", seed, comp)
					}
					if version >= 4 && comp.Type == wire.ComponentCode {
						note("code_component")
						note("code_component_" + locale)
					}
					if version < 4 && comp.Type == wire.ComponentText && comp.Style == wire.TextStyleCode {
						note("code_text")
						note("code_text_" + locale)
					}
					md := buildObjectMarkdownExport(detailItem, st, tx, testToken)
					notice := findComponentIn(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
					})
					if md.Truncated {
						note("markdown_truncated")
						note("markdown_truncated_" + locale)
						if notice == nil || notice.Text != fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total) {
							t.Fatalf("seed %d: truncation notice = %+v, want %d/%d", seed, notice, md.Shown, md.Total)
						}
					} else if notice != nil {
						t.Fatalf("seed %d: unexpected truncation notice %q", seed, notice.Text)
					}
				}
			}
		}
	}
	for _, key := range []string{
		"segmented", "filter_buttons", "colon_action", "code_component", "code_text",
		"footer_truncated", "footer_sparse", "markdown_shown", "markdown_truncated",
		"filter_nonempty",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage is vacuous: %q never exercised (%v)", key, coverage)
		}
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, prefix := range []string{"footer_truncated_", "footer_sparse_", "markdown_truncated_", "code_component_", "code_text_"} {
			if coverage[prefix+locale] == 0 {
				t.Fatalf("property coverage is vacuous for %s: %q never exercised (%v)", locale, prefix, coverage)
			}
		}
	}
}

func repeatLines(line string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s %03d", line, i)
	}
	return out
}

func checkViewStrings(t *testing.T, seed int, v *wire.View) {
	t.Helper()
	check := func(s string) {
		if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
			t.Fatalf("seed %d: raw placeholder in %q", seed, s)
		}
	}
	check(v.Title)
	for _, s := range v.Sections {
		check(s.Title)
		check(s.Footer)
		for _, c := range s.Items {
			check(c.Title)
			check(c.Text)
			check(c.Detail)
			check(c.Subtitle)
			for _, ch := range c.Choices {
				check(ch.Title)
			}
		}
	}
}

func foldPercentHex(s string, upper bool) string {
	hexRe := regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	return hexRe.ReplaceAllStringFunc(s, func(m string) string {
		if upper {
			return strings.ToUpper(m)
		}
		return strings.ToLower(m)
	})
}

func TestRedactionPropertyBoundedAndIdempotent(t *testing.T) {
	clearProxyEnv(t)
	coverage := map[string]int{}
	note := func(k string) { coverage[k]++ }
	alphabet := []byte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/")
	for seed := range redactionPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 3)))
		tokenLen := 8 + rng.Intn(7)
		var tok strings.Builder
		for i := 0; i < tokenLen; i++ {
			tok.WriteByte(alphabet[rng.Intn(len(alphabet))])
		}
		token := tok.String()
		if !strings.ContainsAny(token, "/+") {
			token = token[:len(token)-1] + "/"
		}
		encoded := url.QueryEscape(token)
		if !strings.Contains(encoded, "%") {
			encoded = url.PathEscape(token)
		}
		lowerHex := foldPercentHex(encoded, false)
		upperHex := foldPercentHex(encoded, true)
		password := fmt.Sprintf("pass%04dword", seed)
		splitAt := 1 + rng.Intn(len(token)-1)
		splitToken := token[:splitAt] + "\u200b\u202e\x00" + token[splitAt:]
		pieces := []string{
			"Bearer " + token + " tail",
			"Authorization: Bearer " + token,
			"query token=" + lowerHex,
			"query token=" + upperHex,
			"Basic setup instructions",
			"Basic dXNlcjpwYXNz",
			"https://medium.com/@alice/post",
			"https://user:" + password + "@host/path",
			"split " + splitToken + " done",
		}
		single := strings.Join(pieces, " | ")
		out := redactSecrets(single, token)
		if !utf8.ValidString(out) {
			t.Fatalf("seed %d: output is not valid UTF-8", seed)
		}
		if again := redactSecrets(single, token); again != out {
			t.Fatalf("seed %d: redaction not deterministic", seed)
		}
		if twice := redactSecrets(out, token); twice != out {
			t.Fatalf("seed %d: redaction not idempotent: %q vs %q", seed, out, twice)
		}
		for _, leak := range []string{token, lowerHex, upperHex, password} {
			if strings.Contains(out, leak) {
				t.Fatalf("seed %d: leaked %q in %q", seed, leak, out)
			}
		}
		for _, r := range out {
			if r != '\n' && (r < 0x20 || isBiDiControl(r) || isInvisibleFormat(r)) {
				t.Fatalf("seed %d: output kept control/invisible rune %q", seed, r)
			}
		}
		if !strings.Contains(out, "Basic setup instructions") {
			t.Fatalf("seed %d: prose altered: %q", seed, out)
		}
		note("prose_preserved")
		if !strings.Contains(out, "https://medium.com/@alice/post") {
			t.Fatalf("seed %d: ordinary @ URL altered: %q", seed, out)
		}
		note("medium_preserved")
		if !strings.Contains(out, "tail") {
			t.Fatalf("seed %d: trailing word swallowed: %q", seed, out)
		}
		if !strings.Contains(out, "https://[REDACTED]@host/path") {
			t.Fatalf("seed %d: URL userinfo not redacted: %q", seed, out)
		}
		note("url_userinfo_redacted")
		if !strings.Contains(out, "Authorization: [REDACTED]") {
			t.Fatalf("seed %d: auth header not redacted: %q", seed, out)
		}
		note("header_redacted")
		if !strings.Contains(out, "Basic [REDACTED]") {
			t.Fatalf("seed %d: base64 Basic credential not redacted: %q", seed, out)
		}
		note("bare_redacted")
		if strings.Contains(out, lowerHex) || !strings.Contains(out, "query token=[REDACTED]") {
			t.Fatalf("seed %d: percent-encoded token not redacted: %q", seed, out)
		}
		note("percent_redacted")

		multiline := strings.Join(pieces, "\n")
		mout := redactMultiline(multiline, token)
		if strings.Count(mout, "\n") != strings.Count(multiline, "\n") {
			t.Fatalf("seed %d: multiline line count changed: %d vs %d", seed, strings.Count(mout, "\n"), strings.Count(multiline, "\n"))
		}
		note("multiline_newlines_preserved")
		for _, leak := range []string{token, lowerHex, upperHex, password} {
			if strings.Contains(mout, leak) {
				t.Fatalf("seed %d: multiline leaked %q in %q", seed, leak, mout)
			}
		}
		if again := redactMultiline(multiline, token); again != mout {
			t.Fatalf("seed %d: multiline redaction not deterministic", seed)
		}
		if twice := redactMultiline(mout, token); twice != mout {
			t.Fatalf("seed %d: multiline redaction not idempotent", seed)
		}
	}
	for _, key := range []string{
		"prose_preserved", "medium_preserved", "url_userinfo_redacted",
		"header_redacted", "bare_redacted", "percent_redacted", "multiline_newlines_preserved",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage is vacuous: %q never exercised (%v)", key, coverage)
		}
	}
}
