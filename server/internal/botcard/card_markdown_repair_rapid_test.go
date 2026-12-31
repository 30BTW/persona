package botcard

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// hasUnescapedExternalHTTPImage reports whether s contains any unescaped Markdown image (`![...](http...)`) outside
// fenced/indented code blocks, reference link definitions, and inline code spans.
func hasUnescapedExternalHTTPImage(s string) bool {
	lines := strings.Split(s, "\n")
	tracker := newMarkdownBlockTracker()
	for _, line := range lines {
		if tracker.step(line) || strings.TrimSpace(line) == "" || isRefLinkDefLine(line) {
			continue
		}
		for i := 0; i < len(line); {
			if end, kind := nextNonProseSpan(line, i); kind != nonProseNone {
				if kind == nonProseImage {
					span := line[i:end]
					if closeBracket := findClosingBracket(span, 1); closeBracket > 0 && closeBracket+1 < len(span) && span[closeBracket+1] == '(' {
						dest := parseImageDest(span[closeBracket+2 : len(span)-1])
						if hasHTTPScheme(dest) {
							return true
						}
					}
				}
				i = end
				continue
			}
			i++
		}
	}
	return false
}

func TestMarkdownURLProtectionAndRepairRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"", "!", `\!`, `\\!`, `\`, `\\`, `\\\`,
			"_", "__", "*", "**", "***", "~~",
			"(", "[", "{", "see ", "my_var ", "foo_", "中文",
		}).Draw(t, "prefix")
		scheme := rapid.SampledFrom([]string{"https://", "http://"}).Draw(t, "scheme")
		host := rapid.SampledFrom([]string{
			"example.com",
			"[::1]:8080",
			"*.example.com",
			"grafana.example.com",
			"a{b}^c.example.com",
		}).Draw(t, "host")
		path := rapid.SampledFrom([]string{
			"/plain",
			"/a_b",
			"/~user/a_b",
			"/files/a*b*c",
			"/items/{id}?re=^foo",
			"/explore?expr=rate(http_requests_total{job=~api}[5m])",
			"/q?x=[1]&y=(2)",
			"/mix_a~b*c{d}^e(f)[g]",
		}).Draw(t, "path")
		suffix := rapid.SampledFrom([]string{
			"", "_", "__", "*", "**", "***", "~~",
			")", "]", "}", "(", "[", "{", "[[[", "(((", "{{{",
			".", ",", "!", "。",
		}).Draw(t, "suffix")

		bareLine := prefix + scheme + host + path + suffix

		explicitLabel := rapid.SampledFrom([]string{"doc", "Grafana", "a_b", "x*y"}).Draw(t, "explicitLabel")
		explicitPath := rapid.SampledFrom([]string{
			`/a_b`,
			`/~user/c*d`,
			`/explore?expr=rate(http_requests{job="api|web",re="^v\1` + "`" + `x"}[5m])`,
			`/p_(1)?k=[2]&q={a}^b`,
		}).Draw(t, "explicitPath")
		explicitLine := rapid.SampledFrom([]string{"", "!", `\`, `\\`}).Draw(t, "explicitPrefix") +
			"[" + explicitLabel + "](" + scheme + host + explicitPath + ")"

		autolinkPrefix := rapid.SampledFrom([]string{"", "!", `\!`, `\\!`, `\`, `\\`}).Draw(t, "autolinkPrefix")
		autolinkLine := autolinkPrefix + "<" + scheme + host + path + ">"

		strongLine := rapid.SampledFrom([]string{
			"**label:**text",
			"**foo\\:**bar",
			"**foo\\\\:**bar",
			"**foo\\\\\\:**bar",
			"**foo\\:)**bar",
			"中文**「重点」**说明",
			"a**(foo\\:**bar",
		}).Draw(t, "strongLine")

		fenceCh := rapid.SampledFrom([]string{"`", "~"}).Draw(t, "fenceCh")
		fence := strings.Repeat(fenceCh, rapid.IntRange(3, 4).Draw(t, "fenceLen"))
		fencedBlock := strings.Join([]string{
			fence + "txt",
			"!https://example.com/a_b*c{d}^e",
			`\https://example.com/x_y`,
			`**foo\:**bar`,
			fence,
		}, "\n")

		inlineCode := rapid.SampledFrom([]string{
			"`!https://example.com/a_b*c{d}^e`",
			"``\\https://example.com/x_y **foo\\:**bar``",
			"`_https://example.com/a_b_`",
		}).Draw(t, "inlineCode")

		doc := strings.Join([]string{
			bareLine,
			explicitLine,
			autolinkLine,
			strongLine,
			fencedBlock,
			"prose " + inlineCode + " tail",
		}, "\n")

		// 1. protectMarkdownURLs strict idempotence and invariants.
		p1 := protectMarkdownURLs(doc)
		if p2 := protectMarkdownURLs(p1); p2 != p1 {
			t.Fatalf("protectMarkdownURLs not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, p1, p2)
		}
		if !strings.Contains(p1, fencedBlock) {
			t.Fatalf("protectMarkdownURLs modified fenced code block:\nwant:\n%s\nin:\n%s", fencedBlock, p1)
		}
		if !strings.Contains(p1, inlineCode) {
			t.Fatalf("protectMarkdownURLs modified inline code span %q in:\n%s", inlineCode, p1)
		}
		if strings.Contains(p1, "%5F") || strings.Contains(p1, "%5f") || strings.Contains(p1, "%7E") || strings.Contains(p1, "%7e") {
			t.Fatalf("protectMarkdownURLs percent-encoded RFC 3986 unreserved _ or ~:\n%s", p1)
		}
		if !hasUnescapedExternalHTTPImage(doc) && hasUnescapedExternalHTTPImage(p1) {
			t.Fatalf("protectMarkdownURLs fabricated an unescaped external HTTP image:\ninput:\n%s\noutput:\n%s", doc, p1)
		}

		// 2. repairStrongPunctuation strict idempotence and code invariance.
		r1 := repairStrongPunctuation(doc)
		if r2 := repairStrongPunctuation(r1); r2 != r1 {
			t.Fatalf("repairStrongPunctuation not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, r1, r2)
		}
		if !strings.Contains(r1, fencedBlock) {
			t.Fatalf("repairStrongPunctuation modified fenced code block:\nwant:\n%s\nin:\n%s", fencedBlock, r1)
		}
		if !strings.Contains(r1, inlineCode) {
			t.Fatalf("repairStrongPunctuation modified inline code span %q in:\n%s", inlineCode, r1)
		}

		// 3. Full CardMarkdown pipeline strict idempotence, no fabricated external images, and code invariance.
		c1 := CardMarkdown(doc)
		if c2 := CardMarkdown(c1); c2 != c1 {
			t.Fatalf("CardMarkdown not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, c1, c2)
		}
		if !strings.Contains(c1, fencedBlock) {
			t.Fatalf("CardMarkdown modified fenced code block:\nwant:\n%s\nin:\n%s", fencedBlock, c1)
		}
		if !strings.Contains(c1, inlineCode) {
			t.Fatalf("CardMarkdown modified inline code span %q in:\n%s", inlineCode, c1)
		}
		if hasUnescapedExternalHTTPImage(c1) {
			t.Fatalf("CardMarkdown left or fabricated an unescaped external HTTP image:\ninput:\n%s\noutput:\n%s", doc, c1)
		}
		if strings.Contains(c1, "%5F") || strings.Contains(c1, "%5f") || strings.Contains(c1, "%7E") || strings.Contains(c1, "%7e") {
			t.Fatalf("CardMarkdown percent-encoded RFC 3986 unreserved _ or ~:\n%s", c1)
		}
	})
}

func TestRepairStrongPunctuationBackslashBoundaryRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		before := rapid.SampledFrom([]string{"", " ", "a", "中文", "("}).Draw(t, "before")
		leadPunct := rapid.SampledFrom([]string{"", "(", "「", ":", "!"}).Draw(t, "leadPunct")
		word := rapid.SampledFrom([]string{"foo", "label", "重点"}).Draw(t, "word")
		slashes := strings.Repeat(`\`, rapid.IntRange(0, 4).Draw(t, "slashes"))
		trailPunct := rapid.SampledFrom([]string{":", "：", ")", "）", ":)", "!", ".,"}).Draw(t, "trailPunct")
		after := rapid.SampledFrom([]string{"", " ", "bar", "内容", "."}).Draw(t, "after")

		line := before + "**" + leadPunct + word + slashes + trailPunct + "**" + after
		once := repairStrongPunctuation(line)
		twice := repairStrongPunctuation(once)
		if twice != once {
			t.Fatalf("repairStrongPunctuation not idempotent on %q:\nfirst  %q\nsecond %q", line, once, twice)
		}
		// Never produce an odd backslash run immediately before a closing `**`.
		if idx := strings.LastIndex(once, "**"); idx > 0 && escapedAt(once[:idx]) {
			t.Fatalf("repairStrongPunctuation exposed odd backslash before closing **:\ninput  %q\noutput %q", line, once)
		}
	})
}

func TestLinkAddressEncodingInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http://", "https://"}).Draw(t, "scheme")
		isIPv6 := rapid.Bool().Draw(t, "isIPv6")
		var host string
		if isIPv6 {
			host = rapid.SampledFrom([]string{"[::1]", "[::1]:8080", "[2001:db8::1]:443"}).Draw(t, "ipv6Host")
		} else {
			host = rapid.SampledFrom([]string{
				"example.com",
				"*.example.com",
				"a(b).example.com",
				"h{1}^2.example.com",
			}).Draw(t, "host")
		}
		path := rapid.SampledFrom([]string{
			"",
			"/a_b/~c/d*e",
			`/items/{id}?re=^a|b\c"d` + "`" + `e(f)[g]`,
			"/explore?expr=rate(http_requests_total{job=~api}[5m])",
		}).Draw(t, "path")

		raw := scheme + host + path
		once := linkAddress(raw)
		if twice := linkAddress(once); twice != once {
			t.Fatalf("linkAddress not idempotent on %q: %q -> %q", raw, once, twice)
		}
		idx := strings.Index(once, "://")
		afterScheme := once[idx+3:]
		hostEnd := len(afterScheme)
		if j := strings.IndexAny(afterScheme, "/?#"); j >= 0 {
			hostEnd = j
		}
		encHost, encPath := afterScheme[:hostEnd], afterScheme[hostEnd:]

		if isIPv6 && encHost != host {
			t.Fatalf("IPv6 host altered: got %q, want %q", encHost, host)
		}
		if strings.ContainsAny(encHost, "()*{}^") {
			t.Fatalf("encoded host retained unsafe char: %q", encHost)
		}
		if strings.ContainsAny(encPath, `()[]{}^|\"`+"`") {
			t.Fatalf("encoded path retained unsafe char: %q", encPath)
		}
		if strings.Contains(encPath, "%5F") || strings.Contains(encPath, "%5f") ||
			strings.Contains(encPath, "%7E") || strings.Contains(encPath, "%7e") ||
			strings.Contains(encPath, "%2A") || strings.Contains(encPath, "%2a") {
			t.Fatalf("encoded path percent-encoded preserved char (_, ~, or *): %q", encPath)
		}
	})
}

func TestMultiURLSameLineIdempotenceRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		count := rapid.IntRange(2, 4).Draw(t, "urlCount")
		outerOpen := rapid.SampledFrom([]string{"", "_", "__", "*", "**", "***", "~~", "("}).Draw(t, "outerOpen")
		outerClose := rapid.SampledFrom([]string{"", "_", "__", "*", "**", "***", "~~", ")"}).Draw(t, "outerClose")

		inlineCode := rapid.SampledFrom([]string{
			"`_`",
			"`**`",
			"`~~`",
			"`*`",
			"`https://code.example/_a**b~~c`",
		}).Draw(t, "inlineCode")
		inlinePos := rapid.IntRange(0, count).Draw(t, "inlinePos")

		var parts []string
		for i := 0; i < count; i++ {
			if i == inlinePos {
				parts = append(parts, inlineCode)
			}
			lead := rapid.SampledFrom([]string{
				"", "_", "__", "*", "**", "***", "~~",
				`\_`, `\__`, `\*`, `\**`, `\~~`, `\\_`, `\\**`, `\\~~`,
				"!", `\!`, `\`, `\\`, "(", "see ",
			}).Draw(t, "lead")
			scheme := rapid.SampledFrom([]string{"https://", "http://"}).Draw(t, "scheme")
			host := rapid.SampledFrom([]string{
				"one.example",
				"two.example",
				"three.example",
				"[::1]:8080",
			}).Draw(t, "host")
			path := rapid.SampledFrom([]string{
				"/a",
				"/_b",
				"/__b",
				"/c_",
				"/c__",
				"/a_b_",
				"/a*b",
				"/c*",
				"/a**b",
				"/c**",
				"/a~~b",
				"/c~~",
				"/~u/a_b",
				"/p_(1)",
			}).Draw(t, "path")
			trail := rapid.SampledFrom([]string{
				"", "_", "__", "*", "**", "***", "~~",
				".", ",", ";", ")", "]", "!",
			}).Draw(t, "trail")

			isExplicit := rapid.Bool().Draw(t, "isExplicit")
			if isExplicit {
				label := rapid.SampledFrom([]string{"doc", "a_b", "x*y", "s~~t"}).Draw(t, "label")
				parts = append(parts, lead+"["+label+"]("+scheme+host+path+")"+trail)
			} else {
				parts = append(parts, lead+scheme+host+path+trail)
			}
		}
		if inlinePos == count {
			parts = append(parts, inlineCode)
		}

		sep := rapid.SampledFrom([]string{" ", "  ", ", ", "; ", " | "}).Draw(t, "sep")
		line := outerOpen + strings.Join(parts, sep) + outerClose

		fencedBlock := strings.Join([]string{
			"```",
			"https://one.example/_b https://two.example/c_",
			"https://one.example/a**b https://two.example/c**",
			"```",
		}, "\n")
		doc := line + "\n" + fencedBlock

		p1 := protectMarkdownURLs(doc)
		if p2 := protectMarkdownURLs(p1); p2 != p1 {
			t.Fatalf("protectMarkdownURLs not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, p1, p2)
		}
		if !strings.Contains(p1, inlineCode) {
			t.Fatalf("protectMarkdownURLs altered inline code span %q in:\n%s", inlineCode, p1)
		}
		if !strings.Contains(p1, fencedBlock) {
			t.Fatalf("protectMarkdownURLs altered fenced code block in:\n%s", p1)
		}
		if strings.Contains(p1, "%5F") || strings.Contains(p1, "%5f") || strings.Contains(p1, "%7E") || strings.Contains(p1, "%7e") {
			t.Fatalf("protectMarkdownURLs percent-encoded _ or ~:\n%s", p1)
		}
		if !hasUnescapedExternalHTTPImage(doc) && hasUnescapedExternalHTTPImage(p1) {
			t.Fatalf("protectMarkdownURLs forged external image:\ninput:\n%s\noutput:\n%s", doc, p1)
		}

		c1 := CardMarkdown(doc)
		if c2 := CardMarkdown(c1); c2 != c1 {
			t.Fatalf("CardMarkdown not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, c1, c2)
		}
		if !strings.Contains(c1, inlineCode) {
			t.Fatalf("CardMarkdown altered inline code span %q in:\n%s", inlineCode, c1)
		}
		if !strings.Contains(c1, fencedBlock) {
			t.Fatalf("CardMarkdown altered fenced code block in:\n%s", c1)
		}
		if strings.Contains(c1, "%5F") || strings.Contains(c1, "%5f") || strings.Contains(c1, "%7E") || strings.Contains(c1, "%7e") {
			t.Fatalf("CardMarkdown percent-encoded _ or ~:\n%s", c1)
		}
		if hasUnescapedExternalHTTPImage(c1) {
			t.Fatalf("CardMarkdown left or forged external image:\ninput:\n%s\noutput:\n%s", doc, c1)
		}
	})
}
