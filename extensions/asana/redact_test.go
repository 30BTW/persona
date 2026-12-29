package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMain(m *testing.M) {
	for _, key := range proxyEnvVars {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range proxyEnvVars {
		t.Setenv(key, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-asana-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitVariation := token[:6] + "\ufe0f" + token[6:]
	splitSuppVariation := token[:6] + "\U000E0100" + token[6:]
	splitCGJ := token[:5] + "\u034f" + token[5:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":       "Title " + splitZero,
		"bidi override":    "Title " + splitBidi,
		"control char":     "Title " + splitControl,
		"zwj":              "Title " + splitJoin,
		"variation":        "Title " + splitVariation,
		"supp variation":   "Title " + splitSuppVariation,
		"cgj split":        "Title " + splitCGJ,
		"url userinfo":     "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@asana.example/api\" failed",
		"auth header":      "Authorization: Bearer " + splitBidi,
		"proxy header":     "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":          "X-API-Key: " + splitControl,
		"auth token":       "X-Auth-Token: " + splitVariation,
		"proxy env":        "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"key value":        "access_token=" + splitZero + "&ok=1",
		"newline split":    "Title " + splitNewline,
		"space split":      "Title " + splitSpace,
		"percent encoded":  "q=" + url.QueryEscape(token),
		"url split secret": "https://u:" + splitVariation + "@asana.example/x",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecrets(input, token)
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("missing redaction marker: %q", out)
			}
			for _, leaked := range []string{
				token, splitZero, splitBidi, splitControl, splitJoin, splitVariation, splitSuppVariation, splitCGJ,
				splitNewline, splitSpace, "proxypass", "proxyuser", "user:" + token, "secret", "cHJveHk6cGFzcw==",
			} {
				if leaked != "" && strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d", "\ufe0f", "\U000E0100", "\u034f"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-asana-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	out := redactSecretsMultiline("first "+split+"\nsecond https://user:pass@example.com/x\nthird "+token, token)
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("line breaks changed: %q", out)
	}
	for _, leaked := range []string{token, split, "user:pass", "user:pass@example.com"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("leaked %q in %q", leaked, out)
		}
	}
	if strings.Contains(out, "\u200b") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("unexpected multiline redaction: %q", out)
	}
	splitNewline := token[:6] + "\n" + token[6:]
	crossLine := redactSecretsMultiline("first "+splitNewline+"\nsecond line", token)
	if strings.Contains(crossLine, token) || strings.Contains(crossLine, token[:6]) || strings.Contains(crossLine, token[6:]) || !strings.Contains(crossLine, "[REDACTED]") {
		t.Fatalf("cross-line secret leaked: %q", crossLine)
	}
	if strings.Count(crossLine, "\n") != 2 {
		t.Fatalf("cross-line redaction did not preserve line breaks: %q", crossLine)
	}
	if normal := redactSecrets("hello world", token); normal != "hello world" {
		t.Fatalf("normal text changed: %q", normal)
	}
	if normal := redactSecretsMultiline("first line\nsecond line", token); normal != "first line\nsecond line" {
		t.Fatalf("normal multiline changed: %q", normal)
	}
}

func TestCleanTextRemovesInvisibleCharacters(t *testing.T) {
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg\ufe0fh\U000E0100i")
	if inline != "abcd e fghi" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("a\r\nb\u200b\nc\u202ed\te\x00f\ufe0f")
	if multiline != "a\nb\ncd ef" {
		t.Fatalf("cleanMultilineText = %q", multiline)
	}
	invalid := cleanInlineText(string([]byte{'a', 0xff, 'b'}))
	if invalid != "ab" {
		t.Fatalf("invalid UTF-8 was not repaired: %q", invalid)
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-asana-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	raw := errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	err := sanitizeTransportError(context.Background(), raw, token)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
	}
	if !errors.Is(err, raw) {
		t.Fatalf("error chain lost the underlying transport error: %v", err)
	}
	for _, leaked := range []string{token, split, "secretpass", "user:secretpass", "proxyuser", "proxypass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	if strings.Contains(err.Error(), "\u200b") {
		t.Fatalf("transport error kept invisible character: %q", err.Error())
	}
	deadline := sanitizeTransportError(context.Background(), context.DeadlineExceeded, token)
	if !errors.Is(deadline, errUnavailable) || !errors.Is(deadline, context.DeadlineExceeded) {
		t.Fatalf("deadline chain lost: %v", deadline)
	}
	wrappedDeadline := fmt.Errorf("proxy failed for %s: %w", "http://user:secretpass@proxy.example", context.DeadlineExceeded)
	chained := sanitizeTransportError(context.Background(), wrappedDeadline, token)
	if !errors.Is(chained, errUnavailable) || !errors.Is(chained, context.DeadlineExceeded) || !errors.Is(chained, wrappedDeadline) {
		t.Fatalf("wrapped deadline chain lost: %v", chained)
	}
	if strings.Contains(chained.Error(), "secretpass") || strings.Contains(chained.Error(), "user:secretpass") {
		t.Fatalf("wrapped deadline error leaked credentials: %v", chained)
	}
	canceled := sanitizeTransportError(context.Background(), context.Canceled, token)
	if !errors.Is(canceled, errUnavailable) || !errors.Is(canceled, context.Canceled) {
		t.Fatalf("canceled chain lost: %v", canceled)
	}
	a := newApp()
	cl := newClient("https://app.asana.com/api/1.0", token)
	a.install(cl, nil, nil)
	a.record(cl, fmt.Errorf("Post \"https://user:pass@asana.example/api\": Authorization: Bearer %s", split))
	statusError, _ := a.status()["error"].(string)
	for _, leaked := range []string{token, split, "user:pass"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
}

func TestRedactSecretsShortAndKeywordSecrets(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		secret string
		input  string
		want   string
	}{
		{"A", "Authorization: Bearer my-secret-99", "Authorization: [REMOVED]"},
		{"Bearer", "Authorization: Bearer my-secret-99", "Authorization: [REDACTED]"},
		{"Basic", "Basic dXNlcjpwYXNz", "[REDACTED] [REDACTED]"},
		{"http", "http://user:pass@example.com/path", "[REDACTED]://[REDACTED]@example.com/path"},
	}
	for _, tc := range cases {
		t.Run(tc.secret, func(t *testing.T) {
			out := redactSecrets(tc.input, tc.secret)
			if out != tc.want {
				t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.input, tc.secret, out, tc.want)
			}
			marker := chooseRedactionMarker(collectKnownSecrets(tc.secret))
			if strings.Contains(strings.ToLower(marker), strings.ToLower(tc.secret)) {
				t.Fatalf("marker %q contains secret %q", marker, tc.secret)
			}
		})
	}
	if out := redactSecrets("Basic setup instructions", "synthetic-asana-token-abc123"); out != "Basic setup instructions" {
		t.Fatalf("keyword prose changed: %q", out)
	}
	if out := redactSecrets("Bearer Bearer", "Bearer"); strings.Contains(out, "Bearer") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("keyword token not fully redacted: %q", out)
	}
}

