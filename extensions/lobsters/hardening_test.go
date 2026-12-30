package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestMinScoreJSONTagAcceptedByStoriesTool(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()
	text, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot","min_score":10}`))
	if err != nil {
		t.Fatalf("min_score argument rejected: %v", err)
	}
	if !strings.Contains(text, "Why local-first matters") || strings.Contains(text, "different topic") {
		t.Fatalf("min_score filter did not apply: %s", text)
	}
}

func TestListAndDetailViewCheckViewBoundsDedupAndState(t *testing.T) {
	longTag := strings.Repeat("tag", 800) // 2400 chars > wire.StringMost
	longUser := strings.Repeat("u", 2500)
	longURL := "https://example.com/" + strings.Repeat("a", 2500)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/hottest.json":
			list := []story{
				{ShortID: "dup1", Title: "", Score: 10, Tags: []string{longTag}},
				{ShortID: "dup1", Title: "Duplicate story", Score: 10, Tags: []string{"go"}},
				{ShortID: "../bad", Title: "Invalid ID", Score: 10, Tags: []string{"go"}},
			}
			for i := 1; i <= 310; i++ {
				list = append(list, story{
					ShortID:      fmt.Sprintf("s%d", i),
					Title:        fmt.Sprintf("Story %d", i),
					Score:        i,
					CommentCount: 1,
					Tags:         []string{"go"},
				})
			}
			_ = json.NewEncoder(w).Encode(list)
		case "/s/detail1.json":
			_ = json.NewEncoder(w).Encode(story{
				ShortID:          "detail1",
				Title:            strings.Repeat("T", 2500),
				URL:              longURL,
				CommentsURL:      longURL,
				Score:            5,
				CommentCount:     2,
				Submitter:        longUser,
				Tags:             []string{longTag},
				DescriptionPlain: "\n\n\n",
				Comments: []comment{
					{ShortID: "c1", User: longUser, Score: 1, Depth: 0, Text: "hello"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	listView, err := a.page(t.Context(), req, pageState{})
	if err != nil {
		t.Fatalf("list page: %v", err)
	}
	if err := wire.CheckView(listView); err != nil {
		t.Fatalf("list CheckView: %v", err)
	}
	if len(listView.Sections[0].Items) > maxViewItems {
		t.Fatalf("list items %d exceed cap %d", len(listView.Sections[0].Items), maxViewItems)
	}

	detailRes, err := a.page(t.Context(), req, pageState{Mode: "detail", StoryID: "detail1"})
	if err != nil {
		t.Fatalf("detail page: %v", err)
	}
	if err := wire.CheckView(detailRes); err != nil {
		t.Fatalf("detail CheckView: %v", err)
	}

	// Han search query of 250 runes must be clipped to <= 200 runes and survive readState on subsequent render.
	searchRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-Hans", UIVersion: 6, Action: "search", Values: map[string]string{"q": strings.Repeat("字", 250)},
	}})
	if err != nil {
		t.Fatalf("han search: %v", err)
	}
	if err := wire.CheckView(searchRes.View); err != nil {
		t.Fatalf("han search CheckView: %v", err)
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: searchRes.View.State}})
	if err != nil || utf8.RuneCountInString(st.Query) > 200 {
		t.Fatalf("han query did not round-trip in readState: st=%+v err=%v", st, err)
	}

	// Invalid filter or mode in state must be rejected by readState instead of failing CheckView.
	for _, bad := range []pageState{
		{Filter: "bogus"},
		{Mode: "bogus"},
		{Mode: "detail", StoryID: "../bad"},
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(bad)}}); err == nil {
			t.Errorf("readState accepted invalid state %+v", bad)
		}
	}
}

func TestConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"tags":["programming"],"min_score":1}`),
	}}

	ctx := context.Background()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.init(ctx, in, nil)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				_, _ = a.callTool(ctx, "lobsters_stories", json.RawMessage(`{}`))
			}
		}()
	}
	wg.Wait()
}

func TestValidIDRejectsURLMetaCharactersAndPathInjection(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()

	for _, bad := range []string{
		"story1?foo=bar",
		"story1#frag",
		"story1%2f..%2fadmin",
		"..",
		"a\\b",
		"story 1",
		"story.1",
	} {
		raw, _ := json.Marshal(map[string]string{"id": bad})
		if _, err := a.callTool(t.Context(), "lobsters_story", raw); err == nil {
			t.Errorf("lobsters_story accepted unsafe story ID %q", bad)
		}
	}
	f.mu.Lock()
	hits := len(f.hits)
	f.mu.Unlock()
	if hits != 0 {
		t.Fatalf("unsafe story IDs still reached upstream server (%d requests)", hits)
	}
}

func TestCanceledRequestReturnsContextCanceledAndPreservesStatus(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := a.callTool(ctx, "lobsters_stories", json.RawMessage(`{"filter":"hot"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("canceled request corrupted connector status: %+v", st)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingBody struct {
	closes atomic.Int32
	err    error
}

func (b *trackingBody) Read([]byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	return 0, io.EOF
}

func (b *trackingBody) Close() error {
	b.closes.Add(1)
	return nil
}

func TestNegativeCommentDepthDoesNotPanic(t *testing.T) {
	item := story{
		ShortID:     "neg1",
		Title:       "Negative depth story",
		URL:         "https://example.com/neg",
		CommentsURL: "https://lobste.rs/s/neg1/neg",
		Score:       5,
		Comments: []comment{
			{ShortID: "c1", User: "alice", Score: 2, Depth: -3, Text: "comment body"},
		},
	}

	out := formatStory(item, true)
	if !strings.Contains(out, "by alice") || !strings.Contains(out, "comment body") {
		t.Fatalf("unexpected formatted story: %q", out)
	}

	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", StoryID: "neg1"}, item)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detailView CheckView: %v", err)
	}
}

func TestTransportErrorsRedactCredentialsCloseBodyAndWrapDeadline(t *testing.T) {
	t.Run("closes body and redacts proxy credentials and auth headers", func(t *testing.T) {
		body := &trackingBody{}
		c := newClient("https://lobste.rs")
		c.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://evil.example/"}},
					Body:       body,
				}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New(`proxyconnect tcp: Get "http://proxyuser:supersecret99@proxy.internal:8080/": Proxy-Authorization: Basic dXNlcjpwYXNz`)
			},
		}
		a := &app{client: c}
		_, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot"}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		if got := body.closes.Load(); got != 1 {
			t.Fatalf("response body close count = %d, want exactly 1 (closed once by net/http)", got)
		}
		for _, leak := range []string{"supersecret99", "proxyuser", "dXNlcjpwYXNz"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("returned error leaked %q: %v", leak, err)
			}
			if statusErr, _ := a.status()["error"].(string); strings.Contains(statusErr, leak) {
				t.Fatalf("status error leaked %q: %s", leak, statusErr)
			}
		}
	})

	t.Run("preserves DeadlineExceeded on Do and body Read", func(t *testing.T) {
		cDo := newClient("https://lobste.rs")
		cDo.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("request failed: %w", context.DeadlineExceeded)
			}),
		}
		if _, err := cDo.stories(t.Context(), false); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Do deadline err = %v, want wrapped errUnavailable + DeadlineExceeded", err)
		}

		cRead := newClient("https://lobste.rs")
		cRead.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &trackingBody{err: context.DeadlineExceeded},
				}, nil
			}),
		}
		if _, err := cRead.stories(t.Context(), false); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Read deadline err = %v, want wrapped errUnavailable + DeadlineExceeded", err)
		}
	})

	t.Run("honors pre-canceled context even with warm cache", func(t *testing.T) {
		f := newFakeLobsters(t)
		c := newClient(f.srv.URL)
		if _, err := c.stories(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.stories(ctx, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("cached canceled read err = %v, want context.Canceled", err)
		}
	})

	t.Run("nil context does not panic", func(t *testing.T) {
		f := newFakeLobsters(t)
		a := f.app()
		//nolint:staticcheck // intentionally testing nil context safety
		if _, err := a.client.stories(nil, false); err != nil {
			t.Fatalf("nil ctx stories: %v", err)
		}
		//nolint:staticcheck // intentionally testing nil context safety
		if _, err := a.connector(nil, "tools.call", json.RawMessage(`{"name":"lobsters_stories","args":{}}`)); err != nil {
			t.Fatalf("nil ctx connector: %v", err)
		}
	})
}

