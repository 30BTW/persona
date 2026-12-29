package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func openprojectClearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	openprojectClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitVariation := token[:5] + "\ufe0f" + token[5:]
	splitJoiner := token[:5] + "\u034f" + token[5:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":      "Title " + splitZero,
		"bidi override":   "Title " + splitBidi,
		"control char":    "Title " + splitControl,
		"zwj":             "Title " + splitJoin,
		"variation":       "Title " + splitVariation,
		"grapheme joiner": "Title " + splitJoiner,
		"url userinfo":    "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@openproject.example/api/v3/user\" failed",
		"auth header":     "Authorization: Bearer " + splitBidi,
		"proxy header":    "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":         "X-API-Key: " + splitControl,
		"proxy env":       "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"newline split":   "Title " + splitNewline,
		"space split":     "Title " + splitSpace,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecrets(input, token)
			if !strings.Contains(out, "[redacted]") {
				t.Fatalf("missing redaction marker: %q", out)
			}
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitJoin, splitVariation, splitJoiner, splitNewline, splitSpace, "proxypass", "proxyuser", "user:" + token, "cHJveHk6cGFzcw=="} {
				if strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d", "\ufe0f", "\u034f"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	openprojectClearProxyEnv(t)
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
	if strings.Contains(out, "\u200b") || !strings.Contains(out, "[redacted]") {
		t.Fatalf("unexpected multiline redaction: %q", out)
	}
	splitNewline := token[:6] + "\n" + token[6:]
	crossLine := redactSecretsMultiline("first "+splitNewline+"\nsecond line", token)
	if strings.Contains(crossLine, token) || strings.Contains(crossLine, token[:6]) || strings.Contains(crossLine, token[6:]) || !strings.Contains(crossLine, "[redacted]") {
		t.Fatalf("cross-line secret leaked: %q", crossLine)
	}
	if normal := redactSecrets("hello world", token); normal != "hello world" {
		t.Fatalf("normal text changed: %q", normal)
	}
	urlNewline := redactSecretsMultiline("Post \"https://user:secret\npass@openproject.example/api/v3/user\" failed", token)
	if strings.Contains(urlNewline, "secret") || strings.Contains(urlNewline, "user:") || !strings.Contains(urlNewline, "[redacted]@openproject.example") {
		t.Fatalf("cross-line URL userinfo leaked: %q", urlNewline)
	}
}

