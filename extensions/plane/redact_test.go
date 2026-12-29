package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func planeClearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
}

func TestPlaneRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	planeClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitVariation := token[:5] + "\ufe0f" + token[5:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":    "Title " + splitZero,
		"bidi override": "Title " + splitBidi,
		"control char":  "Title " + splitControl,
		"zwj":           "Title " + splitJoin,
		"variation":     "Title " + splitVariation,
		"url userinfo":  "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@plane.example/api/v1/user\" failed",
		"auth header":   "Authorization: Bearer " + splitBidi,
		"proxy header":  "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":       "X-API-Key: " + splitControl,
		"proxy env":     "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"newline split": "Title " + splitNewline,
		"space split":   "Title " + splitSpace,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecrets(input, token)
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("missing redaction marker: %q", out)
			}
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitJoin, splitVariation, splitNewline, splitSpace, "proxypass", "proxyuser", "user:" + token, "user:secret", "secret\npass", "cHJveHk6cGFzcw=="} {
				if strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d", "\ufe0f"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestPlaneRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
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
	if normal := redactSecrets("hello world", token); normal != "hello world" {
		t.Fatalf("normal text changed: %q", normal)
	}
	urlNewline := redactSecretsMultiline("Post \"https://user:secret\npass@plane.example/api/v1/user\" failed", token)
	if strings.Contains(urlNewline, "secret") || strings.Contains(urlNewline, "user:") || !strings.Contains(urlNewline, "[REDACTED]@plane.example") {
		t.Fatalf("cross-line URL userinfo leaked: %q", urlNewline)
	}
}

