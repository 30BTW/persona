package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRedactSecretsSingleSourceRangeMergingWithKeywordSecrets(t *testing.T) {
	cases := []struct {
		name, text, token string
		wantAbsent        []string
		wantPresent       []string
	}{
		{
			name: "single letter A", text: "Authorization: Bearer A", token: "A",
			wantAbsent: []string{"Bearer A"}, wantPresent: []string{"Authorization: ***"},
		},
		{
			name: "Bearer keyword secret", text: "Authorization: Bearer abc123", token: "Bearer",
			wantAbsent: []string{"Bearer", "abc123"}, wantPresent: []string{"Authorization: [REDACTED]"},
		},
		{
			name: "Basic keyword secret keeps bare detection", text: "Basic dXNlcjpwYXNz", token: "Basic",
			wantAbsent: []string{"Basic", "dXNlcjpwYXNz"}, wantPresent: []string{"[REDACTED]"},
		},
		{
			name: "Token keyword secret keeps bare detection", text: "Token abc123def", token: "Token",
			wantAbsent: []string{"Token", "abc123def"}, wantPresent: []string{"[REDACTED]"},
		},
		{
			name: "http keyword secret keeps userinfo detection", text: "https://user:pass@example.com/path?q=http", token: "http",
			wantAbsent: []string{"http", "user:pass"}, wantPresent: []string{"s://[REDACTED]@example.com/path"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactSecrets(tc.text, tc.token)
			for _, forbidden := range tc.wantAbsent {
				if strings.Contains(got, forbidden) {
					t.Fatalf("leaked %q in %q", forbidden, got)
				}
			}
			for _, want := range tc.wantPresent {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func TestShortSecretsUseWordBoundaries(t *testing.T) {
	cases := []struct{ in, secret, want string }{
		{"A CAT A", "A", "*** CAT ***"},
		{"Authorization: Bearer A", "A", "Authorization: ***"},
		{"to token to", "to", "[REDACTED] token [REDACTED]"},
		{"A-B A_B CA A", "A", "***-B A_B CA ***"},
		{"CAT", "A", "CAT"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.in, tc.secret); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.in, tc.secret, got, tc.want)
		}
	}
}

func TestLongSecretsMatchAcrossWhitespaceAndInvisibleCharacters(t *testing.T) {
	got := redactSecrets("sec ret-\n token and SECRET not", "secret-token")
	if strings.Contains(got, "secret") || strings.Contains(got, "sec ret") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("split long secret was not redacted as one range: %q", got)
	}
	if !strings.HasPrefix(got, "[REDACTED]") {
		t.Fatalf("split long secret output = %q", got)
	}
	got = redactSecrets("ab\u200bcd 1234", "abcd1234")
	if got != "[REDACTED]" {
		t.Fatalf("invisible+space split long secret output = %q", got)
	}
	ranges := secretMatchRanges("ab\u200bcd1234 tail", "abcd1234")
	if len(ranges) != 1 || ranges[0].start != 0 || ranges[0].end != len("ab\u200bcd1234") {
		t.Fatalf("long secret raw range = %+v", ranges)
	}
	if got := redactSecrets("a very long lower case secret", "verylonglowercasesecret"); !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("long lower secret split by spaces was not redacted: %q", got)
	}
}

func TestMergeRedactRangesSkipsEmptyRanges(t *testing.T) {
	got := mergeRedactRanges([]redactRange{{5, 5}, {3, 1}, {1, 2}, {2, 4}, {4, 4}, {6, 8}, {7, 7}})
	if len(got) != 2 || got[0] != (redactRange{1, 4}) || got[1] != (redactRange{6, 8}) {
		t.Fatalf("merged ranges = %+v, want [{1 4} {6 8}]", got)
	}
	if got := mergeRedactRanges([]redactRange{{2, 2}, {5, 4}}); got != nil {
		t.Fatalf("all-empty ranges = %+v, want nil", got)
	}
}

func TestProxySecretThresholdAvoidsShortNormalizedFalsePositives(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://user:pa\u200bss@proxy.example.invalid:8080")
	raw := "pass path/passwords pa\u200bss user"
	got := redactSecrets(raw, "")
	want := "pass path/passwords pass user"
	if got != want {
		t.Fatalf("short proxy secret normalized variants over-redacted: %q, want %q", got, want)
	}
	t.Setenv("HTTPS_PROXY", "http://alice:pa\u200bss@proxy.example.invalid:8080")
	got = redactSecrets("alice pass", "")
	if got != "[REDACTED] pass" {
		t.Fatalf("5-byte proxy user threshold output = %q", got)
	}
}

func TestCredentialTokenHeuristicFalsePositivesAndRealCredentials(t *testing.T) {
	for _, phrase := range []string{
		"Basic phase1",
		"Token step12",
		"Basic guide2.md",
		"Basic readme_v2.md",
		"Token report2024",
		"Basic notes_2024",
		"Token v1.2.3",
	} {
		if got := redactSecrets(phrase, "synthetic-readwise-token"); got != phrase {
			t.Fatalf("ordinary phrase %q was redacted to %q", phrase, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"Basic dXNlcjpwYXNz==", "Basic [REDACTED]"},
		{"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123", "Bearer [REDACTED]"},
		{"Bearer aB3dE5fG", "Bearer [REDACTED]"},
		{"Bearer sk_live_abcdef", "Bearer [REDACTED]"},
		{"Bearer deadbeefcafebabe", "Bearer [REDACTED]"},
		{"Token abc123", "Token [REDACTED]"},
		{"Token 12345678", "Token [REDACTED]"},
	} {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Fatalf("credential %q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactSecretsPunctuationSecretAfterSchemeCoversSuffix(t *testing.T) {
	secret := `abc123,def;ghi"jkl)mno`
	for _, scheme := range []string{"Bearer", "Basic", "Token"} {
		text := scheme + " " + secret + " tail"
		got := redactSecrets(text, secret)
		if strings.Contains(got, secret) || strings.Contains(got, "def;ghi") || strings.Contains(got, `jkl)mno`) {
			t.Fatalf("%s leaked secret or suffix in %q", scheme, got)
		}
		if got != scheme+" [REDACTED] tail" {
			t.Fatalf("%s output = %q, want %q", scheme, got, scheme+" [REDACTED] tail")
		}
	}
	quoted := redactSecrets(`Bearer "abc,def;ghi"`, `abc,def;ghi`)
	if quoted != "Bearer [REDACTED]" {
		t.Fatalf("quoted punctuation secret = %q", quoted)
	}
}

func TestRedactSecretsPreservesOrdinaryProseAndFileNames(t *testing.T) {
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Token notes.txt",
		"Bearer setup guide",
		"Use Basic auth for the guide.md file",
		"Token aaaaaaaaaa",
		"Bearer a.b-c-d",
		"Basic foo-bar-baz",
		"Bearer token another sentence",
		"Basic v2",
		"Token input/output",
		"Basic and/or",
		"Token CHANGELOG.md",
		"Basic README.md",
		"Bearer Guide.md",
	} {
		if got := redactSecrets(text, "synthetic-readwise-token"); got != text {
			t.Fatalf("prose %q changed to %q", text, got)
		}
	}
}

func TestRedactSecretsURLUserInfoAndAtPathPreservation(t *testing.T) {
	unchanged := []string{
		"https://medium.com/@alice/post",
		"see https://example.com/@alice/post?email=me@example.com now",
	}
	for _, text := range unchanged {
		if got := redactSecrets(text, ""); got != text {
			t.Fatalf("@ path URL %q changed to %q", text, got)
		}
	}
	got := redactSecrets("see https://user:pass@example.com/path?x=1 now", "")
	if got != "see https://[REDACTED]@example.com/path?x=1 now" {
		t.Fatalf("userinfo output = %q", got)
	}
	got = redactSecrets("https://user:p@ss@example.com/path?x=1", "")
	if strings.Contains(got, "p@ss") || strings.Contains(got, "user:") || got != "https://[REDACTED]@example.com/path?x=1" {
		t.Fatalf("at-sign password output = %q", got)
	}
	if got := redactSecrets("https://@example.com/path", ""); got != "https://@example.com/path" {
		t.Fatalf("empty userinfo changed to %q", got)
	}
}

func TestRedactSecretsAuthHeadersSameLineAndCrossLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "same line bearer",
			in:   "Authorization: Bearer abc123\nnext line",
			want: "Authorization: [REDACTED]\nnext line",
		},
		{
			name: "cross line empty header",
			in:   "Authorization:\n  Bearer abc123\nnext line",
			want: "Authorization:\n  [REDACTED]\nnext line",
		},
		{
			name: "cross line scheme on header line",
			in:   "Authorization: Bearer\n  abc123\nnext line",
			want: "Authorization: Bearer\n  [REDACTED]\nnext line",
		},
		{
			name: "case insensitive keyword",
			in:   "authorization: Token abc123",
			want: "authorization: [REDACTED]",
		},
		{
			name: "x api key whole line",
			in:   "X-API-Key: key value with spaces",
			want: "X-API-Key: [REDACTED]",
		},
		{
			name: "x auth token cross line",
			in:   "X-Auth-Token:\n tok-456\nnext",
			want: "X-Auth-Token:\n [REDACTED]\nnext",
		},
		{
			name: "proxy authorization negotiate",
			in:   "Proxy-Authorization: Negotiate YII+abc==",
			want: "Proxy-Authorization: [REDACTED]",
		},
		{
			name: "folded bearer continuation",
			in:   "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9\n  .eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123\nafter",
			want: "Authorization: [REDACTED]\n  [REDACTED]\nafter",
		},
		{
			name: "folded x api key continuation",
			in:   "X-API-Key: part1\n  part2\nafter",
			want: "X-API-Key: [REDACTED]\n  [REDACTED]\nafter",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactSecrets(tc.in, ""); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	digestHeader := "Proxy-Authorization: Digest username=\"Mufasa\",\n                 realm=\"testrealm@example.com\",\n                 nonce=\"dcd98b7102dd2f0e8b11d0f600bfb0c093\"\nafter"
	got := redactSecrets(digestHeader, "")
	for _, leak := range []string{"Mufasa", "testrealm", "dcd98b7102dd2f0e8b11d0f600bfb0c093"} {
		if strings.Contains(got, leak) {
			t.Fatalf("multiline digest leaked %q in %q", leak, got)
		}
	}
	if strings.Count(got, "\n") != 3 || !strings.HasSuffix(got, "\nafter") {
		t.Fatalf("multiline digest did not preserve line breaks: %q", got)
	}
	unindented := "Authorization: Digest username=\"Mufasa\",\nrealm=\"testrealm@example.com\",\nnonce=\"dcd98b7102dd2f0e8b11d0f600bfb0c093\"\nafter"
	got = redactSecrets(unindented, "")
	for _, leak := range []string{"Mufasa", "testrealm", "dcd98b7102dd2f0e8b11d0f600bfb0c093"} {
		if strings.Contains(got, leak) {
			t.Fatalf("unindented digest continuation leaked %q in %q", leak, got)
		}
	}
	if !strings.HasSuffix(got, "\nafter") {
		t.Fatalf("unindented digest continuation broke following text: %q", got)
	}
	if got := redactSecrets("NotAuthorization: secret-value", ""); got != "NotAuthorization: secret-value" {
		t.Fatalf("header keyword inside another word was matched: %q", got)
	}
}

func TestRedactSecretsBareSchemesCoverSingleCredentialToken(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123", "Bearer [REDACTED]"},
		{"Token abc123", "Token [REDACTED]"},
		{"Basic dXNlcjpwYXNz", "Basic [REDACTED]"},
		{`Basic "abc123"`, "Basic [REDACTED]"},
		{`Basic "Hello World" program`, `Basic "Hello World" program`},
		{`Basic "setup instructions"`, `Basic "setup instructions"`},
		{`Token 'notes.txt'`, `Token 'notes.txt'`},
		{"Bearer abc123 and more words", "Bearer [REDACTED] and more words"},
		{"Bearer MFRGGZDFMZTWQLK", "Bearer [REDACTED]"},
		{"Bearer averylonglowercasepassword", "Bearer [REDACTED]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Fatalf("%q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactSecretsKnownCredentialsAndPercentEncodings(t *testing.T) {
	secret := "tok en/secret?x"
	text := "a=tok+en%2fsecret%3fx b=tok%20en%2fsecret%3fx c=tok en/secret?x"
	got := redactSecrets(text, secret)
	for _, leak := range []string{secret, "tok+en", "tok%20en", "tok+en%2fsecret%3fx", "tok%20en%2fsecret%3fx"} {
		if strings.Contains(strings.ToLower(got), strings.ToLower(leak)) {
			t.Fatalf("leaked %q in %q", leak, got)
		}
	}

	t.Setenv("HTTPS_PROXY", "http://alice:p%40ss-secret-42@proxy.example.invalid:8080")
	t.Setenv("HTTP_PROXY", "http://proxy-only-token-888@proxy2.example.invalid:3128")
	raw := "dial failed: p@ss-secret-42 p%40ss-secret-42 alice proxy-only-token-888"
	got = redactSecrets(raw, "rw-api-tok-1")
	for _, leak := range []string{"p@ss-secret-42", "p%40ss-secret-42", "alice", "proxy-only-token-888"} {
		if strings.Contains(got, leak) {
			t.Fatalf("proxy secret leaked %q in %q", leak, got)
		}
	}
}

func TestRedactSecretsRemovesInvisibleSplitCharactersBeforeMatching(t *testing.T) {
	token := "secret-token"
	raw := "sec\u200bret-to\u200cken and Beare\u200br abc123def and sec\uFE0fret-token and sec\u202eret-token"
	got := redactSecrets(raw, token)
	for _, leak := range []string{token, "abc123def", "\u200b", "\uFE0f", "\u202e"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q in %q", leak, got)
		}
	}
	if strings.Count(got, "[REDACTED]") < 4 {
		t.Fatalf("expected redaction markers for every split occurrence: %q", got)
	}
}

func TestRedactSecretsNormalizesSecretWithInvisibleCharacters(t *testing.T) {
	raw := "value secret-token here"
	got := redactSecrets(raw, "sec\u200bret-to\uFE0fken")
	if strings.Contains(got, "secret-token") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("invisible secret variant not normalized: %q", got)
	}
}

func TestChooseRedactionMarkerAvoidsSecrets(t *testing.T) {
	if got := chooseRedactionMarker(nil); got != "[REDACTED]" {
		t.Fatalf("empty secrets marker = %q", got)
	}
	marker := chooseRedactionMarker([]string{"A"})
	if strings.Contains(marker, "A") || marker == "" {
		t.Fatalf("marker %q contains secret A", marker)
	}
	marker = chooseRedactionMarker([]string{"[REDACTED]"})
	if strings.Contains(marker, "[REDACTED]") || marker == "" {
		t.Fatalf("marker %q contains the candidate", marker)
	}
	secrets := []string{"[", "*", "#", "~", "_"}
	marker = chooseRedactionMarker(secrets)
	for _, s := range secrets {
		if strings.Contains(marker, s) {
			t.Fatalf("fallback marker %q contains secret %q", marker, s)
		}
	}
	if marker == "" {
		t.Fatal("fallback marker is empty")
	}
}

type failingTransport struct {
	err error
}

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestClientErrorRedactionPreservesChainAndStatusRedacts(t *testing.T) {
	secretErr := errors.New("dial https://user:pass@example.com/x Authorization: Bearer abc123 with " + testToken)
	c := &client{base: "https://example.invalid", token: testToken, http: &http.Client{Transport: failingTransport{err: secretErr}}}
	err := c.do(t.Context(), http.MethodGet, "/list/", nil, nil, nil)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost: %v", err)
	}
	if !errors.Is(err, secretErr) {
		t.Fatalf("underlying transport cause lost from chain: %v", err)
	}
	for _, leak := range []string{"user:pass", "abc123", testToken} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("transport error leaked %q: %v", leak, err)
		}
	}

	a := newApp()
	a.client.token = testToken
	a.mu.Lock()
	a.lastErr = errors.New("fetch failed: https://user:pass@example.com/path?token=" + testToken + " Authorization: Bearer abc123")
	a.mu.Unlock()
	msg, _ := a.status()["error"].(string)
	if msg == "" {
		t.Fatal("missing status error")
	}
	for _, leak := range []string{"user:pass", "abc123", testToken} {
		if strings.Contains(msg, leak) {
			t.Fatalf("status error leaked %q: %q", leak, msg)
		}
	}
}

