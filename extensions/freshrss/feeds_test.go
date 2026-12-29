package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type feedsServer struct {
	srv       *httptest.Server
	mu        sync.Mutex
	listCalls int
	logins    int
	paths     []string
	subs      []subscription
	articles  []article
	listCode  int
	listBody  string
	failLogin int
}

func newFeedsServer(t *testing.T, subs []subscription) *feedsServer {
	f := &feedsServer{subs: subs}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			if r.Method != http.MethodPost || r.FormValue("Email") != testUsername || r.FormValue("Passwd") != testPassword || r.URL.RawQuery != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			f.logins++
			fail := f.failLogin
			f.mu.Unlock()
			if fail != 0 {
				w.WriteHeader(fail)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("Auth=" + testAuth + "\n"))
		case "/reader/api/0/stream/contents/reading-list", "/reader/api/0/stream/contents/user/-/state/com.google/starred":
			if r.Header.Get("Authorization") != "GoogleLogin auth="+testAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			items := f.articles
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(articlePage{Items: items})
		case "/reader/api/0/subscription/list":
			f.mu.Lock()
			f.listCalls++
			code, body := f.listCode, f.listBody
			subs := f.subs
			f.mu.Unlock()
			if r.Header.Get("Authorization") != "GoogleLogin auth="+testAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if code != 0 {
				w.WriteHeader(code)
				return
			}
			if body != "" {
				_, _ = w.Write([]byte(body))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": subs})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *feedsServer) app() *app {
	return &app{client: newClient(f.srv.URL, testUsername, testPassword), receipts: newWriteStore("")}
}

func (f *feedsServer) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func sampleSubscriptions() []subscription {
	return []subscription{
		{ID: "feed/1", Title: "Beta Feed", URL: "https://beta.example.com/rss", HTMLURL: "https://beta.example.com/", Categories: []subscriptionCategory{{ID: "user/-/label/News", Label: "News"}}},
		{ID: "feed/2", Title: "alpha feed", URL: "HTTPS://Alpha.example.com/feed.xml", HTMLURL: "http://alpha.example.com/", Categories: []subscriptionCategory{{Label: "news"}}},
		{ID: "feed/3", Title: "No Category", URL: "https://nocat.example.org/rss"},
		{ID: "feed/4", Title: "Credential Feed", URL: "https://user:pass@secret.example.com/rss", HTMLURL: "https://secret.example.com/", Categories: []subscriptionCategory{{Label: "Tech"}}},
		{ID: "feed/5", Title: "Café\u202eNews\x07", URL: "http://plain.example.com/rss", HTMLURL: "https://plain.example.com/", Categories: []subscriptionCategory{{Label: "Tech"}}},
		{ID: "feed/6", Title: "", URL: "https://untitled.example.com/rss", Categories: []subscriptionCategory{{ID: "user/-/label/Only ID"}}},
	}
}

func feedLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- Feed ") {
			out = append(out, strings.TrimPrefix(line, "- Feed "))
		}
	}
	return out
}