func TestPlaneCleanTextRemovesInvisibleCharacters(t *testing.T) {
	planeClearProxyEnv(t)
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg\ufe0fh")
	if inline != "abcd e fgh" {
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

func TestPlaneChooseRedactionMarkerAvoidsSecrets(t *testing.T) {
	planeClearProxyEnv(t)
	for _, secrets := range [][]string{
		{"A"},
		{"a"},
		{"Bearer"},
		{"Basic"},
		{"http"},
		{"RED"},
		{"ACT"},
		{"REDACTED"},
		{"e"},
		{"*"},
		{"█"},
	} {
		marker := chooseRedactionMarker(secrets)
		if marker == "" {
			t.Fatalf("empty marker for %v", secrets)
		}
		for _, s := range secrets {
			if strings.Contains(marker, s) || strings.Contains(strings.ToLower(marker), strings.ToLower(s)) {
				t.Fatalf("marker %q contains secret %q (secrets %v)", marker, s, secrets)
			}
		}
	}
}

func TestPlaneRedactSecretsShortAndKeywordSecretsKeepSyntax(t *testing.T) {
	planeClearProxyEnv(t)
	cases := []struct {
		name      string
		secret    string
		input     string
		multiline bool
		want      []string
		reject    []string
	}{
		{
			name:      "secret A avoids marker and keeps header syntax",
			secret:    "A",
			input:     "Authorization: Bearer tok123456789\nplain A here",
			multiline: true,
			want:      []string{"Authorization: [hidden]\nplain ", " here"},
			reject:    []string{"tok123456789", "[REDACTED]"},
		},
		{
			name:   "secret Bearer keeps auth header whole value",
			secret: "Bearer",
			input:  "Authorization: Bearer synthetic-plane-api-key",
			want:   []string{"Authorization: [REDACTED]"},
			reject: []string{"Bearer", "synthetic-plane-api-key"},
		},
		{
			name:   "secret Basic keeps proxy header whole value",
			secret: "Basic",
			input:  "Proxy-Authorization: Basic cHJveHk6cGFzcw==",
			want:   []string{"Proxy-Authorization: [REDACTED]"},
			reject: []string{"Basic", "cHJveHk6cGFzcw=="},
		},
		{
			name:   "secret http still redacts URL userinfo",
			secret: "http",
			input:  "See https://user:pass@plane.example/x now",
			want:   []string{"s://[REDACTED]@plane.example/x"},
			reject: []string{"http", "user:pass", "user:pass@plane.example"},
		},
		{
			name:   "secret with punctuation after Bearer leaves no suffix",
			secret: `ab,cd;ef"gh)ij`,
			input:  `Authorization: Bearer ab,cd;ef"gh)ij`,
			want:   []string{"Authorization: [REDACTED]"},
			reject: []string{"ab,cd", "gh)ij", "ij"},
		},
		{
			name:   "short punctuation secret after Bearer is fully removed",
			secret: "a,b",
			input:  "Bearer a,b tail",
			want:   []string{"Bearer [REDACTED] tail"},
			reject: []string{"a,b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.input, tc.secret)
			if tc.multiline {
				out = redactSecretsMultiline(tc.input, tc.secret)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q in %q", want, out)
				}
			}
			for _, bad := range tc.reject {
				if strings.Contains(out, bad) {
					t.Fatalf("leaked %q in %q", bad, out)
				}
			}
		})
	}
}

func TestPlaneRedactSecretsMergesOverlappingSpansOnce(t *testing.T) {
	planeClearProxyEnv(t)
	cases := []struct {
		text, token, want string
	}{
		{"Bearer abc123456789", "abc123456789", "Bearer [REDACTED]"},
		{"https://user:pass@plane.example/x", "user:pass", "https://[REDACTED]@plane.example/x"},
		{"https://user:pass@plane.example/x", "pass@plane.example", "https://[REDACTED]/x"},
		{"Authorization: Bearer tok123456789", "tok123456789", "Authorization: [REDACTED]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
		if got := redactSecretPatterns(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecretPatterns(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
	}
}

func TestPlaneRedactSecretsPreservesOrdinaryProseAndURLPaths(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-plane-api-key"
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Guide.md",
		"Basic README.md",
		"Bearer token authentication",
		"Bearer is a scheme",
		"https://medium.com/@alice/post",
		"See https://medium.com/@alice/post for details",
		"https://@example.com/empty",
	} {
		if got := redactSecrets(text, token); got != text {
			t.Fatalf("ordinary text changed: %q -> %q", text, got)
		}
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("ordinary multiline text changed: %q -> %q", text, got)
		}
	}
	for _, text := range []string{
		"Link https://example.com\n@bob please check",
		"See https://plane.example\nuser@example.com",
	} {
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("ordinary multiline text changed: %q -> %q", text, got)
		}
	}
}

func TestPlaneRedactSecretsBareBearerBasicCredentialShapes(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-plane-api-key"
	redacted := []string{
		"Bearer " + token,
		"Basic cHJveHk6cGFzcw==",
		"Basic dXNlcjpwYXNz",
		"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig",
		"Bearer 123456",
		`Basic "cHJveHk6cGFzcw=="`,
		"Bearer abc123456789 tail",
	}
	for _, text := range redacted {
		out := redactSecrets(text, token)
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("bare credential not redacted: %q -> %q", text, out)
		}
		for _, part := range []string{token, "cHJveHk6cGFzcw==", "dXNlcjpwYXNz", "eyJhbGciOiJIUzI1NiJ9", "123456", "abc123456789"} {
			if strings.Contains(out, part) {
				t.Fatalf("bare credential leaked %q: %q -> %q", part, text, out)
			}
		}
	}
	if out := redactSecrets("Bearer abc123456789 tail", token); out != "Bearer [REDACTED] tail" {
		t.Fatalf("bare token swallowed the line: %q", out)
	}
}