func TestUpstreamInvalidJSONUpdatesConnectorStatusWhileInvalidUserInputDoesNot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "not valid json")
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}
	if _, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot"}`)); err == nil {
		t.Fatal("expected invalid JSON error")
	}
	st := a.status()
	if st["state"] != "error" || st["error"] == nil {
		t.Fatalf("upstream invalid JSON was swallowed from status: %+v", st)
	}

	// Bad user input must not poison a clean app's status.
	clean := newFakeLobsters(t).app()
	if _, err := clean.callTool(t.Context(), "lobsters_story", json.RawMessage(`{"id":"../bad"}`)); err == nil {
		t.Fatal("expected invalid story ID error")
	}
	if st := clean.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("bad user ID corrupted status: %+v", st)
	}
}

func TestBlankTagsClipTextBoundsAndToolLimits(t *testing.T) {
	// clipText must never exceed limit when limit <= 0.
	if got := clipText("hello", 0); got != "" {
		t.Fatalf("clipText(hello, 0) = %q, want empty", got)
	}
	if got := clipText("hello", -5); got != "" {
		t.Fatalf("clipText(hello, -5) = %q, want empty", got)
	}
	if got := clipText("hello", 1); utf8.RuneCountInString(got) > 1 {
		t.Fatalf("clipText(hello, 1) = %q exceeds 1 rune", got)
	}

	// Blank tags in config or tool input must not hide stories or exclude blank upstream tags.
	items := []story{
		{ShortID: "s1", Title: "Go tips", Score: 10, Tags: []string{"go", ""}},
		{ShortID: "s2", Title: "Rust tips", Score: 8, Tags: []string{"rust"}},
	}
	got := filterStories(items, config{Tags: []string{"", "   "}, ExcludeTags: []string{"  "}}, []string{"  "}, "", 0)
	if len(got) != 2 {
		t.Fatalf("blank tags filtered out stories: got %d, want 2", len(got))
	}

	// Overlong tag (> 60 runes), trailing JSON tokens, non-object JSON, and oversized payloads must be rejected.
	a := newFakeLobsters(t).app()
	longTag, _ := json.Marshal(map[string]any{"tags": []string{strings.Repeat("x", 61)}})
	if _, err := a.callTool(t.Context(), "lobsters_stories", longTag); err == nil {
		t.Fatal("accepted tag exceeding 60 runes")
	}
	for _, bad := range []string{
		`{"filter":"hot"} {"extra":1}`,
		`{"filter":"hot"} trailing`,
		`["hot"]`,
		`"hot"`,
		`{"filter":"` + strings.Repeat("a", maxArgsBytes+10) + `"}`,
		`{"filter":"hot"}` + strings.Repeat(" ", maxArgsBytes),
	} {
		if _, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(bad)); err == nil {
			t.Errorf("accepted malformed tool args %q", clipText(bad, 60))
		}
	}

	// Combined output of lobsters_stories across 30 huge stories must stay <= 90000 runes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var list []story
		bigTag := strings.Repeat("tag", 400)
		for i := range 30 {
			list = append(list, story{
				ShortID:     fmt.Sprintf("big%d", i),
				Title:       strings.Repeat("title ", 100),
				URL:         "https://example.com/" + strings.Repeat("p", 3500),
				CommentsURL: "https://lobste.rs/s/big/" + strings.Repeat("c", 3500),
				Submitter:   strings.Repeat("u", 200),
				Score:       10,
				Tags:        []string{bigTag, bigTag},
			})
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	bigApp := &app{client: newClient(srv.URL)}
	text, err := bigApp.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"limit":30}`))
	if err != nil {
		t.Fatalf("lobsters_stories big list: %v", err)
	}
	if runes := utf8.RuneCountInString(text); runes > 90000 {
		t.Fatalf("lobsters_stories combined output = %d runes, want <= 90000", runes)
	}
	if strings.Contains(text, "30 stories shown.") {
		t.Fatalf("capped output misreported pre-clip count in header: %q", clipText(text, 160))
	}
	emitted := strings.Count(text, "\n  discussion: ")
	if emitted <= 0 || emitted >= 30 {
		t.Fatalf("expected 1..29 complete stories emitted under 90000-rune cap, got %d", emitted)
	}
	wantHeader := fmt.Sprintf("Lobsters hot: %d of 30 stories shown (%d omitted: output cap reached).\n", emitted, 30-emitted)
	if !strings.HasPrefix(text, wantHeader) {
		t.Fatalf("header = %q, want prefix %q", clipText(text, 160), wantHeader)
	}
	if gotIDs := strings.Count(text, "\n  ID: big"); gotIDs != emitted {
		t.Fatalf("emitted IDs (%d) != complete discussion footers (%d); a story block was clipped mid-entry", gotIDs, emitted)
	}
}

func TestRedactNetworkErrorPunctuatedUserinfoAndQuotedHeaders(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		forbid   []string
		mustKeep []string
	}{
		{
			name:     "password with authority punctuation",
			in:       `Get "http://puser:sec)ret]a'b,c;d\"e@proxy.internal:8080/hottest.json": dial tcp`,
			forbid:   []string{"puser", "sec", "ret"},
			mustKeep: []string{"http://[REDACTED]@proxy.internal:8080/hottest.json", "dial tcp"},
		},
		{
			name:     "password with ] and IPv6 host",
			in:       `proxy http://u:p]secret@[2001:db8::1]:8080/hottest.json failed`,
			forbid:   []string{"p]secret"},
			mustKeep: []string{"http://[REDACTED]@[2001:db8::1]:8080/hottest.json", "failed"},
		},
		{
			name:     "password with whitespace before at-sign",
			in:       `proxy http://u:my secretpass@proxy.internal:8080/path`,
			forbid:   []string{"secretpass"},
			mustKeep: []string{"http://[REDACTED]@proxy.internal:8080/path"},
		},
		{
			name:     "truncated ambiguous userinfo without at-sign",
			in:       `proxyconnect tcp: Get "http://proxyuser:truncatedsecret"`,
			forbid:   []string{"proxyuser", "truncatedsecret"},
			mustKeep: []string{`Get "http://[REDACTED]"`},
		},
		{
			name:     "glued second URL with punctuated password",
			in:       `http://lobste.rs:443,http://u:p,q;r@proxy.internal:8080/path`,
			forbid:   []string{"p,q;r"},
			mustKeep: []string{"http://lobste.rs:443,", "http://[REDACTED]@proxy.internal:8080/path"},
		},
		{
			name:     "Digest authorization with quoted fields and commas",
			in:       `http error: Authorization: Digest username="alice", realm="corp", nonce="n1", response="deadbeefsecret"`,
			forbid:   []string{"alice", "n1", "deadbeefsecret"},
			mustKeep: []string{"http error: Authorization: [REDACTED]"},
		},
		{
			name:     "quoted Bearer value",
			in:       `Proxy-Authorization: Bearer "quoted_bearer_secret"`,
			forbid:   []string{"quoted_bearer_secret"},
			mustKeep: []string{"Proxy-Authorization: [REDACTED]"},
		},
		{
			name:     "fully quoted header value",
			in:       `Authorization: "Bearer full_quoted_secret"`,
			forbid:   []string{"full_quoted_secret"},
			mustKeep: []string{"Authorization: [REDACTED]"},
		},
		{
			name:     "obs-folded multiline Digest header",
			in:       "Authorization: Digest username=\"alice\",\r\n\tresponse=\"folded_secret\"\r\nX-Trace: ok123",
			forbid:   []string{"alice", "folded_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nX-Trace: ok123"},
		},
		{
			name:     "JSON-quoted authorization key",
			in:       "{\"Authorization\": \"Bearer json_secret_99\", \"Host\": \"lobste.rs\"}\nnext_line",
			forbid:   []string{"json_secret_99"},
			mustKeep: []string{"\"Authorization\": [REDACTED]\nnext_line"},
		},
		{
			name:     "non-secret URL with host:port and later email preserved",
			in:       `Get "https://lobste.rs:443": contact ops@example.com`,
			forbid:   nil,
			mustKeep: []string{`Get "https://lobste.rs:443": contact ops@example.com`},
		},
		{
			name:     "non-secret URL with @ in path preserved",
			in:       `Get "https://lobste.rs/u/alice@example.com": timeout`,
			forbid:   nil,
			mustKeep: []string{`Get "https://lobste.rs/u/alice@example.com": timeout`},
		},
		{
			name:     "IPv6 host without explicit port preserved",
			in:       `Get "http://[2001:db8::1]/path": timeout`,
			forbid:   []string{"[REDACTED]"},
			mustKeep: []string{`Get "http://[2001:db8::1]/path": timeout`},
		},
		{
			name:     "IPv6 host without explicit port or path preserved",
			in:       `Get "http://[2001:db8::1]": timeout`,
			forbid:   []string{"[REDACTED]"},
			mustKeep: []string{`Get "http://[2001:db8::1]": timeout`},
		},
		{
			name:     "host:port with sentence-ending period preserved",
			in:       `Failed connecting to https://example.com:443. Retry later.`,
			forbid:   []string{"[REDACTED]"},
			mustKeep: []string{`Failed connecting to https://example.com:443. Retry later.`},
		},
		{
			name:     "host:port with sentence-ending exclamation preserved",
			in:       `Failed connecting to https://example.com:443! Retry later.`,
			forbid:   []string{"[REDACTED]"},
			mustKeep: []string{`Failed connecting to https://example.com:443! Retry later.`},
		},
		{
			name:     "quoted whole header preserves following diagnostic line",
			in:       "\"Authorization: Bearer quoted_whole_secret\"\r\nX-Trace: ok",
			forbid:   []string{"quoted_whole_secret"},
			mustKeep: []string{"\"Authorization: [REDACTED]\"\r\nX-Trace: ok"},
		},
		{
			name:     "Go-quoted whole Digest header with escaped inner quotes preserves following line",
			in:       "error: \"Authorization: Digest username=\\\"alice\\\", response=\\\"escaped_secret\\\"\"\r\nX-Trace: ok",
			forbid:   []string{"alice", "escaped_secret"},
			mustKeep: []string{"error: \"Authorization: [REDACTED]\"\r\nX-Trace: ok"},
		},
		{
			name:     "IPv6 host with zone ID preserved",
			in:       `Get "http://[fe80::1%25en0]:8080/hottest.json": refused`,
			forbid:   []string{"[REDACTED]"},
			mustKeep: []string{`Get "http://[fe80::1%25en0]:8080/hottest.json": refused`},
		},
		{
			name:     "bracketed non-IPv6 ambiguous userinfo fails closed cleanly",
			in:       `proxy http://[user:secretpass]`,
			forbid:   []string{"secretpass", "[REDACTED]]"},
			mustKeep: []string{"proxy http://[REDACTED]"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactNetworkError(tc.in)
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Errorf("leaked %q in %q", bad, got)
				}
			}
			for _, keep := range tc.mustKeep {
				if !strings.Contains(got, keep) {
					t.Errorf("missing %q in %q", keep, got)
				}
			}
			if twice := redactNetworkError(got); twice != got {
				t.Errorf("not idempotent: once=%q twice=%q", got, twice)
			}
		})
	}

	// End-to-end check: neither callTool error nor connector status leaks punctuated URL passwords or Digest credentials.
	c := newClient("https://lobste.rs")
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New(`proxyconnect tcp: Get "http://u:p)a]s's,q;r@proxy.internal:8080/": Authorization: Digest username="alice", response="digestsecret99"`)
		}),
	}
	a := &app{client: c}
	_, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot"}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	statusErr, _ := a.status()["error"].(string)
	for _, leak := range []string{"p)a]s", "alice", "digestsecret99"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("tool error leaked %q: %v", leak, err)
		}
		if strings.Contains(statusErr, leak) {
			t.Errorf("status error leaked %q: %s", leak, statusErr)
		}
	}
}

