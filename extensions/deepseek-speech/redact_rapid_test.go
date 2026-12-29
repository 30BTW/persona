package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func drawSafeSecretFragment(rt *rapid.T, label string) string {
	return rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, label)
}

func TestRapidRedactSecretsIdempotent(t *testing.T) {
	var (
		bracketQueryCases    int
		parenQueryCases      int
		lowercaseSchemeCases int
		delimiterKeyCases    int
		markerSubKeyCases    int
		freeformCases        int
	)
	assertIdempotent := func(rt *rapid.T, input, key string) {
		once := redactSecrets(input, key)
		twice := redactSecrets(once, key)
		if twice != once {
			rt.Fatalf("redactSecrets not idempotent for input=%q key=%q:\n once=%q\ntwice=%q", input, key, once, twice)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		param := rapid.SampledFrom([]string{"key", "token", "api_key", "signature", "access_token", "client_secret"}).Draw(rt, "param")
		lcScheme := rapid.SampledFrom([]string{"hmac", "hawk", "dpop", "myscheme", "custom"}).Draw(rt, "lc_scheme")
		anyScheme := rapid.SampledFrom([]string{"Bearer", "Basic", "Digest", "CustomV2", lcScheme}).Draw(rt, "any_scheme")
		fragA := drawSafeSecretFragment(rt, "fragA")
		fragB := drawSafeSecretFragment(rt, "fragB")

		// 1. Bracketed query value and existing placeholder.
		bracketVal := rapid.SampledFrom([]string{
			"[REDACTED]",
			fragA + "[" + fragB + "]" + fragA,
			"[" + fragA + "]" + fragB,
			fragA + "]" + fragB,
		}).Draw(rt, "bracket_val")
		bracketURL := "https://example.com/v1?" + param + "=" + bracketVal + "&keep=1"
		if rapid.Bool().Draw(rt, "wrap_bracket") {
			bracketURL = "[" + bracketURL + "], retry"
		}
		assertIdempotent(rt, bracketURL, "")
		bracketQueryCases++

		// 2. Parenthesized query value and outer wrapper.
		parenVal := rapid.SampledFrom([]string{
			fragA + ")" + fragB,
			fragA + "))" + fragB,
			fragA + "(" + fragB + ")" + fragA,
			fragA + ")",
		}).Draw(rt, "paren_val")
		parenURL := "https://example.com/v1?" + param + "=" + parenVal + "&id=9"
		if rapid.Bool().Draw(rt, "wrap_paren") {
			parenURL = "(https://example.com/v1?" + param + "=" + parenVal + ")"
		}
		assertIdempotent(rt, parenURL, "")
		parenQueryCases++

		// 3. Lowercase custom auth header.
		header := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization"}).Draw(rt, "header")
		sep := rapid.SampledFrom([]string{" ", "\t", "   "}).Draw(rt, "sep")
		cred := rapid.SampledFrom([]string{
			fragA + "-" + fragB,
			"key=" + fragA + ", sig=" + fragB,
			"[REDACTED]",
		}).Draw(rt, "cred")
		assertIdempotent(rt, header+": "+lcScheme+sep+cred, "")
		lowercaseSchemeCases++

		// 4. Delimiter-bearing literal key in query/URL.
		delim := rapid.SampledFrom([]string{"&", ",", ")", "]", ";"}).Draw(rt, "delim")
		delimKey := fragA + delim + fragB
		assertIdempotent(rt, "GET https://198.51.100.10/v1?"+param+"="+delimKey+"&ok=1", delimKey)
		delimiterKeyCases++

		// 5. Key that is a substring of "[REDACTED]" to verify marker-safe idempotency.
		markerSubKey := rapid.SampledFrom([]string{"R", "E", "D", "RED", "ACTED", "[", "]", "[REDACTED]"}).Draw(rt, "marker_sub")
		assertIdempotent(rt, "error: "+param+"="+fragA+" [REDACTED] "+markerSubKey+" Authorization: "+anyScheme+" "+fragB, markerSubKey)
		markerSubKeyCases++

		// 6. Arbitrary text mixed with redaction-triggering tokens and punctuation.
		parts := make([]string, rapid.IntRange(1, 6).Draw(rt, "nparts"))
		for i := range parts {
			parts[i] = rapid.SampledFrom([]string{
				"https://example.com/v1",
				"https://user:" + fragA + ")x@198.51.100.20:8443/v1",
				"?token=",
				"&signature=",
				"&api_key=",
				"Authorization: ",
				"Proxy-Authorization: ",
				"Bearer ",
				"hmac ",
				"custom ",
				"[REDACTED]",
				"sk-" + fragA,
				fragA,
				fragB,
				"[", "]", "(", ")", ":", ".", ",", ";", "#", "&", "\n", " ", `"`,
			}).Draw(rt, fmt.Sprintf("part_%d", i))
		}
		freeKey := rapid.SampledFrom([]string{"", fragA, delimKey, "ED", "]"}).Draw(rt, "freekey")
		assertIdempotent(rt, strings.Join(parts, ""), freeKey)
		freeformCases++
	})
	if bracketQueryCases < 100 || parenQueryCases < 100 || lowercaseSchemeCases < 100 || delimiterKeyCases < 100 || markerSubKeyCases < 100 || freeformCases < 100 {
		t.Fatalf("anti-vacuity: bracket=%d paren=%d lowercase=%d delim=%d markerSub=%d freeform=%d",
			bracketQueryCases, parenQueryCases, lowercaseSchemeCases, delimiterKeyCases, markerSubKeyCases, freeformCases)
	}
}