func TestFeedsToolFiltersSortsAndFormats(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	a := f.app()

	all, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(all, "FreshRSS feeds | total subscriptions: 6 | categories: 3 | matched: 6\n") {
		t.Fatalf("summary = %q", strings.SplitN(all, "\n", 2)[0])
	}
	lines := feedLines(all)
	wantOrder := []string{"feed/2: alpha feed", "feed/1: Beta Feed", "feed/6: untitled.example.com", "feed/5: CaféNews", "feed/4: Credential Feed", "feed/3: No Category"}
	if len(lines) != len(wantOrder) {
		t.Fatalf("lines = %q", lines)
	}
	for i, want := range wantOrder {
		if lines[i] != want {
			t.Fatalf("line %d = %q, want %q", i, lines[i], want)
		}
	}
	for _, bad := range []string{"user:pass", "pass@", "secret.example.com/rss", "\u202e", "\x07", "http://alpha.example.com", "http://plain.example.com/rss"} {
		if strings.Contains(all, bad) {
			t.Fatalf("unsafe value %q leaked:\n%s", bad, all)
		}
	}
	for _, want := range []string{
		"Categories: news | feed: https://Alpha.example.com/feed.xml | site: none",
		"Categories: News | feed: https://beta.example.com/rss | site: https://beta.example.com/",
		"Categories: Only ID | feed: https://untitled.example.com/rss | site: none",
		"Categories: Tech | feed: none | site: https://plain.example.com/",
		"Categories: Tech | feed: none | site: https://secret.example.com/",
		"Categories: none | feed: https://nocat.example.org/rss | site: none",
	} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q:\n%s", want, all)
		}
	}

	cases := []struct {
		raw     string
		matched string
		lines   []string
		extra   string
	}{
		{`{"category":"NEWS"}`, "matched: 2\n", []string{"feed/2: alpha feed", "feed/1: Beta Feed"}, ""},
		{`{"category":"tech"}`, "matched: 2\n", []string{"feed/5: CaféNews", "feed/4: Credential Feed"}, ""},
		{`{"query":"alpha.example"}`, "matched: 1\n", []string{"feed/2: alpha feed"}, ""},
		{`{"query":"PLAIN"}`, "matched: 1\n", []string{"feed/5: CaféNews"}, ""},
		{`{"query":"credential"}`, "matched: 1\n", []string{"feed/4: Credential Feed"}, ""},
		{`{"category":"tech","query":"plain"}`, "matched: 1\n", []string{"feed/5: CaféNews"}, ""},
		{`{"limit":2}`, "matched: 6\n", []string{"feed/2: alpha feed", "feed/1: Beta Feed"}, "Showing first 2 of 6 matched subscriptions; raise limit to see more."},
		{`{"category":"none-such"}`, "matched: 0\n", nil, "No subscriptions match the current filter."},
	}
	for _, tc := range cases {
		text, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if !strings.Contains(text, tc.matched) {
			t.Fatalf("%s: missing %q in %q", tc.raw, tc.matched, text)
		}
		got := feedLines(text)
		if len(got) != len(tc.lines) {
			t.Fatalf("%s: lines = %q", tc.raw, got)
		}
		for i := range got {
			if got[i] != tc.lines[i] {
				t.Fatalf("%s: line %d = %q, want %q", tc.raw, i, got[i], tc.lines[i])
			}
		}
		if tc.extra != "" && !strings.Contains(text, tc.extra) {
			t.Fatalf("%s: missing %q in %q", tc.raw, tc.extra, text)
		}
	}

	// Valid boundary values are accepted.
	for _, raw := range []string{
		`{"limit":1}`,
		`{"limit":100}`,
		`{"category":"` + strings.Repeat("a", maxFeedFilterRunes) + `"}`,
		`{"query":"` + strings.Repeat("b", maxFeedFilterRunes) + `"}`,
		`{"query":"\ud83d\ude00"}`,
		`{"query":"\ufffd"}`,
	} {
		if _, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(raw)); err != nil {
			t.Fatalf("valid boundary %s rejected: %v", raw, err)
		}
	}

	empty := newFeedsServer(t, nil)
	text, err := empty.app().callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(text, "No subscriptions found.") {
		t.Fatalf("empty list = %q, %v", text, err)
	}
}