func TestPageNilRequestStateBoundsTitlesAndMonotonicClock(t *testing.T) {
	if _, err := readState(nil); err == nil {
		t.Fatal("readState(nil) succeeded, want error")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"hot","unknown":1}`}}); err == nil {
		t.Fatal("readState accepted unknown JSON field")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"list","s":"../bad"}`}}); err == nil {
		t.Fatal("readState accepted invalid StoryID in list mode")
	}
	oversized := fmt.Sprintf(`{"q":"%s"}`, strings.Repeat("a", wire.StateMost+10))
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: oversized}}); err == nil {
		t.Fatal("readState accepted oversized state")
	}
	paddedOversized := `{"f":"hot"}` + strings.Repeat(" ", wire.StateMost)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: paddedOversized}}); err == nil {
		t.Fatal("readState accepted whitespace-padded oversized state")
	}

	f := newFakeLobsters(t)
	a := f.app()
	vNew, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Filter: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if vNew.Title != textsFor("en").newest {
		t.Fatalf("new feed View.Title = %q, want %q", vNew.Title, textsFor("en").newest)
	}
	if _, err := a.page(t.Context(), nil, pageState{}); err != nil {
		t.Fatalf("page with nil request failed: %v", err)
	}

	// Empty/whitespace detail title must fall back to StoryID rather than rendering blank.
	emptyTitle := story{ShortID: "story9", Title: "   ", Score: 3, Submitter: "bob"}
	dv := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", StoryID: "story9"}, emptyTitle)
	if dv.Title != "story9" {
		t.Fatalf("detailView blank title = %q, want %q", dv.Title, "story9")
	}
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("detailView CheckView: %v", err)
	}

	// Additive hub field in connector envelope must remain accepted, while trailing garbage is rejected.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"lobsters","future_field":true}`)); err != nil {
		t.Fatalf("connector rejected additive field: %v", err)
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"lobsters"} trailing`)); err == nil {
		t.Fatal("connector accepted trailing JSON")
	}

	// Monotonic wall-clock lastOK on a fresh app: an older wall-clock timestamp (even if it were read
	// after an earlier monotonic tick) must not move last_sync backwards.
	freshApp := newApp()
	t1 := time.Date(2026, 12, 29, 12, 0, 10, 0, time.UTC)
	t0 := t1.Add(-5 * time.Second)
	freshApp.recordAt(nil, t1)
	freshApp.recordAt(nil, t0)
	gotSync, _ := freshApp.status()["last_sync"].(time.Time)
	if !gotSync.Equal(t1) {
		t.Fatalf("last_sync regressed to %v, want %v", gotSync, t1)
	}
	// Strip monotonic reading so wall-clock comparison prevents NTP rollback regression.
	nowWithMono := time.Now()
	freshApp2 := newApp()
	freshApp2.recordAt(nil, nowWithMono)
	gotWall, _ := freshApp2.status()["last_sync"].(time.Time)
	if !gotWall.Equal(nowWithMono.UTC().Round(0)) {
		t.Fatalf("last_sync = %v, want %v", gotWall, nowWithMono.UTC().Round(0))
	}
	// Confirm stored timestamp has monotonic reading stripped.
	if strings.Contains(gotWall.String(), "m=") {
		t.Fatalf("last_sync retained monotonic clock reading: %s", gotWall.String())
	}
}

func TestRedactNetworkErrorCompositeAndEscapedJSON(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		forbid   []string
		mustKeep []string
	}{
		{
			name:     "quoted truncated ambiguous URL before Digest header with at-sign",
			in:       `Get "http://alice:p1" Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"alice", "p1", "a@b", "secret_tok_99"},
			mustKeep: []string{`Get "http://[REDACTED]"`, "Authorization: [REDACTED]"},
		},
		{
			name:     "unquoted truncated ambiguous URL before Digest header with at-sign",
			in:       `dial http://alice:p1 Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"alice", "p1", "a@b", "secret_tok_99"},
			mustKeep: []string{"dial http://[REDACTED]", "Authorization: [REDACTED]"},
		},
		{
			name:     "unquoted truncated ambiguous URL before Proxy-Authorization Digest header",
			in:       `proxyconnect http://alice:p1 Proxy-Authorization: Digest username=u@corp.example, response=proxy_secret_88`,
			forbid:   []string{"alice", "p1", "u@corp.example", "proxy_secret_88"},
			mustKeep: []string{"proxyconnect http://[REDACTED]", "Proxy-Authorization: [REDACTED]"},
		},
		{
			name:     "quoted URL with space in password and no path before Digest header",
			in:       `Get "http://alice:p1 z2@host.internal:8080" Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"alice", "p1", "z2", "a@b", "secret_tok_99"},
			mustKeep: []string{`Get "http://[REDACTED]@host.internal:8080"`, "Authorization: [REDACTED]"},
		},
		{
			name:     "unquoted URL with space in password and no path before Digest header",
			in:       `dial http://alice:p1 z2@host.internal:8080 Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"alice", "p1", "z2", "a@b", "secret_tok_99"},
			mustKeep: []string{"dial http://[REDACTED]@host.internal:8080", "Authorization: [REDACTED]"},
		},
		{
			name:     "JSON object with truncated URL followed by Authorization key",
			in:       `{"url":"http://alice:p1","Authorization":"Bearer secret_tok_99"}`,
			forbid:   []string{"alice", "p1", "secret_tok_99"},
			mustKeep: []string{`"url":"http://[REDACTED]"`, `"Authorization": [REDACTED]`},
		},
		{
			name:     "JSON object with full URL and Digest Authorization containing at-sign",
			in:       `{"url":"http://alice:p1@host.example","Authorization":"Digest username=a@b, response=secret_tok_99"}`,
			forbid:   []string{"alice", "p1", "a@b", "secret_tok_99"},
			mustKeep: []string{`"url":"http://[REDACTED]@host.example"`, `"Authorization": [REDACTED]`},
		},
		{
			name:     "JSON object with truncated URL and spaceless Digest Authorization containing at-sign",
			in:       `{"url":"http://alice:p1","Authorization":"Digest_u=a@b,response=secret_tok_99"}`,
			forbid:   []string{"alice", "p1", "a@b", "secret_tok_99"},
			mustKeep: []string{`"url":"http://[REDACTED]"`, `"Authorization": [REDACTED]`},
		},
		{
			name:     "comma-glued unquoted ambiguous URL and Authorization header",
			in:       `http://alice:p1,Authorization:Bearer secret_tok_99`,
			forbid:   []string{"alice", "p1", "secret_tok_99"},
			mustKeep: []string{"http://[REDACTED],Authorization: [REDACTED]"},
		},
		{
			name:     "escaped JSON Authorization key with Bearer token",
			in:       `proxy error: "{\"Authorization\": \"Bearer secret_tok_99\"}"` + "\r\nX-Keep: ok",
			forbid:   []string{"secret_tok_99"},
			mustKeep: []string{`\"Authorization\": [REDACTED]`, "\r\nX-Keep: ok"},
		},
		{
			name:     "escaped JSON Proxy-Authorization key with Digest credentials",
			in:       `proxy error: "{\"Proxy-Authorization\" : \"Digest username=\\\"alice\\\", response=\\\"secret_tok_99\\\"\"}"` + "\r\nX-Keep: ok",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{`\"Proxy-Authorization\" : [REDACTED]`, "\r\nX-Keep: ok"},
		},
		{
			name:     "double-escaped JSON Authorization key",
			in:       `nested: "{\\\"Authorization\\\": \\\"Bearer secret_tok_99\\\"}"` + "\r\nX-Keep: ok",
			forbid:   []string{"secret_tok_99"},
			mustKeep: []string{`\\\"Authorization\\\": [REDACTED]`, "\r\nX-Keep: ok"},
		},
		{
			name:     "escaped JSON object with truncated URL and escaped Authorization key",
			in:       `wrapped: "{\"url\":\"http://alice:p1\",\"Authorization\":\"Bearer secret_tok_99\"}"`,
			forbid:   []string{"alice", "p1", "secret_tok_99"},
			mustKeep: []string{`\"url\":\"http://[REDACTED]`, `\"Authorization\": [REDACTED]`},
		},
		{
			name:     "parenthesized quoted truncated URL before Digest header",
			in:       `Get ("http://alice:p1") Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"alice", "p1", "a@b", "secret_tok_99"},
			mustKeep: []string{`Get ("http://[REDACTED]")`, "Authorization: [REDACTED]"},
		},
		{
			name:     "single-quoted URL with apostrophe in password redacts full password",
			in:       `Get 'http://user:abc'def@proxy.example:8080/'`,
			forbid:   []string{"user", "abc", "def"},
			mustKeep: []string{`Get 'http://[REDACTED]@proxy.example:8080/'`},
		},
		{
			name:     "single-quoted URL with apostrophe before space in password redacts full password",
			in:       `Get 'http://user:abc' def@proxy.example/'`,
			forbid:   []string{"user", "abc", "def"},
			mustKeep: []string{`Get 'http://[REDACTED]@proxy.example/'`},
		},
		{
			name:     "single-quoted URL with space and interior apostrophe in password redacts full password",
			in:       `Get 'http://user:p1 p2'p3@proxy.example:8080/hottest.json'`,
			forbid:   []string{"user", "p1", "p2", "p3"},
			mustKeep: []string{`Get 'http://[REDACTED]@proxy.example:8080/hottest.json'`},
		},
		{
			name:     "single-quoted truncated URL with interior apostrophe before Digest header",
			in:       `Get 'http://user:abc'def' Authorization: Digest username=a@b, response=secret_tok_99`,
			forbid:   []string{"user", "abc", "def", "a@b", "secret_tok_99"},
			mustKeep: []string{`Get 'http://[REDACTED]'`, "Authorization: [REDACTED]"},
		},
		{
			name:     "header-like text inside numeric-prefix URL password redacts full userinfo",
			in:       `http://user:1234,Authorization:secret@proxy.example/`,
			forbid:   []string{"user", "1234", "secret"},
			mustKeep: []string{`http://[REDACTED],Authorization: [REDACTED]`},
		},
		{
			name:     "quoted header-like text inside single-quoted numeric-prefix URL password redacts full userinfo",
			in:       `Get 'http://user:1234','Authorization':secret@proxy.example/'`,
			forbid:   []string{"user", "1234", "secret"},
			mustKeep: []string{`Get 'http://[REDACTED]','Authorization': [REDACTED]`},
		},
		{
			name:     "Authorization marker immediately after scheme does not leak token",
			in:       `http://Authorization:Bearer secret_tok_99`,
			forbid:   []string{"secret_tok_99"},
			mustKeep: []string{`http://Authorization: [REDACTED]`},
		},
		{
			name:     "URL with at-sign in password before inline Authorization and later at-sign fails closed",
			in:       `http://user:p@secret-fragment,Authorization:credential@proxy.example/`,
			forbid:   []string{"user", "secret-fragment", "credential"},
			mustKeep: []string{`http://[REDACTED],Authorization: [REDACTED]`},
		},
		{
			name:     "URL with multiple at-signs before inline Proxy-Authorization and later at-sign fails closed",
			in:       `http://user:p@frag1@frag2,Proxy-Authorization:cred_tok@proxy.example/`,
			forbid:   []string{"user", "frag1", "frag2", "cred_tok"},
			mustKeep: []string{`http://[REDACTED],Proxy-Authorization: [REDACTED]`},
		},
		{
			name:     "spaceless JSON with URL at-sign and Digest at-sign fails closed without leaking authority",
			in:       `{"url":"http://user:p@secret-fragment","Authorization":"Digest_u=a@b,response=secret_tok_99"}`,
			forbid:   []string{"user", "secret-fragment", "a@b", "secret_tok_99"},
			mustKeep: []string{`"url":"http://[REDACTED]"`, `"Authorization": [REDACTED]`},
		},
		{
			name:     "malformed unclosed multiline quoted Digest auth redacts continuation and preserves independent header",
			in:       "Authorization: Digest username=\"alice\nresponse=\"secret_tok_99\"\nX-Keep: ok",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "malformed unclosed multiline quoted Digest auth preserves following plain diagnostic line",
			in:       "Authorization: Digest username=\"alice\nresponse=\"secret_tok_99\"\nnext_line",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\nnext_line"},
		},
		{
			name:     "malformed unclosed multiline CRLF quoted Digest auth with unquoted continuation preserves independent header",
			in:       "Proxy-Authorization: Digest username=\"alice\r\nresponse=secret_tok_99\r\nX-Keep: ok",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Proxy-Authorization: [REDACTED]\r\nX-Keep: ok"},
		},
		{
			name:     "valid multiline quoted Bearer value with closing quote at line start preserves independent header",
			in:       "Authorization: Bearer \"part1_secret\n\"\nX-Keep: ok",
			forbid:   []string{"part1_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth immediately followed by independent HTTP header preserves independent header",
			in:       "Authorization: Digest username=\"alice\nX-Keep: ok",
			forbid:   []string{"alice"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth immediately followed by blank line preserves body",
			in:       "Authorization: Digest username=\"alice\n\nBody: ok",
			forbid:   []string{"alice"},
			mustKeep: []string{"Authorization: [REDACTED]\n\nBody: ok"},
		},
		{
			name:     "apostrophe inside unquoted Bearer token does not swallow following diagnostic line",
			in:       "Authorization: Bearer don't_leak_tok_99\nnext_line",
			forbid:   []string{"don't_leak_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\nnext_line"},
		},
		{
			name:     "unclosed quoted auth followed by compact HTTP header without space after colon preserves header",
			in:       "Authorization: Bearer \"unfinished\r\nHost:example.com\r\nX-Keep: ok",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com\r\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth followed by spaced quoted ETag header preserves header",
			in:       "Authorization: Bearer \"unfinished\r\nETag: \"v1\"\r\nX-Keep:ok",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nETag: \"v1\"\r\nX-Keep:ok"},
		},
		{
			name:     "malformed unclosed multiline Basic auth with compact quoted credential continuation stays redacted",
			in:       "Authorization: Basic \"alice\nuser:\"secret_tok_99\"\r\nX-Keep: ok",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth followed by compact Host and later compact quoted ETag preserves Host",
			in:       "Authorization: Bearer \"unfinished\r\nHost:example.com\r\nETag:\"v1\"\r\nX-Keep: ok",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com\r\nETag:\"v1\"\r\nX-Keep: ok"},
		},
		{
			name:     "multiline quoted auth containing colon-delimited secret closing quote stays redacted",
			in:       "Authorization: Basic \"alice\nuser:secret_tok_99\"\r\nHost:example.com",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "multiline quoted auth containing colon-delimited secret with standalone closing quote on next line stays redacted",
			in:       "Authorization: Basic \"alice\nuser:secret_tok_99\n\"\r\nHost:example.com",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "multiline quoted auth with standalone closing quote followed by compact quoted ETag preserves headers",
			in:       "Authorization: Basic \"alice\nuser:secret_tok_99\n\"\r\nETag:\"v1\"\r\nHost:example.com",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nETag:\"v1\"\r\nHost:example.com"},
		},
		{
			name:     "unclosed quoted auth followed by compact Host and later spaced header with unclosed quote preserves Host",
			in:       "Authorization: Bearer \"unfinished\r\nHost:example.com\r\nX-Note: \"later",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com\r\nX-Note: \"later"},
		},
		{
			name:     "unclosed single-quoted auth followed by compact headers containing apostrophe preserves headers",
			in:       "Authorization: Bearer 'unfinished\r\nHost:example.com\r\nX-Note:don't retry\r\nX-Keep: ok",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com\r\nX-Note:don't retry\r\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth followed by underscore HTTP field name preserves header",
			in:       "Authorization: Bearer \"unfinished\r\nX_Request_ID: abc123\r\nX_Trace_ID:trace-9",
			forbid:   []string{"unfinished"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nX_Request_ID: abc123\r\nX_Trace_ID:trace-9"},
		},
		{
			name:     "multiline quoted auth containing URL scheme on continuation line stays redacted",
			in:       "Authorization: Bearer \"prefix_tok\nhttps://internal.secret/path\"\r\nHost:example.com",
			forbid:   []string{"prefix_tok", "internal.secret"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "unclosed quoted Basic auth followed by spaced credential auth-parameter lines stays redacted",
			in:       "Authorization: Basic \"alice\nuser: secret_tok_99\npassword: secret_pass_88\nX-Keep: ok",
			forbid:   []string{"alice", "secret_tok_99", "secret_pass_88"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted Basic auth followed by compact user credential without later quote stays redacted",
			in:       "Authorization: Basic \"alice\nuser:secret_tok_99\r\nHost:example.com",
			forbid:   []string{"alice", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "unclosed quoted Digest auth followed by spaced username, response, cnonce, nonce, token stays redacted and preserves User-Agent",
			in:       "Authorization: Digest username=\"alice\nUsername: bob_secret\nResponse: resp_secret_1\nCNonce: cn_secret_2\nNonce: n_secret_3\nToken: tok_secret_4\nUser-Agent: curl/8.0",
			forbid:   []string{"alice", "bob_secret", "resp_secret_1", "cn_secret_2", "n_secret_3", "tok_secret_4"},
			mustKeep: []string{"Authorization: [REDACTED]\nUser-Agent: curl/8.0"},
		},
		{
			name:     "multiline quoted Basic auth with compact prefix before spaced user line and closing quote stays redacted",
			in:       "Authorization: Basic \"alice\nfoo:bar_secret\nuser: secret_tok_99\n\"\r\nHost:example.com",
			forbid:   []string{"alice", "bar_secret", "secret_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "malformed multiline Digest with multiple non-obs-fold quoted response continuations stays redacted",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=\"second_secret\"\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest with multiple quoted continuations preserves plain diagnostic line",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=\"second_secret\"\nnext_line",
			forbid:   []string{"alice", "first_secret", "second_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nnext_line"},
		},
		{
			name:     "malformed multiline Digest with mixed quoted and unquoted auth-param continuations preserves compact Host",
			in:       "Proxy-Authorization: Digest username=\"alice\r\nresponse=\"first_secret\",\r\ncnonce=\"cn_secret\", nc=00000001\r\nresponse = \"second_secret\"\r\nHost:example.com",
			forbid:   []string{"alice", "first_secret", "cn_secret", "second_secret"},
			mustKeep: []string{"Proxy-Authorization: [REDACTED]\r\nHost:example.com"},
		},
		{
			name:     "malformed multiline Basic with multiple quoted and spaced credential continuations stays redacted",
			in:       "Authorization: Basic \"alice\nuser:\"first_secret\"\npassword: second_secret\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest where later continuation re-opens unclosed quote stays redacted",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=\"second_part1\nsecond_part2\"\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_part1", "second_part2"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "malformed single-quoted multiline Digest with multiple continuations stays redacted",
			in:       "Authorization: Digest username='alice\nresponse='first_secret'\nresponse='second_secret'\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "obs-folded Bearer header preserves following key-value response diagnostic",
			in:       "Authorization: Bearer part1_tok\r\n part2_tok\r\nresponse=503 Service Unavailable\r\nX-Keep: ok",
			forbid:   []string{"part1_tok", "part2_tok"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nresponse=503 Service Unavailable\r\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest stops before subsequent Authorization header and redacts both",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nProxy-Authorization: Bearer second_tok_99\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_tok_99"},
			mustKeep: []string{"Authorization: [REDACTED]\nProxy-Authorization: [REDACTED]\nX-Keep: ok"},
		},
		{
			name:     "completed multiline quoted Bearer value preserves following Response diagnostic line",
			in:       "Authorization: Bearer \"part1_secret\npart2_secret\"\nResponse: 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"part1_secret", "part2_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "obs-folded Digest header preserves following Response diagnostic line",
			in:       "Authorization: Digest username=\"alice\",\r\n\tresponse=\"folded_secret\"\r\nResponse: 503 Service Unavailable\r\nX-Keep: ok",
			forbid:   []string{"alice", "folded_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\r\nResponse: 503 Service Unavailable\r\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest with multiple equals continuations preserves following Response diagnostic line",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=\"second_secret\"\nResponse: 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret", "second_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest quoted continuation preserves following equals-delimited HTTP status diagnostic",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nresponse=503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "malformed multiline Digest quoted continuation preserves following equals-delimited HTTP-version status diagnostic",
			in:       "Authorization: Digest username=\"alice\nresponse=\"first_secret\"\nresponse=HTTP/1.1 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nresponse=HTTP/1.1 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "colon-delimited quoted credential continuation preserves following Response status diagnostic",
			in:       "Authorization: Basic \"alice\nuser:\"first_secret\"\nResponse: 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"alice", "first_secret"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted Bearer value preserves following HTTP-version-prefixed Response status and URI diagnostics",
			in:       "Authorization: Bearer \"unfinished_tok\nResponse: HTTP/1.1 503 Service Unavailable\nURI: https://lobste.rs/hottest.json\nX-Keep: ok",
			forbid:   []string{"unfinished_tok"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: HTTP/1.1 503 Service Unavailable\nURI: https://lobste.rs/hottest.json\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted Bearer value preserves following bare Response status diagnostic",
			in:       "Authorization: Bearer \"unfinished_tok\nResponse: 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"unfinished_tok"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted Bearer value preserves following equals-delimited HTTP status diagnostic",
			in:       "Authorization: Bearer \"unfinished_tok\nresponse=503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"unfinished_tok"},
			mustKeep: []string{"Authorization: [REDACTED]\nresponse=503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted Bearer value preserves following equals-delimited HTTP-version status diagnostic",
			in:       "Authorization: Bearer \"unfinished_tok\nresponse=HTTP/1.1 503 Service Unavailable\nX-Keep: ok",
			forbid:   []string{"unfinished_tok"},
			mustKeep: []string{"Authorization: [REDACTED]\nresponse=HTTP/1.1 503 Service Unavailable\nX-Keep: ok"},
		},
		{
			name:     "unclosed quoted auth still redacts hex response token starting with digits",
			in:       "Authorization: Digest username=\"alice\nresponse: 503deadbeef99\nResponse: 401 Unauthorized",
			forbid:   []string{"alice", "503deadbeef99"},
			mustKeep: []string{"Authorization: [REDACTED]\nResponse: 401 Unauthorized"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactNetworkError(tc.in)
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Errorf("leaked %q: in=%q out=%q", bad, tc.in, got)
				}
			}
			for _, keep := range tc.mustKeep {
				if !strings.Contains(got, keep) {
					t.Errorf("missing expected %q: in=%q out=%q", keep, tc.in, got)
				}
			}
			if twice := redactNetworkError(got); twice != got {
				t.Errorf("not idempotent: once=%q twice=%q", got, twice)
			}
		})
	}
}

func TestRedactNetworkErrorRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "dial tcp ", "İznik error: ", "ß-check: ", "proxyconnect "}).Draw(rt, "prefix")
		ordinary := rapid.StringMatching(`[a-z0-9._-]{4,12}`).Draw(rt, "ordinary")
		secretUser := "u_" + rapid.StringMatching(`[a-zA-Z0-9]{6,10}`).Draw(rt, "user")
		punct := rapid.SampledFrom([]string{"", ")", "]", "'", "' ", ",", ";", `\"`, ">", " "}).Draw(rt, "punct")
		secretHead := "p_" + rapid.StringMatching(`[a-zA-Z0-9]{6,10}`).Draw(rt, "pass")
		secretSuffix := "q_" + rapid.StringMatching(`[a-zA-Z0-9]{6,10}`).Draw(rt, "pass2")
		secretPass := secretHead + punct + secretSuffix
		secretTok := "tok_" + rapid.StringMatching(`[a-zA-Z0-9]{8,14}`).Draw(rt, "tok")
		host := rapid.SampledFrom([]string{
			rapid.StringMatching(`[a-z]{3,8}\.internal:8080`).Draw(rt, "host"),
			"[2001:db8::1]:8080",
		}).Draw(rt, "hostKind")
		hdrName := rapid.SampledFrom([]string{
			"Authorization:",
			"authorization:",
			"Proxy-Authorization:",
			"PROXY-AUTHORIZATION:",
			`"Authorization":`,
			`\"Authorization\":`,
			`\"Proxy-Authorization\":`,
			`\\\"Authorization\\\":`,
		}).Draw(rt, "hdr")
		hdrFormat := rapid.IntRange(0, 10).Draw(rt, "hdrFormat")
		withURL := rapid.Bool().Draw(rt, "withURL")
		urlFormat := rapid.IntRange(0, 5).Draw(rt, "urlFormat")
		withHdr := rapid.Bool().Draw(rt, "withHdr")
		secretTok2 := "tok2_" + rapid.StringMatching(`[a-zA-Z0-9]{8,14}`).Draw(rt, "tok2")

		var parts []string
		parts = append(parts, prefix+"marker_"+ordinary)
		if withURL {
			switch urlFormat {
			case 0:
				parts = append(parts, fmt.Sprintf(`Get "http://%s:%s@%s/hottest.json"`, secretUser, secretPass, host))
			case 1:
				parts = append(parts, fmt.Sprintf(`Get "http://%s:%s@%s"`, secretUser, secretPass, host))
			case 2:
				// Truncated quoted URL without '@' (must not cross into following auth header).
				parts = append(parts, fmt.Sprintf(`Get "http://%s:%s"`, secretUser, secretHead))
			case 3:
				// Truncated unquoted URL without '@' (must not cross into following auth header).
				parts = append(parts, fmt.Sprintf(`http://%s:%s`, secretUser, secretHead))
			case 4:
				// Single-quoted URL with punctuated password (including "' " and interior apostrophe).
				parts = append(parts, fmt.Sprintf(`Get 'http://%s:%s@%s/hottest.json'`, secretUser, secretPass, host))
			case 5:
				// Glued URL with '@' before inline Authorization header and later '@' after it.
				parts = append(parts, fmt.Sprintf(`http://%s:%s@%s,Authorization:%s@%s/`, secretUser, secretHead, secretSuffix, secretTok, host))
			}
		}
		if withHdr {
			switch hdrFormat {
			case 0:
				parts = append(parts, fmt.Sprintf(`%s Basic %s`, hdrName, secretTok))
			case 1:
				parts = append(parts, fmt.Sprintf(`%s Bearer "%s"`, hdrName, secretTok))
			case 2:
				parts = append(parts, fmt.Sprintf(`%s Digest username="%s", response="%s"`, hdrName, secretUser, secretTok))
			case 3:
				parts = append(parts, fmt.Sprintf("%s Digest username=\"%s\",\r\n\tresponse=\"%s\"\r\nX-Keep: ok", hdrName, secretUser, secretTok))
			case 4:
				parts = append(parts, fmt.Sprintf("\"Authorization: Bearer %s\"\r\nX-Keep: ok", secretTok))
			case 5:
				// Digest header carrying an '@' inside username (exercises ambiguous URL lookahead boundary).
				parts = append(parts, fmt.Sprintf(`%s Digest username=%s@corp.example, response=%s`, hdrName, secretUser, secretTok))
			case 6:
				// Malformed unclosed multiline quoted Digest continuation before an independent header.
				parts = append(parts, fmt.Sprintf("Authorization: Digest username=\"%s\nresponse=\"%s\"\r\nX-Keep: ok", secretUser, secretTok))
			case 7:
				// Multiline quoted Basic value with colon-delimited secret and standalone closing quote before compact header.
				parts = append(parts, fmt.Sprintf("Authorization: Basic \"%s\nuser:%s\n\"\r\nHost:example.com\r\nX-Keep: ok", secretUser, secretTok))
			case 8:
				// Malformed unclosed multiline Basic value with compact quoted credential continuation (user:"secret").
				parts = append(parts, fmt.Sprintf("Authorization: Basic \"%s\nuser:\"%s\"\r\nX-Keep: ok", secretUser, secretTok))
			case 9:
				// Malformed unclosed multiline Basic value with spaced/compact auth-parameter lines (user:, response:, password:) before User-Agent.
				authField := rapid.SampledFrom([]string{"user:", "user: ", "username: ", "response: ", "password: ", "token: ", "cnonce: ", "nonce: "}).Draw(rt, "authField")
				parts = append(parts, fmt.Sprintf("Authorization: Basic \"%s\n%s%s\r\nUser-Agent: curl/8.0\r\nX-Keep: ok", secretUser, authField, secretTok))
			case 10:
				// Malformed multiline Digest value with multiple non-obs-fold quoted response continuations.
				parts = append(parts, fmt.Sprintf("Authorization: Digest username=\"%s\nresponse=\"%s\"\nresponse=\"%s\"\r\nX-Keep: ok", secretUser, secretTok, secretTok2))
			}
		}
		msg := strings.Join(parts, " ")
		got := redactNetworkError(msg)

		if !utf8.ValidString(got) {
			rt.Fatalf("redacted output is invalid UTF-8: %q", got)
		}
		if !strings.Contains(got, "marker_"+ordinary) {
			rt.Fatalf("ordinary text lost: in=%q out=%q", msg, got)
		}
		if withURL {
			if strings.Contains(got, secretUser) || strings.Contains(got, secretHead) {
				rt.Fatalf("URL userinfo leaked: in=%q out=%q", msg, got)
			}
			if urlFormat == 5 {
				if strings.Contains(got, secretSuffix) || strings.Contains(got, secretTok) {
					rt.Fatalf("glued atAfterHdr URL secret leaked: in=%q out=%q", msg, got)
				}
			}
			if urlFormat == 0 || urlFormat == 1 || urlFormat == 4 {
				if strings.Contains(got, secretPass) || strings.Contains(got, secretSuffix) {
					rt.Fatalf("URL full password/suffix leaked: in=%q out=%q", msg, got)
				}
				if !strings.Contains(got, "http://[REDACTED]@"+host) {
					rt.Fatalf("host not preserved after URL redaction: in=%q out=%q", msg, got)
				}
			}
		}
		if withHdr {
			if strings.Contains(got, secretTok) || (hdrFormat == 10 && strings.Contains(got, secretTok2)) || ((hdrFormat == 2 || hdrFormat == 3 || hdrFormat == 5 || hdrFormat == 6 || hdrFormat == 7 || hdrFormat == 8 || hdrFormat == 9 || hdrFormat == 10) && strings.Contains(got, secretUser)) {
				rt.Fatalf("auth header secret leaked: in=%q out=%q", msg, got)
			}
			if (hdrFormat == 3 || hdrFormat == 4 || hdrFormat == 6 || hdrFormat == 7 || hdrFormat == 8 || hdrFormat == 9 || hdrFormat == 10) && !strings.Contains(got, "\r\nX-Keep: ok") {
				rt.Fatalf("following header line lost: in=%q out=%q", msg, got)
			}
			if hdrFormat == 9 && !strings.Contains(got, "\r\nUser-Agent: curl/8.0") {
				rt.Fatalf("User-Agent header lost after auth-param continuation: in=%q out=%q", msg, got)
			}
			if hdrFormat == 7 && !strings.Contains(got, "\r\nHost:example.com") {
				rt.Fatalf("compact Host header lost after multiline closing quote: in=%q out=%q", msg, got)
			}
		}
		if twice := redactNetworkError(got); twice != got {
			rt.Fatalf("redactNetworkError not idempotent: once=%q twice=%q", got, twice)
		}
	})
}

func TestFormatStoriesListRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		filter := rapid.SampledFrom([]string{"hot", "new"}).Draw(rt, "filter")
		n := rapid.IntRange(0, 12).Draw(rt, "count")
		stories := make([]story, n)
		for i := range n {
			titleUnit := rapid.SampledFrom([]string{"a", "字", "🚀"}).Draw(rt, fmt.Sprintf("u_%d", i))
			titleRep := rapid.IntRange(1, 60).Draw(rt, fmt.Sprintf("r_%d", i))
			stories[i] = story{
				ShortID:     fmt.Sprintf("id_%d", i),
				Title:       strings.Repeat(titleUnit, titleRep),
				URL:         "https://example.com/" + strings.Repeat("p", rapid.IntRange(1, 120).Draw(rt, fmt.Sprintf("url_%d", i))),
				CommentsURL: "https://lobste.rs/s/" + fmt.Sprintf("id_%d", i),
				Submitter:   "alice",
				Score:       i + 1,
				Tags:        []string{"go"},
			}
		}
		maxRunes := rapid.IntRange(-2, 1800).Draw(rt, "maxRunes")

		out := formatStoriesList(filter, stories, maxRunes)
		if !utf8.ValidString(out) {
			rt.Fatalf("invalid UTF-8 output")
		}
		if rc := utf8.RuneCountInString(out); rc > max(0, maxRunes) {
			rt.Fatalf("output %d runes > maxRunes %d", rc, maxRunes)
		}
		if maxRunes <= 0 {
			if out != "" {
				rt.Fatalf("maxRunes=%d produced non-empty %q", maxRunes, out)
			}
			return
		}

		// Compute ground-truth full size.
		fullHeader := fmt.Sprintf("Lobsters %s: %d stories shown.\n", filter, n)
		blocks := make([]string, n)
		fullRunes := utf8.RuneCountInString(fullHeader)
		for i, s := range stories {
			blocks[i] = formatStory(s, false)
			fullRunes += utf8.RuneCountInString(blocks[i])
		}

		if fullRunes <= maxRunes {
			if !strings.HasPrefix(out, fullHeader) {
				rt.Fatalf("all-fit output missing full header %q: %q", fullHeader, clipText(out, 120))
			}
			for i := range n {
				if !strings.Contains(out, fmt.Sprintf("ID: id_%d ", i)) {
					rt.Fatalf("all-fit output missing story id_%d", i)
				}
			}
			return
		}

		if n == 0 {
			return
		}
		// Truncated case: verify exact count emitted matches header and is maximal.
		emitted := strings.Count(out, "\n  discussion: ")
		wantHeader := fmt.Sprintf("Lobsters %s: %d of %d stories shown (%d omitted: output cap reached).\n", filter, emitted, n, n-emitted)
		if utf8.RuneCountInString(wantHeader) <= maxRunes {
			if !strings.HasPrefix(out, wantHeader) {
				rt.Fatalf("truncated header mismatch: got %q, want prefix %q", clipText(out, 140), wantHeader)
			}
			if gotIDs := strings.Count(out, "\n  ID: id_"); gotIDs != emitted {
				rt.Fatalf("IDs (%d) != complete discussions (%d)", gotIDs, emitted)
			}
			for i := range n {
				marker := fmt.Sprintf("\n  ID: id_%d ", i)
				if i < emitted && !strings.Contains(out, marker) {
					rt.Fatalf("missing emitted story %d", i)
				}
				if i >= emitted && strings.Contains(out, marker) {
					rt.Fatalf("unexpected omitted story %d present", i)
				}
			}
			if emitted < n {
				// Adding the next story must exceed maxRunes under its corresponding header.
				nextHeader := fmt.Sprintf("Lobsters %s: %d of %d stories shown (%d omitted: output cap reached).\n", filter, emitted+1, n, n-(emitted+1))
				nextRunes := utf8.RuneCountInString(nextHeader)
				for i := 0; i <= emitted; i++ {
					nextRunes += utf8.RuneCountInString(blocks[i])
				}
				if nextRunes <= maxRunes {
					rt.Fatalf("emitted %d stories is not maximal: %d stories fit in %d <= %d runes", emitted, emitted+1, nextRunes, maxRunes)
				}
			}
		}
	})
}

func TestTextComponentsCapAndClipRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		lineCount := rapid.IntRange(0, 6).Draw(rt, "lines")
		lines := make([]string, lineCount)
		alphabet := []string{"a", "字", "🚀", " ", "x"}
		for i := range lineCount {
			seg := rapid.SampledFrom(alphabet).Draw(rt, fmt.Sprintf("ch_%d", i))
			rep := rapid.IntRange(0, 2200).Draw(rt, fmt.Sprintf("rep_%d", i))
			lines[i] = strings.Repeat(seg, rep)
		}
		text := strings.Join(lines, "\n")
		limit := rapid.IntRange(-2, 12).Draw(rt, "limit")

		comps := textComponents(text, limit)
		wantMax := max(0, limit)
		if len(comps) > wantMax {
			rt.Fatalf("textComponents len=%d > limit=%d", len(comps), wantMax)
		}
		var joined strings.Builder
		for i, c := range comps {
			rc := utf8.RuneCountInString(c.Text)
			if rc == 0 || rc > 2000 || !utf8.ValidString(c.Text) {
				rt.Fatalf("component %d invalid: runes=%d valid=%v", i, rc, utf8.ValidString(c.Text))
			}
			joined.WriteString(c.Text)
		}
		// Concatenation of returned components must match the exact prefix of non-empty lines joined without newlines.
		noNewlines := strings.ReplaceAll(text, "\n", "")
		if !strings.HasPrefix(noNewlines, joined.String()) {
			rt.Fatalf("textComponents output is not a prefix of input text")
		}

		capN := rapid.IntRange(-1, 8).Draw(rt, "capN")
		orig := append([]wire.Component(nil), comps...)
		capped := capComponents(comps, capN)
		if len(capped) > max(0, capN) {
			rt.Fatalf("capComponents len=%d > capN=%d", len(capped), capN)
		}
		// Must not mutate caller's backing slice.
		for i := range orig {
			if comps[i].Text != orig[i].Text || comps[i].Type != orig[i].Type {
				rt.Fatalf("capComponents mutated caller slice at index %d", i)
			}
		}
		if capN > 0 && len(comps) > capN {
			last := capped[len(capped)-1].Text
			if !strings.HasSuffix(last, " […]") || utf8.RuneCountInString(last) > 2000 {
				rt.Fatalf("capComponents truncation marker/bound invalid: runes=%d suffix=%v", utf8.RuneCountInString(last), strings.HasSuffix(last, " […]"))
			}
		}

		clipLim := rapid.IntRange(-2, 40).Draw(rt, "clipLim")
		sample := rapid.String().Draw(rt, "clipText")
		clipped := clipText(sample, clipLim)
		if rc := utf8.RuneCountInString(clipped); rc > max(0, clipLim) {
			rt.Fatalf("clipText(%q, %d) = %q (%d runes) exceeded limit", sample, clipLim, clipped, rc)
		}
		if clipLim > 0 && utf8.RuneCountInString(sample) <= clipLim && clipped != sample {
			rt.Fatalf("clipText modified short string: in=%q out=%q", sample, clipped)
		}
	})
}