func TestUpdateDraftNotesStayLosslessWhileDisplayIsRedacted(t *testing.T) {
	var received string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/update/doc-1/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		received = string(body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	notes := "keep\n\u200braw " + testToken + " Authorization: Bearer abc123"
	raw, _ := json.Marshal(map[string]any{"id": "doc-1", "notes": notes})
	if _, err := a.doAction(t.Context(), "lossless-1", "readwise_update", raw); err != nil {
		t.Fatal(err)
	}
	var receivedPatch struct {
		Notes string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(received), &receivedPatch); err != nil {
		t.Fatalf("update patch is not valid JSON: %v (%s)", err, received)
	}
	if receivedPatch.Notes != notes {
		t.Fatalf("update patch changed the draft notes: got %q want %q", receivedPatch.Notes, notes)
	}
	display := redactSecrets(notes, testToken)
	for _, leak := range []string{testToken, "abc123"} {
		if strings.Contains(display, leak) {
			t.Fatalf("display leaked %q in %q", leak, display)
		}
	}
	summary, err := describeActionWithToken("readwise_update", raw, testToken)
	if err != nil {
		t.Fatal(err)
	}
	summaryText := fmt.Sprint(summary["summary"])
	for _, leak := range []string{testToken, "abc123"} {
		if strings.Contains(summaryText, leak) {
			t.Fatalf("confirmation summary leaked %q: %q", leak, summaryText)
		}
	}
}

func TestCredentialURLsOmittedFromOutputAndLinks(t *testing.T) {
	token := testToken
	doc := document{ID: "doc-1", Title: "Article", SourceURL: "https://user:pass@example.com/private?token=" + token}
	out := formatDocumentWithToken(doc, token)
	for _, leak := range []string{"user:pass", "example.com/private", token} {
		if strings.Contains(out, leak) {
			t.Fatalf("formatted document leaked %q: %q", leak, out)
		}
	}
	untitled := documentTitleFor(document{ID: "doc-2", SourceURL: "https://user:pass@example.com/x"}, token)
	if untitled != "doc-2" {
		t.Fatalf("credential URL became title: %q", untitled)
	}
	for _, raw := range []string{"https://user:pass@example.com/a", "https://example.com/a?token=" + token, "http://example.com/a"} {
		v, err := detailViewWithToken(uiRequestFor("en", 6), pageState{Mode: "detail", DocumentID: "doc-1"}, document{ID: "doc-1", Title: "T", SourceURL: raw, HTMLContent: "<p>Body</p>"}, nil, token)
		if err != nil {
			t.Fatal(err)
		}
		if c := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink }); c != nil {
			t.Fatalf("link rendered for %q: %+v", raw, c)
		}
	}
	md := buildMarkdownExport(document{ID: "doc-1", Title: "T", SourceURL: "https://user:pass@example.com/a"}, nil, textsFor("en"), token)
	if strings.Contains(md.Text, "user:pass") || strings.Contains(md.Text, "example.com/a") {
		t.Fatalf("markdown export rendered credential URL: %q", md.Text)
	}
}