func TestFeedsToolRejectsInvalidArguments(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	a := f.app()
	invalid := []struct {
		name string
		raw  json.RawMessage
	}{
		{"unknown field", json.RawMessage(`{"extra":1}`)},
		{"uppercase field", json.RawMessage(`{"Category":"news"}`)},
		{"folded field", json.RawMessage(`{"quer` + "y" + `":"x","QUE` + "RY" + `":"y"}`)},
		{"duplicate query", json.RawMessage(`{"query":"a","query":"b"}`)},
		{"duplicate limit", json.RawMessage(`{"limit":1,"limit":2}`)},
		{"null category", json.RawMessage(`{"category":null}`)},
		{"null query", json.RawMessage(`{"query":null}`)},
		{"null limit", json.RawMessage(`{"limit":null}`)},
		{"top-level null", json.RawMessage(`null`)},
		{"empty category", json.RawMessage(`{"category":""}`)},
		{"empty query", json.RawMessage(`{"query":""}`)},
		{"limit zero", json.RawMessage(`{"limit":0}`)},
		{"limit negative", json.RawMessage(`{"limit":-1}`)},
		{"limit over max", json.RawMessage(`{"limit":101}`)},
		{"limit overflow", json.RawMessage(`{"limit":99999999999999999999}`)},
		{"limit fractional", json.RawMessage(`{"limit":1.5}`)},
		{"limit exponent", json.RawMessage(`{"limit":1e2}`)},
		{"limit string", json.RawMessage(`{"limit":"5"}`)},
		{"limit bool", json.RawMessage(`{"limit":true}`)},
		{"category number", json.RawMessage(`{"category":5}`)},
		{"query array", json.RawMessage(`{"query":["x"]}`)},
		{"query object", json.RawMessage(`{"query":{"x":1}}`)},
		{"invalid utf8", json.RawMessage("{\"query\":\"\xff\xfe\"}")},
		{"lone surrogate", json.RawMessage(`{"query":"\ud800"}`)},
		{"lone surrogate beside replacement", json.RawMessage(`{"query":"\ufffd\ud800"}`)},
		{"lone low surrogate", json.RawMessage(`{"query":"\udc00"}`)},
		{"category too long", json.RawMessage(`{"category":"` + strings.Repeat("a", maxFeedFilterRunes+1) + `"}`)},
		{"query too long", json.RawMessage(`{"query":"` + strings.Repeat("日", maxFeedFilterRunes+1) + `"}`)},
		{"category controls only", json.RawMessage(`{"category":"\u202e\x07 "}`)},
		{"query spaces only", json.RawMessage(`{"query":"   "}`)},
		{"trailing tokens", json.RawMessage(`{} {}`)},
		{"array top level", json.RawMessage(`[]`)},
		{"string top level", json.RawMessage(`"news"`)},
		{"truncated json", json.RawMessage(`{"query":"news"`)},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.callTool(t.Context(), "freshrss_feeds", tc.raw)
			if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
				t.Fatalf("%s accepted or wrong error: %v", tc.name, err)
			}
		})
	}
	if calls := f.calls(); calls != 0 {
		t.Fatalf("invalid arguments reached the server %d times", calls)
	}

	// A JSON object with no fields and a nil argument both mean no filter.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(" \n{}\t")} {
		if _, err := a.callTool(t.Context(), "freshrss_feeds", raw); err != nil {
			t.Fatalf("empty arguments %q rejected: %v", raw, err)
		}
	}
}

