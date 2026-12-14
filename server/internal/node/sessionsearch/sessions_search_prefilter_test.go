package sessionsearch

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/chatsearch"
)

// PrefilterLineHolds may only say a line cannot hold every word; it must never rule out a line whose real,
// Markdown-aware match (chatsearch.IndexText + chatsearch.Fold/Holds) would find every word. These two cases are
// the ones docs/plans/plan-session-search.md names by name: "foo**bar**" for the query "foobar" (the reduction
// strips the emphasis markers) and "[foo](u)bar" for "foobar" (a link target's "](" spares the whole line from the
// reduction, since stripping its punctuation could as easily eat a real letter as a markup character).
func TestPrefilterLineHoldsNamedCases(t *testing.T) {
	cases := []struct {
		name, line, query string
	}{
		{"double-star emphasis", "foo**bar**", "foobar"},
		{"link target brackets", "[foo](u)bar", "foobar"},
		{"reference label brackets", "see [the fix][ref] here", "thefix"},
		{"html tag adjacent letters", "<b>foo</b>bar", "foobar"},
		{"html entity", "foo&amp;bar", "foobar"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			words := chatsearch.Words(c.query)
			if !PrefilterLineHolds(c.line, words) {
				t.Errorf("PrefilterLineHolds(%q, %q) = false, want true (must never rule out a real match)", c.line, c.query)
			}
		})
	}
}

// A line that plainly cannot hold the query (no letters in common at all) is ruled out, so the prefilter actually
// saves work; otherwise it would be a no-op and sessions.search's scan would parse every candidate regardless.
func TestPrefilterLineHoldsRulesOutAClearMiss(t *testing.T) {
	words := chatsearch.Words("zzzznotpresent")
	if PrefilterLineHolds(`{"type":"user","message":{"content":"hello world, nothing like that here"}}`, words) {
		t.Fatal("PrefilterLineHolds ruled nothing out for a line with no letters in common with the query")
	}
}

// Case, full/half width and Chinese text all fold the same way as the real match (chatsearch.Fold: NFKC + lower).
func TestPrefilterLineHoldsFoldsLikeTheRealMatch(t *testing.T) {
	cases := []struct {
		name, line, query string
	}{
		{"upper case query, lower case line", "the retry budget is RELAY_RETRY_BUDGET", "relay_retry_budget"},
		{"fullwidth digits in line", "错误码４０４已修复", "错误码404"}, // ４０４ (fullwidth) vs 404
		{"chinese words split across punctuation", "修复了，登录，页面的问题", "登录 页面"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			words := chatsearch.Words(c.query)
			if !PrefilterLineHolds(c.line, words) {
				t.Errorf("PrefilterLineHolds(%q, %q) = false, want true", c.line, c.query)
			}
		})
	}
}

// JSON escapes in the raw line (as a transcript actually stores a multi-line message) are undone before the
// reduction, so a match split across an escaped newline or an escaped quote is not missed.
func TestPrefilterLineHoldsUnescapesJSON(t *testing.T) {
	raw := `{"text":"line one\nthe RELAY_RETRY_BUDGET fix\nline three"}`
	words := chatsearch.Words("RELAY_RETRY_BUDGET")
	if !PrefilterLineHolds(raw, words) {
		t.Fatalf("PrefilterLineHolds did not see the word across a JSON-escaped newline/\\u escape: %q", raw)
	}
}

// No words at all (an empty or all-stopword-like query) holds trivially: there is nothing to rule out.
func TestPrefilterLineHoldsEmptyWords(t *testing.T) {
	if !PrefilterLineHolds("anything at all", nil) {
		t.Fatal("PrefilterLineHolds with no words must hold")
	}
}

// Property test: over many generated lines mixing the Markdown/HTML/JSON-escape constructs the plan calls out
// (emphasis, code spans, links, images, reference links, fullwidth letters, JSON escapes) and a literal query drawn
// from the same line, PrefilterLineHolds must never rule the line out when the real index
// (chatsearch.IndexText-equivalent fold+substring, via chatsearch.Fold/Holds on the line taken as plain text) would
// still find the word somewhere in it. This does not reproduce searchPlain's full Markdown stripping (that is
// chatsearch's own contract, tested there); it checks PrefilterLineHolds's own promise: it only rules out what
// plainly cannot match after the same fold+letters-only reduction, and it never does so across the markup
// carve-out constructs.
func TestPrefilterLineHoldsPropertyNeverFalseNegative(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	templates := []string{
		"foo**%s**bar",
		"*%s* plain",
		"`%s` in code",
		"[%s](https://example.com/x)",
		"![%s](https://example.com/img.png)",
		"[%s][ref]",
		"~~%s~~ strike",
		"<b>%s</b>",
		"%s &amp; more",
		"plain %s text",
		"行内文字 %s 结束",
		"\\n%s\\nescaped",
	}
	words := []string{"foobar", "重试预算", "RELAY_BUDGET", "login", "退款"}
	for i := 0; i < 500; i++ {
		w := words[rng.Intn(len(words))]
		tmpl := templates[rng.Intn(len(templates))]
		line := strings.Replace(tmpl, "%s", w, 1)
		q := chatsearch.Words(w)
		if !PrefilterLineHolds(line, q) {
			t.Fatalf("PrefilterLineHolds ruled out a line that contains its own query literally: line=%q query=%q", line, w)
		}
	}
}
