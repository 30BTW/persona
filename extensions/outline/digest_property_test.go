package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const digestPropertySeeds = 20

func propPublished(item document) bool {
	return strings.TrimSpace(cleanInlineText(item.PublishedAt)) != ""
}

func propSortDigest(results []searchResult) []searchResult {
	out := append([]searchResult(nil), results...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Document, out[j].Document
		ta, ea := time.Parse(time.RFC3339Nano, strings.TrimSpace(cleanInlineText(a.UpdatedAt)))
		tb, eb := time.Parse(time.RFC3339Nano, strings.TrimSpace(cleanInlineText(b.UpdatedAt)))
		switch {
		case ea == nil && eb == nil:
			if !ta.Equal(tb) {
				return ta.After(tb)
			}
		case (ea == nil) != (eb == nil):
			return ea == nil
		default:
			if a.UpdatedAt != b.UpdatedAt {
				return a.UpdatedAt > b.UpdatedAt
			}
		}
		return a.ID < b.ID
	})
	return out
}

func TestDigestPropertyDeterministicBoundedAndCounted(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:p%40ss%2Fword@proxy.example:8080")
	token := "ol_api/secret+key=value&x?y"
	encodedLower := lowerHexEscapes(url.QueryEscape(token))
	colA := "11111111-2222-3333-4444-555555555555"
	colB := "22222222-3333-4444-5555-666666666666"
	colC := "33333333-4444-5555-6666-777777777777"
	emptyCol := "99999999-8888-7777-6666-555555555555"
	collections := []string{colA, colB, colC, colB}
	statuses := []string{"all", "published", "draft"}
	limits := []int{1, 3, 20, 50}
	coverage := map[string]int{}
	note := func(k string) { coverage[k]++ }

	for seed := 0; seed < digestPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 31)))
		nDocs := 60 + (seed%3)*10
		if seed == 0 {
			nDocs = 4
		}
		var all []searchResult
		for i := 0; i < nDocs; i++ {
			id := fmt.Sprintf("doc-%03d", i+1)
			col := collections[(i+seed)%len(collections)]
			title := fmt.Sprintf("Document %d", i+1)
			snippet := fmt.Sprintf("context %d", i+1)
			if seed%2 == 0 && i%7 == 0 {
				title = "Split " + token[:6] + "\u200b" + token[6:] + " title"
				note("secret_doc")
			}
			if seed%2 == 0 && i%11 == 0 {
				snippet = "encoded " + encodedLower + " and proxy p%40ss%2fword and proxyuser"
			}
			if i%4 == 0 {
				snippet = "Basic setup instructions stay. " + snippet
				note("prose_doc")
			}
			updated := []string{
				"2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z",
				"2026-01-03T01:00:00+02:00", "", "not-a-time",
			}[rng.Intn(6)]
			published := []string{"2026-01-01T00:00:00Z", "", " \u200b "}[rng.Intn(3)]
			if seed%5 == 0 {
				published = "2026-01-01T00:00:00Z"
			}
			if seed%5 == 1 {
				published = ""
			}
			all = append(all, digestDoc(id, col, title, updated, published, snippet))
		}
		// Include one invalid ID and one duplicate across pages.
		all = append(all, digestDoc("../bad", colA, "bad", "2026-01-01T00:00:00Z", "", "bad"))
		pages := map[int][]searchResult{}
		next := map[int]int{}
		var chunks [][]searchResult
		for offset := 0; offset < len(all); offset += 25 {
			end := min(offset+25, len(all))
			chunks = append(chunks, append([]searchResult(nil), all[offset:end]...))
		}
		for i, chunk := range chunks {
			offset := i * 25
			if i == 1 && len(chunks[0]) > 0 {
				chunk = append(chunk, chunks[0][0])
			}
			pages[offset] = chunk
			if i+1 < len(chunks) {
				next[offset] = offset + 25
			}
		}
		d := newDigestServer(t, pages, next)
		a := d.appWithToken(token)

		collection := []string{"", colA, colB, colC}[(seed/4)%4]
		if seed == 0 {
			collection = emptyCol
		}
		status := statuses[seed%3]
		pagesArg := 1 + seed%5
		limit := limits[seed%4]
		raw, _ := json.Marshal(map[string]any{
			"query": "reading", "status": status, "pages": pagesArg, "limit": limit,
		})
		if collection != "" {
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			m["collection_id"] = collection
			raw, _ = json.Marshal(m)
		}

		out, err := a.callTool(t.Context(), "outline_digest", raw)
		if err != nil {
			t.Fatalf("seed %d call: %v", seed, err)
		}
		out2, err := a.callTool(t.Context(), "outline_digest", raw)
		if err != nil || out2 != out {
			t.Fatalf("seed %d output not deterministic: %v", seed, err)
		}
		if len([]rune(out)) > maxDigestOutputRunes || len(out) > maxDigestOutputBytes || !utf8.ValidString(out) {
			t.Fatalf("seed %d output bounds: runes=%d bytes=%d", seed, len([]rune(out)), len(out))
		}
		if !strings.Contains(out, "Outline digest | collection: ") {
			t.Fatalf("seed %d missing header: %s", seed, out)
		}
		if strings.Contains(out, token) || strings.Contains(out, encodedLower) || strings.Contains(out, "p%40ss%2fword") || strings.Contains(out, "proxyuser") {
			t.Fatalf("seed %d leaked credential: %s", seed, out)
		}
		if seed%2 == 0 && strings.Contains(out, "[REDACTED]") {
			note("secret_checked")
		}

		// Independent model of the bounded scan.
		var scanned []searchResult
		seen := map[string]bool{}
		pos := 0
		pagesScanned := 0
		hasMore := false
		for pagesScanned < pagesArg {
			chunk := pages[pos]
			pagesScanned++
			for _, r := range chunk {
				if !validDocumentID(r.Document.ID) || seen[r.Document.ID] {
					if validDocumentID(r.Document.ID) {
						note("dedup_skipped")
					}
					continue
				}
				seen[r.Document.ID] = true
				scanned = append(scanned, r)
			}
			if n, ok := next[pos]; ok {
				hasMore = true
				if pagesScanned >= pagesArg {
					break
				}
				pos = n
			} else {
				hasMore = false
				break
			}
		}
		var scope []searchResult
		published, draft := 0, 0
		for _, r := range scanned {
			if collection != "" && r.Document.CollectionID != collection {
				continue
			}
			scope = append(scope, r)
			if propPublished(r.Document) {
				published++
			} else {
				draft++
			}
		}
		var matched []searchResult
		for _, r := range scope {
			pub := propPublished(r.Document)
			if (status == "published" && !pub) || (status == "draft" && pub) {
				continue
			}
			matched = append(matched, r)
		}
		matched = propSortDigest(matched)
		shown := matched
		if len(shown) > limit {
			shown = shown[:limit]
		}
		if len(scope) > 0 && len(scope) < len(scanned) {
			note("collection_isolation")
		}
		if collection != "" {
			note("collection_filter")
		}
		switch status {
		case "published":
			note("status_published")
		case "draft":
			note("status_draft")
		default:
			note("status_all")
		}
		if pagesArg > 1 {
			note("pages_gt_1")
		}
		if hasMore {
			note("has_more_pages")
		}
		if len(matched) == 0 {
			note("no_match")
		}
		if len(matched) > len(shown) {
			if limit < maxDigestLimit {
				note("limit_capped_raise")
				if !strings.Contains(out, "raise limit to see more.") {
					t.Fatalf("seed %d missing raise hint: %s", seed, out)
				}
			} else {
				note("limit_capped_narrow")
				if strings.Contains(out, "raise limit") || !strings.Contains(out, "narrow query, collection_id or status") {
					t.Fatalf("seed %d limit=50 hint wrong: %s", seed, out)
				}
			}
		} else if strings.Contains(out, "Showing first") {
			t.Fatalf("seed %d unexpected truncation hint: %s", seed, out)
		}

		header := fmt.Sprintf("pages scanned: %d | documents scanned: %d | in scope: %d | published: %d | draft: %d | matched: %d | more pages: %s",
			pagesScanned, len(scanned), len(scope), published, draft, len(matched), yesNo(hasMore))
		if !strings.Contains(out, header) {
			t.Fatalf("seed %d header mismatch:\nwant %s\ngot  %s", seed, header, out)
		}
		if len(shown) == 0 {
			if strings.Contains(out, "- Document ") {
				t.Fatalf("seed %d rendered documents with zero matched: %s", seed, out)
			}
		} else {
			last := -1
			for _, r := range shown {
				needle := "- Document " + r.Document.ID + ":"
				if strings.Count(out, needle) != 1 {
					t.Fatalf("seed %d document %s not shown exactly once: %s", seed, r.Document.ID, out)
				}
				idx := strings.Index(out, needle)
				if idx <= last {
					t.Fatalf("seed %d document %s out of order: %s", seed, r.Document.ID, out)
				}
				last = idx
			}
		}
		if strings.Contains(out, "Basic setup instructions") {
			note("prose_preserved")
		}
	}
	for _, key := range []string{
		"secret_checked", "secret_doc", "prose_doc", "prose_preserved", "dedup_skipped",
		"collection_isolation", "collection_filter", "status_published", "status_draft", "status_all",
		"pages_gt_1", "has_more_pages", "no_match", "limit_capped_raise", "limit_capped_narrow",
	} {
		if coverage[key] == 0 {
			t.Fatalf("digest property coverage missing %q: %v", key, coverage)
		}
	}
}