func TestFeedsToolInputSchemaAndManifestCoverage(t *testing.T) {
	var found *tool
	for i := range readTools {
		if readTools[i].Name == "freshrss_feeds" {
			found = &readTools[i]
		}
	}
	if found == nil {
		t.Fatal("freshrss_feeds missing from readTools")
	}
	if !strings.Contains(found.Description, "untrusted") || !strings.Contains(found.Description, "Read-only") {
		t.Fatalf("description = %q", found.Description)
	}
	raw, err := json.Marshal(found.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Type       string `json:"type"`
		Required   []string
		Properties map[string]struct {
			Type      string `json:"type"`
			MinLength *int   `json:"minLength"`
			MaxLength *int   `json:"maxLength"`
			Minimum   *int   `json:"minimum"`
			Maximum   *int   `json:"maximum"`
			Default   *int   `json:"default"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || len(schema.Required) != 0 || len(schema.Properties) != 3 {
		t.Fatalf("schema = %s", raw)
	}
	for _, name := range []string{"category", "query"} {
		p, ok := schema.Properties[name]
		if !ok || p.Type != "string" || p.MinLength == nil || *p.MinLength != 1 || p.MaxLength == nil || *p.MaxLength != maxFeedFilterRunes {
			t.Fatalf("%s schema = %+v", name, p)
		}
	}
	lim := schema.Properties["limit"]
	if lim.Type != "integer" || lim.Minimum == nil || *lim.Minimum != 1 || lim.Maximum == nil || *lim.Maximum != maxFeedLimit || lim.Default == nil || *lim.Default != defaultFeedLimit {
		t.Fatalf("limit schema = %+v", lim)
	}

	var m wireManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].AgentTools) != 1 || m.Contributes.Connectors[0].AgentTools[0] != "freshrss_*" {
		t.Fatalf("agent_tools = %+v", m.Contributes.Connectors)
	}
	if m.Permissions.Network[0] != "config:instance_url" || len(m.Permissions.Network) != 1 {
		t.Fatalf("permissions = %+v", m.Permissions)
	}
}

type wireManifest struct {
	Contributes struct {
		Connectors []struct {
			AgentTools []string `json:"agent_tools"`
		} `json:"connectors"`
	} `json:"contributes"`
	Permissions struct {
		Network []string `json:"network"`
	} `json:"permissions"`
}

func TestFeedsToolRedactsCredentialsInOutputAndErrors(t *testing.T) {
	leaky := []subscription{{
		ID:      "feed/1",
		Title:   "Echo " + testPassword + " and " + testAuth,
		URL:     "https://user:" + testPassword + "@leak.example.com/rss",
		HTMLURL: "https://" + testPassword + "@leak.example.com/",
	}, {
		ID:    "feed/2",
		Title: "Bare synthetic-session-credential token",
		URL:   "https://bare.example.com/rss",
	}, {
		ID:    "feed/3",
		Title: "Echo reader username",
		URL:   "https://username.example.com/rss",
	}}
	f := newFeedsServer(t, leaky)
	a := f.app()
	text, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testPassword, testAuth, "synthetic-session-credential", "reader"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked in output: %q", secret, text)
		}
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("expected redaction marker in %q", text)
	}

	// HTTP failures surface only the status code, never credentials.
	f2 := newFeedsServer(t, sampleSubscriptions())
	f2.listCode = http.StatusInternalServerError
	if _, err := f2.app().callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`)); err == nil || strings.Contains(err.Error(), testPassword) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("server error = %v", err)
	}

	// A rejected login returns the fixed credential error without echoing secrets.
	f3 := newFeedsServer(t, sampleSubscriptions())
	f3.failLogin = http.StatusUnauthorized
	err = func() error {
		_, err := f3.app().callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
		return err
	}()
	if !errors.Is(err, errToken) || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("login error = %v", err)
	}

	// A transport error containing the password, auth token and URL userinfo is
	// redacted after a successful login cached the session credential.
	f4 := newFeedsServer(t, sampleSubscriptions())
	c := newClient(f4.srv.URL, testUsername, testPassword)
	if _, _, err := c.login(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(`Post "` + req.URL.String() + `" from 192.0.2.10:443 p=` + testPassword + ` auth=` + testAuth + ` user=alice:topsecret@proxy.example:8080`)
	})}
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err = a2.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err == nil || !errors.Is(err, errUnavailable) {
		t.Fatalf("transport error = %v", err)
	}
	for _, secret := range []string{testPassword, testAuth, "synthetic-session-credential", "topsecret", "alice:", "192.0.2.10", "proxy.example", f4.srv.URL, "127.0.0.1", "/accounts/ClientLogin", "/reader/api"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("secret or internal address %q leaked in error: %v", secret, err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFeedsToolBoundsOutput(t *testing.T) {
	var subs []subscription
	for i := range 140 {
		subs = append(subs, subscription{
			ID:         fmt.Sprintf("feed/%d", i),
			Title:      strings.Repeat("标题\x07\u202e", 120) + fmt.Sprintf(" %d", i),
			URL:        "https://host.example.com/" + strings.Repeat("p", 900),
			HTMLURL:    "https://site.example.com/" + strings.Repeat("q", 900),
			Categories: []subscriptionCategory{{Label: strings.Repeat("分类\u200b", 80)}},
		})
	}
	f := newFeedsServer(t, subs)
	text, err := f.app().callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{"limit":100}`))
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(text) > maxFeedsOutputRunes || len(text) > maxFeedsOutputBytes {
		t.Fatalf("output size = %d runes, %d bytes", utf8.RuneCountInString(text), len(text))
	}
	for _, bad := range []string{"\x07", "\u202e", "\u200b"} {
		if strings.Contains(text, bad) {
			t.Fatalf("output kept %q", bad)
		}
	}
	if !strings.Contains(text, "FreshRSS feeds | total subscriptions: 140 |") {
		t.Fatalf("summary missing: %q", text[:min(len(text), 120)])
	}
}

func TestFeedsToolConcurrentWithClientReplacement(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets:   map[string]string{"api_username": testUsername, "api_password": testPassword},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	var failures atomic.Int32
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					text, err := a.callTool(context.Background(), "freshrss_feeds", json.RawMessage(`{"limit":3}`))
					if err != nil || !strings.Contains(text, "matched: 6") {
						failures.Add(1)
						return
					}
				}
			}
		}()
	}
	for range 100 {
		next := newClient(f.srv.URL, testUsername, testPassword)
		old := a.api()
		a.mu.Lock()
		a.client = next
		a.receipts = newWriteStore("")
		a.mu.Unlock()
		closeIdleConnections(old)
	}
	close(stop)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatal("concurrent freshrss_feeds call failed during client replacement")
	}
}

func TestFeedsToolQueryMatchesHostAcrossLinks(t *testing.T) {
	subs := []subscription{
		{ID: "feed/1", Title: "HTTP Link Feed", URL: "http://http-only.example/rss", HTMLURL: "https://public.example/"},
		{ID: "feed/2", Title: "Safe HTTPS Feed", URL: "https://safe.example/atom", HTMLURL: "https://other.example/"},
	}
	f := newFeedsServer(t, subs)
	a := f.app()
	for _, tc := range []struct {
		query string
		lines int
	}{
		{"http-only", 1},
		{"public", 1},
		{"safe.example", 1},
		{"other", 1},
		{"missing", 0},
	} {
		text, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{"query":"`+tc.query+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(feedLines(text)); got != tc.lines {
			t.Fatalf("query %q matched %d lines, want %d:\n%s", tc.query, got, tc.lines, text)
		}
	}
}

func TestFeedsToolCleansFormatCharacters(t *testing.T) {
	subs := []subscription{{
		ID:         "feed/1",
		Title:      "A\U000E0020B\u202eC\u200bD \U0001F468\u200d\U0001F469\u200d\U0001F467 \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645",
		URL:        "https://clean.example/rss",
		Categories: []subscriptionCategory{{Label: "Cat\U000E0020Tag\u202e"}},
	}}
	f := newFeedsServer(t, subs)
	text, err := f.app().callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"\U000E0020", "\u202e", "\u200b"} {
		if strings.Contains(text, bad) {
			t.Fatalf("format character %q survived: %q", bad, text)
		}
	}
	for _, want := range []string{"ABCD", "CatTag", "\U0001F468\u200d\U0001F469\u200d\U0001F467", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"} {
		if !strings.Contains(text, want) {
			t.Fatalf("cleaned text missing %q: %q", want, text)
		}
	}
}

