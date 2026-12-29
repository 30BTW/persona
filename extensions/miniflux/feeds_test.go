package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type feedTestServer struct {
	srv        *httptest.Server
	mu         sync.Mutex
	feeds      []feed
	reads      map[string]int
	unreads    map[string]int
	entries    []entry
	byFeed     map[int64][]entry
	paths      []string
	feedsRaw   string
	counterRaw string
}

func newFeedTestServer(t *testing.T) *feedTestServer {
	f := &feedTestServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		feedsRaw, counterRaw := f.feedsRaw, f.counterRaw
		feeds := append([]feed(nil), f.feeds...)
		reads, unreads := f.reads, f.unreads
		entries := append([]entry(nil), f.entries...)
		byFeed := map[int64][]entry{}
		for id, list := range f.byFeed {
			byFeed[id] = append([]entry(nil), list...)
		}
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/feeds":
			if feedsRaw != "" {
				_, _ = w.Write([]byte(feedsRaw))
				return
			}
			if feeds == nil {
				feeds = []feed{}
			}
			_ = json.NewEncoder(w).Encode(feeds)
		case r.URL.Path == "/v1/feeds/counters":
			if counterRaw != "" {
				_, _ = w.Write([]byte(counterRaw))
				return
			}
			if reads == nil {
				reads = map[string]int{}
			}
			if unreads == nil {
				unreads = map[string]int{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"reads": reads, "unreads": unreads})
		case strings.HasPrefix(r.URL.Path, "/v1/feeds/") && strings.HasSuffix(r.URL.Path, "/entries"):
			rawID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/feeds/"), "/entries")
			id, _ := strconv.ParseInt(rawID, 10, 64)
			list := byFeed[id]
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset < 0 {
				offset = 0
			}
			if offset > len(list) {
				offset = len(list)
			}
			end := min(offset+50, len(list))
			_ = json.NewEncoder(w).Encode(entryPage{Total: len(list), Entries: list[offset:end]})
		case r.URL.Path == "/v1/entries":
			list := filterTestEntries(entries, r)
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset < 0 {
				offset = 0
			}
			if offset > len(list) {
				offset = len(list)
			}
			end := min(offset+50, len(list))
			_ = json.NewEncoder(w).Encode(entryPage{Total: len(list), Entries: list[offset:end]})
		default:
			if strings.HasPrefix(r.URL.Path, "/v1/entries/") {
				rawID := strings.TrimPrefix(r.URL.Path, "/v1/entries/")
				id, _ := strconv.ParseInt(rawID, 10, 64)
				for _, item := range entries {
					if item.ID == id {
						_ = json.NewEncoder(w).Encode(item)
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func filterTestEntries(entries []entry, r *http.Request) []entry {
	q := r.URL.Query()
	var out []entry
	for _, item := range entries {
		if q.Get("status") == "unread" && item.Status != "" && item.Status != "unread" {
			continue
		}
		if q.Get("starred") == "true" && !item.Starred {
			continue
		}
		if search := q.Get("search"); search != "" && !strings.Contains(strings.ToLower(item.Title), strings.ToLower(search)) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (f *feedTestServer) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *feedTestServer) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *feedTestServer) resetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = nil
}

func syntheticFeed(id int64, title, category, site, feedURL string, unread, read, parsingErrors int, disabled bool) feed {
	f := feed{ID: id, Title: title, SiteURL: site, FeedURL: feedURL, ParsingErrorCount: parsingErrors, Disabled: disabled}
	f.Category.ID = id + 100
	f.Category.Title = category
	return f
}

func TestFeedsToolListsCountsAndOrders(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{
		syntheticFeed(3, "Beta feed", "Tech", "https://beta.example.com", "https://beta.example.com/rss", 4, 2, 0, false),
		syntheticFeed(1, "alpha feed", "Tech", "https://alpha.example.com", "https://alpha.example.com/rss", 9, 1, 2, true),
		syntheticFeed(2, "Gamma feed", "Personal", "http://gamma.example.com", "https://user:secret@gamma.example.com/rss", 4, 5, 0, false),
		syntheticFeed(4, "Delta feed", "Personal", "https://delta.example.com", "https://delta.example.com/rss", 0, 7, 0, false),
	}
	f.unreads = map[string]int{"1": 9, "2": 4, "3": 4, "4": 0}
	f.reads = map[string]int{"1": 1, "2": 5, "3": 2, "4": 7}
	a := f.app()
	text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Feeds: 4 shown of 4 total | Total unread: 17 | Parsing errors: 1") {
		t.Fatalf("summary missing or wrong:\n%s", text)
	}
	order := []string{"- Feed #1: alpha feed", "- Feed #3: Beta feed", "- Feed #2: Gamma feed", "- Feed #4: Delta feed"}
	pos := -1
	for _, want := range order {
		idx := strings.Index(text, want)
		if idx < 0 || idx <= pos {
			t.Fatalf("unexpected order, want %q after %d in:\n%s", want, pos, text)
		}
		pos = idx
	}
	for _, want := range []string{
		"Category: Tech | unread: 9 | read: 1 | disabled: true | parsing errors: 2",
		"Site: https://alpha.example.com",
		"Feed URL: https://alpha.example.com/rss",
		"Site: https://delta.example.com",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	for _, leaked := range []string{"http://gamma.example.com", "user:secret@", "secret@"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("unsafe URL leaked %q in:\n%s", leaked, text)
		}
	}
	paths := strings.Join(f.requests(), "\n")
	for _, want := range []string{"/v1/feeds\n", "/v1/feeds/counters"} {
		if !strings.Contains(paths, want) {
			t.Fatalf("missing request %q in:\n%s", want, paths)
		}
	}
}

func TestFeedsToolFiltersCategoryQueryUnreadAndLimit(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{
		syntheticFeed(1, "Go Weekly", "Development", "https://go.example.com", "https://go.example.com/rss", 5, 0, 0, false),
		syntheticFeed(2, "Rust Notes", "Development", "https://rust.example.com", "https://rust.example.com/rss", 0, 3, 0, false),
		syntheticFeed(3, "Cooking", "Home", "https://cook.example.com", "https://cook.example.com/rss", 2, 1, 1, false),
		syntheticFeed(4, "Travel", "Home", "https://travel.example.com", "https://travel.example.com/rss", 1, 0, 0, false),
	}
	f.unreads = map[string]int{"1": 5, "2": 0, "3": 2, "4": 1}
	f.reads = map[string]int{"1": 0, "2": 3, "3": 1, "4": 0}
	a := f.app()

	text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"category":"  development  "}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Feeds: 2 shown of 4 total") || !strings.Contains(text, "- Feed #1:") || !strings.Contains(text, "- Feed #2:") || strings.Contains(text, "- Feed #3:") {
		t.Fatalf("category filter wrong:\n%s", text)
	}

	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"category":"DEVELOP\u202eMENT\u0000"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Feeds: 2 shown of 4 total") || !strings.Contains(text, "- Feed #1:") {
		t.Fatalf("category filter did not clean control/bidi characters:\n%s", text)
	}

	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"query":"RUST"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "- Feed #2: Rust Notes") || strings.Contains(text, "- Feed #1:") {
		t.Fatalf("query title filter wrong:\n%s", text)
	}
	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"query":"home"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "- Feed #3:") || !strings.Contains(text, "- Feed #4:") || strings.Contains(text, "- Feed #1:") {
		t.Fatalf("query category filter wrong:\n%s", text)
	}

	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"unread_only":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Feeds: 3 shown of 4 total") || strings.Contains(text, "- Feed #2:") {
		t.Fatalf("unread_only filter wrong:\n%s", text)
	}

	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Feeds: 2 shown of 4 total") || !strings.Contains(text, "2 more feeds match; increase limit to see them.") {
		t.Fatalf("limit truncation wrong:\n%s", text)
	}

	text, err = a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"query":"no-such-feed"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "No feeds match this filter.") || !strings.Contains(text, "Feeds: 0 shown of 4 total") {
		t.Fatalf("empty filter result wrong:\n%s", text)
	}
}