func TestRedactSecretsPunctuatedSecretsAfterBearer(t *testing.T) {
	clearProxyEnv(t)
	secrets := []string{
		"abc,def",
		"abc;def",
		`abc"def`,
		"abc)def",
		"abc123,def)",
		`a,b;c"d)`,
		"secret123;tail",
	}
	for _, secret := range secrets {
		for _, scheme := range []string{"Bearer", "Basic"} {
			text := scheme + " " + secret + " next"
			out := redactSecrets(text, secret)
			if strings.Contains(out, secret) {
				t.Fatalf("%s %q leaked in %q", scheme, secret, out)
			}
			for _, fragment := range []string{"def", "tail", `"`, ")", ";"} {
				if fragment != "" && fragment != `"` && strings.Contains(out, fragment) {
					t.Fatalf("%s secret %q left suffix %q in %q", scheme, secret, fragment, out)
				}
			}
			if !strings.Contains(out, "[REDACTED]") || !strings.HasSuffix(out, " next") {
				t.Fatalf("%s secret %q output wrong: %q", scheme, secret, out)
			}
			trimmed := strings.TrimSuffix(out, " next")
			if strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, scheme), " ")) != "[REDACTED]" {
				t.Fatalf("%s secret %q left a suffix: %q", scheme, secret, out)
			}
		}
	}
}