func TestPlaneRedactSecretsAuthHeadersSameLineAndAcrossLines(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-plane-api-key"
	cases := map[string]string{
		"X-API-Key: secretvalue":                                    "X-API-Key: [REDACTED]",
		"X-Auth-Token: secretvalue":                                 "X-Auth-Token: [REDACTED]",
		"Authorization: Bearer secretvalue":                         "Authorization: [REDACTED]",
		"Authorization: Basic cHJveHk6cGFzcw==":                     "Authorization: [REDACTED]",
		"Authorization: Digest username=\"a\", realm=\"b\"":         "Authorization: [REDACTED]",
		"Authorization: Negotiate YIIHbgYGKwYBBQUCoIIH":             "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic cHJveHk6cGFzcw==":               "Proxy-Authorization: [REDACTED]",
		"Authorization: Bearer secretvalue\nnext line":              "Authorization: [REDACTED]\nnext line",
		"X-API-Key:\nsecretvalue":                                   "X-API-Key:\n[REDACTED]",
		"Authorization: Bearer\nsecretvalue":                        "Authorization: [REDACTED]",
		"Authorization: Digest username=\"a\",\n  nonce=\"secret\"": "Authorization: [REDACTED]",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPlaneRedactSecretsURLUserinfoRules(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-plane-api-key"
	cases := map[string]string{
		"https://user:pass@plane.example/x":       "https://[REDACTED]@plane.example/x",
		"https://user@plane.example/x":            "https://[REDACTED]@plane.example/x",
		"https://:pass@plane.example/x":           "https://[REDACTED]@plane.example/x",
		"https://@plane.example/x":                "https://@plane.example/x",
		"https://medium.com/@alice/post":          "https://medium.com/@alice/post",
		"https://plane.example?email=a@b.example": "https://plane.example?email=a@b.example",
		"https://plane.example#a@b":               "https://plane.example#a@b",
		"https://plane.example/a/b@c":             "https://plane.example/a/b@c",
	}
	for input, want := range cases {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPlaneRedactSecretsQuotedProxyBackslashAndShortCredentials(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	t.Setenv("HTTPS_PROXY", `http://user:pa\ss@proxy.example:8080`)
	quoted := `parse "http://user:pa\\ss@proxy.example:8080": proxyconnect failed for pa\\ss`
	out := redactSecrets(quoted, token)
	for _, leaked := range []string{`pa\ss`, `pa\\ss`, "user:pa", "user:pa\\ss"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("quoted proxy error leaked %q: %q", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]@proxy.example:8080") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("quoted proxy error not redacted: %q", out)
	}

	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	short := redactSecrets("proxy authentication failed for pw and http://u:pw@proxy.example:8080", token)
	if !strings.Contains(short, "for pw and") || !strings.Contains(short, "http://[REDACTED]@proxy.example:8080") {
		t.Fatalf("short proxy password handling wrong: %q", short)
	}
	if normal := redactSecrets("pword http://example.com/path", token); normal != "pword http://example.com/path" {
		t.Fatalf("short secret corrupted normal text: %q", normal)
	}
	if normal := redactSecrets("a b c", "abc"); normal != "a b c" {
		t.Fatalf("short token matched across spaces: %q", normal)
	}
	if replaced := redactSecrets("token abc here", "abc"); replaced != "token [REDACTED] here" {
		t.Fatalf("short token at boundaries not replaced: %q", replaced)
	}
	if normal := redactSecrets("xabcx", "abc"); normal != "xabcx" {
		t.Fatalf("short token matched inside a word: %q", normal)
	}
}

func TestPlaneRedactSecretsDoesNotCorruptRedactionMarker(t *testing.T) {
	planeClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:EDACT@proxy.example:8080")
	out := redactSecrets("longsecret-token", "longsecret-token")
	if strings.Contains(out, "longsecret-token") || strings.Contains(out, "EDACT") || strings.Contains(out, "RED[") {
		t.Fatalf("secret corrupted or leaked through marker: %q", out)
	}
	if out != chooseRedactionMarker(knownSecrets("longsecret-token")) {
		t.Fatalf("unexpected marker: %q", out)
	}
}

func TestPlaneRedactSecretsPercentEncodedHexCaseInsensitive(t *testing.T) {
	planeClearProxyEnv(t)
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

func TestPlaneSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	planeClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	raw := errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	err := sanitizeTransportError(context.Background(), raw, token)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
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
	canceled := sanitizeTransportError(context.Background(), context.Canceled, token)
	if !errors.Is(canceled, errUnavailable) || !errors.Is(canceled, context.Canceled) {
		t.Fatalf("canceled chain lost: %v", canceled)
	}
	a := newApp()
	a.record(0, errors.New("Post \"https://user:pass@plane.example/api/v1/user\": Authorization: Bearer "+split))
	statusError, _ := a.status()["error"].(string)
	for _, leaked := range []string{token, split, "user:pass"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
}

func TestPlaneRedactSecretsStripsANSISequencesAndQuotedHeaders(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	if got := redactSecrets("Safe\x1b[31mRed\u202eText", token); got != "SafeRedText" {
		t.Fatalf("ANSI sequence not stripped cleanly: %q", got)
	}
	if got := redactSecretsMultiline("Line1 \x1b]8;;https://x\x07link\x1b]8;;\x07\nLine2", token); got != "Line1 link\nLine2" {
		t.Fatalf("OSC ANSI sequence not stripped cleanly: %q", got)
	}
	cases := map[string]string{
		`{"Authorization":"Bearer ` + token + `"}`: `{"Authorization":[REDACTED]`,
		`"X-API-Key": "secretvalue"`:               `"X-API-Key": [REDACTED]`,
		`Bearer "` + token + `" tail`:              `Bearer [REDACTED] tail`,
		"Bearer '" + token + "' tail":              "Bearer [REDACTED] tail",
	}
	for input, want := range cases {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPlaneRedactBareAndURLCrossLineRules(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	for _, text := range []string{
		"Please use Bearer\nAbCdEfGh12345678",
		"See https://example.com:443\n@bob please check",
		"https://example.com\n@bob please check",
		"https://example.com\nuser@example.com",
	} {
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("cross-line false positive: %q -> %q", text, got)
		}
	}
	cases := map[string]string{
		"https://user\n:pass@host/x":       "https://[REDACTED]@host/x",
		"https://user:secret\npass@host/x": "https://[REDACTED]@host/x",
		"https://user:pass\n@host/x":       "https://[REDACTED]@host/x",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPlaneApprovalSummaryRedactsSecrets(t *testing.T) {
	planeClearProxyEnv(t)
	res, err := describeAction("plane_create_work_item", []byte(`{"project_id":"project-1","name":"Task","description":"Header Authorization: Bearer abc123456789 and https://user:pass@plane.example/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Summary, "abc123456789") || strings.Contains(res.Summary, "user:pass") || !strings.Contains(res.Summary, "[REDACTED]") {
		t.Fatalf("approval summary leaked secret: %q", res.Summary)
	}
	a := &app{client: newClient("https://api.plane.so/api/v1", testToken), workspace: "personal", receipts: newWriteStore("")}
	args, _ := json.Marshal(map[string]any{"project_id": "project-1", "name": "Task", "description": "Body " + testToken})
	envelope, _ := json.Marshal(map[string]any{"contribution": "plane", "name": "plane_create_work_item", "args": json.RawMessage(args)})
	out, err := a.connector(t.Context(), "actions.describe", envelope)
	if err != nil {
		t.Fatal(err)
	}
	desc := out.(actionDescribeResult)
	if strings.Contains(desc.Summary, testToken) || !strings.Contains(desc.Summary, "[REDACTED]") {
		t.Fatalf("connector describe leaked token: %q", desc.Summary)
	}
}

func TestPlaneRedactCombiningGraphemeJoinerAndProxyVariants(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	split := token[:5] + "\u034f" + token[5:]
	if cleaned := cleanInlineText("a\u034fb"); cleaned != "ab" {
		t.Fatalf("cleanInlineText kept U+034F: %q", cleaned)
	}
	out := redactSecrets("Title "+split, token)
	if strings.Contains(out, token) || strings.Contains(out, "\u034f") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("U+034F split secret not redacted: %q", out)
	}

	t.Setenv("HTTPS_PROXY", "http://user:p@ss@proxy.example:8080")
	for _, encoded := range []string{"user%3Ap%40ss", "user%3ap%40ss"} {
		out := redactSecrets("proxy auth "+encoded+" failed", token)
		if strings.Contains(strings.ToLower(out), strings.ToLower(encoded)) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("proxy raw userinfo variant %q leaked: %q", encoded, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://user:pa%25ss@proxy.example:8080")
	for _, encoded := range []string{"user%3Apa%25ss", "user%3apa%25ss", "pa%25ss", "pa%2Fss"} {
		text := "proxy auth " + encoded + " failed"
		out := redactSecrets(text, token)
		if encoded == "pa%2Fss" {
			if out != text {
				t.Fatalf("unexpected non-secret %q redacted: %q", encoded, out)
			}
			continue
		}
		if strings.Contains(strings.ToLower(out), strings.ToLower(encoded)) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("proxy encoded variant %q leaked: %q", encoded, out)
		}
	}
}

func TestPlaneRedactDottedCredentialsAndURLFirstLineAt(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	redacted := []string{
		"Bearer sk_live_abc12345.xyz987654",
		"Bearer Ab3dEf9h.Gh1jKl2m",
		"Basic my_live_token_abcdefgh.xyzabcdefgh",
	}
	for _, text := range redacted {
		out := redactSecrets(text, token)
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("dotted credential not redacted: %q -> %q", text, out)
		}
		for _, part := range []string{"sk_live_abc12345", "xyz987654", "Ab3dEf9h", "Gh1jKl2m", "my_live_token_abcdefgh"} {
			if strings.Contains(out, part) {
				t.Fatalf("dotted credential leaked %q: %q -> %q", part, text, out)
			}
		}
	}
	for _, text := range []string{
		"Basic guide.md",
		"Basic notes/plan.md",
		"Basic archive.tar.gz",
		"Basic documentation.tar.gz",
		"Basic my_file.name",
	} {
		if out := redactSecrets(text, token); out != text {
			t.Fatalf("ordinary filename changed: %q -> %q", text, out)
		}
	}
	crossCases := map[string]string{
		"https://user@host\nfoo@bar.com":           "https://[REDACTED]@host\nfoo@bar.com",
		"https://user:pass@host:8080\nfoo@bar.com": "https://[REDACTED]@host:8080\nfoo@bar.com",
		"https://user:secret\npass@host/x":         "https://[REDACTED]@host/x",
		"https://user\n:pass@host/x":               "https://[REDACTED]@host/x",
	}
	for input, want := range crossCases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	for _, text := range []string{
		"https://host:8080\nfoo@bar.com",
		"https://example.com\nfoo@bar.com",
	} {
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("cross-line email false positive: %q -> %q", text, got)
		}
	}
}

func TestPlaneRedactProxyCredentialsApplyFiveByteThresholdToVariants(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	t.Setenv("HTTPS_PROXY", "http://user:pa\u200bss@proxy.example:8080")
	for _, secret := range knownSecrets(token) {
		if secret == "pass" {
			t.Fatalf("de-formatted 4-byte proxy fragment registered as secret: %q", secret)
		}
	}
	out := redactSecretsMultiline("please pass the test\nproxy http://user:pa\u200bss@proxy.example:8080 failed", token)
	if !strings.Contains(out, "please pass the test") {
		t.Fatalf("ordinary prose pass was redacted: %q", out)
	}
	if strings.Contains(out, "user:pa") || strings.Contains(out, "user:pass") || !strings.Contains(out, "http://[REDACTED]@proxy.example:8080") {
		t.Fatalf("proxy URL userinfo not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	for _, secret := range knownSecrets(token) {
		if secret == "pw" || secret == "u:pw" {
			t.Fatalf("short proxy credential registered as secret: %q", secret)
		}
	}
	if out := redactSecrets("the pw variable stays plain", token); out != "the pw variable stays plain" {
		t.Fatalf("short proxy credential corrupted prose: %q", out)
	}
}

func TestPlaneRedactPureStrongSymbolTokens(t *testing.T) {
	planeClearProxyEnv(t)
	token := "synthetic-token-abc123"
	for _, tok := range []string{"===", "+++", "///", "___", "~~~", "+/=", "===="} {
		if !looksLikeCredentialToken(tok) {
			t.Fatalf("pure strong symbol token %q should be a credential", tok)
		}
		for _, prefix := range []string{"Bearer ", "Basic "} {
			text := prefix + tok + " tail"
			out := redactSecrets(text, token)
			if out != prefix+"[REDACTED] tail" {
				t.Fatalf("pure strong symbol credential %q not redacted whole: %q -> %q", tok, text, out)
			}
		}
	}
	for _, tok := range []string{"==", "++", "//", "__", "~~", "---", "...", "a=1", "setup", "guide.md", "notes/plan.md"} {
		if looksLikeCredentialToken(tok) {
			t.Fatalf("ordinary token %q should not be a credential", tok)
		}
	}
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic notes/plan.md",
		"Bearer == tail",
		"Bearer --- tail",
		"Basic ... tail",
		"Basic a=1 tail",
	} {
		if out := redactSecrets(text, token); out != text {
			t.Fatalf("ordinary prose or filename changed: %q -> %q", text, out)
		}
	}
}