func TestFeedsToolRejectsInvalidArguments(t *testing.T) {
	f := newFeedTestServer(t)
	a := f.app()
	bad := []string{
		`{"unknown":1}`,
		`{"category":"Tech","category":"Home"}`,
		`{"CATEGORY":"Tech"}`,
		`{"category":null}`,
		`{"query":null}`,
		`{"unread_only":null}`,
		`{"limit":null}`,
		`null`,
		`[]`,
		`"text"`,
		`{} trailing`,
		`{"category":123}`,
		`{"query":true}`,
		`{"unread_only":"yes"}`,
		`{"limit":"5"}`,
		`{"limit":1.5}`,
		`{"limit":0}`,
		`{"limit":-1}`,
		`{"limit":101}`,
		`{"limit":999999999999999999999999}`,
		`{"category":""}`,
		`{"category":"   "}`,
		`{"category":"\u0000\u202e"}`,
		`{"category":"` + strings.Repeat("a", 121) + `"}`,
		`{"query":"` + strings.Repeat("b", 121) + `"}`,
		`{"category":"ok"}` + "\x00",
	}
	for _, raw := range bad {
		if text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid arguments %q: %s", raw, text)
		}
	}
	invalidUTF8 := append([]byte(`{"category":"`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}`)...)
	if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(invalidUTF8)); err == nil {
		t.Fatal("accepted invalid UTF-8 category")
	}
	if len(f.requests()) != 0 {
		t.Fatalf("invalid arguments reached upstream: %v", f.requests())
	}
}

func TestFeedsToolRejectsOversizedUpstreamResponses(t *testing.T) {
	f := newFeedTestServer(t)
	var many strings.Builder
	many.WriteByte('[')
	for i := 0; i <= maxFeeds; i++ {
		if i > 0 {
			many.WriteByte(',')
		}
		fmt.Fprintf(&many, `{"id":%d,"title":"f","feed_url":"https://example.com/%d"}`, i+1, i)
	}
	many.WriteByte(']')
	f.feedsRaw = many.String()
	a := f.app()
	if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "too many feeds") {
		t.Fatalf("oversized feed list error = %v", err)
	}

	f.feedsRaw = ""
	f.feeds = []feed{
		syntheticFeed(1, "One", "Cat", "https://one.example.com", "https://one.example.com/rss", 0, 0, 0, false),
		syntheticFeed(2, "Two", "Cat", "https://two.example.com", "https://two.example.com/rss", 0, 0, 0, false),
	}
	f.counterRaw = `{"reads":null,"unreads":{"1":-3,"2":4},"extra":true}`
	text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Total unread: 4") {
		t.Fatalf("negative counter not clamped:\n%s", text)
	}

	f.counterRaw = `{"reads":null,"unreads":null}`
	if text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`)); err != nil || !strings.Contains(text, "Total unread: 0") {
		t.Fatalf("null counter maps not tolerated: %v\n%s", err, text)
	}

	f.counterRaw = `null`
	if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`)); err == nil {
		t.Fatal("null counters body accepted")
	}

	f.counterRaw = ""
	f.feedsRaw = `null`
	if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`)); err == nil {
		t.Fatal("null feeds body accepted")
	}

	f.feedsRaw = ""
	var huge strings.Builder
	huge.WriteString(`{"reads":{`)
	for i := 1; i <= maxCounterEntries+1; i++ {
		if i > 1 {
			huge.WriteByte(',')
		}
		fmt.Fprintf(&huge, `"%d":1`, i)
	}
	huge.WriteString(`},"unreads":{}}`)
	f.counterRaw = huge.String()
	if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "too many feed counters") {
		t.Fatalf("oversized counter map error = %v", err)
	}
}