func TestRedactSecretsPreservesOrdinaryProseAndFilenames(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-asana-token-abc123"
	samples := []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Bearer token overview",
		"Basic instructions manual",
		"Basic Report.Final.Draft",
		"Read the Authorization section carefully",
		"https://medium.com/@alice/post",
		"See https://example.com/user@example.com/path",
		"https://@host/path",
		"Link https://example.com\n@bob please check",
		"See https://example.com\nuser@example.com",
	}
	for _, sample := range samples {
		if out := redactSecretsMultiline(sample, token); out != sample {
			t.Fatalf("ordinary text changed: %q -> %q", sample, out)
		}
	}
}

func TestRedactSecretsURLUserinfoRules(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		"https://medium.com/@alice/post":                       "https://medium.com/@alice/post",
		"https://@host/path":                                   "https://@host/path",
		"https://example.com/a@b/c":                            "https://example.com/a@b/c",
		"https://user:pass@example.com/x":                      "https://[REDACTED]@example.com/x",
		"https://alice:p@ssword@proxy.example:8080/api failed": "https://[REDACTED]@proxy.example:8080/api failed",
		"socks5h://u:s3cr3t@proxy.example:1080":                "socks5h://[REDACTED]@proxy.example:1080",
	}
	for input, want := range cases {
		if out := redactSecrets(input, "unrelated-token"); out != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, out, want)
		}
	}
}

func TestRedactSecretsAuthHeaderVariants(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		input  string
		leaks  []string
		prefix string
	}{
		{"Authorization: Bearer abc123", []string{"abc123"}, "Authorization: [REDACTED]"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", []string{"dXNlcjpwYXNz"}, "Proxy-Authorization: [REDACTED]"},
		{"X-API-Key: key-123", []string{"key-123"}, "X-API-Key: [REDACTED]"},
		{"X-Auth-Token: tok-456", []string{"tok-456"}, "X-Auth-Token: [REDACTED]"},
		{`Authorization: Digest username="u", realm="r", response="abc"`, []string{"username", "realm", "response", "abc"}, "Authorization: [REDACTED]"},
		{"Authorization:\n  Bearer secret-789", []string{"secret-789"}, "Authorization:\n  [REDACTED]"},
		{"X-API-Key:\n  key-123", []string{"key-123"}, "X-API-Key:\n  [REDACTED]"},
		{"Authorization: Bearer abc123, X-API-Key: key-456", []string{"abc123", "key-456"}, "Authorization: [REDACTED]"},
		{"Authorization: Digest username=\"u\",\n  realm=\"r\", response=\"abc\"", []string{"username", "realm", "response", "abc"}, "Authorization: [REDACTED]\n[REDACTED]"},
		{"X-API-Key:\n  abcdef", []string{"abcdef"}, "X-API-Key:\n  [REDACTED]"},
		{"Authorization:\n  abcdef", []string{"abcdef"}, "Authorization:\n  [REDACTED]"},
		{"X-Auth-Token:\n  ABCDEFGHIJKLMNOP", []string{"ABCDEFGHIJKLMNOP"}, "X-Auth-Token:\n  [REDACTED]"},
		{"Authorization: Bearer\n  secret", []string{"secret"}, "Authorization: [REDACTED]\n[REDACTED]"},
		{"Authorization: Basic\n  dXNlcjpwYXNz", []string{"dXNlcjpwYXNz"}, "Authorization: [REDACTED]\n[REDACTED]"},
		{"Proxy-Authorization: Bearer\n  my-secret-pat", []string{"my-secret-pat"}, "Proxy-Authorization: [REDACTED]\n[REDACTED]"},
		{`X-Not-Authorization: Digest username="u", realm="r"`, nil, `X-Not-Authorization: Digest username="u", realm="r"`},
		{"X-Not-Authorization: dXNlcjpwYXNz", nil, "X-Not-Authorization: dXNlcjpwYXNz"},
		{"X-Not-Authorization: Bearer\n  secret", nil, "X-Not-Authorization: Bearer\n  secret"},
		{"Not-Authorization: dXNlcjpwYXNz", nil, "Not-Authorization: dXNlcjpwYXNz"},
		{"foo_Authorization: dXNlcjpwYXNz", nil, "foo_Authorization: dXNlcjpwYXNz"},
	}
	for _, tc := range cases {
		out := redactSecretsMultiline(tc.input, "unrelated-token")
		if out != tc.prefix {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", tc.input, out, tc.prefix)
		}
		for _, leak := range tc.leaks {
			if strings.Contains(out, leak) {
				t.Fatalf("header input %q leaked %q in %q", tc.input, leak, out)
			}
		}
	}
	if out := redactSecretsMultiline("Authorization: Bearer abc\nnote: keep", "unrelated-token"); out != "Authorization: [REDACTED]\nnote: keep" {
		t.Fatalf("bearer value swallowed unindented next line: %q", out)
	}
}

