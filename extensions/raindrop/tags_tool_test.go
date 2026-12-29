package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestTagsSummaryAggregatesAcrossBoundedPages(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	page0 := make([]raindrop, 50)
	for i := range page0 {
		id := int64(i + 1)
		item := raindrop{ID: id, Title: "Article", Link: "https://example.com/a", Domain: "example.com"}
		switch {
		case i < 10:
			item.Tags = []string{"Reading", "later"}
			item.Important = i%2 == 0
		case i < 20:
			item.Tags = []string{"reading"}
		case i < 30:
			item.Tags = []string{"later"}
			item.Important = true
		case i < 40:
			item.Tags = []string{"news", "Reading"}
		default:
			item.Tags = []string{"科技", "reading"}
		}
		page0[i] = item
	}
	page1 := make([]raindrop, 50)
	page1[0] = raindrop{ID: 50, Title: "Duplicate", Link: "https://example.com/dup", Tags: []string{"news"}}
	for i := 1; i < 50; i++ {
		id := int64(50 + i)
		page1[i] = raindrop{ID: id, Title: "Later page", Link: "https://example.com/b", Tags: []string{"news"}, Important: id >= 51 && id <= 60}
	}
	page2 := make([]raindrop, 20)
	for i := range page2 {
		page2[i] = raindrop{ID: int64(101 + i), Title: "Third page", Link: "https://example.com/c", Tags: []string{"extra"}}
	}
	f.setPages(0, page0, page1, page2)
	f.setCount(0, 120)
	a := f.app(tagTestToken)

	out, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Raindrop tags | collection: 0 | pages scanned: 2 | bookmarks scanned: 99 | important only: no | more pages: yes",
		"- news: 59 bookmarks (starred: 10)",
		"- Reading: 40 bookmarks (starred: 5)",
		"- later: 20 bookmarks (starred: 15)",
		"- 科技: 10 bookmarks (starred: 0)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if !(strings.Index(out, "- news:") < strings.Index(out, "- Reading:") &&
		strings.Index(out, "- Reading:") < strings.Index(out, "- later:") &&
		strings.Index(out, "- later:") < strings.Index(out, "- 科技:")) {
		t.Fatalf("tags not sorted by count then lowercase name:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || reqs[0] != "/rest/v1/raindrops/0?page=0&perpage=50" || reqs[1] != "/rest/v1/raindrops/0?page=1&perpage=50" {
		t.Fatalf("requests = %v", reqs)
	}

	// Three pages read a short third page, report no more pages and count the
	// duplicate ID only once.
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"pages":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 3 | bookmarks scanned: 119 | important only: no | more pages: no") || !strings.Contains(out, "- extra: 20 bookmarks (starred: 0)") {
		t.Fatalf("three-page output:\n%s", out)
	}

	// important_only filters before aggregation.
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"important_only":true,"pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bookmarks scanned: 25 | important only: yes | more pages: yes") ||
		!strings.Contains(out, "- later: 15 bookmarks (starred: 15)") ||
		strings.Contains(out, "科技") {
		t.Fatalf("important-only output:\n%s", out)
	}

	// A collection name resolves through the existing collection list path.
	parent := struct {
		ID int64 `json:"$id"`
	}{ID: 10}
	f.setCollections([]collection{{ID: 10, Title: "Research"}}, []collection{{ID: 12, Title: "AI", Parent: &parent}})
	f.setPages(12, []raindrop{
		{ID: 701, Title: "AI one", Link: "https://example.com/ai", Tags: []string{"ai"}, Important: true},
		{ID: 702, Title: "AI two", Link: "https://example.com/ai2", Tags: []string{"ai", "go"}},
	})
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"collection":"Research / AI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "collection: 12 | pages scanned: 1 | bookmarks scanned: 2") || !strings.Contains(out, "- ai: 2 bookmarks (starred: 1)") {
		t.Fatalf("named collection output:\n%s", out)
	}
	reqs = f.recorded()
	if reqs[len(reqs)-1] != "/rest/v1/raindrops/12?page=0&perpage=50" {
		t.Fatalf("named collection request = %s", reqs[len(reqs)-1])
	}

	f.setPages(-1, []raindrop{{ID: 801, Title: "Unsorted", Link: "https://example.com/u", Tags: []string{"misc"}}})
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"collection":"-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "collection: -1 | pages scanned: 1 | bookmarks scanned: 1") {
		t.Fatalf("unsorted output:\n%s", out)
	}
}