func TestSafeHTTPSURLRules(t *testing.T) {
	good := []struct{ in, want string }{
		{"https://example.com/new", "https://example.com/new"},
		{"HTTPS://example.com/a?b=1", "https://example.com/a?b=1"},
		{"https://medium.com/@alice/post", "https://medium.com/@alice/post"},
	}
	for _, tc := range good {
		got, ok := safeHTTPSURL(tc.in, testToken)
		if !ok || got != tc.want {
			t.Fatalf("safeHTTPSURL(%q) = %q, %v; want %q", tc.in, got, ok, tc.want)
		}
	}
	bad := []string{
		"", "http://example.com/a", "https://user:pass@example.com/a", "https://example.com/a?token=" + testToken,
		"https://example.com/a b", "https://example.com/\u202ea", "https://example.com/\u200ba",
		"https://example.com/\ufeffa", "https://example.com/\ufe0fa", "https://example.com:99999/a",
		"https://./a", "javascript:alert(1)", "https://example.com\\@evil.test",
	}
	for _, raw := range bad {
		if got, ok := safeHTTPSURL(raw, testToken); ok {
			t.Fatalf("safeHTTPSURL(%q) accepted %q", raw, got)
		}
	}
	if got, ok := safeDisplayURL("http://example.com/old", testToken); !ok || got != "http://example.com/old" {
		t.Fatalf("safeDisplayURL rejected safe http URL: %q %v", got, ok)
	}
	if _, ok := safeDisplayURL("http://user:pass@example.com/old", testToken); ok {
		t.Fatal("safeDisplayURL accepted credentials")
	}
}