func TestCleanTextRemovesInvisibleCharacters(t *testing.T) {
	openprojectClearProxyEnv(t)
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg\ufe0fh\u034fi\x1b[31mj")
	if inline != "abcd e fghij" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("a\r\nb\u200b\nc\u202ed\te\x00f\ufe0f\u034fg")
	if multiline != "a\nb\ncd efg" {
		t.Fatalf("cleanMultilineText = %q", multiline)
	}
	invalid := cleanInlineText(string([]byte{'a', 0xff, 'b'}))
	if invalid != "ab" {
		t.Fatalf("invalid UTF-8 was not repaired: %q", invalid)
	}
	if got := redactSecrets("Safe\x1b[31mRed\u202eText", "token"); got != "SafeRedText" {
		t.Fatalf("ANSI sequence not stripped cleanly: %q", got)
	}
	if got := redactSecretsMultiline("Line1 \x1b]8;;https://x\x07link\x1b]8;;\x07\nLine2", "token"); got != "Line1 link\nLine2" {
		t.Fatalf("OSC ANSI sequence not stripped cleanly: %q", got)
	}
}

func TestChooseRedactionMarkerAvoidsSecrets(t *testing.T) {
	openprojectClearProxyEnv(t)
	for _, secrets := range [][]string{
		{"A"},
		{"a"},
		{"Bearer"},
		{"Basic"},
		{"http"},
		{"RED"},
		{"ACT"},
		{"REDACTED"},
		{"redacted"},
		{"e"},
		{"*"},
		{"█"},
		{"[redacted]"},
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

func TestShortAndKeywordSecretsKeepSyntax(t *testing.T) {
	openprojectClearProxyEnv(t)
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
			want:      []string{"Authorization: [removed]\nplain ", " here"},
			reject:    []string{"tok123456789", "[redacted]"},
		},
		{
			name:   "secret Bearer keeps auth header whole value",
			secret: "Bearer",
			input:  "Authorization: Bearer synthetic-openproject-api-key",
			want:   []string{"Authorization: [redacted]"},
			reject: []string{"Bearer", "synthetic-openproject-api-key"},
		},
		{
			name:   "secret Basic keeps proxy header whole value",
			secret: "Basic",
			input:  "Proxy-Authorization: Basic cHJveHk6cGFzcw==",
			want:   []string{"Proxy-Authorization: [redacted]"},
			reject: []string{"Basic", "cHJveHk6cGFzcw=="},
		},
		{
			name:   "secret http still redacts URL userinfo",
			secret: "http",
			input:  "See https://user:pass@openproject.example/x now",
			want:   []string{"s://[redacted]@openproject.example/x"},
			reject: []string{"http", "user:pass", "user:pass@openproject.example"},
		},
		{
			name:   "secret with punctuation after Bearer leaves no suffix",
			secret: `ab,cd;ef"gh)ij`,
			input:  `Authorization: Bearer ab,cd;ef"gh)ij`,
			want:   []string{"Authorization: [redacted]"},
			reject: []string{"ab,cd", "gh)ij", "ij"},
		},
		{
			name:   "short punctuation secret after Bearer is fully removed",
			secret: "a,b",
			input:  "Bearer a,b tail",
			want:   []string{"Bearer [redacted] tail"},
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

func TestShortSecretsUseWordBoundariesAndLongSecretsCrossSeparators(t *testing.T) {
	openprojectClearProxyEnv(t)
	cases := []struct{ in, secret, want string }{
		{"A CAT A", "A", "[removed] CAT [removed]"},
		{"Authorization: Bearer A", "A", "Authorization: [removed]"},
		{"to token to", "to", "[redacted] token [redacted]"},
		{"A-B A_B CA A", "A", "[removed]-B A_B CA [removed]"},
		{"CAT", "A", "CAT"},
		{"token abc here", "abc", "token [redacted] here"},
		{"xabcx", "abc", "xabcx"},
		{"a b c", "abc", "a b c"},
		{"xa-a-a", "a-a", "xa-[redacted]"},
		{"xa.a.a", "a.a", "xa.[redacted]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.in, tc.secret); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.in, tc.secret, got, tc.want)
		}
	}
	got := redactSecrets("sec ret-\n token and SECRET not", "secret-token")
	if strings.Contains(got, "secret") || strings.Contains(got, "sec ret") || !strings.HasPrefix(got, "[redacted]") {
		t.Fatalf("split long secret was not redacted as one range: %q", got)
	}
	if got := redactSecrets("ab\u200bcd 1234", "abcd1234"); got != "[redacted]" {
		t.Fatalf("invisible+space split long secret output = %q", got)
	}
	if got := redactSecrets("a very long lower case secret", "verylonglowercasesecret"); !strings.Contains(got, "[redacted]") {
		t.Fatalf("long lower secret split by spaces was not redacted: %q", got)
	}
}

func TestRedactionSpansMergeOverlappingAndAdjacentOnce(t *testing.T) {
	openprojectClearProxyEnv(t)
	merged := mergeRedactionSpans([]redactSpan{{5, 5}, {3, 1}, {1, 2}, {2, 4}, {4, 4}, {6, 8}, {7, 7}})
	if len(merged) != 2 || merged[0] != (redactSpan{1, 4}) || merged[1] != (redactSpan{6, 8}) {
		t.Fatalf("merged spans = %+v, want [{1 4} {6 8}]", merged)
	}
	if got := mergeRedactionSpans([]redactSpan{{2, 2}, {5, 4}}); got != nil {
		t.Fatalf("all-empty spans = %+v, want nil", got)
	}
	cases := []struct {
		text, token, want string
	}{
		{"Bearer abc123456789", "abc123456789", "Bearer [redacted]"},
		{"https://user:pass@openproject.example/x", "user:pass", "https://[redacted]@openproject.example/x"},
		{"https://user:pass@openproject.example/x", "pass@openproject.example", "https://[redacted]/x"},
		{"Authorization: Bearer tok123456789", "tok123456789", "Authorization: [redacted]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
		if got := redactSecretPatterns(cleanInlineText(tc.text), tc.token); got != tc.want {
			t.Fatalf("redactSecretPatterns(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
	}
}

func TestRedactSecretsPreservesOrdinaryProseAndURLPaths(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-openproject-api-key"
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Guide.md",
		"Basic README.md",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Basic guide2.md",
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
		"See https://openproject.example\nuser@example.com",
		"Please use Bearer\nAbCdEfGh12345678",
		"See https://example.com:443\n@bob please check",
		"https://example.com\n@bob please check",
		"https://example.com\nuser@example.com",
	} {
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("ordinary multiline text changed: %q -> %q", text, got)
		}
	}
}

func TestBareBearerBasicCredentialShapes(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-openproject-api-key"
	redacted := []string{
		"Bearer " + token,
		"Basic cHJveHk6cGFzcw==",
		"Basic dXNlcjpwYXNz",
		"Basic dXNlcjpwYXNz==",
		"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc12345",
		"Bearer 123456",
		"Basic 12345678",
		`Basic "cHJveHk6cGFzcw=="`,
		"Bearer abc123456789 tail",
		"Bearer sk_live_abc12345.xyz987654",
		"Bearer Ab3dEf9h.Gh1jKl2m",
		"Bearer deadbeefcafebabe",
		"Bearer aB3dE5fG",
		"Bearer abc+defghijkl",
	}
	for _, text := range redacted {
		out := redactSecrets(text, token)
		if !strings.Contains(out, "[redacted]") {
			t.Fatalf("bare credential not redacted: %q -> %q", text, out)
		}
		for _, part := range []string{token, "cHJveHk6cGFzcw==", "dXNlcjpwYXNz", "eyJhbGciOiJIUzI1NiJ9", "123456", "12345678", "abc123456789", "sk_live_abc12345", "xyz987654", "Ab3dEf9h", "Gh1jKl2m", "deadbeefcafebabe", "aB3dE5fG", "abc+defghijkl"} {
			if strings.Contains(out, part) {
				t.Fatalf("bare credential leaked %q: %q -> %q", part, text, out)
			}
		}
	}
	if out := redactSecrets("Bearer abc123456789 tail", token); out != "Bearer [redacted] tail" {
		t.Fatalf("bare token swallowed the line: %q", out)
	}
	if out := redactSecrets("Bearer (abc123456789)", token); out != "Bearer ([redacted])" {
		t.Fatalf("parenthesized credential not redacted: %q", out)
	}
	if out := redactSecrets("Bearer abc123456789,next", token); out != "Bearer [redacted],next" {
		t.Fatalf("comma-delimited credential not redacted: %q", out)
	}
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Basic guide2.md",
		"Basic archive.tar.gz",
		"Basic documentation.tar.gz",
		"Basic my_file.name",
		"Basic notes_2024",
		"Basic note_v1.2.md",
		"Basic some_long_variable",
		"Bearer report2024",
		"Bearer v1.2.3",
	} {
		if out := redactSecrets(text, token); out != text {
			t.Fatalf("ordinary phrase changed: %q -> %q", text, out)
		}
	}
}

func TestBareBearerBasicDottedJWTAndProse(t *testing.T) {
	openprojectClearProxyEnv(t)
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
				if !strings.Contains(out, "[redacted]") || !strings.HasSuffix(out, " next") {
					t.Fatalf("%s token %q output wrong: %q", scheme, jwt, out)
				}
			}
		}
	}
	for _, sample := range []string{
		"Basic version.2026.01.release",
		"Basic Version.Release.Candidate",
		"Basic Configuration.Settings.Development",
		"Basic architecture.planning.document",
		"Basic Report.Final.Draft",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Bearer service." + "internal" + ".example",
		"Bearer alpha.beta.gamma",
		"Bearer example.domain.name",
		"Bearer Release.Candidate.Notes",
		"Basic some_very_long_variable_name",
		"Basic note_v1.2.md",
		"Basic my_live_token_abcdefgh.xyzabcdefgh",
	} {
		if got := redactSecrets(sample, "unrelated-token"); got != sample {
			t.Fatalf("ordinary dotted or identifier text %q changed to %q", sample, got)
		}
	}
	for _, token := range []string{
		"Configuration.Settings.Development",
		"version.2026.01.release",
		"Short.AbcDefGhIjKlMnOp.QrStUvWxYzAbCdEf",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.Shortword",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb.Extra",
		"some_very_long_variable_name",
	} {
		if looksLikeCredentialToken(token) {
			t.Fatalf("dotted prose or identifier token %q matched the credential heuristic", token)
		}
	}
	if !looksLikeCredentialToken("AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb") {
		t.Fatal("no-digit base64url JWT did not match the credential heuristic")
	}
	for _, tc := range []struct{ in, want string }{
		{"Bearer ab+cdefg", "Bearer [redacted]"},
		{"Bearer abc~defgh", "Bearer [redacted]"},
	} {
		if got := redactSecrets(tc.in, "unrelated-token"); got != tc.want {
			t.Fatalf("strong symbol token %q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAuthHeadersSameLineAndAcrossLines(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-openproject-api-key"
	cases := map[string]string{
		"X-API-Key: secretvalue":                                    "X-API-Key: [redacted]",
		"X-Auth-Token: secretvalue":                                 "X-Auth-Token: [redacted]",
		"Authorization: Bearer secretvalue":                         "Authorization: [redacted]",
		"Authorization: Basic cHJveHk6cGFzcw==":                     "Authorization: [redacted]",
		"Authorization: Digest username=\"a\", realm=\"b\"":         "Authorization: [redacted]",
		"Authorization: Negotiate YIIHbgYGKwYBBQUCoIIH":             "Authorization: [redacted]",
		"Proxy-Authorization: Basic cHJveHk6cGFzcw==":               "Proxy-Authorization: [redacted]",
		"Authorization: Bearer secretvalue\nnext line":              "Authorization: [redacted]\nnext line",
		"X-API-Key:\nsecretvalue":                                   "X-API-Key:\n[redacted]",
		"Authorization: Bearer\nsecretvalue":                        "Authorization: [redacted]",
		"Authorization:\n  Bearer secret-789":                       "Authorization:\n  [redacted]",
		"Authorization: Digest username=\"a\",\n  nonce=\"secret\"": "Authorization: [redacted]",
		"Authorization: Digest username=\"a\",\nnonce=\"secret\"":   "Authorization: [redacted]",
		"Authorization: \"Bearer\" secret_tail":                     "Authorization: [redacted]",
		"Authorization: 'Bearer' secret_tail":                       "Authorization: [redacted]",
		"Authorization: \"Bearer\", next":                           "Authorization: [redacted], next",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{
		"X-Not-Authorization: Bearer secretvalue",
		"Not-Authorization: Bearer secretvalue",
		"X-Not-Proxy-Authorization: Bearer secretvalue",
		"Read the Authorization section carefully",
	} {
		if got := redactSecrets(input, token); got != input {
			t.Fatalf("non-auth header text changed: %q -> %q", input, got)
		}
	}
	quoted := map[string]string{
		`{"Authorization":"Bearer ` + token + `"}`: `{"Authorization":[redacted]}`,
		`"X-API-Key": "secretvalue"`:               `"X-API-Key": [redacted]`,
		`Bearer "abc123456789" tail`:               `Bearer [redacted] tail`,
		"Bearer 'abc123456789' tail":               "Bearer [redacted] tail",
		`Authorization: "Bearer" (next)`:           `Authorization: [redacted]`,
		`Authorization: "Bearer" next`:             `Authorization: [redacted]`,
	}
	for input, want := range quoted {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestURLUserinfoRules(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-openproject-api-key"
	cases := map[string]string{
		"https://user:pass@openproject.example/x":       "https://[redacted]@openproject.example/x",
		"https://user@openproject.example/x":            "https://[redacted]@openproject.example/x",
		"https://:pass@openproject.example/x":           "https://[redacted]@openproject.example/x",
		"https://@openproject.example/x":                "https://@openproject.example/x",
		"https://medium.com/@alice/post":                "https://medium.com/@alice/post",
		"https://openproject.example?email=a@b.example": "https://openproject.example?email=a@b.example",
		"https://openproject.example#a@b":               "https://openproject.example#a@b",
		"https://openproject.example/a/b@c":             "https://openproject.example/a/b@c",
		"https://user\n:pass@host/x":                    "https://[redacted]@host/x",
		"https://user:secret\npass@host/x":              "https://[redacted]@host/x",
		"https://user:pass\n@host/x":                    "https://[redacted]@host/x",
		"https://user@host\nfoo@bar.com":                "https://[redacted]@host\nfoo@bar.com",
	}
	for input, want := range cases {
		got := redactSecrets(input, token)
		if strings.Contains(input, "\n") {
			got = redactSecretsMultiline(input, token)
		}
		if got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{
		"https://host:8080\nfoo@bar.com",
		"https://example.com\nfoo@bar.com",
		"https://example.com:443\n@bob please check",
		"https://foo:bar\nfoo@bar.com",
		"https://host:\nfoo@bar.com",
	} {
		if got := redactSecretsMultiline(input, token); got != input {
			t.Fatalf("cross-line email false positive: %q -> %q", input, got)
		}
	}
}

func TestProxyCredentialsApplyFiveByteThresholdToEveryVariant(t *testing.T) {
	openprojectClearProxyEnv(t)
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
	if strings.Contains(out, "user:pa") || strings.Contains(out, "user:pass") || !strings.Contains(out, "http://[redacted]@proxy.example:8080") {
		t.Fatalf("proxy URL userinfo not redacted: %q", out)
	}
	raw := "pass path/passwords pa\u200bss user"
	if got := redactSecrets(raw, ""); got != "pass path/passwords pass user" {
		t.Fatalf("short proxy normalized variants over-redacted: %q", got)
	}

	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	for _, secret := range knownSecrets(token) {
		if secret == "pw" || secret == "u:pw" {
			t.Fatalf("short proxy credential registered as secret: %q", secret)
		}
	}
	if got := redactSecrets("the pw variable stays plain", token); got != "the pw variable stays plain" {
		t.Fatalf("short proxy credential corrupted prose: %q", got)
	}

	// Two CJK characters are six bytes but only two characters, so they must
	// not register as a proxy secret either.
	t.Setenv("HTTPS_PROXY", "http://user:密码@proxy.example:8080")
	if got := redactSecrets("the 密码 value stays plain", token); got != "the 密码 value stays plain" {
		t.Fatalf("two-character proxy credential over-redacted prose: %q", got)
	}

	t.Setenv("HTTPS_PROXY", "http://user:pa%25ss@proxy.example:8080")
	for _, encoded := range []string{"user%3Apa%25ss", "user%3apa%25ss", "pa%25ss"} {
		text := "proxy auth " + encoded + " failed"
		got := redactSecrets(text, token)
		if strings.Contains(strings.ToLower(got), strings.ToLower(encoded)) || !strings.Contains(got, "[redacted]") {
			t.Fatalf("proxy encoded variant %q leaked: %q", encoded, got)
		}
	}
	if text := "proxy auth pa%2Fss failed"; redactSecrets(text, token) != text {
		t.Fatalf("unrelated encoded word was redacted: %q", redactSecrets(text, token))
	}

	t.Setenv("HTTPS_PROXY", "http://user:p@ss@proxy.example:8080")
	for _, encoded := range []string{"user%3Ap%40ss", "user%3ap%40ss"} {
		text := "proxy auth " + encoded + " failed"
		got := redactSecrets(text, token)
		if strings.Contains(strings.ToLower(got), strings.ToLower(encoded)) || !strings.Contains(got, "[redacted]") {
			t.Fatalf("proxy raw userinfo variant %q leaked: %q", encoded, got)
		}
	}

	t.Setenv("HTTPS_PROXY", `http://user:pa\ss@proxy.example:8080`)
	quoted := `parse "http://user:pa\\ss@proxy.example:8080": proxyconnect failed for pa\\ss`
	got := redactSecrets(quoted, token)
	for _, leaked := range []string{`pa\ss`, `pa\\ss`, "user:pa", "user:pa\\ss"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("quoted proxy error leaked %q: %q", leaked, got)
		}
	}
	if !strings.Contains(got, "[redacted]@proxy.example:8080") {
		t.Fatalf("quoted proxy error not redacted: %q", got)
	}
}

func TestPercentEncodedHexCaseInsensitive(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "©/?"
	upper := url.QueryEscape(token)
	lower := strings.ToLower(upper)
	mixed := strings.ToLower(upper[:2]) + upper[2:4] + strings.ToLower(upper[4:6]) + upper[6:]
	for _, encoded := range []string{upper, lower, mixed} {
		out := redactSecrets("token="+encoded, token)
		if strings.Contains(out, encoded) || strings.Contains(strings.ToLower(out), strings.ToLower(upper)) || !strings.Contains(out, "[redacted]") {
			t.Fatalf("percent-encoded token %q leaked: %q", encoded, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://u:ab%2Fcd@proxy.example:8080")
	for _, encoded := range []string{"ab%2Fcd", "ab%2fcd"} {
		out := redactSecrets("proxy auth failed for "+encoded, token)
		if strings.Contains(strings.ToLower(out), "ab%2fcd") || strings.Contains(out, "ab/cd") || !strings.Contains(out, "[redacted]") {
			t.Fatalf("percent-encoded proxy password %q leaked: %q", encoded, out)
		}
	}
}

func TestRedactionMarkerNotCorruptedByProxySecret(t *testing.T) {
	openprojectClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:EDACT@proxy.example:8080")
	out := redactSecrets("longsecret-token", "longsecret-token")
	if strings.Contains(out, "longsecret-token") || strings.Contains(out, "EDACT") || strings.Contains(out, "RED[") {
		t.Fatalf("secret corrupted or leaked through marker: %q", out)
	}
	if out != chooseRedactionMarker(knownSecrets("longsecret-token")) {
		t.Fatalf("unexpected marker: %q", out)
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	openprojectClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	raw := errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	err := sanitizeTransportError(context.Background(), raw, token)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
	}
	if !errors.Is(err, raw) {
		t.Fatalf("error chain lost original error: %v", err)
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
	a := &app{lastErr: errors.New("Post \"https://user:pass@openproject.example/api/v3/user\": Authorization: Bearer " + split)}
	statusError, _ := a.status()["error"].(string)
	for _, leaked := range []string{token, split, "user:pass"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
}

func TestApprovalSummaryAndWriteResultsRedactSecrets(t *testing.T) {
	openprojectClearProxyEnv(t)
	res, err := describeAction("openproject_create_work_package", []byte(`{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"Task","description":"Header Authorization: Bearer abc123456789 and https://user:pass@openproject.example/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := res["summary"].(string)
	if strings.Contains(summary, "abc123456789") || strings.Contains(summary, "user:pass") || !strings.Contains(summary, "[redacted]") {
		t.Fatalf("approval summary leaked secret: %q", summary)
	}

	f := newFakeOpenProject(t)
	a := f.app()
	args, _ := json.Marshal(map[string]any{"project_href": "/api/v3/projects/7", "type_href": "/api/v3/types/1", "subject": "Task " + testToken, "description": "Body " + testToken})
	envelope, _ := json.Marshal(map[string]any{"contribution": "openproject", "name": "openproject_create_work_package", "args": json.RawMessage(args)})
	out, err := a.connector(t.Context(), "actions.describe", envelope)
	if err != nil {
		t.Fatal(err)
	}
	desc := out.(map[string]any)
	summary, _ = desc["summary"].(string)
	if strings.Contains(summary, testToken) || !strings.Contains(summary, "[redacted]") {
		t.Fatalf("connector describe leaked token: %q", summary)
	}

	result, err := a.doAction(t.Context(), "redact-write-1", "openproject_create_work_package", args)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := result["text"].(string)
	if strings.Contains(text, testToken) || !strings.Contains(text, "[redacted]") {
		t.Fatalf("write result leaked token: %q", text)
	}
}

type redactionTestHandler struct {
	item  workPackage
	token string
}

func (h *redactionTestHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := h.token
	if token == "" {
		token = testToken
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/hal+json")
	switch r.URL.Path {
	case "/api/v3/users/me":
		_ = json.NewEncoder(w).Encode(currentUser{ID: 42, Name: "Reader", Login: "reader"})
	case "/api/v3/work_packages":
		var out collection[workPackage]
		out.Embedded.Elements = []workPackage{h.item}
		out.Total, out.Count, out.PageSize, out.Offset = 1, 1, 50, 1
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v3/work_packages/42":
		_ = json.NewEncoder(w).Encode(h.item)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestPageAndToolsRedactDisplayWhileFormDraftsStayRaw(t *testing.T) {
	openprojectClearProxyEnv(t)
	item := sampleWorkPackage()
	item.Subject = "Title " + testToken
	item.Description.Raw = "Line one " + testToken + "\nLine two Authorization: Bearer abc123456789"
	item.Links.Project.Title = "Reading " + testToken
	item.Links.Type.Title = "Task " + testToken
	item.Links.Status.Title = "New " + testToken
	srv := httptest.NewServer(&redactionTestHandler{item: item})
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "abc123456789") {
		t.Fatalf("work package list view leaked secret: %s", raw)
	}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkID: 42})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(detail)
	if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "abc123456789") {
		t.Fatalf("work package detail view leaked secret: %s", raw)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: detail.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("markdown toggle: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(shown.View)
	if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "abc123456789") {
		t.Fatalf("markdown brief leaked secret: %s", raw)
	}

	text, err := a.callTool(t.Context(), "openproject_work_packages", json.RawMessage(`{}`))
	if err != nil || strings.Contains(text, testToken) || strings.Contains(text, "abc123456789") || !strings.Contains(text, "[redacted]") {
		t.Fatalf("openproject_work_packages leaked secret: %v %s", err, text)
	}
	one, err := a.callTool(t.Context(), "openproject_work_package", json.RawMessage(`{"work_package_id":42}`))
	if err != nil || strings.Contains(one, testToken) || strings.Contains(one, "abc123456789") || !strings.Contains(one, "[redacted]") {
		t.Fatalf("openproject_work_package leaked secret: %v %s", err, one)
	}

	// Form fields keep the raw draft lossless; review shows redacted text.
	form, err := a.page(t.Context(), r, pageState{Mode: "create", ProjectHref: "/api/v3/projects/7", ProjectName: "Reading", TypeHref: "/api/v3/types/1", TypeName: "Task", DraftID: "draft-1", Subject: "Draft " + testToken, Description: "Body " + testToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(form); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(form)
	if !strings.Contains(string(raw), "Draft "+testToken) || !strings.Contains(string(raw), "Body "+testToken) {
		t.Fatalf("form draft was altered: %s", raw)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", ProjectHref: "/api/v3/projects/7", ProjectName: "Reading", TypeHref: "/api/v3/types/1", TypeName: "Task", DraftID: "draft-2"}),
		Values: map[string]string{"subject": "Draft " + testToken, "description": "Body " + testToken},
	}})
	if err != nil || review.View == nil {
		t.Fatalf("review-create: %v %+v", err, review)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatal(err)
	}
	displayTexts := []string{review.View.Title}
	for _, section := range review.View.Sections {
		displayTexts = append(displayTexts, section.Title)
		for _, comp := range section.Items {
			displayTexts = append(displayTexts, comp.Title, comp.Text, comp.Label, comp.Value)
		}
	}
	shownText := strings.Join(displayTexts, "\n")
	if strings.Contains(shownText, testToken) || !strings.Contains(shownText, "[redacted]") {
		t.Fatalf("review display leaked draft secret: %s", shownText)
	}
	if !strings.Contains(review.View.State, "Draft "+testToken) {
		t.Fatalf("review state lost the raw draft: %s", review.View.State)
	}
}

func TestPageHidesSecretIDsInKeysActionsAndState(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "42"
	item := sampleWorkPackage()
	item.ID = 42
	item.Subject = "Normal work package"
	item.Description.Raw = "Body"
	srv := httptest.NewServer(&redactionTestHandler{item: item, token: token})
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), token) {
		t.Fatalf("work package list leaked a secret ID: %s", raw)
	}
	row := v.Sections[0].Items[0]
	if row.Action != nil {
		t.Fatalf("row with secret ID kept an action: %+v", row.Action)
	}
	if strings.Contains(row.Key, token) {
		t.Fatalf("row key echoed the secret ID: %q", row.Key)
	}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkID: 42})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(detail)
	if strings.Contains(string(raw), token) {
		t.Fatalf("detail leaked a secret ID: %s", raw)
	}
	if detail.State != "{}" {
		t.Fatalf("detail state = %q, want {}", detail.State)
	}
	for _, comp := range detail.Sections[0].Items {
		if comp.Action != nil && comp.Action.ID == "markdown" {
			t.Fatal("detail with secret ID still offered markdown toggle")
		}
	}
}

func TestSafeRedactedHrefDropsCredentials(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-token-abc123"
	if got := safeRedactedHref("/api/v3/projects/7", token); got != "/api/v3/projects/7" {
		t.Fatalf("plain HAL href = %q", got)
	}
	for _, raw := range []string{
		"https://user:pass@openproject.example/x",
		"https://user@openproject.example/x",
		"/api/v3/projects/" + token,
		"https://openproject.example/x?token=" + token,
	} {
		if got := safeRedactedHref(raw, token); got != "" {
			t.Fatalf("credential-bearing link %q was kept as %q", raw, got)
		}
	}
	if got := safeRedactedHref("https://openproject.example/x", token); got != "https://openproject.example/x" {
		t.Fatalf("clean external link = %q", got)
	}
}

func TestAuthHeaderUnclosedQuoteStopsAtDelimiterOrLineEnd(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-openproject-api-key"
	cases := map[string]string{
		`Authorization: "Bearer secret, other=1`:             `Authorization: [redacted], other=1`,
		`Authorization: "Bearer secret}`:                     `Authorization: [redacted]}`,
		`X-API-Key: 'secret] next`:                           `X-API-Key: [redacted]] next`,
		`Proxy-Authorization: "Basic secret) tail`:           `Proxy-Authorization: [redacted]) tail`,
		`Authorization: "Bearer secret`:                      `Authorization: [redacted]`,
		"Authorization: \"Bearer secret, other=1\nnext line": "Authorization: [redacted], other=1\nnext line",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	// A closed quoted value followed by a delimiter still truncates at the
	// closing quote, and following JSON fields stay intact.
	jsonInput := `{"Authorization":"Bearer secret","other":1}`
	if got, want := redactSecrets(jsonInput, token), `{"Authorization":[redacted],"other":1}`; got != want {
		t.Fatalf("closed JSON quote = %q, want %q", got, want)
	}
}