func TestRapidRedactQueryAndAuthNoSecretLeak(t *testing.T) {
	var (
		bracketSuffixCases   int
		parenSuffixCases     int
		wrapperPreserved     int
		lowercaseAuthCases   int
		quotedLowerAuthCases int
	)
	rapid.Check(t, func(rt *rapid.T) {
		param := rapid.SampledFrom([]string{"key", "token", "api_key", "signature", "access_token", "secret", "client_secret"}).Draw(rt, "param")
		head := "hd" + drawSafeSecretFragment(rt, "head")
		tail := "tl" + drawSafeSecretFragment(rt, "tail")

		// 1. Bracketed and unmatched-bracket query secrets must never leak tail.
		sepBracket := rapid.SampledFrom([]string{"]", "[x]", "][", "]]"}).Draw(rt, "sep_bracket")
		inBracket := "https://example.com/v1?" + param + "=" + head + sepBracket + tail + "&keep=yes"
		outBracket := redactSecrets(inBracket, "")
		if strings.Contains(outBracket, head) || strings.Contains(outBracket, tail) {
			rt.Fatalf("bracket query leaked secret: in=%q out=%q", inBracket, outBracket)
		}
		if !strings.Contains(outBracket, "&keep=yes") {
			rt.Fatalf("bracket query dropped non-secret param: in=%q out=%q", inBracket, outBracket)
		}
		if redactSecrets(outBracket, "") != outBracket {
			rt.Fatalf("bracket query output not idempotent: %q", outBracket)
		}
		bracketSuffixCases++

		// 2. Literal ')' query secrets must never leak tail, while outer ')' wrapper stays intact.
		sepParen := rapid.SampledFrom([]string{")", "))", "(x)"}).Draw(rt, "sep_paren")
		inParen := "(https://example.com/v1?" + param + "=" + head + sepParen + tail + ")"
		outParen := redactSecrets(inParen, "")
		if strings.Contains(outParen, head) || strings.Contains(outParen, tail) {
			rt.Fatalf("paren query leaked secret: in=%q out=%q", inParen, outParen)
		}
		if !strings.HasSuffix(outParen, ")") {
			rt.Fatalf("outer closing paren lost: in=%q out=%q", inParen, outParen)
		}
		if redactSecrets(outParen, "") != outParen {
			rt.Fatalf("paren query output not idempotent: %q", outParen)
		}
		parenSuffixCases++
		wrapperPreserved++

		// 3. Lowercase custom auth scheme must hide credential completely.
		lcScheme := rapid.StringMatching(`[a-z]{2,10}`).Draw(rt, "lc_scheme")
		header := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization"}).Draw(rt, "header")
		cred := "cr" + drawSafeSecretFragment(rt, "cred") + "-" + tail
		inAuth := header + ": " + lcScheme + " " + cred
		outAuth := redactSecrets(inAuth, "")
		if strings.Contains(outAuth, cred) || strings.Contains(outAuth, tail) {
			rt.Fatalf("lowercase auth scheme leaked credential: in=%q out=%q", inAuth, outAuth)
		}
		if redactSecrets(outAuth, "") != outAuth {
			rt.Fatalf("lowercase auth output not idempotent: %q", outAuth)
		}
		lowercaseAuthCases++

		// 4. Quoted lowercase custom auth scheme inside JSON preserves trailing fields.
		inJSON := fmt.Sprintf(`{%q: %q, "status": "ok"}`, header, lcScheme+" "+cred)
		outJSON := redactSecrets(inJSON, "")
		if strings.Contains(outJSON, cred) || strings.Contains(outJSON, tail) {
			rt.Fatalf("quoted lowercase auth leaked credential: in=%q out=%q", inJSON, outJSON)
		}
		if !strings.Contains(outJSON, `"status": "ok"`) {
			rt.Fatalf("quoted lowercase auth corrupted trailing JSON: in=%q out=%q", inJSON, outJSON)
		}
		quotedLowerAuthCases++
	})
	if bracketSuffixCases < 100 || parenSuffixCases < 100 || wrapperPreserved < 100 || lowercaseAuthCases < 100 || quotedLowerAuthCases < 100 {
		t.Fatalf("anti-vacuity: bracket=%d paren=%d wrap=%d lcAuth=%d quotedAuth=%d",
			bracketSuffixCases, parenSuffixCases, wrapperPreserved, lowercaseAuthCases, quotedLowerAuthCases)
	}
}

