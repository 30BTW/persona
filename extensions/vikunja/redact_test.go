package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":    "Title " + splitZero,
		"bidi override": "Title " + splitBidi,
		"control char":  "Title " + splitControl,
		"zwj":           "Title " + splitJoin,
		"url userinfo":  "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@vikunja.example/api/v1/user\" failed",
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
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitJoin, splitNewline, splitSpace, "proxypass", "proxyuser", "user:" + token, "user:secret", "secret\npass", "cHJveHk6cGFzcw=="} {
				if strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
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
	urlNewline := redactSecretsMultiline("Post \"https://user:secret\npass@vikunja.example/api/v1/user\" failed", token)
	if strings.Contains(urlNewline, "secret") || strings.Contains(urlNewline, "user:") || !strings.Contains(urlNewline, "[REDACTED]@vikunja.example") {
		t.Fatalf("cross-line URL userinfo leaked: %q", urlNewline)
	}
}

func TestCleanTextRemovesInvisibleCharacters(t *testing.T) {
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg")
	if inline != "abcd e fg" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("a\r\nb\u200b\nc\u202ed\te\x00f")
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
	a.record(fmt.Errorf("Post \"https://user:pass@vikunja.example/api/v1/user\": Authorization: Bearer %s", split))
	statusError, _ := a.status()["error"].(string)
	for _, leaked := range []string{token, split, "user:pass"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
}

func TestRedactSecretsQuotedProxyBackslashAndShortCredentials(t *testing.T) {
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
	short := redactSecrets("proxy authentication failed for pw and user:u:pw@proxy.example:8080", token)
	if strings.Contains(short, "pw") || !strings.Contains(short, "[REDACTED]") {
		t.Fatalf("short proxy password leaked: %q", short)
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

func TestRedactSecretsDoesNotCorruptRedactionMarker(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://u:EDACT@proxy.example:8080")
	out := redactSecrets("longsecret-token", "longsecret-token")
	if out != "[REDACTED]" {
		t.Fatalf("short secret corrupted marker: %q", out)
	}
	if strings.Contains(out, "RED[REDACTED]") {
		t.Fatalf("marker corrupted: %q", out)
	}
}

func TestRedactURLUserInfoDoesNotCrossLineWithoutUserinfo(t *testing.T) {
	for _, text := range []string{
		"Link https://example.com\n@bob please check",
		"See https://vikunja.io\nuser@example.com",
	} {
		if out := redactSecretsMultiline(text, ""); out != text {
			t.Fatalf("normal multiline URL text changed: %q -> %q", text, out)
		}
	}
}

func TestCreateTaskResponseRedactsSplitTitle(t *testing.T) {
	f := newFakeVikunja(t)
	a := f.app()
	split := testToken[:5] + "\u200b" + testToken[5:]
	raw, _ := json.Marshal(map[string]any{"project_id": 7, "title": "Task " + split})
	out, err := a.doAction(t.Context(), "create-redact-1", "vikunja_create_task", raw)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := out["text"].(string)
	if !strings.Contains(text, "[REDACTED]") || strings.Contains(text, testToken) || strings.Contains(text, "\u200b") {
		t.Fatalf("create response leaked title secret: %q", text)
	}
}

func TestRedactSecretsPercentEncodedHexCaseInsensitive(t *testing.T) {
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
