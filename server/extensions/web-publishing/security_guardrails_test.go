package webpublishing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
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

func TestRenderRejectsJSONEscapingAmplification(t *testing.T) {
	buildCommentsFixture := func(t *testing.T, rawTitle string, commentCount int) string {
		t.Helper()
		encodedTitle, err := json.Marshal(rawTitle)
		if err != nil {
			t.Fatalf("marshal fixture title: %v", err)
		}
		var body strings.Builder
		body.WriteString(`{"review":{"id":"rev_1","title":"Spec","status":"active"},"section_titles":{"s":`)
		body.Write(encodedTitle)
		body.WriteString(`},"comments":[`)
		for i := range commentCount {
			if i > 0 {
				body.WriteByte(',')
			}
			body.WriteString(`{"section_key":"s"}`)
		}
		body.WriteString(`]}`)
		if body.Len() >= maxRenderBodyBytes {
			t.Fatalf("fixture body = %d bytes, want < %d", body.Len(), maxRenderBodyBytes)
		}
		return body.String()
	}

	cases := []struct {
		name         string
		rawTitle     string
		commentCount int
	}{
		{
			// 16 KiB '&' x 400 comments: plain rendered text is ~6.6 MiB (< 32 MiB),
			// while JSON escaping '&' -> '\u0026' (6x) expands the response to ~39.4 MiB (> 32 MiB).
			name:         "ampersand_6x_expansion",
			rawTitle:     strings.Repeat("&", 16384),
			commentCount: 400,
		},
		{
			// 16 KiB '<>' x 300 comments: quoteUntrusted produces ~28.8 MiB plain text (< 32 MiB),
			// while JSON escaping every '\' in '\u003c'/'\u003e' pushes the response to ~33.6 MiB (> 32 MiB).
			name:         "angle_brackets_double_escape",
			rawTitle:     strings.Repeat("<>", 8192),
			commentCount: 300,
		},
		{
			// Control characters, line separators, quotes, backslashes, and HTML-escaped chars combined:
			// plain rendered text stays below 32 MiB while final JSON exceeds 32 MiB.
			name:         "controls_and_quotes_expansion",
			rawTitle:     strings.Repeat("&\x00\x1f\u2028\u2029\"\\<>", 1200),
			commentCount: 500,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := buildCommentsFixture(t, tc.rawTitle, tc.commentCount)
			var parsed reviewsGetResult
			if err := json.Unmarshal([]byte(fixture), &parsed); err != nil {
				t.Fatalf("unmarshal fixture: %v", err)
			}
			plainText, err := formatReviewCommentsGetBounded(parsed, true, maxRenderOutputBytes)
			if err != nil {
				t.Fatalf("expected plain text to fit under %d bytes, got err=%v", maxRenderOutputBytes, err)
			}
			if len(plainText) >= maxRenderOutputBytes {
				t.Fatalf("plain text len = %d, want < %d", len(plainText), maxRenderOutputBytes)
			}

			req := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(fixture))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s: status = %d (plain=%d, json=%d), want %d",
					tc.name, rec.Code, len(plainText), rec.Body.Len(), http.StatusRequestEntityTooLarge)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("%s: 413 response wrote %d bytes, want 0", tc.name, rec.Body.Len())
			}
		})
	}

	t.Run("massive_ampersand_amplification_bounded_alloc", func(t *testing.T) {
		// 16 KiB '&' x 1,800 comments: plain text is ~29.5 MiB (< 32 MiB), while naive
		// json.Marshal(text) would allocate a ~177 MiB JSON byte slice before checking length.
		fixture := buildCommentsFixture(t, strings.Repeat("&", 16384), 1800)
		var parsed reviewsGetResult
		if err := json.Unmarshal([]byte(fixture), &parsed); err != nil {
			t.Fatalf("unmarshal fixture: %v", err)
		}
		plainText, err := formatReviewCommentsGetBounded(parsed, true, maxRenderOutputBytes)
		if err != nil {
			t.Fatalf("expected plain text < %d bytes, got err=%v", maxRenderOutputBytes, err)
		}
		if len(plainText) >= maxRenderOutputBytes {
			t.Fatalf("plain text len = %d, want < %d", len(plainText), maxRenderOutputBytes)
		}

		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		req := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(fixture))
		rec := httptest.NewRecorder()
		render(rec, req)
		runtime.ReadMemStats(&after)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("massive '&' amplification status = %d (body=%d), want 413", rec.Code, rec.Body.Len())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("massive '&' amplification wrote %d bytes, want 0", rec.Body.Len())
		}
		allocDelta := after.TotalAlloc - before.TotalAlloc
		const maxAllowedAlloc = 128 << 20 // strictly below naive ~177 MiB JSON buffer allocation
		if allocDelta >= maxAllowedAlloc {
			t.Fatalf("massive '&' amplification allocated %d bytes (>= %d), expected streaming abort before oversized allocation", allocDelta, maxAllowedAlloc)
		}
	})

	t.Run("all_endpoints_exact_json_cap_boundaries", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
		tricky := "A&B<C>D\"E\\F\x00\x1f\t\n\r\u2028\u2029"

		sharesPayload := reviewsListResult{
			Reviews: []reviewShareSummary{
				{ID: "rev_1", Title: tricky, Status: "active", CreatedAt: now, UpdatedAt: now},
			},
		}
		commentsPayload := reviewsGetResult{
			Review:        reviewShareSummary{ID: "rev_1", Title: tricky, Status: "active", CreatedAt: now, UpdatedAt: now},
			SectionTitles: map[string]string{"s": tricky},
			Comments: []reviewShareComment{
				{ID: "c1", SectionKey: "s", AuthorName: "Alice & Bob", Body: tricky, CreatedAt: now},
			},
			Events: []reviewShareCommentEvent{
				{ID: "e1", CommentID: "c1", ActorName: "Owner", EventKind: "status", FromStatus: "open", ToStatus: "resolved", Note: tricky, CreatedAt: now},
			},
		}

		endpoints := []struct {
			path     string
			bodyObj  any
			wantText string
		}{
			{"/shares", sharesPayload, formatReviewSharesList(sharesPayload)},
			{"/comments", commentsPayload, formatReviewCommentsGet(commentsPayload, true)},
			{"/summary", commentsPayload, formatReviewCommentsGet(commentsPayload, false)},
		}

		for _, ep := range endpoints {
			rawReq, err := json.Marshal(ep.bodyObj)
			if err != nil {
				t.Fatalf("marshal %s request: %v", ep.path, err)
			}
			wantJSON, err := json.Marshal(ep.wantText)
			if err != nil {
				t.Fatalf("marshal %s expected text: %v", ep.path, err)
			}
			wantWire := append(wantJSON, '\n')
			if len(wantWire) <= len(ep.wantText) {
				t.Fatalf("%s: expected JSON expansion (%d <= %d)", ep.path, len(wantWire), len(ep.wantText))
			}

			// Exact JSON limit succeeds and matches append(json.Marshal(text), '\n') byte-for-byte.
			req := httptest.NewRequest(http.MethodPost, ep.path, bytes.NewReader(rawReq))
			rec := httptest.NewRecorder()
			renderWithOutputLimit(rec, req, len(wantWire))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s exact JSON limit (%d): status = %d, want 200", ep.path, len(wantWire), rec.Code)
			}
			if !bytes.Equal(rec.Body.Bytes(), wantWire) {
				t.Fatalf("%s exact JSON limit output mismatch:\ngot:  %q\nwant: %q", ep.path, rec.Body.Bytes(), wantWire)
			}

			// One byte under the JSON limit (even though still > len(wantText)) must fail closed with 413.
			if len(wantWire)-1 < len(ep.wantText) {
				t.Fatalf("%s: test fixture JSON overhead too small (%d vs %d)", ep.path, len(wantWire), len(ep.wantText))
			}
			req = httptest.NewRequest(http.MethodPost, ep.path, bytes.NewReader(rawReq))
			rec = httptest.NewRecorder()
			renderWithOutputLimit(rec, req, len(wantWire)-1)
			if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.Len() != 0 {
				t.Fatalf("%s under JSON limit (%d): status=%d body=%d, want 413 empty", ep.path, len(wantWire)-1, rec.Code, rec.Body.Len())
			}

			// Tiny limit below the 3-byte empty JSON string response (`""\n`) fails closed with 413.
			req = httptest.NewRequest(http.MethodPost, ep.path, bytes.NewReader(rawReq))
			rec = httptest.NewRecorder()
			renderWithOutputLimit(rec, req, 2)
			if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.Len() != 0 {
				t.Fatalf("%s tiny limit (2): status=%d body=%d, want 413 empty", ep.path, rec.Code, rec.Body.Len())
			}
		}
	})
}

