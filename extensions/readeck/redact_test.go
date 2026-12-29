package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRedactSecretsScansOriginalBytes(t *testing.T) {
	c := newClient("http://127.0.0.1:9428", "secret-token")
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/api/bookmarks": Bearer secret-token`)
	})
	_, err := c.bookmarks(context.Background(), "unread", "", 0)
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	for _, leak := range []string{"secret-token", "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", msg)
	}

	t.Setenv("HTTP_PROXY", "http://envuser:envpass@proxy.example:8080")
	got := redactSecrets("dial http://envuser:envpass@proxy.example:8080", "")
	if strings.Contains(got, "envpass") || strings.Contains(got, "envuser") {
		t.Fatalf("proxy credentials leaked: %s", got)
	}
}

func TestRedactURLUserInfoStopsAtAuthorityTerminators(t *testing.T) {
	for _, raw := range []string{
		`http://user:pass@host/path`,
		`http://user:pass@host)tail`,
		`http://user:pass@host]tail`,
		"http://user:pass@host\\tail",
		"http://user:pass@host\ntail",
		"http://user:pass@host\rtail",
	} {
		got := redactURLUserInfo(raw)
		if strings.Contains(got, "pass") {
			t.Fatalf("userinfo password leaked in %q -> %q", raw, got)
		}
		if !strings.Contains(got, "[REDACTED]@") {
			t.Fatalf("userinfo not redacted in %q -> %q", raw, got)
		}
	}
}

func TestRedactAuthorizationHeaderWithoutBearerPrefix(t *testing.T) {
	got := redactSecrets(`header: Authorization: raw-secret-value and Bearer another-token`, "")
	if strings.Contains(got, "raw-secret-value") || strings.Contains(got, "another-token") {
		t.Fatalf("authorization values leaked: %s", got)
	}
}

func TestRedactMalformedAndSchemelessProxyCredentials(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://user:p)ass@proxy:badport")
	got := redactSecrets(`invalid proxy address "http://user:p)ass@proxy:badport": bad`, "")
	for _, leak := range []string{"user", "p)ass", "pass"} {
		if strings.Contains(got, leak) {
			t.Fatalf("malformed proxy credentials leaked %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("malformed proxy address not redacted: %s", got)
	}

	t.Setenv("HTTP_PROXY", "user:pass@proxy.example:8080")
	got = redactSecrets(`invalid proxy address "user:pass@proxy.example:8080"`, "")
	if strings.Contains(got, "user:pass") || strings.Contains(got, "pass") {
		t.Fatalf("schemeless proxy credentials leaked: %s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("schemeless proxy address not redacted: %s", got)
	}
}

func TestRedactMultiPartAuthorizationHeaders(t *testing.T) {
	for _, raw := range []string{
		`Authorization: Digest username="u", realm="r", nonce="n", response="deadbeef"`,
		`Proxy-Authorization: Basic dXNlcjpwYXNz`,
		`Authorization: AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/20261229/us-east-1/s3/aws4_request, Signature=abcdef012345`,
		`x-api-key: sk-live-secret-value`,
	} {
		got := redactSecrets(raw, "")
		for _, leak := range []string{"deadbeef", "nonce=", "dXNlcjpwYXNz", "AKIAEXAMPLE", "Signature=abcdef", "sk-live-secret-value"} {
			if strings.Contains(got, leak) {
				t.Fatalf("header value leaked %q in %q -> %q", leak, raw, got)
			}
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("header not redacted in %q -> %q", raw, got)
		}
	}
}

func TestRedactLeavesOrdinaryProseAlone(t *testing.T) {
	for _, prose := range []string{
		"Basic concepts and the bearer of bad news",
		"user guide and pass the salt",
	} {
		t.Setenv("HTTP_PROXY", "http://user:pass@proxy.example:8080")
		if got := redactSecrets(prose, ""); got != prose {
			t.Fatalf("ordinary prose changed: %q -> %q", prose, got)
		}
	}
	if got := redactSecrets("Bearer another-token", ""); strings.Contains(got, "another-token") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("credential token not redacted: %q", got)
	}
}

func TestRedactPreservesNewlines(t *testing.T) {
	got := redactSecrets("first "+testToken+"\nsecond "+testToken+"\nthird", testToken)
	if strings.Count(got, "\n") != 2 {
		t.Fatalf("redaction changed line breaks: %q", got)
	}
	if strings.Contains(got, testToken) || strings.Count(got, "[REDACTED]") != 2 {
		t.Fatalf("multiline redaction = %q", got)
	}
}

func TestStatusErrorIsRedacted(t *testing.T) {
	a := &app{client: newClient("http://127.0.0.1:9428", testToken), receipts: newWriteStore("")}
	a.lastErr = errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/api/bookmarks": Bearer ` + testToken)
	out := a.status()
	msg, _ := out["error"].(string)
	for _, leak := range []string{testToken, "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("status error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("status error lacks redaction marker: %s", msg)
	}
}