func TestFeedsToolUncategorizedFilter(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{syntheticFeed(1, "Plain feed", "", "https://plain.example.com", "https://plain.example.com/rss", 1, 0, 0, false)}
	f.unreads = map[string]int{"1": 1}
	a := f.app()
	for _, raw := range []string{`{"category":"uncategorized"}`, `{"category":"UNCATEGORIZED"}`, `{"query":"uncat"}`} {
		text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(raw))
		if err != nil || !strings.Contains(text, "- Feed #1: Plain feed") || !strings.Contains(text, "Category: Uncategorized") {
			t.Fatalf("filter %s failed: %v\n%s", raw, err, text)
		}
	}
}

func TestFeedsToolRedactsTokenAndCredentials(t *testing.T) {
	f := newFeedTestServer(t)
	secretToken := testToken
	f.feeds = []feed{
		syntheticFeed(1, "Title with "+secretToken, "Tech", "https://user:pass@site.example.com", "https://user:pass@feed.example.com/rss", 3, 0, 0, false),
		syntheticFeed(2, strings.Repeat("a", 295)+secretToken+"tail", "Tech", "https://ok.example.com", "https://ok.example.com/rss", 0, 0, 0, false),
	}
	f.unreads = map[string]int{"1": 3}
	a := f.app()
	text, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{secretToken, "user:pass@", "pass@", "synth"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("output leaked %q:\n%s", leaked, text)
		}
	}
	if strings.Count(text, "[REDACTED]") < 1 {
		t.Fatalf("token in titles was not redacted before clipping:\n%s", text)
	}

	c := newClient("https://miniflux.example.com", secretToken)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial https://user:%s@proxy.example:8080?token=%s failed", "proxy-secret", secretToken)
	})
	if _, err := c.feeds(context.Background()); err == nil {
		t.Fatal("expected transport error")
	} else {
		msg := err.Error()
		for _, leaked := range []string{secretToken, "proxy-secret", "user:"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("feeds error leaked %q: %v", leaked, msg)
			}
		}
	}
	if _, _, err := c.feedCounters(context.Background()); err == nil || strings.Contains(err.Error(), secretToken) {
		t.Fatalf("feedCounters error = %v", err)
	}
}