func TestJSONContentEncodingMatchesStdlib(t *testing.T) {
	samples := []string{
		"",
		"plain ASCII 123 !@#$%^*()_+-=[]{}|;:',./?",
		`&<>"\`,
		"\x00\x01\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x1f\x7f",
		"\u0080\u0085\u009f\u2028\u2029\ufeff\ufffd",
		"中文 🚀 mixed & <tag> \"quote\" \\slash\nline2",
		"invalid\xffutf8\xfe\x80tail",
	}
	for b := range 256 {
		samples = append(samples, string([]byte{byte(b)}))
	}

	for _, s := range samples {
		wantJSON, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("json.Marshal(%q): %v", s, err)
		}
		wantWire := append(wantJSON, '\n')
		wantContentLen := len(wantJSON) - 2

		gotLenStr, okStr := jsonContentLenBounded(s, -1)
		if !okStr || gotLenStr != wantContentLen {
			t.Fatalf("jsonContentLenBounded(string %q) = (%d, %v), want (%d, true)", s, gotLenStr, okStr, wantContentLen)
		}
		gotLenBytes, okBytes := jsonContentLenBounded([]byte(s), -1)
		if !okBytes || gotLenBytes != wantContentLen {
			t.Fatalf("jsonContentLenBounded([]byte %q) = (%d, %v), want (%d, true)", s, gotLenBytes, okBytes, wantContentLen)
		}
		if wantContentLen > 0 {
			if _, ok := jsonContentLenBounded(s, wantContentLen-1); ok {
				t.Fatalf("jsonContentLenBounded(%q, %d) unexpectedly succeeded", s, wantContentLen-1)
			}
		}

		// Verify writeString matches stdlib byte-for-byte.
		wStr := newBoundedJSONReviewWriter(len(wantWire))
		wStr.writeString(s)
		gotStr, err := wStr.finishJSON()
		if err != nil || !bytes.Equal(gotStr, wantWire) {
			t.Fatalf("writeString(%q): err=%v got=%q want=%q", s, err, gotStr, wantWire)
		}

		// Verify Write([]byte) matches stdlib byte-for-byte.
		wBytes := newBoundedJSONReviewWriter(len(wantWire))
		if _, err := wBytes.Write([]byte(s)); err != nil {
			t.Fatalf("Write(%q): %v", s, err)
		}
		gotBytes, err := wBytes.finishJSON()
		if err != nil || !bytes.Equal(gotBytes, wantWire) {
			t.Fatalf("Write(%q): err=%v got=%q want=%q", s, err, gotBytes, wantWire)
		}

		// Verify single-byte writeByte matches stdlib for every 1-byte input.
		if len(s) == 1 {
			wByte := newBoundedJSONReviewWriter(len(wantWire))
			wByte.writeByte(s[0])
			gotByte, err := wByte.finishJSON()
			if err != nil || !bytes.Equal(gotByte, wantWire) {
				t.Fatalf("writeByte(0x%02x): err=%v got=%q want=%q", s[0], err, gotByte, wantWire)
			}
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

func TestGuardrailsRapidProperty(t *testing.T) {
	validFrags := []string{
		`abc`,
		`\\uD800`,
		`\\\\uDC00`,
		`\u0041`,
		`\u005CuD800`,
		`\uD83D\uDE80`,
		`\ud800\udc00`,
		`\uDBFF\uDFFF`,
		`\uFFFD`,
	}
	invalidFrags := []string{
		`\uD800`,
		`\uDBFF`,
		`\uDC00`,
		`\uDFFF`,
		`\uD83D\u0041`,
		`\uDE80\uD83D`,
		`\\\uD800`,
		"a\xffb",
		"\xfe",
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

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var (
		jsonAccept   int
		jsonReject   int
		structReject int
		mapAccept    int
		boundAccept  int
		boundReject  int
	)

	rapid.Check(t, func(rt *rapid.T) {
		// 1. UTF-8 and surrogate pair validation property: valid fragment compositions succeed,
		// while injecting any invalid UTF-8 byte or lone surrogate fails closed.
		validCount := rapid.IntRange(1, 4).Draw(rt, "valid_frag_count")
		var validSB strings.Builder
		for i := range validCount {
			if i > 0 {
				validSB.WriteByte('-')
			}
			validSB.WriteString(rapid.SampledFrom(validFrags).Draw(rt, fmt.Sprintf("valid_frag_%d", i)))
		}
		validRaw := []byte(`{"action":"publish","html":"` + validSB.String() + `"}`)
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(validRaw)}); err != nil {
			rt.Fatalf("valid JSON %q rejected: %v", validRaw, err)
		}
		jsonAccept++

		badFrag := rapid.SampledFrom(invalidFrags).Draw(rt, "invalid_frag")
		badRaw := []byte(`{"action":"publish","html":"` + validSB.String() + `-` + badFrag + `"}`)
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(badRaw)}); err == nil {
			rt.Fatalf("invalid JSON %q accepted", badRaw)
		}
		jsonReject++

		// 2. Case-folded duplicate property: struct objects reject folded duplicates while
		// section_titles maps preserve distinct case keys.
		pair := rapid.SampledFrom(foldPairs).Draw(rt, "fold_pair")
		structTarget := rapid.IntRange(0, 2).Draw(rt, "struct_target")
		var structBody string
		structPath := "/comments"
		switch structTarget {
		case 0:
			structPath = "/shares"
			structBody = fmt.Sprintf(`{"reviews":[{"id":"r1",%q:true,%q:false}]}`, pair.a, pair.b)
		case 1:
			structBody = fmt.Sprintf(`{"review":{"id":"r1",%q:"a",%q:"b"}}`, pair.a, pair.b)
		default:
			structBody = fmt.Sprintf(`{"review":{"id":"r1"},"comments":[{"id":"c1",%q:"a",%q:"b"}]}`, pair.a, pair.b)
		}
		req := httptest.NewRequest(http.MethodPost, structPath, strings.NewReader(structBody))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusBadRequest {
			rt.Fatalf("struct case-folded dup %s on %s -> status %d, want 400", structBody, structPath, rec.Code)
		}
		structReject++

		mapBody := fmt.Sprintf(`{"review":{"id":"r1"},"section_titles":{%q:"one",%q:"two"}}`, pair.a, pair.b)
		req = httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(mapBody))
		rec = httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusOK {
			rt.Fatalf("section_titles case-distinct map %s -> status %d, want 200", mapBody, rec.Code)
		}
		mapAccept++

		// 3. Bounded formatter exact-limit and quoteUntrusted lower-bound invariants.
		titleLen := rapid.IntRange(4, 36).Draw(rt, "title_len")
		title := strings.Repeat("<a", titleLen)
		if len(quoteUntrusted(title)) < len(title)+2 {
			rt.Fatalf("quoteUntrusted length invariant violated for len=%d", len(title))
		}
		count := rapid.IntRange(1, 6).Draw(rt, "comment_count")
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
		extra := rapid.IntRange(0, 10).Draw(rt, "limit_slack")
		if got, err := formatReviewCommentsGetBounded(res, true, len(unbounded)+extra); err != nil || got != unbounded {
			rt.Fatalf("bounded(limit=%d, len=%d) err=%v mismatch", len(unbounded)+extra, len(unbounded), err)
		}
		boundAccept++

		deficit := rapid.IntRange(1, min(10, len(unbounded)-1)).Draw(rt, "limit_deficit")
		if _, err := formatReviewCommentsGetBounded(res, true, len(unbounded)-deficit); !errors.Is(err, errRenderOutputTooLarge) {
			rt.Fatalf("bounded(limit=%d, len=%d) err=%v, want errRenderOutputTooLarge", len(unbounded)-deficit, len(unbounded), err)
		}
		boundReject++
	})

	if jsonAccept == 0 || jsonReject == 0 || structReject == 0 || mapAccept == 0 || boundAccept == 0 || boundReject == 0 {
		t.Fatalf("anti-vacuity failure: jsonAccept=%d jsonReject=%d structReject=%d mapAccept=%d boundAccept=%d boundReject=%d",
			jsonAccept, jsonReject, structReject, mapAccept, boundAccept, boundReject)
	}
}

func TestRenderJSONOutputCapRapidProperty(t *testing.T) {
	alphabet := []string{
		"a", "Z", "0", " ", "&", "&&&", "<", ">", `"`, `\`,
		"\x00", "\b", "\f", "\n", "\r", "\t", "\x1f", "\x7f",
		"\u0085", "\u2028", "\u2029", "\ufeff", "\u202e",
		"中文", "🚀", "->", "|",
	}
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	var (
		seenSharesOK        int
		seenCommentsOK      int
		seenSummaryOK       int
		seenEscapingGap413  int
		seenExactJSONCapOK  int
		seenUnderJSONCap413 int
	)

	drawText := func(rt *rapid.T, label string) string {
		n := rapid.IntRange(1, 16).Draw(rt, label+"_n")
		var sb strings.Builder
		for i := range n {
			sb.WriteString(rapid.SampledFrom(alphabet).Draw(rt, fmt.Sprintf("%s_%d", label, i)))
		}
		return sb.String()
	}

	rapid.Check(t, func(rt *rapid.T) {
		endpoint := rapid.IntRange(0, 2).Draw(rt, "endpoint")
		// Ensure every generated payload has at least one escaping-amplified character so
		// len(wantWire) > len(wantText) is exercised consistently.
		title := drawText(rt, "title") + "&<>\""
		bodyText := drawText(rt, "body") + "&\\\n"

		var (
			path     string
			rawReq   []byte
			wantText string
			err      error
		)
		switch endpoint {
		case 0:
			path = "/shares"
			revCount := rapid.IntRange(1, 4).Draw(rt, "rev_count")
			revs := make([]reviewShareSummary, revCount)
			for i := range revCount {
				revs[i] = reviewShareSummary{
					ID:            fmt.Sprintf("r%d", i),
					Title:         title,
					Status:        "active",
					SourceMachine: bodyText,
					CreatedAt:     now,
					UpdatedAt:     now,
				}
			}
			payload := reviewsListResult{Reviews: revs}
			wantText = formatReviewSharesList(payload)
			rawReq, err = json.Marshal(payload)
		case 1:
			path = "/comments"
			cmtCount := rapid.IntRange(1, 5).Draw(rt, "cmt_count")
			cmts := make([]reviewShareComment, cmtCount)
			for i := range cmtCount {
				cmts[i] = reviewShareComment{
					ID:         fmt.Sprintf("c%d", i),
					SectionKey: "sec",
					AuthorName: "User & Co",
					Body:       bodyText,
					CreatedAt:  now,
				}
			}
			payload := reviewsGetResult{
				Review:        reviewShareSummary{ID: "r1", Title: title, Status: "active", CreatedAt: now, UpdatedAt: now},
				SectionTitles: map[string]string{"sec": title},
				Comments:      cmts,
				Events: []reviewShareCommentEvent{
					{ID: "e1", CommentID: "c0", ActorName: "Owner", EventKind: "status", FromStatus: "open", ToStatus: "resolved", Note: bodyText, CreatedAt: now},
				},
			}
			wantText = formatReviewCommentsGet(payload, true)
			rawReq, err = json.Marshal(payload)
		default:
			path = "/summary"
			payload := reviewsGetResult{
				Review: reviewShareSummary{ID: "r1", Title: title, Status: "active", SourceMachine: bodyText, CreatedAt: now, UpdatedAt: now},
			}
			wantText = formatReviewCommentsGet(payload, false)
			rawReq, err = json.Marshal(payload)
		}
		if err != nil {
			rt.Fatalf("marshal %s request: %v", path, err)
		}

		wantJSON, err := json.Marshal(wantText)
		if err != nil {
			rt.Fatalf("marshal expected text: %v", err)
		}
		wantWire := append(wantJSON, '\n')

		// 1. Default maxRenderOutputBytes render must succeed with final JSON length <= maxRenderOutputBytes
		//    and match append(json.Marshal(wantText), '\n') byte-for-byte.
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(rawReq))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusOK {
			rt.Fatalf("render %s status = %d, want 200", path, rec.Code)
		}
		if rec.Body.Len() > maxRenderOutputBytes {
			rt.Fatalf("render %s response %d bytes exceeds maxRenderOutputBytes (%d)", path, rec.Body.Len(), maxRenderOutputBytes)
		}
		if !bytes.Equal(rec.Body.Bytes(), wantWire) {
			rt.Fatalf("render %s response bytes differ from json.Marshal(text)+'\\n'", path)
		}
		var roundTrip string
		if err := json.Unmarshal(rec.Body.Bytes(), &roundTrip); err != nil || roundTrip != wantText {
			rt.Fatalf("render %s round-trip failed: err=%v", path, err)
		}
		switch endpoint {
		case 0:
			seenSharesOK++
		case 1:
			seenCommentsOK++
		default:
			seenSummaryOK++
		}

		// 2. Exact JSON response cap accepts and strictly satisfies len(body) <= cap.
		req = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(rawReq))
		rec = httptest.NewRecorder()
		renderWithOutputLimit(rec, req, len(wantWire))
		if rec.Code != http.StatusOK || rec.Body.Len() > len(wantWire) || !bytes.Equal(rec.Body.Bytes(), wantWire) {
			rt.Fatalf("renderWithOutputLimit(%s, %d): status=%d len=%d", path, len(wantWire), rec.Code, rec.Body.Len())
		}
		seenExactJSONCapOK++

		// 3. Any cap strictly below len(wantWire) fails closed with 413 and empty body,
		//    specifically including caps in [len(wantText), len(wantWire)-1] (escaping amplification gap).
		deficit := rapid.IntRange(1, min(len(wantWire)-1, 32)).Draw(rt, "cap_deficit")
		underCap := len(wantWire) - deficit
		req = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(rawReq))
		rec = httptest.NewRecorder()
		renderWithOutputLimit(rec, req, underCap)
		if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.Len() != 0 {
			rt.Fatalf("renderWithOutputLimit(%s, %d < %d): status=%d body=%d, want 413 empty",
				path, underCap, len(wantWire), rec.Code, rec.Body.Len())
		}
		seenUnderJSONCap413++

		if len(wantWire) > len(wantText) {
			gapCap := rapid.IntRange(len(wantText), len(wantWire)-1).Draw(rt, "gap_cap")
			req = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(rawReq))
			rec = httptest.NewRecorder()
			renderWithOutputLimit(rec, req, gapCap)
			if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.Len() != 0 {
				rt.Fatalf("escaping gap %s (plain=%d <= cap=%d < json=%d): status=%d body=%d, want 413 empty",
					path, len(wantText), gapCap, len(wantWire), rec.Code, rec.Body.Len())
			}
			seenEscapingGap413++
		}
	})

	minObs := 10
	if testing.Short() {
		minObs = 1
	}
	for name, count := range map[string]int{
		"sharesOK":        seenSharesOK,
		"commentsOK":      seenCommentsOK,
		"summaryOK":       seenSummaryOK,
		"exactJSONCapOK":  seenExactJSONCapOK,
		"underJSONCap413": seenUnderJSONCap413,
		"escapingGap413":  seenEscapingGap413,
	} {
		if count < minObs {
			t.Fatalf("anti-vacuity failure: %s count = %d, want >= %d", name, count, minObs)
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