func TestTagsFilterMatchesCaseInsensitiveAndReturnsSummaries(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{
		{ID: 501, Title: "Alpha", Tags: []string{"Reading", "news"}, Important: true, Link: "https://example.com/alpha",
			Excerpt: "ex1\nex2", Note: "line1\nline2"},
		{ID: 502, Title: "Beta", Tags: []string{"reading"}, Link: "http://example.com/beta"},
		{ID: 503, Title: "Gamma", Tags: []string{"#work", "reading"}, Link: "https://user:pass@example.com/gamma", Excerpt: "x", Note: "y"},
		{ID: 504, Title: "Delta", Tags: []string{"work"}, Link: "HTTPS://example.com/delta"},
		{ID: 505, Title: "", Tags: []string{"other"}},
	})
	a := f.app(tagTestToken)

	out, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"READING"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`Raindrop tag "READING" | collection: 0 | pages scanned: 1 | bookmarks scanned: 5 | important only: no | matched: 3 | more pages: no`,
		"- Bookmark 501: Alpha\n  starred: yes | link: https://example.com/alpha | tags: Reading, news\n  excerpt: ex1\nex2\n  note: line1\nline2",
		"- Bookmark 502: Beta\n  starred: no | link: none | tags: reading",
		"- Bookmark 503: Gamma\n  starred: no | link: none | tags: #work, reading\n  excerpt: x\n  note: y",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("tag output missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"504", "505", "user:pass", "example.com/gamma"} {
		if strings.Contains(out, bad) {
			t.Fatalf("tag output leaked %q:\n%s", bad, out)
		}
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"reading","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 3") || !strings.Contains(out, "Showing first 1 of 3 matched bookmarks; raise limit to see more.") ||
		strings.Contains(out, "Bookmark 502") {
		t.Fatalf("limited tag output:\n%s", out)
	}

	// Leading '#' is ignored for matching, and the HTTPS scheme is normalized.
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"#work"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 2") || !strings.Contains(out, "link: https://example.com/delta") || !strings.Contains(out, "Bookmark 503") {
		t.Fatalf("#work output:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"work"}`))
	if err != nil || !strings.Contains(out, "matched: 2") {
		t.Fatalf("work output: %v\n%s", err, out)
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"missing"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 0") || !strings.Contains(out, `No bookmarks with tag "missing" in the scanned bookmarks.`) {
		t.Fatalf("missing tag output:\n%s", out)
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"other"}`))
	if err != nil || !strings.Contains(out, "- Bookmark 505: (untitled)\n  starred: no | link: none | tags: other") {
		t.Fatalf("untitled output: %v\n%s", err, out)
	}
}

func TestTagsRejectsInvalidArguments(t *testing.T) {
	f := newTagFakeServer(t)
	a := f.app(tagTestToken)
	bad := []string{
		`{"unknown":1}`,
		`{"tag":"a","tag":"b"}`,
		`{"tag":"a","Tag":"b"}`,
		`{"pages":1,"PAGES":2}`,
		`{"collection":null}`,
		`{"tag":null}`,
		`{"important_only":null}`,
		`{"pages":null}`,
		`{"limit":null}`,
		`{"collection":""}`,
		`{"collection":"   "}`,
		`{"collection":"a\u0000b"}`,
		`{"tag":""}`,
		`{"tag":"   "}`,
		`{"tag":"\u202e\u200e"}`,
		`{"tag":"#"}`,
		`{"collection":12}`,
		`{"collection":true}`,
		`{"tag":123}`,
		`{"tag":[]}`,
		`{"important_only":"true"}`,
		`{"important_only":1}`,
		`{"pages":"1"}`,
		`{"pages":1.5}`,
		`{"pages":true}`,
		`{"pages":{}}`,
		`{"limit":true}`,
		`{"limit":[]}`,
		`{"pages":0}`,
		`{"pages":5}`,
		`{"pages":-1}`,
		`{"pages":99999999999999999999999}`,
		`{"limit":0}`,
		`{"limit":51}`,
		`{"limit":-1}`,
		`{"collection":"` + strings.Repeat("c", maxCollectionRunes+1) + `"}`,
		`{"tag":"` + strings.Repeat("t", maxTagRunes+1) + `"}`,
		`{"tag":"\ud800"}`,
		`{"tag":"\udc00"}`,
		`{"tag":"\ud800A"}`,
		`{"tag":"\ud83d"}`,
		`{"tag":"\ud800\ud800"}`,
		`{"\ud800":1}`,
		`[]`,
		`"text"`,
		`1`,
		`{"tag":"a"}{"tag":"b"}`,
		`{"tag":"` + strings.Repeat("a", maxArgsBytes) + `"}`,
	}
	for _, raw := range bad {
		if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid arguments: %s", raw)
		}
	}
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage([]byte("{\"tag\":\"\xff\"}"))); err == nil {
		t.Fatal("accepted invalid UTF-8 bytes")
	}
	if reqs := f.recorded(); len(reqs) != 0 {
		t.Fatalf("invalid arguments reached the API: %v", reqs)
	}

	// Valid forms still work: empty object, JSON null, omitted arguments and a
	// valid surrogate pair escape.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`null`), json.RawMessage(`{"tag":"\ud83d\ude00"}`), json.RawMessage(`{"tag":"\\ud800"}`)} {
		if _, err := a.callTool(t.Context(), "raindrop_tags", raw); err != nil {
			t.Fatalf("valid arguments %q rejected: %v", raw, err)
		}
	}
	if reqs := f.recorded(); len(reqs) != 5 {
		t.Fatalf("valid calls made %d requests, want 5", len(reqs))
	}
}

func TestTagsRedactsBeforeAggregationAndMatching(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.example:8080")

	token := "rd_secret_tok/with+special=chars"
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{
		{ID: 1, Title: "Title " + token + " end", Tags: []string{token, "safe"}, Important: true,
			Excerpt: "excerpt Bearer leaked-bearer-token",
			Note:    "note\nAuthorization: Basic YWxpY2U6cEBzcw==\nnext line",
			Link:    "https://example.com/ok"},
		{ID: 2, Title: "proxy http://envuser:p%20ss%40word@proxy.example:8080 failed",
			Tags:    []string{"envuser", "raw p%20ss%40word"},
			Excerpt: "decoded p ss@word query p+ss%40word path p%20ss@word",
			Note:    `Authorization: Bearer "quoted secret"`,
			Link:    "https://user:pass@example.com/private"},
		{ID: 3, Title: "token=abc123&next", Tags: []string{"secret=xyz", "normal"},
			Excerpt: "Proxy-Authorization: Basic cHJveHk6c2VjcmV0",
			Note:    "line one\nAuthorization: Bearer topsecret\nline three",
			Link:    "http://example.com/insecure"},
		{ID: 4, Title: "pre" + token + " suffix", Tags: []string{"pre" + token},
			Excerpt: "plain", Note: "plain", Link: "https://example.com/four"},
		{ID: 5, Title: "Case " + strings.ToUpper(token), Tags: []string{strings.ToUpper(token), "keep"},
			Excerpt: "plain", Note: "plain", Link: "https://example.com/five"},
		{ID: 6, Title: "Query link", Tags: []string{"qlink"}, Link: "https://example.com/q?access_token=" + token,
			Excerpt: "plain", Note: "plain"},
	})
	a := f.app(token)

	out, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{
		token, strings.ToUpper(token), url.QueryEscape(token), url.PathEscape(token), "envuser", "p ss@word",
		"p+ss%40word", "p%20ss@word", "p%20ss%40word", "leaked-bearer-token",
		"YWxpY2U6cEBzcw==", "quoted secret", "abc123", "xyz", "cHJveHk6c2VjcmV0",
		"topsecret", "user:pass", "example.com/private", "example.com/insecure",
	} {
		if leaked != "" && strings.Contains(out, leaked) {
			t.Fatalf("summary leaked %q:\n%s", leaked, out)
		}
	}
	for _, want := range []string{
		"- safe: 1 bookmarks (starred: 1)",
		"- normal: 1 bookmarks (starred: 0)",
		"- [REDACTED]: 3 bookmarks (starred: 1)",
		"- keep: 1 bookmarks (starred: 0)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary missing %q:\n%s", want, out)
		}
	}

	// Probing with the raw secret as a tag must not match the redacted tag.
	for _, probe := range []string{token, strings.ToUpper(token), "pre" + token, "envuser", "secret=xyz"} {
		raw, _ := json.Marshal(map[string]string{"tag": probe})
		out, err = a.callTool(t.Context(), "raindrop_tags", raw)
		if err != nil {
			t.Fatalf("probe %q: %v", probe, err)
		}
		if !strings.Contains(out, "matched: 0") {
			t.Fatalf("probe %q matched a redacted tag:\n%s", probe, out)
		}
		for _, leaked := range []string{token, strings.ToUpper(token), "envuser", "secret=xyz", "xyz"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("probe %q leaked %q:\n%s", probe, leaked, out)
			}
		}
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"safe"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- Bookmark 1: Title [REDACTED] end",
		"starred: yes | link: https://example.com/ok | tags: [REDACTED], safe",
		"excerpt: excerpt Bearer [REDACTED]",
		"note: note\nAuthorization: Basic [REDACTED]\nnext line",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("safe tag output missing %q:\n%s", want, out)
		}
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"normal"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"starred: no | link: none | tags: secret=[REDACTED], normal",
		"excerpt: Proxy-Authorization: Basic [REDACTED]",
		"note: line one\nAuthorization: Bearer [REDACTED]\nline three",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("normal tag output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "abc123") || strings.Contains(out, "topsecret") || strings.Contains(out, "cHJveHk6c2VjcmV0") {
		t.Fatalf("normal tag output leaked a secret:\n%s", out)
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"qlink"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "starred: no | link: none") || strings.Contains(out, token) || strings.Contains(out, "example.com/q") {
		t.Fatalf("secret-bearing link output:\n%s", out)
	}

	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"raw [REDACTED]"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- Bookmark 2: proxy http://[REDACTED]@proxy.example:8080 failed",
		"starred: no | link: none | tags: [REDACTED], raw [REDACTED]",
		"excerpt: decoded [REDACTED] query [REDACTED] path [REDACTED]",
		"note: Authorization: Bearer [REDACTED]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("raw tag output missing %q:\n%s", want, out)
		}
	}
}

func TestTagsOutputRespectsCharacterAndByteLimits(t *testing.T) {
	clearProxyEnv(t)
	if maxTagOutputRunes != 90000 || maxTagOutputBytes != 90000 {
		t.Fatalf("tag output limits = %d runes, %d bytes, want 90000", maxTagOutputRunes, maxTagOutputBytes)
	}
	f := newTagFakeServer(t)
	emoji := strings.Repeat("\U0001F600", 1000)
	items := make([]raindrop, 50)
	for i := range items {
		items[i] = raindrop{ID: int64(i + 1), Title: "Bulk", Tags: []string{"bulk"}, Link: "https://example.com/bulk",
			Excerpt: "excerpt", Note: emoji}
	}
	f.setPages(0, items)
	a := f.app(tagTestToken)
	out, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"bulk","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 90000 || utf8.RuneCountInString(out) > 90000 {
		t.Fatalf("output too large: %d bytes, %d runes", len(out), utf8.RuneCountInString(out))
	}
	if !utf8.ValidString(out) || !strings.HasSuffix(out, "…") {
		t.Fatalf("output was not cleanly clipped: valid=%v tail=%q", utf8.ValidString(out), out[max(0, len(out)-20):])
	}

	wide := strings.Repeat("字", 500)
	excerpt := strings.Repeat("摘", 700)
	note := strings.Repeat("记", 1000)
	for i := range items {
		items[i] = raindrop{ID: int64(100 + i), Title: wide, Tags: []string{"wide", strings.Repeat("标", 60)}, Link: "https://example.com/w",
			Excerpt: excerpt, Note: note}
	}
	f.setPages(0, items)
	out, err = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"wide","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || utf8.RuneCountInString(out) > maxTagOutputRunes || !utf8.ValidString(out) {
		t.Fatalf("wide output exceeds limits or is invalid: %d bytes, %d runes", len(out), utf8.RuneCountInString(out))
	}
}

func TestTagsUnconfiguredAndExistingToolContracts(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`)); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured raindrop_tags err = %v, want errMissingToken", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"collection":"Research"}`)); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured named collection err = %v, want errMissingToken", err)
	}
	for _, raw := range []string{`{"unknown":1}`, `{"tag":""}`, `{"pages":0}`, `{"tag":"\ud800"}`} {
		_, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(raw))
		if err == nil || errors.Is(err, errMissingToken) || strings.Contains(err.Error(), "access token") {
			t.Fatalf("invalid raindrop_tags args %s returned %v, want validation error before config check", raw, err)
		}
	}

	// Existing tools keep their original unconfigured and argument contracts.
	if _, err := a.callTool(t.Context(), "raindrop_search", nil); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured raindrop_search err = %v, want errMissingToken", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_search", json.RawMessage(`{"unknown":true}`)); err == nil || errors.Is(err, errMissingToken) {
		t.Fatalf("invalid raindrop_search args err = %v, want argument error", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_read", json.RawMessage(`{"id":"1"}`)); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured raindrop_read err = %v, want errMissingToken", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_read", json.RawMessage(`{"id":"0"}`)); err == nil || errors.Is(err, errMissingToken) {
		t.Fatalf("invalid raindrop_read args err = %v, want argument error", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_collections", nil); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured raindrop_collections err = %v, want errMissingToken", err)
	}
	if _, err := a.callTool(t.Context(), "raindrop_save", json.RawMessage(`{"url":"https://example.com"}`)); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("raindrop_save through tools.call err = %v", err)
	}

	// Configured tools never contact the API on invalid arguments.
	f := newTagFakeServer(t)
	cfg := f.app(tagTestToken)
	for _, call := range []struct {
		name string
		raw  string
	}{
		{"raindrop_tags", `{"unknown":1}`},
		{"raindrop_tags", `{"pages":9}`},
		{"raindrop_search", `{"unknown":1}`},
		{"raindrop_read", `{"id":"-1"}`},
	} {
		if _, err := cfg.callTool(t.Context(), call.name, json.RawMessage(call.raw)); err == nil {
			t.Fatalf("%s accepted %s", call.name, call.raw)
		}
	}
	if reqs := f.recorded(); len(reqs) != 0 {
		t.Fatalf("invalid tool calls reached the API: %v", reqs)
	}
}