func TestEntriesToolsRedactToken(t *testing.T) {
	f := newFeedTestServer(t)
	item := sampleEntry()
	item.Title = "Entry " + testToken
	item.Author = "author " + testToken
	item.Feed.Title = "feed " + testToken
	item.Content = "<p>body " + testToken + "</p>"
	f.entries = []entry{item}
	f.byFeed = map[int64][]entry{7: {item}}
	a := f.app()
	for _, tc := range []struct {
		name string
		args string
	}{
		{"miniflux_entries", `{}`},
		{"miniflux_entries", `{"feed_id":7}`},
		{"miniflux_entry", `{"entry_id":42}`},
	} {
		text, err := a.callTool(t.Context(), tc.name, json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.Contains(text, testToken) || !strings.Contains(text, "[REDACTED]") {
			t.Fatalf("%s %s leaked or did not redact:\n%s", tc.name, tc.args, text)
		}
	}
}

func TestEntriesFeedIDFilterAndValidation(t *testing.T) {
	f := newFeedTestServer(t)
	other := sampleEntry()
	other.ID = 43
	other.Title = "Other feed entry"
	other.Feed.ID = 8
	f.entries = []entry{sampleEntry(), other}
	f.byFeed = map[int64][]entry{7: {sampleEntry()}}
	a := f.app()

	text, err := a.callTool(t.Context(), "miniflux_entries", json.RawMessage(`{"feed_id":7}`))
	if err != nil || !strings.Contains(text, "Entry #42") || strings.Contains(text, "Entry #43") {
		t.Fatalf("feed_id filter failed: %v\n%s", err, text)
	}
	paths := strings.Join(f.requests(), "\n")
	if !strings.Contains(paths, "/v1/feeds/7/entries?direction=desc&limit=50&offset=0&order=published_at&status=unread") {
		t.Fatalf("feed entries request wrong:\n%s", paths)
	}

	f.resetRequests()
	text, err = a.callTool(t.Context(), "miniflux_entries", json.RawMessage(`{"feed_id":7,"view":"search","query":"context"}`))
	if err != nil || !strings.Contains(text, "Entry #42") {
		t.Fatalf("feed_id search failed: %v\n%s", err, text)
	}
	paths = strings.Join(f.requests(), "\n")
	if !strings.Contains(paths, "/v1/feeds/7/entries?direction=desc&limit=50&offset=0&order=published_at&search=context") {
		t.Fatalf("feed search request wrong:\n%s", paths)
	}

	f.resetRequests()
	text, err = a.callTool(t.Context(), "miniflux_entries", json.RawMessage(`{"offset":0}`))
	if err != nil || !strings.Contains(text, "Entry #42") || !strings.Contains(text, "Entry #43") {
		t.Fatalf("default list changed: %v\n%s", err, text)
	}
	paths = strings.Join(f.requests(), "\n")
	if !strings.Contains(paths, "/v1/entries?") || strings.Contains(paths, "/v1/feeds/") {
		t.Fatalf("default list hit wrong endpoint:\n%s", paths)
	}

	f.resetRequests()
	bad := []string{
		`{"feed_id":0}`,
		`{"feed_id":-1}`,
		`{"feed_id":null}`,
		`{"feed_id":"7"}`,
		`{"feed_id":7.5}`,
		`{"feed_id":true}`,
		`{"feed_id":7,"feed_id":8}`,
		`{"feed_id":7,"unknown":1}`,
		`{"FEED_ID":7}`,
		`{"feed_id":999999999999999999999999}`,
	}
	for _, raw := range bad {
		if text, err := a.callTool(t.Context(), "miniflux_entries", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid feed_id %q: %s", raw, text)
		}
	}
	invalidUTF8 := append([]byte(`{"feed_id":7`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`}`)...)
	if _, err := a.callTool(t.Context(), "miniflux_entries", json.RawMessage(invalidUTF8)); err == nil {
		t.Fatal("accepted invalid UTF-8 arguments")
	}
	if len(f.requests()) != 0 {
		t.Fatalf("invalid feed_id reached upstream: %v", f.requests())
	}
	if _, err := a.client.entries(context.Background(), "unread", "", 0, -1); err == nil {
		t.Fatal("negative feed ID accepted by client")
	}
}

func TestFeedsClientReadsBoundedFeedsAndCounters(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{syntheticFeed(5, "Feed", "Cat", "https://site.example.com", "https://feed.example.com/rss", 2, 1, 0, false)}
	f.reads = map[string]int{"5": 1, "6": -2}
	f.unreads = map[string]int{"5": 2}
	a := f.app()
	feeds, err := a.client.feeds(context.Background())
	if err != nil || len(feeds) != 1 || feeds[0].ID != 5 || feeds[0].Category.Title != "Cat" || feeds[0].FeedURL != "https://feed.example.com/rss" {
		t.Fatalf("feeds decode: %+v %v", feeds, err)
	}
	reads, unreads, err := a.client.feedCounters(context.Background())
	if err != nil || reads["5"] != 1 || reads["6"] != 0 || unreads["5"] != 2 || counterFor(unreads, 99) != 0 {
		t.Fatalf("counters decode: reads=%v unreads=%v err=%v", reads, unreads, err)
	}

	f.feedsRaw = ``
	f.counterRaw = ``
	f.mu.Lock()
	f.feeds = nil
	f.reads = nil
	f.unreads = nil
	f.mu.Unlock()
	feeds, err = a.client.feeds(context.Background())
	if err != nil || len(feeds) != 0 {
		t.Fatalf("empty feeds decode: %+v %v", feeds, err)
	}
	reads, unreads, err = a.client.feedCounters(context.Background())
	if err != nil || len(reads) != 0 || len(unreads) != 0 {
		t.Fatalf("empty counters decode: %v %v %v", reads, unreads, err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("unexpected cancellation")
	}
}