func TestRedactSecretsPercentEncodedHexCaseInsensitive(t *testing.T) {
	clearProxyEnv(t)
	token := "©/?"
	upper := url.QueryEscape(token)
	lower := strings.ToLower(upper)
	mixed := strings.ToLower(upper[:2]) + upper[2:4] + strings.ToLower(upper[4:6]) + upper[6:]
	for _, encoded := range []string{upper, lower, mixed} {
		out := redactSecrets("token="+encoded, token)
		if strings.Contains(out, encoded) || strings.Contains(strings.ToLower(out), strings.ToLower(upper)) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded token %q leaked: %q", encoded, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://u:ab%2Fcd@proxy.example:8080")
	for _, encoded := range []string{"ab%2Fcd", "ab%2fcd"} {
		out := redactSecrets("proxy auth failed for "+encoded, token)
		if strings.Contains(strings.ToLower(out), "ab%2fcd") || strings.Contains(out, "ab/cd") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded proxy password %q leaked: %q", encoded, out)
		}
	}
}

func TestRedactSecretsMarkerSafeAndIdempotent(t *testing.T) {
	clearProxyEnv(t)
	for _, secrets := range [][]string{
		{"REDACTED"},
		{"A"},
		{"REMOVED"},
		{"*"},
		{"…"},
		{"["},
		{"red"},
		{"ACTED"},
	} {
		marker := chooseRedactionMarker(secrets)
		for _, s := range secrets {
			if strings.Contains(strings.ToLower(marker), strings.ToLower(s)) {
				t.Fatalf("chooseRedactionMarker(%v) = %q contains secret %q", secrets, marker, s)
			}
		}
	}
	token := "synthetic-asana-token-abc123"
	input := "Title " + token + " https://user:pass@example.com/x Authorization: Bearer abc123"
	once := redactSecrets(input, token)
	twice := redactSecrets(once, token)
	if once != twice {
		t.Fatalf("redaction is not idempotent:\n%q\n%q", once, twice)
	}
	redactedToken := "REDACTED"
	out := redactSecrets("value "+redactedToken+" end", redactedToken)
	if strings.Contains(out, redactedToken) || !strings.Contains(out, "[REMOVED]") {
		t.Fatalf("marker for REDACTED secret wrong: %q", out)
	}
}

func TestCreateTaskFormDraftPreservedAndReviewRedacted(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeAsana(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	rawName := "Draft " + testToken
	rawNotes := "Notes with " + testToken
	create, err := a.page(t.Context(), r, pageState{Mode: "create", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DraftID: "draft-1", Name: rawName, Notes: rawNotes, DueOn: "2026-11-30"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(create); err != nil {
		t.Fatal(err)
	}
	var nameField, notesField *wire.Component
	for i := range create.Sections[0].Items {
		item := &create.Sections[0].Items[i]
		if item.Type == wire.ComponentField && item.Name == "name" {
			nameField = item
		}
		if item.Type == wire.ComponentField && item.Name == "notes" {
			notesField = item
		}
	}
	if nameField == nil || nameField.Value != rawName || notesField == nil || notesField.Value != rawNotes {
		t.Fatalf("create form draft was altered: name=%+v notes=%+v", nameField, notesField)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DraftID: "draft-1"}),
		Values: map[string]string{"name": rawName, "notes": rawNotes, "project_gid": "project-1", "due_on": "2026-11-30"},
	}})
	if err != nil || review.View == nil || wire.CheckView(review.View) != nil {
		t.Fatalf("review-create: %v %+v", err, review)
	}
	reviewText := allViewText(review.View)
	if strings.Contains(reviewText, testToken) || !strings.Contains(reviewText, "[REDACTED]") {
		t.Fatalf("review display did not redact: %s", reviewText)
	}
	var state pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: review.View.State}}).DecodeState(&state); err != nil {
		t.Fatal(err)
	}
	if state.Name != rawName || state.Notes != rawNotes {
		t.Fatalf("review state draft was altered: %+v", state)
	}
	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-create", State: review.View.State}})
	if err != nil || !confirm.Pop || len(f.creates) != 1 {
		t.Fatalf("confirm-create: %v %+v creates=%v", err, confirm, f.creates)
	}
	if f.creates[0]["name"] != rawName || f.creates[0]["notes"] != rawNotes {
		t.Fatalf("confirm sent altered draft: %v", f.creates[0])
	}
}

