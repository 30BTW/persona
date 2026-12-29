package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type canceledBodyReader struct {
	err error
}

func (r canceledBodyReader) Read(_ []byte) (int, error) {
	return 0, r.err
}

func (r canceledBodyReader) Close() error { return nil }

func TestRenderRejectsSectionTitlesAmplification(t *testing.T) {
	// Small (~25 KiB) valid JSON payload with 400 comments referencing one 16 KiB '<' section title.
	// Each '<' escapes to 6 bytes (\u003c), so unbounded rendering expands to ~39.3 MiB (> 32 MiB).
	largeTitle := strings.Repeat("<", 16384)
	var body strings.Builder
	body.WriteString(`{"review":{"id":"rev_1","title":"Spec","status":"active"},"section_titles":{"s":"`)
	body.WriteString(largeTitle)
	body.WriteString(`"},"comments":[`)
	for i := range 400 {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{"section_key":"s"}`)
	}
	body.WriteString(`]}`)
	if body.Len() >= maxRenderBodyBytes {
		t.Fatalf("test fixture body = %d bytes, want < %d", body.Len(), maxRenderBodyBytes)
	}

	req := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(body.String()))
	rec := httptest.NewRecorder()
	render(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("amplified /comments status = %d (rendered %d bytes), want %d", rec.Code, rec.Body.Len(), http.StatusRequestEntityTooLarge)
	}

	// Normal section_titles reuse across multiple comments remains accepted and matches formatReviewCommentsGet.
	validBody := `{"review":{"id":"rev_1","title":"Spec","status":"active"},"section_titles":{"arch":"Architecture & Design"},"comments":[{"id":"c1","section_key":"arch","author_name":"A","body":"one"},{"id":"c2","section_key":"arch","author_name":"B","body":"two"}]}`
	req = httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(validBody))
	rec = httptest.NewRecorder()
	render(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid /comments status = %d, want 200", rec.Code)
	}
	var got string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal valid response: %v", err)
	}
	if strings.Count(got, `section_label: "Architecture & Design"`) != 2 {
		t.Fatalf("valid /comments missing repeated section_label:\n%s", got)
	}

	// Context cancellation during body read reports 408 Request Timeout.
	for _, readErr := range []error{context.Canceled, context.DeadlineExceeded} {
		req = httptest.NewRequest(http.MethodPost, "/shares", nil)
		req.Body = canceledBodyReader{err: readErr}
		rec = httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusRequestTimeout {
			t.Errorf("read error %v: status = %d, want %d", readErr, rec.Code, http.StatusRequestTimeout)
		}
	}
}

func TestBoundedReviewFormattingBoundariesAndMassiveFanOut(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	sharesRes := reviewsListResult{
		Reviews: []reviewShareSummary{
			{ID: "rev_1", Title: "One", Status: "active", CreatedAt: now, UpdatedAt: now},
			{ID: "rev_2", Title: "Two", Status: "locked", CreatedAt: now, UpdatedAt: now},
		},
	}
	unboundedShares := formatReviewSharesList(sharesRes)
	if got, err := formatReviewSharesListBounded(sharesRes, len(unboundedShares)); err != nil || got != unboundedShares {
		t.Fatalf("shares exact limit: err=%v len=%d want=%d", err, len(got), len(unboundedShares))
	}
	if _, err := formatReviewSharesListBounded(sharesRes, len(unboundedShares)-1); !errors.Is(err, errRenderOutputTooLarge) {
		t.Fatalf("shares under limit: err=%v, want errRenderOutputTooLarge", err)
	}

	commentsRes := reviewsGetResult{
		Review:        reviewShareSummary{ID: "rev_1", Title: "Spec", Status: "active", CreatedAt: now, UpdatedAt: now},
		SectionTitles: map[string]string{"sec-1": "Heading <One>"},
		Comments: []reviewShareComment{
			{ID: "c1", SectionKey: "sec-1", AuthorName: "Alice", Body: "body 1", CreatedAt: now},
			{ID: "c2", SectionKey: "sec-1", AuthorName: "Bob", Body: "body 2", CreatedAt: now},
		},
		Events: []reviewShareCommentEvent{
			{ID: "e1", CommentID: "c1", ActorName: "Owner", EventKind: "reply", Note: "noted", CreatedAt: now},
		},
	}
	for _, includeComments := range []bool{true, false} {
		unbounded := formatReviewCommentsGet(commentsRes, includeComments)
		if got, err := formatReviewCommentsGetBounded(commentsRes, includeComments, len(unbounded)); err != nil || got != unbounded {
			t.Fatalf("comments(include=%v) exact limit: err=%v len=%d want=%d", includeComments, err, len(got), len(unbounded))
		}
		if _, err := formatReviewCommentsGetBounded(commentsRes, includeComments, len(unbounded)-1); !errors.Is(err, errRenderOutputTooLarge) {
			t.Fatalf("comments(include=%v) under limit: err=%v, want errRenderOutputTooLarge", includeComments, err)
		}
	}

	// Massive 40 GiB fan-out (1 MiB section title x 40,000 comments) must fail closed promptly without OOM.
	fanOutComments := make([]reviewShareComment, 40000)
	for i := range fanOutComments {
		fanOutComments[i] = reviewShareComment{ID: "c", SectionKey: "big", CreatedAt: now}
	}
	fanOutRes := reviewsGetResult{
		Review:        reviewShareSummary{ID: "rev_1", Title: "Spec", Status: "active", CreatedAt: now, UpdatedAt: now},
		SectionTitles: map[string]string{"big": strings.Repeat("x", 1<<20)},
		Comments:      fanOutComments,
	}
	if _, err := formatReviewCommentsGetBounded(fanOutRes, true, maxRenderOutputBytes); !errors.Is(err, errRenderOutputTooLarge) {
		t.Fatalf("40 GiB fan-out err = %v, want errRenderOutputTooLarge", err)
	}
	// Summary mode omits comments so the same struct still renders cleanly.
	if out, err := formatReviewCommentsGetBounded(fanOutRes, false, maxRenderOutputBytes); err != nil || !strings.Contains(out, "comments: omitted") {
		t.Fatalf("summary on fan-out struct: err=%v out=%q", err, out)
	}

	// Large whitespace-only section_titles entry is memoized once across 10,000 comments.
	wsComments := make([]reviewShareComment, 10000)
	for i := range wsComments {
		wsComments[i] = reviewShareComment{ID: "c", SectionKey: "ws", CreatedAt: now}
	}
	wsRes := reviewsGetResult{
		Review:        reviewShareSummary{ID: "rev_1", Title: "Spec", Status: "active", CreatedAt: now, UpdatedAt: now},
		SectionTitles: map[string]string{"ws": strings.Repeat(" ", 1<<20)},
		Comments:      wsComments,
	}
	if out, err := formatReviewCommentsGetBounded(wsRes, true, maxRenderOutputBytes); err != nil || strings.Contains(out, "section_label:") {
		t.Fatalf("whitespace section_titles memoization: err=%v has_label=%v", err, strings.Contains(out, "section_label:"))
	}
}

func TestRenderRejectsCaseFoldedDuplicateStructKeys(t *testing.T) {
	rejected := []struct {
		name string
		path string
		body string
	}{
		{"root reviews ascii fold", "/shares", `{"reviews":[],"Reviews":[]}`},
		{"root reviews unicode long-s fold", "/shares", "{\"reviews\":[],\"Review\u017f\":[]}"},
		{"review summary locked fold", "/shares", `{"reviews":[{"id":"r1","locked":true,"LOCKED":false}]}`},
		{"review summary status unicode fold", "/shares", "{\"reviews\":[{\"id\":\"r1\",\"status\":\"active\",\"Statu\u017f\":\"revoked\"}]}"},
		{"root review fold", "/comments", `{"review":{"id":"r1"},"Review":{"id":"r2"}}`},
		{"nested review title fold", "/comments", `{"review":{"id":"r1","title":"real","TITLE":"spoof"}}`},
		{"root comments fold", "/comments", `{"review":{"id":"r1"},"comments":[{"id":"c1"}],"Comments":[{"id":"c2"}]}`},
		{"comment author_role fold", "/comments", `{"review":{"id":"r1"},"comments":[{"id":"c1","author_role":"reviewer","AUTHOR_ROLE":"owner"}]}`},
		{"root events unicode fold", "/comments", "{\"review\":{\"id\":\"r1\"},\"events\":[{\"id\":\"e1\"}],\"Event\u017f\":[{\"id\":\"e2\"}]}"},
		{"event note fold", "/comments", `{"review":{"id":"r1"},"events":[{"id":"e1","note":"a","NOTE":"b"}]}`},
		{"root section_titles fold", "/comments", `{"review":{"id":"r1"},"section_titles":{"a":"1"},"Section_Titles":{"b":"2"}}`},
		{"summary review id fold", "/summary", `{"review":{"id":"r1","ID":"r2"}}`},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s on %s: status = %d, want 400", tc.body, tc.path, rec.Code)
			}
		})
	}

	accepted := []struct {
		name string
		path string
		body string
	}{
		{"section_titles distinct case map keys", "/comments", `{"review":{"id":"r1","title":"Spec"},"section_titles":{"API":"Upper","api":"Lower"},"comments":[{"id":"c1","section_key":"API","author_name":"A","body":"hi"},{"id":"c2","section_key":"api","author_name":"B","body":"lo"}]}`},
		{"additive unknown map with case variants", "/comments", `{"review":{"id":"r1","title":"Spec","future_map":{"A":1,"a":2}}}`},
		{"single case-folded Reviews key", "/shares", `{"Reviews":[{"id":"r1","title":"Ok"}]}`},
	}
	for _, tc := range accepted {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s on %s: status = %d, want 200", tc.body, tc.path, rec.Code)
			}
		})
	}
}

func TestStrictJSONRejectsInvalidUTF8AndLoneSurrogates(t *testing.T) {
	invalidToolCalls := []struct {
		name         string
		contribution wire.MCPToolName
		args         []byte
	}{
		{"publish invalid utf8 source_path", publish, []byte("{\"action\":\"publish\",\"source_path\":\"site/\xffindex.html\"}")},
		{"publish invalid utf8 target_artifact_id", publish, []byte("{\"action\":\"list\",\"target_artifact_id\":\"art_\xff1\"}")},
		{"publish invalid utf8 value", publish, []byte("{\"action\":\"state_set\",\"scope\":\"mine\",\"key\":\"k\",\"value\":\"\xff\"}")},
		{"publish invalid utf8 html", publish, []byte("{\"action\":\"publish\",\"html\":\"<p>\xff</p>\"}")},
		{"publish lone high surrogate", publish, []byte(`{"action":"publish","source_path":"site/\uD800.html"}`)},
		{"publish lone low surrogate", publish, []byte(`{"action":"list","cursor":"cur_\uDC00"}`)},
		{"publish high followed by ascii escape", publish, []byte(`{"action":"list","draft_id":"dr_\uD83D\u0041"}`)},
		{"publish reversed surrogate pair", publish, []byte(`{"action":"list","machine":"m_\uDE80\uD83D"}`)},
		{"publish lone high before valid pair", publish, []byte(`{"action":"publish","html":"\uD800\uD83D\uDE80"}`)},
		{"publish triple backslash lone surrogate", publish, []byte(`{"action":"publish","html":"\\\uD800"}`)},
		{"publish lone surrogate in value key", publish, []byte(`{"action":"state_set","scope":"mine","key":"k","value":{"\uD800":1}}`)},
		{"comments invalid utf8 id", comments, []byte("{\"id\":\"rev_\xff1\"}")},
		{"comments lone surrogate id", comments, []byte(`{"id":"rev_\uD800"}`)},
		{"comments lone low surrogate section_key", comments, []byte(`{"id":"rev_1","section_key":"sec_\udfff"}`)},
		{"shares invalid utf8 source_machine", shares, []byte("{\"source_machine\":\"mac_\xfe1\"}")},
		{"shares lone surrogate source_session", shares, []byte(`{"source_session":"sess_\uDBFF"}`)},
	}
	for _, tc := range invalidToolCalls {
		t.Run("tool_reject/"+tc.name, func(t *testing.T) {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: tc.contribution, Args: wire.MCPToolArguments(tc.args)}); err == nil {
				t.Fatalf("%s accepted invalid payload %q", tc.contribution, tc.args)
			}
		})
	}

	validToolCalls := []struct {
		name         string
		contribution wire.MCPToolName
		args         string
	}{
		{"publish valid surrogate pair", publish, `{"action":"publish","html":"<p>\uD83D\uDE80</p>"}`},
		{"publish lowercase surrogate pair", publish, `{"action":"publish","html":"<p>\ud83d\ude80</p>"}`},
		{"publish escaped backslash literal uD800", publish, `{"action":"publish","html":"\\uD800"}`},
		{"publish quad backslash literal uD800", publish, `{"action":"publish","html":"\\\\uD800"}`},
		{"publish escaped quote around literal", publish, `{"action":"publish","html":"\"\\uD800\""}`},
		{"publish explicit U+FFFD escape", publish, `{"action":"publish","html":"\uFFFD"}`},
		{"comments valid surrogate pair", comments, `{"id":"rev_\uD83D\uDE80"}`},
		{"shares escaped backslash literal", shares, `{"source_machine":"mac\\uD800"}`},
	}
	for _, tc := range validToolCalls {
		t.Run("tool_accept/"+tc.name, func(t *testing.T) {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: tc.contribution, Args: wire.MCPToolArguments(tc.args)}); err != nil {
				t.Fatalf("%s rejected valid payload %q: %v", tc.contribution, tc.args, err)
			}
		})
	}

	invalidRender := []struct {
		name string
		path string
		body []byte
	}{
		{"shares invalid utf8", "/shares", []byte("{\"reviews\":[{\"id\":\"r\xff1\"}]}")},
		{"shares lone high surrogate", "/shares", []byte(`{"reviews":[{"title":"\uD800"}]}`)},
		{"comments invalid utf8", "/comments", []byte("{\"review\":{\"title\":\"a\xffb\"}}")},
		{"comments lone low surrogate", "/comments", []byte(`{"review":{"title":"\uDC00"}}`)},
	}
	for _, tc := range invalidRender {
		t.Run("render_reject/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(string(tc.body)))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("render %s %q: status = %d, want 400", tc.path, tc.body, rec.Code)
			}
		})
	}

	validRender := []struct {
		name string
		path string
		body string
	}{
		{"shares valid surrogate pair", "/shares", `{"reviews":[{"id":"r1","title":"\uD83D\uDE80"}]}`},
		{"comments escaped backslash literal", "/comments", `{"review":{"id":"r1","title":"\\uD800"}}`},
	}
	for _, tc := range validRender {
		t.Run("render_accept/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("render %s %q: status = %d, want 200", tc.path, tc.body, rec.Code)
			}
		})
	}
}

func TestCanonicalFoldKeyMatchesEqualFoldExhaustive(t *testing.T) {
	multiOrbitCount := 0
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		got := canonicalFoldRune(r)
		next := unicode.SimpleFold(r)
		if got != canonicalFoldRune(next) {
			t.Fatalf("U+%04X and its SimpleFold U+%04X folded to U+%04X vs U+%04X", r, next, got, canonicalFoldRune(next))
		}
		if !strings.EqualFold(string(r), string(got)) {
			t.Fatalf("U+%04X does not EqualFold its canonical U+%04X", r, got)
		}
		if next != r && unicode.SimpleFold(next) != r {
			multiOrbitCount++
		}
	}
	if multiOrbitCount == 0 {
		t.Fatal("anti-vacuity failure: no multi-rune fold orbit observed")
	}
	if canonicalFoldKey("Review\u017f") != canonicalFoldKey("reviews") || canonicalFoldKey("Loc\u212aed") != canonicalFoldKey("LOCKED") {
		t.Fatal("expected Unicode fold keys to match")
	}
}

func TestGuardrailsSeededProperty(t *testing.T) {
	seeds := []uint64{
		0x67726401, 0x67726402, 0x67726403, 0x67726404,
		0x67726405, 0x67726406, 0x67726407, 0x67726408,
		0x67726409, 0x6772640a, 0x6772640b, 0x6772640c,
		0x6772640d, 0x6772640e, 0x6772640f, 0x67726410,
	}
	if len(seeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(seeds))
	}

	type jsonFrag struct {
		raw   string
		valid bool
		kind  string
	}
	frags := []jsonFrag{
		{`abc`, true, "plain"},
		{`\\uD800`, true, "escapedBackslash"},
		{`\\\\uDC00`, true, "escapedBackslash"},
		{`\u0041`, true, "bmp"},
		{`\u005CuD800`, true, "bmp"},
		{`\uD83D\uDE80`, true, "surrogatePair"},
		{`\ud800\udc00`, true, "surrogatePair"},
		{`\uDBFF\uDFFF`, true, "surrogatePair"},
		{`\uFFFD`, true, "bmp"},
		{`\uD800`, false, "loneHigh"},
		{`\uDBFF`, false, "loneHigh"},
		{`\uDC00`, false, "loneLow"},
		{`\uDFFF`, false, "loneLow"},
		{`\uD83D\u0041`, false, "loneHigh"},
		{`\uDE80\uD83D`, false, "loneLow"},
		{`\\\uD800`, false, "loneHigh"},
		{"a\xffb", false, "invalidUTF8"},
		{"\xfe", false, "invalidUTF8"},
	}

	foldPairs := []struct {
		a, b string
	}{
		{"reviews", "Reviews"},
		{"reviews", "Review\u017f"},
		{"review", "REVIEW"},
		{"comments", "Comment\u017f"},
		{"events", "EVENTS"},
		{"locked", "Loc\u212aed"},
		{"status", "Statu\u017f"},
		{"author_role", "AUTHOR_ROLE"},
	}

	observed := map[string]int{}
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		for range 20 {
			// 1. Seeded UTF-8 and surrogate pair validation property.
			n := 1 + rng.IntN(4)
			var sb strings.Builder
			expectValid := true
			for i := range n {
				if i > 0 {
					sb.WriteByte('-')
				}
				f := frags[rng.IntN(len(frags))]
				sb.WriteString(f.raw)
				observed["frag:"+f.kind]++
				if !f.valid {
					expectValid = false
				}
			}
			raw := []byte(`{"action":"publish","html":"` + sb.String() + `"}`)
			_, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)})
			if expectValid {
				observed["json:accept"]++
				if err != nil {
					t.Fatalf("seed %#x: valid JSON %q rejected: %v", seed, raw, err)
				}
			} else {
				observed["json:reject"]++
				if err == nil {
					t.Fatalf("seed %#x: invalid JSON %q accepted", seed, raw)
				}
			}

			// 2. Seeded case-folded duplicate property: struct objects reject, section_titles map accepts distinct case.
			pair := foldPairs[rng.IntN(len(foldPairs))]
			var renderBody string
			path := "/comments"
			switch rng.IntN(4) {
			case 0:
				path = "/shares"
				renderBody = fmt.Sprintf(`{"reviews":[{"id":"r1",%q:true,%q:false}]}`, pair.a, pair.b)
				observed["fold:structReject"]++
			case 1:
				renderBody = fmt.Sprintf(`{"review":{"id":"r1",%q:"a",%q:"b"}}`, pair.a, pair.b)
				observed["fold:structReject"]++
			case 2:
				renderBody = fmt.Sprintf(`{"review":{"id":"r1"},"comments":[{"id":"c1",%q:"a",%q:"b"}]}`, pair.a, pair.b)
				observed["fold:structReject"]++
			default:
				renderBody = fmt.Sprintf(`{"review":{"id":"r1"},"section_titles":{%q:"one",%q:"two"}}`, pair.a, pair.b)
				observed["fold:mapAccept"]++
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(renderBody))
			rec := httptest.NewRecorder()
			render(rec, req)
			if strings.Contains(renderBody, `"section_titles"`) {
				if rec.Code != http.StatusOK {
					t.Fatalf("seed %#x: section_titles case-distinct map %s -> status %d, want 200", seed, renderBody, rec.Code)
				}
			} else if rec.Code != http.StatusBadRequest {
				t.Fatalf("seed %#x: struct case-folded dup %s -> status %d, want 400", seed, renderBody, rec.Code)
			}

			// 3. Seeded bounded formatter property + quoteUntrusted lower-bound invariant.
			titleLen := 4 + rng.IntN(32)
			title := strings.Repeat("<a", titleLen)
			if len(quoteUntrusted(title)) < len(title)+2 {
				t.Fatalf("quoteUntrusted length invariant violated for len=%d", len(title))
			}
			count := 1 + rng.IntN(6)
			cmts := make([]reviewShareComment, count)
			for i := range count {
				cmts[i] = reviewShareComment{
					ID:         fmt.Sprintf("c%d", i),
					SectionKey: "s",
					AuthorName: "User",
					Body:       "msg",
					CreatedAt:  now,
				}
			}
			res := reviewsGetResult{
				Review:        reviewShareSummary{ID: "r1", Title: "T", Status: "active", CreatedAt: now, UpdatedAt: now},
				SectionTitles: map[string]string{"s": title},
				Comments:      cmts,
			}
			unbounded := formatReviewCommentsGet(res, true)
			limit := len(unbounded) - 10 + rng.IntN(21)
			if limit < 1 {
				limit = 1
			}
			got, berr := formatReviewCommentsGetBounded(res, true, limit)
			if len(unbounded) <= limit {
				observed["bound:accept"]++
				if berr != nil || got != unbounded {
					t.Fatalf("seed %#x: bounded(limit=%d, len=%d) err=%v mismatch", seed, limit, len(unbounded), berr)
				}
			} else {
				observed["bound:reject"]++
				if !errors.Is(berr, errRenderOutputTooLarge) {
					t.Fatalf("seed %#x: bounded(limit=%d, len=%d) err=%v, want errRenderOutputTooLarge", seed, limit, len(unbounded), berr)
				}
			}
		}
	}

	for _, key := range []string{
		"frag:plain", "frag:escapedBackslash", "frag:bmp", "frag:surrogatePair",
		"frag:loneHigh", "frag:loneLow", "frag:invalidUTF8",
		"json:accept", "json:reject",
		"fold:structReject", "fold:mapAccept",
		"bound:accept", "bound:reject",
	} {
		if observed[key] == 0 {
			t.Fatalf("anti-vacuity failure: %s count = 0", key)
		}
	}
}

func TestConcurrentRenderAndValidationGuardrails(t *testing.T) {
	var ampBody strings.Builder
	ampBody.WriteString(`{"review":{"id":"r1","title":"T"},"section_titles":{"s":"`)
	ampBody.WriteString(strings.Repeat("<", 16384))
	ampBody.WriteString(`"},"comments":[`)
	for i := range 400 {
		if i > 0 {
			ampBody.WriteByte(',')
		}
		ampBody.WriteString(`{"section_key":"s"}`)
	}
	ampBody.WriteString(`]}`)
	amplified := ampBody.String()

	const (
		goroutines = 12
		iterations = 8
	)
	var (
		wg               sync.WaitGroup
		start            = make(chan struct{})
		errCh            = make(chan error, goroutines*iterations*4)
		seen413          atomic.Int64
		seenFold400      atomic.Int64
		seenSurrogateErr atomic.Int64
		seenValidOK      atomic.Int64
	)
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			for i := range iterations {
				switch (g + i) % 4 {
				case 0:
					req := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(amplified))
					rec := httptest.NewRecorder()
					render(rec, req)
					if rec.Code != http.StatusRequestEntityTooLarge {
						errCh <- fmt.Errorf("amplified status = %d, want 413", rec.Code)
					} else {
						seen413.Add(1)
					}
				case 1:
					req := httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader("{\"reviews\":[],\"Review\u017f\":[]}"))
					rec := httptest.NewRecorder()
					render(rec, req)
					if rec.Code != http.StatusBadRequest {
						errCh <- fmt.Errorf("case-fold dup status = %d, want 400", rec.Code)
					} else {
						seenFold400.Add(1)
					}
				case 2:
					_, err := call(context.Background(), wire.MCPToolCallParams{
						Contribution: comments,
						Args:         wire.MCPToolArguments(`{"id":"rev_\uD800"}`),
					})
					var extErr *ext.Error
					if err == nil || !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
						errCh <- fmt.Errorf("lone surrogate err = %#v, want invalid_params", err)
					} else {
						seenSurrogateErr.Add(1)
					}
				default:
					res, err := call(context.Background(), wire.MCPToolCallParams{
						Contribution: comments,
						Args:         wire.MCPToolArguments(`{"id":"rev_\uD83D\uDE80"}`),
					})
					if err != nil || !strings.Contains(res.Text, "rev_🚀") {
						errCh <- fmt.Errorf("valid surrogate pair = %q, %v", res.Text, err)
					} else {
						seenValidOK.Add(1)
					}
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if seen413.Load() == 0 || seenFold400.Load() == 0 || seenSurrogateErr.Load() == 0 || seenValidOK.Load() == 0 {
		t.Fatalf("anti-vacuity failure: 413=%d fold400=%d surrogateErr=%d validOK=%d",
			seen413.Load(), seenFold400.Load(), seenSurrogateErr.Load(), seenValidOK.Load())
	}
}