func TestTagsConcurrentCallsAndCredentialRotation(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{makeTagRaindrop(1, "One", []string{"reading"}, true, "https://example.com/1")})
	a := f.app(tagTestToken)
	dir := t.TempDir()
	initParams := func(token string) *ext.Init {
		return &ext.Init{InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Config:    json.RawMessage(`{"default_collection":"0"}`),
			Secrets:   map[string]string{"access_token": token},
			Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: dir},
		}}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(4)
		go func() {
			defer wg.Done()
			_, _ = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`))
		}()
		go func() {
			defer wg.Done()
			_, _ = a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"tag":"reading"}`))
		}()
		go func() {
			defer wg.Done()
			_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "list"})
		}()
		go func() {
			defer wg.Done()
			// Re-initialize without a token so the brief window before the fake
			// client is installed cannot reach the public API.
			_, _ = a.init(t.Context(), initParams(""), nil)
			a.mu.Lock()
			a.api = newAPIClient(f.srv.URL, tagTestToken)
			a.mu.Unlock()
			_ = a.status()
		}()
	}
	wg.Wait()

	// Rotating credentials while a tag scan is in flight must not let the old
	// client poison the new account's result or health status.
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	oldSrv := newTagFakeServer(t)
	oldSrv.setPages(0, []raindrop{makeTagRaindrop(10, "Old", []string{"oldtag"}, false, "https://example.com/old")})
	oldSrv.setBlock(block, entered)
	newSrv := newTagFakeServer(t)
	newSrv.setPages(0, []raindrop{makeTagRaindrop(20, "New", []string{"newtag"}, false, "https://example.com/new")})
	rot := &app{api: newAPIClient(oldSrv.srv.URL, tagTestToken), receipts: newSaveStore("")}

	oldDone := make(chan string, 1)
	oldErr := make(chan error, 1)
	go func() {
		out, err := rot.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`))
		oldDone <- out
		oldErr <- err
	}()
	<-entered
	rot.mu.Lock()
	rot.api = newAPIClient(newSrv.srv.URL, tagTestToken)
	rot.cols, rot.colsAt = nil, time.Time{}
	rot.mu.Unlock()
	close(block)
	if err := <-oldErr; err != nil {
		t.Fatalf("in-flight old call: %v", err)
	}
	if old := <-oldDone; !strings.Contains(old, "oldtag") {
		t.Fatalf("in-flight old call output: %s", old)
	}
	out, err := rot.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "newtag") || strings.Contains(out, "oldtag") {
		t.Fatalf("rotated call used stale client: %s", out)
	}
	if st := rot.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("status after rotation = %v", st)
	}

	// The concurrent re-initializations may leave a transient error from an
	// empty-token client; a successful call settles healthy status.
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("post-concurrency tags call: %v", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("status after concurrency = %v", st)
	}

	// A canceled context stays context.Canceled and does not pollute status.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, "raindrop_tags", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled tags call err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("context.Canceled polluted status: %v", st)
	}
}

func TestTagsHealthStatusAndCollectionErrors(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{makeTagRaindrop(1, "One", []string{"reading"}, false, "https://example.com/1")})
	parent := struct {
		ID int64 `json:"$id"`
	}{ID: 10}
	f.setCollections([]collection{
		{ID: 10, Title: "Research"},
		{ID: 11, Title: "Research"},
	}, []collection{{ID: 12, Title: "AI", Parent: &parent}})
	a := f.app(tagTestToken)

	// Invalid arguments never record an API error even when the server would fail.
	f.setFailure(500)
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{"pages":9}`)); err == nil {
		t.Fatal("invalid pages accepted")
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("validation failure polluted status: %v", st)
	}

	// Authentication and rate-limit failures update health status.
	f.setFailure(401)
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`)); !errors.Is(err, errBadToken) {
		t.Fatalf("401 err = %v, want errBadToken", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("401 status = %v", st)
	}
	f.setFailure(429)
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 err = %v, want errRateLimited", err)
	}
	if st := a.status(); st["state"] != "rate_limited" {
		t.Fatalf("429 status = %v", st)
	}
	f.setFailure(0)
	if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("recovered status = %v", st)
	}

	// Collection errors happen after argument validation and before scanning.
	before := len(f.recorded())
	for _, raw := range []string{`{"collection":"-2"}`, `{"collection":"Missing"}`, `{"collection":"Research"}`} {
		if _, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid collection %s", raw)
		}
	}
	reqs := f.recorded()[before:]
	for _, req := range reqs {
		if strings.HasPrefix(req, "/rest/v1/raindrops/") {
			t.Fatalf("collection error still scanned bookmarks: %v", reqs)
		}
	}
}

type failingRoundTripper struct{ err error }

func (f failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestTagsTransportErrorRedactsProxyCredentials(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.example:8080")
	token := "rd_transport_secret"
	raw := "proxyconnect tcp: http://envuser:p%20ss%40word@proxy.example:8080: dial failed token=" + token + "\nsecond line"
	c := newAPIClient("https://api.raindrop.io", token)
	c.http = &http.Client{Transport: failingRoundTripper{err: errors.New(raw)}}
	a := &app{api: c, receipts: newSaveStore("")}
	for _, args := range []string{`{}`, `{"collection":"Named"}`, `{"tag":"reading"}`} {
		_, err := a.callTool(t.Context(), "raindrop_tags", json.RawMessage(args))
		if err == nil || !errors.Is(err, errUnreachable) {
			t.Fatalf("args %s: err = %v, want errUnreachable", args, err)
		}
		msg := err.Error()
		for _, leaked := range []string{"envuser", "p%20ss%40word", "p ss@word", "p+ss%40word", token, "\n"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("args %s: transport error leaked %q: %s", args, leaked, msg)
			}
		}
		if !strings.Contains(msg, "[REDACTED]") {
			t.Fatalf("args %s: transport error was not redacted: %s", args, msg)
		}
		st := a.status()
		if st["state"] != "error" {
			t.Fatalf("args %s: status = %v", args, st)
		}
		if errText, _ := st["error"].(string); errText == "" {
			t.Fatalf("args %s: status error missing", args)
		} else {
			for _, leaked := range []string{"envuser", "p%20ss%40word", token} {
				if strings.Contains(errText, leaked) {
					t.Fatalf("args %s: status error leaked %q: %s", args, leaked, errText)
				}
			}
		}
	}
}