func TestRedactSecretsBareSchemeTokenShapes(t *testing.T) {
	clearProxyEnv(t)
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature"
	out := redactSecrets("Bearer "+jwt+" next", "unrelated-token")
	if out != "Bearer [REDACTED] next" {
		t.Fatalf("JWT after bare Bearer = %q", out)
	}
	for _, sample := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Report.Final.Draft",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Basic version.2026.01.release",
		"Bearer token overview",
		"Bearer example.domain.name",
	} {
		if got := redactSecrets(sample, "unrelated-token"); got != sample {
			t.Fatalf("ordinary text %q changed to %q", sample, got)
		}
	}
	for _, credential := range []string{
		"dXNlcjpwYXNz",
		"aBcDeFgHiJkLmN",
		"ghp_16C7e42F292c6912E7710c838347Ae178B4a",
		"abc+def=",
		"dXNlcjpwYXNz==",
		"abcdef0123456789abcdef0123456789",
		"Zx9Qw8Er7Tz6",
		"quoted-secret-99",
		"12345678901234567890",
	} {
		got := redactSecrets("Bearer "+credential+" next", "unrelated-token")
		if strings.Contains(got, credential) || got != "Bearer [REDACTED] next" {
			t.Fatalf("credential-shaped token %q not redacted: %q", credential, got)
		}
	}
}

func TestRedactSecretsDottedJWTAndDottedProse(t *testing.T) {
	clearProxyEnv(t)
	// Three-segment base64url JWTs without any digits must be redacted after a bare scheme.
	for _, jwt := range []string{
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb",
		"eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.AbCdEfGhIjKlMnOp",
		"eyJhbGciOiJub25lIn0.eyJzdWIiOiJhbGljZSJ9.AbCdEfGhIjKlMnOp",
		"eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJhbGljZSJ9.eyJhdWQiOiJhc2FuYSJ9",
	} {
		for _, scheme := range []string{"Bearer", "Basic"} {
			for _, text := range []string{scheme + " " + jwt + " next", scheme + " \"" + jwt + "\" next"} {
				out := redactSecrets(text, "unrelated-token")
				if strings.Contains(out, jwt) || strings.Contains(out, "AbCdEfGhIjKlMnOp") || strings.Contains(out, "eyJhbGci") {
					t.Fatalf("%s token %q leaked in %q", scheme, jwt, out)
				}
				if !strings.Contains(out, "[REDACTED]") || !strings.HasSuffix(out, " next") {
					t.Fatalf("%s token %q output wrong: %q", scheme, jwt, out)
				}
			}
		}
	}
	// Ordinary dotted phrases and filenames must stay intact.
	for _, sample := range []string{
		"Basic version.2026.01.release",
		"Basic Version.Release.Candidate",
		"Basic Configuration.Settings.Development",
		"Basic Report.Final.Draft",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Bearer alpha.beta.gamma",
		"Bearer example.domain.name",
		"Bearer Release.Candidate.Notes",
	} {
		if got := redactSecrets(sample, "unrelated-token"); got != sample {
			t.Fatalf("ordinary dotted text %q changed to %q", sample, got)
		}
	}
	// A single non-base64url or short segment keeps the value out of the JWT rule.
	for _, token := range []string{
		"Configuration.Settings.Development",
		"Short.AbcDefGhIjKlMnOp.QrStUvWxYzAbCdEf",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.Shortword",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb.Extra",
	} {
		if looksLikeCredentialToken(token) {
			t.Fatalf("dotted prose token %q matched the credential heuristic", token)
		}
	}
	if !looksLikeCredentialToken("AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb") {
		t.Fatal("no-digit base64url JWT did not match the credential heuristic")
	}
}