func TestReadwiseToolsRedactDisplayAndRejectSecretQueries(t *testing.T) {
	doc := document{
		ID:              "doc-1",
		Title:           "Article " + testToken + " Authorization: Bearer abc123",
		Author:          "Author " + testToken,
		SiteName:        "Site Bearer abc123",
		Notes:           "note " + testToken,
		SourceURL:       "https://user:pass@example.com/private?token=" + testToken,
		HTMLContent:     "<article><p>Body " + testToken + " Authorization: Bearer abc123</p></article>",
		ReadingProgress: 0.5,
	}
	hs := []document{{ID: "h-" + testToken, ParentID: "doc-1", Content: "quote " + testToken, Notes: "note Bearer abc123"}}
	f := newReaderFixture(t, map[string]listPage{"": {Count: 1, Results: []document{doc}}}, map[string]document{"doc-1": doc}, map[string][]document{"doc-1": hs})
	a := f.app()

	list, err := a.callTool(t.Context(), "readwise_documents", json.RawMessage(`{"query":"Article"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, "abc123", "user:pass", "example.com/private"} {
		if strings.Contains(list, leak) {
			t.Fatalf("readwise_documents leaked %q:\n%s", leak, list)
		}
	}
	if !strings.Contains(list, "[REDACTED]") {
		t.Fatalf("readwise_documents missing redaction marker:\n%s", list)
	}
	if _, err := a.callTool(t.Context(), "readwise_documents", json.RawMessage(`{"query":"`+testToken+`"}`)); err == nil {
		t.Fatal("readwise_documents accepted a query containing the token")
	}
	cleaned, err := a.callTool(t.Context(), "readwise_documents", json.RawMessage(`{"query":"Art\u202eicle\u200b"}`))
	if err != nil || !strings.Contains(cleaned, "ID: doc-1") {
		t.Fatalf("readwise_documents did not clean control/BiDi query: %v %q", err, cleaned)
	}

	read, err := a.callTool(t.Context(), "readwise_read", json.RawMessage(`{"id":"doc-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, "abc123", "user:pass", "example.com/private"} {
		if strings.Contains(read, leak) {
			t.Fatalf("readwise_read leaked %q:\n%s", leak, read)
		}
	}
	if !strings.Contains(read, "Body [REDACTED]") || !strings.Contains(read, "quote [REDACTED]") {
		t.Fatalf("readwise_read missing redacted content:\n%s", read)
	}
}

func TestSecretDocumentIDFallbackAndActionResponsesRedacted(t *testing.T) {
	secretID := "doc-" + testToken
	item := document{ID: secretID, SourceURL: "https://user:pass@example.com/x"}
	if title := documentTitleFor(item, testToken); strings.Contains(title, testToken) || title != "doc-[REDACTED]" {
		t.Fatalf("documentTitleFor secret ID fallback = %q", title)
	}
	formatted := formatDocumentWithToken(item, testToken)
	if strings.Contains(formatted, testToken) {
		t.Fatalf("formatDocumentWithToken leaked secret ID: %q", formatted)
	}
	md := buildMarkdownExport(item, nil, textsFor("en"), testToken)
	if strings.Contains(md.Text, testToken) {
		t.Fatalf("markdown export leaked secret ID: %q", md.Text)
	}
	dv, err := detailViewWithToken(uiRequestFor("en", 6), pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1"}, item, nil, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(dv), testToken) {
		t.Fatalf("detail view leaked secret ID: %q", fmt.Sprint(dv))
	}

	summary, err := describeActionWithToken("readwise_save", json.RawMessage(`{"url":"https://example.com/a?token=`+testToken+`"}`), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(summary["summary"]), testToken) {
		t.Fatalf("save confirmation summary leaked token: %v", summary)
	}

	var receivedPatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/save/":
			_, _ = w.Write([]byte(`{"id":"saved-` + testToken + `"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/update/doc-1/":
			body, _ := io.ReadAll(r.Body)
			receivedPatch = string(body)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	out, err := a.doAction(t.Context(), "secret-save-id", "readwise_save", []byte(`{"url":"https://example.com/a"}`))
	if err != nil {
		t.Fatal(err)
	}
	if text := out["text"].(string); strings.Contains(text, testToken) {
		t.Fatalf("save response leaked secret ID: %q", text)
	}
	rawNotes, _ := json.Marshal(map[string]any{"id": "doc-1", "notes": "note " + testToken})
	if _, err := a.doAction(t.Context(), "secret-update-id", "readwise_update", rawNotes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(receivedPatch, testToken) {
		t.Fatalf("update draft patch lost raw notes: %s", receivedPatch)
	}
	for _, raw := range []string{"https://example.com/\u200ba", "https://example.com/\ufe0fa", "https://example.com/\ufeffa"} {
		if _, err := validHTTPURL(raw); err == nil {
			t.Fatalf("validHTTPURL accepted invisible format character: %q", raw)
		}
	}
}

func TestClipRunesBytesAndDigestOutputLimits(t *testing.T) {
	if got := clipRunesBytes("héllo", 3, 100); got != "hél" {
		t.Fatalf("clipRunesBytes rune limit = %q", got)
	}
	if got := clipRunesBytes("héllo", 100, 3); got != "hé" {
		t.Fatalf("clipRunesBytes byte limit = %q", got)
	}
	noticeRunes := utf8.RuneCountInString(digestTruncatedNote)
	noticeBytes := len(digestTruncatedNote)
	// Rune-bound exact reservation: prefix is exactly limit minus the notice.
	text := strings.Repeat("x", 1000)
	got := clipDigestOutput(text, 200, 2000)
	if utf8.RuneCountInString(got) != 200 || len(got) != 200 {
		t.Fatalf("clipDigestOutput rune boundary = %d runes %d bytes, want 200", utf8.RuneCountInString(got), len(got))
	}
	if got != strings.Repeat("x", 200-noticeRunes)+digestTruncatedNote {
		t.Fatalf("clipDigestOutput reserved the wrong rune space")
	}
	// Byte-bound exact reservation with ASCII.
	got = clipDigestOutput(text, 2000, 200)
	if len(got) != 200 || utf8.RuneCountInString(got) > 2000 {
		t.Fatalf("clipDigestOutput byte boundary = %d bytes", len(got))
	}
	if got != strings.Repeat("x", 200-noticeBytes)+digestTruncatedNote {
		t.Fatalf("clipDigestOutput reserved the wrong byte space")
	}
	// Multibyte text where bytes bind before runes.
	han := strings.Repeat("阅", 100) // 300 bytes, 100 runes
	got = clipDigestOutput(han, 2000, 200)
	if len(got) > 200 || utf8.RuneCountInString(got) > 2000 {
		t.Fatalf("clipDigestOutput multibyte exceeded limits: %d bytes %d runes", len(got), utf8.RuneCountInString(got))
	}
	if !strings.HasSuffix(got, digestTruncatedNote) || !utf8.ValidString(got) {
		t.Fatalf("clipDigestOutput multibyte output invalid")
	}
	prefix := strings.TrimSuffix(got, digestTruncatedNote)
	if len(prefix) > 200-noticeBytes || len(prefix)+3 <= 200-noticeBytes {
		t.Fatalf("clipDigestOutput multibyte prefix not maximal whole rune: %d bytes", len(prefix))
	}
	if got := clipDigestOutput("short", 200, 200); got != "short" {
		t.Fatalf("clipDigestOutput changed short text: %q", got)
	}
	// Exact limit text is not truncated.
	exact := strings.Repeat("x", 200)
	if got := clipDigestOutput(exact, 200, 2000); got != exact {
		t.Fatalf("clipDigestOutput truncated exact-limit text")
	}
}
