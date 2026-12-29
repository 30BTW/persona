package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRedactTextProxyPasswordWithAtAndAuthHeaders verifies that proxy URLs
// whose passwords contain '@' characters, Authorization/Proxy-Authorization/
// X-API-Key/Basic headers, and URL-escaped API tokens are fully redacted from
// transport errors and connector status.
func TestRedactTextProxyPasswordWithAtAndAuthHeaders(t *testing.T) {
	token := "tok+with/special=chars"
	raw := `proxyconnect tcp: dial http://alice:p@ss@w0rd!@proxy.example:8080/api ` +
		`Proxy-Authorization: Basic dXNlcjpwYXNz ` +
		`Authorization: Token raw-header-secret ` +
		`X-API-Key: api-key-secret-42 ` +
		`escaped=` + url.QueryEscape(token)

	got := redactText(raw, token)
	for _, leaked := range []string{
		"alice", "p@ss@w0rd!", "ss@w0rd!", "w0rd!",
		"dXNlcjpwYXNz", "raw-header-secret", "api-key-secret-42",
		token, url.QueryEscape(token),
	} {
		if strings.Contains(got, leaked) {
			t.Errorf("redactText leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "http://[REDACTED]@proxy.example:8080/api") {
		t.Errorf("proxy host/path damaged: %q", got)
	}
}

// TestClientGetAndStatusRedactProxyAtPasswordAndHeaders verifies end-to-end
// that transport failures surfaced via client.get and connector.status redact
// proxy passwords containing '@', Proxy-Authorization/X-API-Key/Basic headers,
// and URL-escaped tokens.
func TestClientGetAndStatusRedactProxyAtPasswordAndHeaders(t *testing.T) {
	token := "tok+with/special=chars"
	c := newClient("https://paperless.example.com", token)
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New(
				"proxyconnect tcp: http://alice:p@ss@w0rd!@proxy.example:8080 " +
					"Proxy-Authorization: Basic dXNlcjpwYXNz X-API-Key: secret-key-99 " +
					"q=" + url.QueryEscape(token),
			)
		}),
	}
	a := &app{client: c}
	_, gen := a.snapshot()
	var out page[document]
	err := c.get(t.Context(), "/api/documents/", nil, &out)
	if err == nil {
		t.Fatal("expected transport error")
	}
	a.record(t.Context(), gen, err)
	stErr, _ := a.status()["error"].(string)
	for _, haystack := range []string{err.Error(), stErr} {
		for _, leaked := range []string{"alice", "p@ss@w0rd!", "ss@w0rd!", "w0rd!", "dXNlcjpwYXNz", "secret-key-99", token, url.QueryEscape(token)} {
			if strings.Contains(haystack, leaked) {
				t.Errorf("leaked %q in %q", leaked, haystack)
			}
		}
	}
}

// TestRedactTextURLUserInfoDelimiters verifies that userinfo/passwords
// containing closing delimiters, quotes, backslashes, or '@' are redacted
// without truncating before '@' or corrupting non-credential URLs.
func TestRedactTextURLUserInfoDelimiters(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		secrets   []string
		wantMatch string
	}{
		{
			name:      "paren in password",
			raw:       `dial http://alice:pa)ss@host.example:8080/api`,
			secrets:   []string{"alice", "pa)ss"},
			wantMatch: `http://[REDACTED]@host.example:8080/api`,
		},
		{
			name:      "bracket in password",
			raw:       `invalid proxy address "http://bob:sec]ret@proxy.example:8080"`,
			secrets:   []string{"bob", "sec]ret"},
			wantMatch: `"http://[REDACTED]@proxy.example:8080"`,
		},
		{
			name:      "single quote double quote and backslash in password",
			raw:       `parse "https://carol:p'a\"s\\s@w0)r]d@proxy.example:8443": invalid URL`,
			secrets:   []string{"carol", `p'a\"s\\s`, "w0)r]d"},
			wantMatch: `"https://[REDACTED]@proxy.example:8443":`,
		},
		{
			name:      "parenthesized URL without path",
			raw:       `failed (http://dave:pa)ss@host.example:8080)`,
			secrets:   []string{"dave", "pa)ss"},
			wantMatch: `(http://[REDACTED]@host.example:8080)`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactText(tc.raw)
			for _, secret := range tc.secrets {
				if strings.Contains(got, secret) {
					t.Errorf("redactText leaked %q in %q", secret, got)
				}
			}
			if !strings.Contains(got, tc.wantMatch) {
				t.Errorf("got %q, want substring %q", got, tc.wantMatch)
			}
		})
	}

	for _, intact := range []string{
		"https://example.com/user@domain",
		"https://example.com?contact=user@domain",
		"https://example.com#user@domain",
	} {
		if got := redactText(intact); got != intact {
			t.Errorf("redactText altered non-credential URL %q to %q", intact, got)
		}
	}
}

// TestRedactTextCredentialInvariantsProperty generates proxy URLs with '@'
// and delimiter characters (')', ']', quotes, backslash) in userinfo,
// Authorization/Proxy-Authorization/X-API-Key headers, and tokens requiring
// URL escaping, asserting none leak after redactText.
func TestRedactTextCredentialInvariantsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		delim1 := rapid.SampledFrom([]string{"@", ")", "]", "'", `"`, `\`, `\")`}).Draw(rt, "delim1")
		delim2 := rapid.SampledFrom([]string{"@", ")", "]", "'", `"`, `\`}).Draw(rt, "delim2")
		part1 := "p1" + rapid.StringMatching(`[A-Za-z0-9]{4,10}`).Draw(rt, "part1")
		part2 := "p2" + rapid.StringMatching(`[A-Za-z0-9]{4,10}`).Draw(rt, "part2")
		user := "u" + rapid.StringMatching(`[a-z0-9]{5,8}`).Draw(rt, "user")
		pass := part1 + delim1 + part2 + delim2 + "tail"
		headerVal := "hdr-" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "headerVal")
		apiKey := "key-" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "apiKey")
		token := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "tokA") + "+/" + rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "tokB")
		wrap := rapid.SampledFrom([][2]string{{"", ""}, {"(", ")"}, {"[", "]"}, {`"`, `"`}}).Draw(rt, "wrap")

		msg := "dial " + wrap[0] + "https://" + user + ":" + pass + "@proxy.example.net:8443/v1" + wrap[1] + " " +
			"Proxy-Authorization: Basic " + headerVal + "; " +
			"X-API-Key: " + apiKey + " " +
			"q=" + url.QueryEscape(token)

		got := redactText(msg, token)
		for _, secret := range []string{user, part1, part2, pass, headerVal, apiKey, token, url.QueryEscape(token)} {
			if strings.Contains(got, secret) {
				rt.Fatalf("redactText leaked %q in %q", secret, got)
			}
		}
		wantURL := wrap[0] + "https://[REDACTED]@proxy.example.net:8443/v1" + wrap[1]
		if !strings.Contains(got, wantURL) {
			rt.Fatalf("proxy authority corrupted: got %q, want %q", got, wantURL)
		}
	})
}
