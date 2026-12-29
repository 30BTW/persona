package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	redactUsername = "alice-secret"
	redactPassword = "synthetic-freshrss-password"
	redactToken    = "synthetic-session-credential"
	redactAuth     = redactUsername + "/" + redactToken
)

type redactionServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	subs     []subscription
	articles []article
	item     article
}

func newRedactionServer(t *testing.T, subs []subscription, articles []article, item article) *redactionServer {
	f := &redactionServer{subs: subs, articles: articles, item: item}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			if r.Method != http.MethodPost || r.FormValue("Email") != redactUsername || r.FormValue("Passwd") != redactPassword {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("Auth=" + redactAuth + "\n"))
		case "/reader/api/0/subscription/list":
			if r.Header.Get("Authorization") != "GoogleLogin auth="+redactAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			subs := f.subs
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": subs})
		case "/reader/api/0/stream/contents/reading-list", "/reader/api/0/stream/contents/user/-/state/com.google/starred":
			if r.Header.Get("Authorization") != "GoogleLogin auth="+redactAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			articles := f.articles
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(articlePage{Items: articles})
		case "/reader/api/0/stream/items/contents":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "GoogleLogin auth="+redactAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			item := f.item
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []article{item}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func secretValues() []string { return []string{redactPassword, redactToken, redactUsername} }

func checkNoSecrets(t *testing.T, label, text string) {
	t.Helper()
	for _, secret := range secretValues() {
		if strings.Contains(text, secret) {
			t.Fatalf("%s leaked %q:\n%s", label, secret, text)
		}
	}
}

func TestCredentialRedactionBeforeFilteringAndRendering(t *testing.T) {
	subs := []subscription{
		{
			ID:         "feed/1",
			Title:      "Leak " + redactPassword + " " + redactToken + " " + redactUsername,
			URL:        "https://example.com/rss?p=" + redactPassword,
			HTMLURL:    "https://example.com/site?u=" + redactUsername,
			Categories: []subscriptionCategory{{ID: "user/-/label/Leak " + redactUsername, Label: "Cat " + redactPassword + " " + redactToken + " " + redactUsername}},
		},
		{ID: "feed/2", Title: "Safe Feed", URL: "https://safe.example.com/rss", HTMLURL: "https://safe.example.com/", Categories: []subscriptionCategory{{Label: "Safe"}}},
		{
			ID:         "feed/3",
			Title:      "OPML " + redactPassword + " " + redactUsername,
			URL:        "https://opml.example.com/rss",
			Categories: []subscriptionCategory{{Label: "Group " + redactToken + " " + redactUsername}},
		},
	}
	secretArticle := sampleArticle()
	secretArticle.Title = "Title " + redactPassword + " " + redactToken + " " + redactUsername
	secretArticle.Author = "Author " + redactPassword + " " + redactUsername
	secretArticle.Origin.Title = "Feed " + redactToken + " " + redactUsername
	secretArticle.Origin.StreamID = "feed/1"
	secretArticle.Summary.Content = `<p>Body ` + redactPassword + ` ` + redactToken + ` ` + redactUsername + `</p>`
	secretArticle.Content.Content = `<p>Full ` + redactPassword + ` ` + redactToken + ` ` + redactUsername + `</p>`
	secretArticle.Alternate[0].Href = "https://example.com/article?p=" + redactPassword
	safeArticle := feedArticle(2, "feed/2", "Safe Feed")
	safeArticle.Alternate[0].Href = "https://safe.example.com/article"

	f := newRedactionServer(t, subs, []article{secretArticle, safeArticle}, secretArticle)
	a := &app{client: newClient(f.srv.URL, redactUsername, redactPassword), receipts: newWriteStore("")}

	// freshrss_feeds redacts before filtering: credentials never appear and a
	// query for any of them matches nothing.
	all, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	checkNoSecrets(t, "freshrss_feeds", all)
	for _, want := range []string{"matched: 3\n", "Safe Feed", "[redacted]", "feed: none | site: none"} {
		if !strings.Contains(all, want) {
			t.Fatalf("freshrss_feeds missing %q:\n%s", want, all)
		}
	}
	for _, secret := range secretValues() {
		text, err := a.callTool(t.Context(), "freshrss_feeds", json.RawMessage(`{"query":"`+secret+`"}`))
		if err != nil {
			t.Fatalf("query probe %q: %v", secret, err)
		}
		checkNoSecrets(t, "freshrss_feeds query probe", text)
		if !strings.Contains(text, "matched: 0\n") || !strings.Contains(text, "No subscriptions match the current filter.") {
			t.Fatalf("query %q matched redacted data:\n%s", secret, text)
		}
	}

	// Other read-only tools redact subscription and article display data.
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"freshrss_articles", nil},
		{"freshrss_article", json.RawMessage(`{"item_id":"` + itemID + `"}`)},
		{"freshrss_subscriptions", json.RawMessage(`{}`)},
	} {
		text, err := a.callTool(t.Context(), tc.name, tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		checkNoSecrets(t, tc.name, text)
		if tc.name == "freshrss_articles" || tc.name == "freshrss_article" {
			if !strings.Contains(text, itemID) {
				t.Fatalf("%s lost exact item ID:\n%s", tc.name, text)
			}
			if strings.Contains(text, "https://example.com/article") {
				t.Fatalf("%s kept credential-bearing article link:\n%s", tc.name, text)
			}
		}
	}

	// List, detail and subscriptions pages redact every displayed value.
	renderJSON := func(label string, req *ext.UIRequest, st pageState) (*wire.View, string) {
		t.Helper()
		v, err := a.page(t.Context(), req, st)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", label, err)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		checkNoSecrets(t, label, string(raw))
		return v, string(raw)
	}
	for _, version := range []int{1, 6} {
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}
		v, raw := renderJSON("list page", req, pageState{View: "unread"})
		if !strings.Contains(raw, "Safe Feed") || !strings.Contains(raw, "[redacted]") {
			t.Fatalf("v%d list page missing redacted rows: %s", version, raw)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		renderJSON("filtered list page", req, pageState{View: "unread", Feed: "feed/1"})
		renderJSON("opml page", req, pageState{View: "unread", ShowOPML: true})
	}
	detailReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	detail, raw := renderJSON("detail page", detailReq, pageState{Mode: "detail", View: "unread", ArticleID: itemID})
	if !strings.Contains(raw, "[redacted]") || strings.Contains(raw, "https://example.com/article") {
		t.Fatalf("detail page not redacted: %s", raw)
	}
	if detail.Title == "" || strings.Contains(detail.Title, redactPassword) {
		t.Fatalf("detail title = %q", detail.Title)
	}
	renderJSON("subscriptions page", detailReq, pageState{Mode: "subscriptions"})

	// The OPML export includes only safe feeds with redacted titles and groups,
	// and counts the credential-bearing feed URL as skipped.
	opmlView, _ := renderJSON("opml page", detailReq, pageState{View: "unread", ShowOPML: true})
	opmlSec := findSection(opmlView, textsFor("en").opmlTitle)
	if opmlSec == nil || len(opmlSec.Items) == 0 {
		t.Fatalf("OPML section missing")
	}
	xmlText := opmlSec.Items[0].Text
	checkNoSecrets(t, "OPML export", xmlText)
	doc := parseOPML(t, xmlText)
	flat := flattenOutlines(doc.Body.Outlines)
	if len(flat) != 2 {
		t.Fatalf("OPML outlines = %+v", flat)
	}
	if strings.Contains(xmlText, "https://example.com/rss") || !strings.Contains(xmlText, "safe.example.com/rss") || !strings.Contains(xmlText, "opml.example.com/rss") {
		t.Fatalf("OPML URLs not filtered:\n%s", xmlText)
	}
	skipped := findComponentIn(opmlView, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == "Skipped 1 subscriptions without a usable https feed URL."
	})
	if skipped == nil {
		t.Fatalf("OPML skipped notice missing: %+v", opmlSec.Items)
	}
}

// TestSanitizeSubscriptionsCopiesInput guards that sanitization never mutates
// the caller's slice or nested category data.
func TestSanitizeSubscriptionsCopiesInput(t *testing.T) {
	c := newClient("https://fresh.example.com/api", redactUsername, redactPassword)
	original := []subscription{{
		ID:         "feed/1",
		Title:      "Title " + redactPassword,
		URL:        "https://example.com/rss?p=" + redactPassword,
		HTMLURL:    "https://example.com/site",
		Categories: []subscriptionCategory{{ID: "user/-/label/Cat", Label: "Cat " + redactUsername}},
	}}
	safe := c.sanitizeSubscriptions(original)
	if original[0].Title != "Title "+redactPassword || original[0].URL == "" || original[0].Categories[0].Label != "Cat "+redactUsername {
		t.Fatalf("sanitize mutated input: %+v", original)
	}
	if strings.Contains(safe[0].Title, redactPassword) || strings.Contains(safe[0].Categories[0].Label, redactUsername) || safe[0].URL != "" || safe[0].HTMLURL != "https://example.com/site" {
		t.Fatalf("sanitized copy = %+v", safe[0])
	}
}