func TestSecretVariantsCoverCleanedAndPercentEncodedForms(t *testing.T) {
	clearProxyEnv(t)
	set := map[string]struct{}{}
	addSecretVariants(set, "sec\u200bret token")
	for _, want := range []string{"secret+token", "secret%20token", "sec%E2%80%8Bret+token"} {
		if _, ok := set[want]; !ok {
			t.Fatalf("addSecretVariants missed %q: %v", want, set)
		}
	}
	if got := redactSecrets("x secret+token y", "sec\u200bret token"); got != "x [REDACTED] y" {
		t.Fatalf("cleaned percent-encoded variant leaked: %q", got)
	}
	multi := map[string]struct{}{}
	addSecretVariants(multi, "alpha\u2028beta")
	if _, ok := multi["alpha%0Abeta"]; !ok {
		t.Fatalf("addSecretVariants missed multiline percent-encoded variant: %v", multi)
	}
	if got := redactSecrets("x alpha%0Abeta y", "alpha\u2028beta"); got != "x [REDACTED] y" {
		t.Fatalf("multiline percent-encoded variant leaked: %q", got)
	}
}

func TestProxyCredentialVariantsRespectLengthThreshold(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pa\u200bss@proxy.example:8080")
	secrets := map[string]bool{}
	for _, s := range collectKnownSecrets("unrelated-token") {
		secrets[s] = true
	}
	if secrets["pass"] || secrets["pa\u200bss"] {
		t.Fatalf("short cleaned proxy variant was registered: %v", secrets)
	}
	if got := redactSecrets("please pass this along", "unrelated-token"); got != "please pass this along" {
		t.Fatalf("short cleaned proxy variant mis-redacted prose: %q", got)
	}
	if got := redactSecrets("proxy failed for u:pass", "unrelated-token"); got != "proxy failed for [REDACTED]" {
		t.Fatalf("long proxy auth pair was not redacted: %q", got)
	}

	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pa\u200bss1@proxy.example:8080")
	secrets = map[string]bool{}
	for _, s := range collectKnownSecrets("unrelated-token") {
		secrets[s] = true
	}
	if !secrets["pass1"] {
		t.Fatalf("long cleaned proxy variant was not registered: %v", secrets)
	}
	if got := redactSecrets("proxy failed for pass1", "unrelated-token"); got != "proxy failed for [REDACTED]" {
		t.Fatalf("long cleaned proxy variant leaked: %q", got)
	}
	if got := redactSecrets("please pass this along", "unrelated-token"); got != "please pass this along" {
		t.Fatalf("long proxy variant mis-redacted prose: %q", got)
	}
}

func TestToolOutputsRedactSplitSecretsAndCredentialLinks(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := task{
		GID:          "task-1",
		Name:         "Task " + splitZero,
		Notes:        "Notes " + splitBidi + " https://user:secretpass@asana.example/x",
		DueOn:        "2026-12-31",
		PermalinkURL: "https://user:secretpass@app.asana.com/0/1/task-1",
		Projects:     []resource{{GID: "project-1", Name: "Project " + splitZero}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/workspaces":
			_ = json.NewEncoder(w).Encode(page[workspace]{Data: []workspace{{GID: "workspace-1", Name: "WS " + splitZero}}})
		case "/projects":
			_ = json.NewEncoder(w).Encode(page[resource]{Data: []resource{{GID: "project-1", Name: "Project " + splitZero}}})
		case "/tasks":
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
				return
			}
			_ = json.NewEncoder(w).Encode(page[task]{Data: []task{item}})
		case "/tasks/task-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
	for _, tc := range []struct {
		tool string
		raw  string
	}{
		{"asana_workspaces", `{}`},
		{"asana_projects", `{"workspace_gid":"workspace-1"}`},
		{"asana_tasks", `{"workspace_gid":"workspace-1"}`},
		{"asana_task", `{"task_gid":"task-1"}`},
	} {
		out, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%s missing redaction marker: %s", tc.tool, out)
		}
		for _, leaked := range []string{token, splitZero, splitBidi, "secretpass", "user:secretpass", "\u200b", "\u202e"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("%s leaked %q: %s", tc.tool, leaked, out)
			}
		}
		if tc.tool == "asana_task" && strings.Contains(out, "app.asana.com") {
			t.Fatalf("asana_task rendered credential permalink: %s", out)
		}
	}
	raw, _ := json.Marshal(map[string]any{"workspace_gid": "workspace-1", "name": "Created " + splitZero, "notes": "Notes " + splitZero})
	out, err := a.doAction(t.Context(), "create-redact-1", "asana_create_task", raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Text, token) || strings.Contains(out.Text, splitZero) || strings.Contains(out.Text, splitBidi) || !strings.Contains(out.Text, "[REDACTED]") {
		t.Fatalf("create response not redacted: %q", out.Text)
	}
}

