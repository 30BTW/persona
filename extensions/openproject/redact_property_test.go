package main

import (
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// secretLeaks checks whether a short secret still appears with word
// boundaries in out, and whether a long secret appears at all.
func secretLeaks(out, secret string) bool {
	if secret == "" {
		return false
	}
	if utf8.RuneCountInString(secret) >= 4 {
		return strings.Contains(out, secret)
	}
	for pos := 0; pos <= len(out)-len(secret); {
		rel := strings.Index(out[pos:], secret)
		if rel < 0 {
			return false
		}
		start := pos + rel
		end := start + len(secret)
		prevOK, nextOK := true, true
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(out[:start])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				prevOK = false
			}
		}
		if end < len(out) {
			r, _ := utf8.DecodeRuneInString(out[end:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				nextOK = false
			}
		}
		if prevOK && nextOK {
			return true
		}
		pos = start + 1
	}
	return false
}

func TestRedactSecretsPropertyNoLeaksAndNormalizes(t *testing.T) {
	openprojectClearProxyEnv(t)
	const seeds = 20
	tokenPool := []string{"synthetic-token-abc123", "opapi_test_openproject_42", "©/?", "abc"}
	invisible := []string{"\u200b", "\u202e", "\u034f", "\ufe0f", "\u200d", "\x00", "\t", " "}
	prose := []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"https://medium.com/@alice/post",
		"Bearer token authentication",
		"Configuration.Settings.Development",
		"version.2026.01.release",
	}
	var authCases, urlCases, percentCases, splitCases int
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed+1), uint64(seed+1)*0x9e3779b97f4a7c15))
		token := tokenPool[seed%len(tokenPool)]
		split := func(s string) string {
			runes := []rune(s)
			if len(runes) < 2 {
				return s
			}
			p := 1 + rng.IntN(len(runes)-1)
			sep := invisible[rng.IntN(len(invisible))]
			return string(runes[:p]) + sep + string(runes[p:])
		}
		encoded := strings.ToLower(url.QueryEscape(token))
		parts := []string{
			"Title " + split(token),
			"Authorization: Bearer " + split(token),
			"X-API-Key: " + split(token),
			"Basic " + split(token),
			"See https://user:" + split(token) + "@openproject.example/x",
			"token=" + encoded,
		}
		chosen := make([]string, 0, len(parts)+2)
		for i := 0; i < 2; i++ {
			chosen = append(chosen, parts[rng.IntN(len(parts))])
		}
		p1 := prose[rng.IntN(len(prose))]
		p2 := prose[rng.IntN(len(prose))]
		chosen = append(chosen, p1, p2)
		text := strings.Join(chosen, "\n")
		out := redactSecretsMultiline(text, token)
		if out != redactSecretsMultiline(text, token) {
			t.Fatalf("seed %d: redaction is not deterministic", seed)
		}
		if twice := redactSecretsMultiline(out, token); secretLeaks(twice, token) || secretLeaks(strings.ToLower(lowerPercentHex(twice)), strings.ToLower(lowerPercentHex(encoded))) {
			t.Fatalf("seed %d: second pass leaked a secret: %q -> %q", seed, out, twice)
		}
		for _, inv := range []string{"\u200b", "\u202e", "\u034f", "\ufe0f", "\u200d", "\x00"} {
			if strings.Contains(out, inv) {
				t.Fatalf("seed %d: invisible character %q survived: %q", seed, inv, out)
			}
		}
		if secretLeaks(out, token) {
			t.Fatalf("seed %d: output leaked token %q: %q", seed, token, out)
		}
		normOut := strings.ToLower(lowerPercentHex(out))
		if secretLeaks(normOut, strings.ToLower(lowerPercentHex(encoded))) {
			t.Fatalf("seed %d: output leaked encoded token %q: %q", seed, encoded, out)
		}
		if !strings.Contains(out, "[redacted]") {
			t.Fatalf("seed %d: missing marker: %q", seed, out)
		}
		for _, phrase := range []string{p1, p2} {
			if !strings.Contains(out, phrase) {
				t.Fatalf("seed %d: ordinary prose %q was changed: %q", seed, phrase, out)
			}
		}
		if strings.Count(out, "\n") != strings.Count(text, "\n") {
			t.Fatalf("seed %d: line breaks changed: %q -> %q", seed, text, out)
		}
		if strings.Contains(text, "Authorization:") || strings.Contains(text, "X-API-Key:") {
			authCases++
		}
		if strings.Contains(text, "https://user:") {
			urlCases++
		}
		if strings.Contains(text, "token=") {
			percentCases++
		}
		if strings.Contains(text, "\u200b") || strings.Contains(text, "\u034f") || strings.Contains(text, "\ufe0f") || strings.Contains(text, "\u202e") || strings.Contains(text, "\u200d") {
			splitCases++
		}
	}
	if authCases == 0 || urlCases == 0 || percentCases == 0 || splitCases == 0 {
		t.Fatalf("property coverage missing: auth=%d url=%d percent=%d split=%d", authCases, urlCases, percentCases, splitCases)
	}
}
