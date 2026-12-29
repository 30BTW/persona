package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCleaningRemovesInvisibleFormatsAndKeepsJoiners(t *testing.T) {
	in := "Li\u202ene\u200b1\x00\x07\u2028Line2\ufeff\u00ad"
	got := cleanMultilineText(in)
	for _, bad := range []string{"\u202e", "\u200b", "\x00", "\x07", "\ufeff", "\u00ad", "\u2028", "\u2029"} {
		if strings.Contains(got, bad) {
			t.Fatalf("cleanMultilineText kept %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "Line1") || !strings.Contains(got, "Line2") || !strings.Contains(got, "\n") {
		t.Fatalf("cleanMultilineText lost text or newlines: %q", got)
	}
	inline := cleanInlineText("a\nb\tc\u202ed\u200be")
	if strings.ContainsAny(inline, "\n\t\u202e\u200b") || !strings.Contains(inline, "a b c") {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	// ZWNJ and ZWJ are legitimate text and stay.
	joined := cleanInlineText("می\u200cخواهم \U0001F468\u200d\U0001F469")
	if !strings.Contains(joined, "\u200c") || !strings.Contains(joined, "\u200d") {
		t.Fatalf("cleanInlineText removed joiners: %q", joined)
	}
	if labelHasVisibleRune("\u200b\u202e\x00 ") || !labelHasVisibleRune("work") {
		t.Fatal("labelHasVisibleRune wrong")
	}
}

func TestNormalizeLabelFilterRejectsInvisibleEmptyAndLong(t *testing.T) {
	for _, bad := range []string{"", "   ", strings.Repeat("t", maxLabelRunes+1), "\u202e\u200e", "\u200b", "\ufeff", "\u200d", "\u200c", "\x00\t"} {
		if _, ok := normalizeLabelFilter(bad); ok {
			t.Fatalf("normalizeLabelFilter accepted %q", bad)
		}
	}
	got, ok := normalizeLabelFilter(" rea\u202eding\u200b\u0000 ")
	if !ok || got != "reading" {
		t.Fatalf("normalizeLabelFilter cleaned = %q, %v", got, ok)
	}
	if got, ok := normalizeLabelFilter(strings.Repeat("t", maxLabelRunes)); !ok || got != strings.Repeat("t", maxLabelRunes) {
		t.Fatalf("normalizeLabelFilter boundary = %d, %v", len(got), ok)
	}
}

func TestRedactSecretsCoversTokenHeadersKeyValuesAndCredentialURLs(t *testing.T) {
	clearProxyEnv(t)
	token := "secret-token-123456"
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	in := "token=" + token +
		"\nBearer " + token +
		"\nAuthorization: Bearer abcdef123456" +
		"\nproxy-authorization: Basic dXNlcjpwYXNz" +
		"\nx-api-key: keyvalue123" +
		"\npassword=hunter2" +
		"\napi_key=apivalue" +
		"\nmy_token=mytokenvalue" +
		"\npassword=\nhunter3" +
		"\nAuthor\u200bization: Bearer abcdef654321" +
		"\nBear\u200ber xyzabc12345" +
		"\npass\u200bword=supersecret456" +
		"\nsee https://user:pass@example.com/private?token=" + token + " end" +
		"\nproxyuser proxypass"
	out := redactSecrets(in, token)
	for _, leak := range []string{token, "abcdef123456", "dXNlcjpwYXNz", "keyvalue123", "hunter2", "hunter3", "apivalue", "mytokenvalue", "abcdef654321", "xyzabc12345", "supersecret456", "user:pass", "example.com", "proxyuser", "proxypass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("redactSecrets leaked %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, redactedMarker) {
		t.Fatalf("redactSecrets did not mark redactions: %s", out)
	}
	// Already redacted text stays stable on a second pass.
	if again := redactSecrets(out, token); again != out {
		t.Fatalf("redaction is not idempotent:\n%s\n%s", out, again)
	}
	// Ordinary prose with the words bearer/basic/token stays readable.
	plain := "the bearer of good news and a basic plan for tokens; Basic Authentication and Bearer GoodNews"
	if got := redactSecrets(plain, token); got != plain {
		t.Fatalf("ordinary prose changed: %q", got)
	}
}

func TestRedactSecretsClearsCredentialURLsButKeepsPlainURLs(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"https://example.com/path?q=1", "https://example.com/path?q=1"},
		{"visit http://example.com/a now", "visit http://example.com/a now"},
		{"https://user:pass@example.com/a", redactedMarker},
		{"see http://token-only@example.com:8080/x end", "see " + redactedMarker + " end"},
		{"see https://host.example/p?token=secret123 end", "see " + redactedMarker + " end"},
		{"see https://host.example/p?q=1&api_key=abc end", "see " + redactedMarker + " end"},
		{"see //user:pass@host.example/a end", "see " + redactedMarker + " end"},
		{"see https://user:pass\\@host.example/x end", "see " + redactedMarker + " end"},
		{"https://medium.com/@alice/post", "https://medium.com/@alice/post"},
		{"https://www.npmjs.com/package/@scope/pkg", "https://www.npmjs.com/package/@scope/pkg"},
		{"https://example.com/path?email=a@b.com", "https://example.com/path?email=a@b.com"},
		{"path //not-a-url/a", "path //not-a-url/a"},
		{"https://example.com/a?q=1&b=2", "https://example.com/a?q=1&b=2"},
	} {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactSecretsReassemblesSplitSecretsBeforeRedaction(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-todoist-token"
	split := "syn" + "\u200b" + "thetic-todo" + "\u202e" + "ist-token"
	if got := redactSecrets(split, token); got != redactedMarker {
		t.Fatalf("redactSecrets(split) = %q, want %q", got, redactedMarker)
	}
	c := newClient("https://api.todoist.com", token)
	if got := c.redact("Task " + split); got != "Task "+redactedMarker {
		t.Fatalf("client.redact(split) = %q", got)
	}
	// A task description split the same way is also redacted through the outline tool.
	a, _ := outlineApp(t, func(call int, cursor string, w http.ResponseWriter) {
		writeOutlinePage(w, []outlineTask{{ID: "root", Project: "p", Content: "Task " + split, Priority: 1}}, "")
	})
	raw, _ := json.Marshal(map[string]any{"name": "todoist_outline", "contribution": "todoist", "args": map[string]any{"project_id": "p"}})
	result, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	text := result.(map[string]any)["text"].(string)
	if strings.Contains(text, "syn") || strings.Contains(text, "thetic") || !strings.Contains(text, redactedMarker) {
		t.Fatalf("outline output leaked split secret: %s", text)
	}
}

func TestCreateViewsRedactSecretsAndInvisibleFormats(t *testing.T) {
	token := testToken
	f := newScriptedTodoist(t, map[string][]task{"": {{ID: "t1", Content: "Task"}}}, nil)
	f.setContext([]project{{ID: "proj-1", Name: "Proj " + token[:4] + "\u200b" + token[4:]}}, nil, nil)
	a := f.app()
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", State: ext.EncodeState(pageState{Mode: "create", CreateID: "draft-1"})}})
	if err != nil {
		t.Fatal(err)
	}
	raw := viewJSON(t, v)
	if strings.Contains(raw, token) || strings.Contains(raw, "\u200b") || !strings.Contains(raw, redactedMarker) {
		t.Fatalf("create view leaked secret: %s", raw)
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", State: ext.EncodeState(pageState{Mode: "create", CreateID: "draft-1"}), Action: "submit-create", Values: map[string]string{
		"content": "Task " + token[:4] + "\u200b" + token[4:], "description": "Desc " + token, "labels": "lbl-" + token, "priority": "1", "project_id": "proj-1",
	}}}
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	sectionsRaw, err := json.Marshal(res.View.Sections)
	if err != nil {
		t.Fatal(err)
	}
	raw = string(sectionsRaw)
	if strings.Contains(raw, token) || strings.Contains(raw, "\u200b") || !strings.Contains(raw, redactedMarker) {
		t.Fatalf("review view leaked secret: %s", raw)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
}

func TestRedactSecretsCatchesJoinersTagCharsAndSplitKeywords(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-todoist-token"
	cases := []string{
		"lbl-" + token[:4] + "\u200d" + token[4:],
		"lbl-" + token[:4] + "\u200c" + token[4:],
		"lbl-" + token[:4] + "\U000E0020" + token[4:],
		"Author\u200dization: Bearer abcdef123456",
		"pass\u200bword=supersecret789",
		"api\u200c_key=apivalue789",
	}
	for _, in := range cases {
		out := redactSecrets(in, token)
		for _, leak := range []string{token[:4] + token[4:], token, "abcdef123456", "supersecret789", "apivalue789"} {
			if strings.Contains(out, leak) {
				t.Fatalf("redactSecrets(%q) leaked %q: %q", in, leak, out)
			}
		}
		if !strings.Contains(out, redactedMarker) {
			t.Fatalf("redactSecrets(%q) did not mark: %q", in, out)
		}
	}
	// Ordinary joiner text stays intact when no secret is present.
	joined := "می\u200cخواهم \U0001F468\u200d\U0001F469"
	if got := redactSecrets(joined, token); got != joined {
		t.Fatalf("redactSecrets changed legitimate joiners: %q", got)
	}
}

func TestRedactSecretsIsIdempotentWhenTokenIsSubstringOfMarker(t *testing.T) {
	clearProxyEnv(t)
	for _, token := range []string{"REDACTED", "RED", "ACT"} {
		once := redactSecrets("token "+token+" and password="+token, token)
		twice := redactSecrets(once, token)
		if once != twice {
			t.Fatalf("token %q not idempotent:\n%s\n%s", token, once, twice)
		}
		if strings.Contains(once, "[[") {
			t.Fatalf("token %q expanded markers: %q", token, once)
		}
	}
}

func TestScrubForPreservesErrorChain(t *testing.T) {
	clearProxyEnv(t)
	c := newClient("https://api.todoist.com", testToken)
	a := &app{client: c, receipts: newWriteStore("")}
	err := fmt.Errorf("%w: token %s", errUnavailable, testToken)
	got := a.scrubFor(c, err)
	if got == nil {
		t.Fatal("scrubFor returned nil")
	}
	if !errors.Is(got, errUnavailable) {
		t.Fatalf("scrubFor dropped errUnavailable chain: %v", got)
	}
	if strings.Contains(got.Error(), testToken) || !strings.Contains(strings.ToLower(got.Error()), "redacted") {
		t.Fatalf("scrubFor error = %q", got.Error())
	}
}

func TestProjectsToolRedactsSplitSecrets(t *testing.T) {
	clearProxyEnv(t)
	f := newScriptedTodoist(t, map[string][]task{"": {{ID: "t1", Content: "Task"}}}, nil)
	f.setContext(
		[]project{{ID: "proj-1", Name: "Proj " + testToken[:4] + "\u200b" + testToken[4:]}},
		[]section{{ID: "sec-1", ProjectID: "proj-1", Name: "Sec " + testToken[:4] + "\u200d" + testToken[4:]}},
		nil,
	)
	a := f.app()
	out, err := a.callTool(t.Context(), labelsUIRequest("UTC"), "todoist_projects", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, testToken[:4], testToken[4:], "\u200b", "\u200d"} {
		if strings.Contains(out, leak) {
			t.Fatalf("todoist_projects leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, redactedMarker) {
		t.Fatalf("todoist_projects did not redact:\n%s", out)
	}
}