func TestDescribeActionRedactsSummary(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeAsana(t)
	a := f.app()
	args, _ := json.Marshal(map[string]any{
		"workspace_gid": "workspace-1",
		"name":          "Title " + testToken,
		"notes":         "https://user:secretpass@asana.example/x Authorization: Bearer secret-123",
	})
	envelope, _ := json.Marshal(map[string]any{"name": "asana_create_task", "args": json.RawMessage(args)})
	raw, err := a.connector(t.Context(), "actions.describe", envelope)
	if err != nil {
		t.Fatal(err)
	}
	desc := raw.(actionDescription)
	if !strings.Contains(desc.Summary, "[REDACTED]") {
		t.Fatalf("summary missing redaction: %s", desc.Summary)
	}
	for _, leaked := range []string{testToken, "secretpass", "user:secretpass", "secret-123"} {
		if strings.Contains(desc.Summary, leaked) {
			t.Fatalf("summary leaked %q: %s", leaked, desc.Summary)
		}
	}
	completeArgs, _ := json.Marshal(map[string]any{"task_gid": testToken})
	completeEnvelope, _ := json.Marshal(map[string]any{"name": "asana_complete_task", "args": json.RawMessage(completeArgs)})
	raw, err = a.connector(t.Context(), "actions.describe", completeEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if complete := raw.(actionDescription); strings.Contains(complete.Summary, testToken) || !strings.Contains(complete.Summary, "[REDACTED]") {
		t.Fatalf("complete summary leaked: %s", complete.Summary)
	}
	if _, err := describeAction("asana_create_task", args); err != nil {
		t.Fatalf("describeAction wrapper failed: %v", err)
	}
}

func TestOutputGIDRedaction(t *testing.T) {
	clearProxyEnv(t)
	token := "secret123"
	item := task{GID: token, Name: "\u200b", Notes: "Notes", Projects: []resource{{GID: token, Name: "Project"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/workspaces":
			_ = json.NewEncoder(w).Encode(page[workspace]{Data: []workspace{{GID: token, Name: "WS"}}})
		case "/projects":
			_ = json.NewEncoder(w).Encode(page[resource]{Data: []resource{{GID: token, Name: "Project"}}})
		case "/tasks":
			_ = json.NewEncoder(w).Encode(page[task]{Data: []task{item}})
		case "/tasks/" + token:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
	for _, tc := range []struct {
		tool string
		raw  string
	}{
		{"asana_workspaces", `{}`},
		{"asana_projects", `{"workspace_gid":"workspace-1"}`},
		{"asana_tasks", `{"workspace_gid":"workspace-1"}`},
		{"asana_task", `{"task_gid":"secret123"}`},
	} {
		out, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if strings.Contains(out, token) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%s did not redact GID: %s", tc.tool, out)
		}
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	ws, err := a.page(t.Context(), r, pageState{})
	if err != nil || wire.CheckView(ws) != nil {
		t.Fatalf("workspace page: %v", err)
	}
	if text := allViewText(ws); strings.Contains(text, token) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("workspace page did not redact GID: %s", text)
	}
	list, err := a.page(t.Context(), r, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
	if err != nil || wire.CheckView(list) != nil {
		t.Fatalf("task list page: %v", err)
	}
	if text := allViewText(list); strings.Contains(text, token) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("task list page did not redact GID fallback: %s", text)
	}
}