// TestFeedsDirectoryProperty drives deterministic seeded subscription sets and
// filter combinations, asserting bounded deterministic output, exact filtering
// against an independent oracle, and ordering. Explicit counters guard against
// a vacuous generator.
func TestFeedsDirectoryProperty(t *testing.T) {
	const seeds = 16
	titles := []string{"Alpha", "beta", "Gamma news", "delta", "Echo", "zeta feed", "Tokyo 日記", "omega"}
	cats := []string{"News", "news", "Tech", "Reading", "日記", ""}
	urls := []string{
		"https://one.example.com/rss",
		"https://two.example.com/feed",
		"http://insecure.example.com/rss",
		"https://user:pass@secret.example.com/rss",
		"HTTPS://Three.example.com/atom",
		"",
	}
	var (
		matchedNonZero, matchedZero       int
		categoryFiltered, queryFiltered   int
		limitTruncated, uncategorizedSeen int
		emptySets                         int
		rowsChecked                       int
	)
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed+901), uint64(seed*17+3)))
		n := rng.IntN(24)
		if seed == 0 {
			n = 0
		}
		var subs []subscription
		for i := range n {
			s := subscription{
				ID:      fmt.Sprintf("feed/%d", i+1),
				Title:   titles[rng.IntN(len(titles))],
				URL:     urls[rng.IntN(len(urls))],
				HTMLURL: urls[rng.IntN(len(urls))],
			}
			if c := cats[rng.IntN(len(cats))]; c != "" {
				s.Categories = []subscriptionCategory{{Label: c}}
			}
			subs = append(subs, s)
		}
		var q feedsQuery
		q.Limit = 1 + rng.IntN(8)
		if seed%2 == 1 {
			q.Category = cats[rng.IntN(4)]
		}
		if seed%3 == 0 {
			q.Query = []string{"a", "news", "example", "tech", "日記"}[rng.IntN(5)]
		}
		first := formatFeeds(subs, q, nil)
		second := formatFeeds(subs, q, nil)
		if first != second {
			t.Fatalf("seed %d: output is not deterministic", seed)
		}
		if utf8.RuneCountInString(first) > maxFeedsOutputRunes || len(first) > maxFeedsOutputBytes {
			t.Fatalf("seed %d: output exceeds bounds", seed)
		}
		if !strings.HasPrefix(first, fmt.Sprintf("FreshRSS feeds | total subscriptions: %d |", len(subs))) {
			t.Fatalf("seed %d: summary = %q", seed, first)
		}
		// Independent oracle over clean generated fields.
		var want []expectRow
		for _, s := range subs {
			cat := ""
			if len(s.Categories) > 0 {
				cat = s.Categories[0].Label
			}
			if q.Category != "" && !strings.EqualFold(cat, q.Category) {
				continue
			}
			if q.Query != "" {
				needle := strings.ToLower(q.Query)
				ok := strings.Contains(strings.ToLower(s.Title), needle) || strings.Contains(strings.ToLower(cat), needle)
				if !ok {
					// Hostname match uses the host of every subscription link.
					var hosts []string
					for _, raw := range []string{s.URL, s.HTMLURL} {
						if safe := safeHTTPSURL(raw); safe != "" {
							hosts = appendUnique(hosts, hostnameOf(safe))
						}
						if h := hostnameFromRawURL(raw); h != "" {
							hosts = appendUnique(hosts, h)
						}
					}
					for _, host := range hosts {
						if strings.Contains(host, needle) {
							ok = true
							break
						}
					}
				}
				if !ok {
					continue
				}
			}
			want = append(want, expectRow{id: s.ID, title: s.Title, cat: cat})
		}
		sortFeedRowsTest(want)
		matched := len(want)
		if matched == 0 {
			matchedZero++
			if !strings.Contains(first, "matched: 0\n") {
				t.Fatalf("seed %d: expected zero matched notice: %q", seed, first)
			}
		} else {
			matchedNonZero++
		}
		if len(subs) == 0 {
			emptySets++
		}
		shown := min(matched, q.Limit)
		got := feedLines(first)
		if len(got) != shown {
			t.Fatalf("seed %d: lines=%d want %d\n%s", seed, len(got), shown, first)
		}
		if matched > q.Limit {
			limitTruncated++
			if !strings.Contains(first, fmt.Sprintf("Showing first %d of %d matched subscriptions", shown, matched)) {
				t.Fatalf("seed %d: truncation notice missing: %q", seed, first)
			}
		}
		if q.Category != "" && matched > 0 {
			categoryFiltered++
		}
		if q.Query != "" && matched > 0 {
			queryFiltered++
		}
		for i, e := range want[:shown] {
			wantLine := fmt.Sprintf("%s: %s", e.id, e.title)
			if e.title == "" {
				wantLine = fmt.Sprintf("%s: (untitled)", e.id)
			}
			if got[i] != wantLine {
				t.Fatalf("seed %d: line %d = %q want %q", seed, i, got[i], wantLine)
			}
			rowsChecked++
		}
		// Uncategorized rows must come after every categorized row.
		seenUncat := false
		for _, line := range strings.Split(first, "\n") {
			if !strings.HasPrefix(line, "  Categories: ") {
				continue
			}
			if strings.HasPrefix(line, "  Categories: none |") {
				seenUncat = true
				uncategorizedSeen++
			} else if seenUncat {
				t.Fatalf("seed %d: categorized row after uncategorized row: %q", seed, line)
			}
		}
		for _, bad := range []string{"user:pass", "\x00", "\u202e"} {
			if strings.Contains(first, bad) {
				t.Fatalf("seed %d: unsafe text %q in output", seed, bad)
			}
		}
	}
	if matchedNonZero == 0 || matchedZero == 0 || categoryFiltered == 0 || queryFiltered == 0 ||
		limitTruncated == 0 || uncategorizedSeen == 0 || emptySets == 0 || rowsChecked == 0 {
		t.Fatalf("vacuous property run: matched=%d zero=%d cat=%d query=%d trunc=%d uncat=%d empty=%d rows=%d",
			matchedNonZero, matchedZero, categoryFiltered, queryFiltered, limitTruncated, uncategorizedSeen, emptySets, rowsChecked)
	}
}

type expectRow struct {
	id, title, cat string
}

func sortFeedRowsTest(rows []expectRow) {
	// Order by category lowercase (empty last), then title lowercase, then ID.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		ak, bk := strings.ToLower(a.cat), strings.ToLower(b.cat)
		if (ak == "") != (bk == "") {
			return ak != ""
		}
		if ak != bk {
			return ak < bk
		}
		at, bt := strings.ToLower(a.title), strings.ToLower(b.title)
		if at != bt {
			return at < bt
		}
		return a.id < b.id
	})
}