func TestRapidScrubErrorDelimiterKeyNoTailLeak(t *testing.T) {
	var (
		msgCases     int
		wrappedCases int
		pluginCases  int
	)
	sentinel := errors.New("dial tcp 198.51.100.30:443: refused")
	rapid.Check(t, func(rt *rapid.T) {
		head := "hd" + drawSafeSecretFragment(rt, "head")
		tail := "tl" + drawSafeSecretFragment(rt, "tail")
		delim := rapid.SampledFrom([]string{"&", ",", ";", ")", "]", "[", "&x="}).Draw(rt, "delim")
		prefix := rapid.SampledFrom([]string{"", "sk-"}).Draw(rt, "prefix")
		key := prefix + head + delim + tail
		encodedKey := url.QueryEscape(key)
		pathKey := url.PathEscape(key)
		param := rapid.SampledFrom([]string{"api_key", "token", "key", "signature"}).Draw(rt, "param")

		// 1. *failure.msg carrying raw + escaped delimiter-bearing key.
		fMsg := &failure{
			service: serviceASR,
			kind:    failForbidden,
			status:  http.StatusUnauthorized,
			msg:     fmt.Sprintf("GET https://example.com/v1?%s=%s q=%s", param, key, encodedKey),
		}
		scrubbedMsg := scrubError(fMsg, key)
		gotMsg := scrubbedMsg.Error()
		if strings.Contains(gotMsg, key) || strings.Contains(gotMsg, tail) || strings.Contains(gotMsg, encodedKey) {
			rt.Fatalf("scrubError(failure.msg) leaked key/tail: key=%q out=%q", key, gotMsg)
		}
		var extracted *failure
		if !errors.As(scrubbedMsg, &extracted) || extracted.kind != failForbidden || extracted.status != http.StatusUnauthorized {
			rt.Fatalf("scrubError(failure.msg) broke errors.As chain: %v", scrubbedMsg)
		}
		msgCases++

		// 2. *failure.err wrapping a sentinel and URL with delimiter-bearing key.
		fErr := &failure{
			service: serviceTTS,
			kind:    failNetwork,
			err:     fmt.Errorf("Post %q path=%s: %w", "https://example.com/v1?"+param+"="+key, pathKey, sentinel),
		}
		scrubbedErr := scrubError(fErr, key)
		gotErr := scrubbedErr.Error()
		if strings.Contains(gotErr, key) || strings.Contains(gotErr, tail) || strings.Contains(gotErr, pathKey) {
			rt.Fatalf("scrubError(failure.err) leaked key/tail: key=%q out=%q", key, gotErr)
		}
		if !errors.Is(scrubbedErr, sentinel) {
			rt.Fatalf("scrubError(failure.err) broke errors.Is chain: %v", scrubbedErr)
		}
		wrappedCases++

		// 3. Plugin.redactErrorWith with extra candidate token + active key.
		pl := newPlugin(settingsForm{}, key, "en", nil)
		gotPlugin := pl.redactErrorWith(fMsg, "other_candidate_"+head)
		if strings.Contains(gotPlugin, key) || strings.Contains(gotPlugin, tail) || strings.Contains(gotPlugin, encodedKey) {
			rt.Fatalf("redactErrorWith leaked key/tail: key=%q out=%q", key, gotPlugin)
		}
		pluginCases++
	})
	if msgCases < 100 || wrappedCases < 100 || pluginCases < 100 {
		t.Fatalf("anti-vacuity: msg=%d wrapped=%d plugin=%d", msgCases, wrappedCases, pluginCases)
	}
}
