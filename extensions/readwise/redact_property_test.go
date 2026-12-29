package main

import (
	"net/url"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func lowerPercentHex(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			b.WriteByte('%')
			b.WriteByte(asciiLowerByte(s[i+1]))
			b.WriteByte(asciiLowerByte(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func insertInvisibleSplit(s string) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return s
	}
	head := string(runes[:1])
	tail := string(runes[1:])
	return head + "\u200b" + tail + "\uFE0f"
}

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
	const seeds = 20
	tokenPool := []string{
		"A", "Bearer", "Basic", "Token", "http",
		"secret-token-42", `abc,def;ghi"jkl)mno`, "tok,en;x", "sk_live_abc123", "AbCdEfGhIjKl",
	}
	prose := []string{
		"Basic setup instructions", "Basic guide.md", "Token notes.txt",
		"Bearer setup guide", "https://medium.com/@alice/post",
		`Basic "Hello World" program`, "Basic phase1", "Token step12",
		"Basic guide2.md", "Basic readme_v2.md",
	}
	var (
		headerCases, bareCases, urlCases, percentCases, splitCases int
		punctuationCases, punctuationBareCases, keywordSecretCases int
		markerFallbackCases                                        int
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		secret := tokenPool[int(seed)%len(tokenPool)]
		context := int(seed) % 6
		var b strings.Builder
		switch context {
		case 0:
			headerCases++
			b.WriteString("Authorization: Bearer " + secret)
		case 1:
			bareCases++
			b.WriteString("Bearer " + secret)
		case 2:
			bareCases++
			b.WriteString("Basic " + secret)
		case 3:
			bareCases++
			b.WriteString("Token " + secret)
		case 4:
			urlCases++
			b.WriteString("https://user:" + secret + "@example.com/path")
		case 5:
			headerCases++
			b.WriteString("X-API-Key: " + secret)
		}
		b.WriteString("\n")
		q := url.QueryEscape(secret)
		p := url.PathEscape(secret)
		percentCases++
		b.WriteString("q=" + lowerPercentHex(q) + " p=" + lowerPercentHex(p) + "\n")
		splitCases++
		b.WriteString("split " + insertInvisibleSplit(secret) + "\n")
		phrase := prose[int(seed)%len(prose)]
		b.WriteString(phrase)
		text := b.String()

		out := redactSecrets(text, secret)
		if !utf8.ValidString(out) {
			t.Fatalf("seed %d: output is not valid UTF-8", seed)
		}
		if out != redactSecrets(text, secret) {
			t.Fatalf("seed %d: redaction is not deterministic", seed)
		}
		if secretLeaks(out, secret) {
			t.Fatalf("seed %d: output leaked secret %q: %q", seed, secret, out)
		}
		normOut := normalizePercentHex(out)
		for _, encoded := range []string{q, p} {
			if encoded == "" {
				continue
			}
			if secretLeaks(normOut, normalizePercentHex(encoded)) {
				t.Fatalf("seed %d: output leaked encoded secret %q: %q", seed, encoded, out)
			}
		}
		for _, r := range out {
			if r == '\n' {
				continue
			}
			if unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) || unicode.Is(unicode.Cf, r) || isVariationSelector(r) {
				t.Fatalf("seed %d: output kept invisible/control rune %U: %q", seed, r, out)
			}
		}
		if !strings.Contains(out, "[REDACTED]") && !strings.Contains(out, "***") {
			t.Fatalf("seed %d: output has no redaction marker: %q", seed, out)
		}
		if strings.Contains(phrase, secret) {
			// The phrase itself carries the secret; it must be redacted.
			if strings.Contains(out, phrase) {
				t.Fatalf("seed %d: prose carrying secret stayed intact: %q", seed, out)
			}
		} else if last := out[strings.LastIndexByte(out, '\n')+1:]; last != phrase {
			t.Fatalf("seed %d: harmless prose %q changed to %q by secret %q", seed, phrase, last, secret)
		}
		if strings.ContainsAny(secret, `,;"`) {
			punctuationCases++
			tail := secret[max(0, len(secret)-4):]
			if tail != "" && !strings.Contains("[REDACTED]", tail) && strings.Contains(out, tail) {
				t.Fatalf("seed %d: punctuation secret left suffix %q: %q", seed, tail, out)
			}
			if context >= 1 && context <= 3 {
				punctuationBareCases++
				scheme := []string{"Bearer", "Basic", "Token"}[context-1]
				first, _, _ := strings.Cut(out, "\n")
				if first != scheme+" [REDACTED]" {
					t.Fatalf("seed %d: punctuation secret after %s = %q", seed, scheme, first)
				}
			}
		}
		switch secret {
		case "A", "Bearer", "Basic", "Token", "http":
			keywordSecretCases++
		}
		if secret == "A" {
			markerFallbackCases++
		}
		marker := chooseRedactionMarker([]string{secret})
		if marker == "" || strings.Contains(marker, secret) {
			t.Fatalf("seed %d: marker %q contains secret %q", seed, marker, secret)
		}
	}
	if headerCases < 5 || bareCases < 8 || urlCases < 3 || percentCases != seeds || splitCases != seeds ||
		punctuationCases < 4 || punctuationBareCases < 1 || keywordSecretCases < 8 || markerFallbackCases < 2 {
		t.Fatalf("property coverage too low: header=%d bare=%d url=%d percent=%d split=%d punctuation=%d punctuationBare=%d keyword=%d markerFallback=%d",
			headerCases, bareCases, urlCases, percentCases, splitCases, punctuationCases, punctuationBareCases, keywordSecretCases, markerFallbackCases)
	}
}
