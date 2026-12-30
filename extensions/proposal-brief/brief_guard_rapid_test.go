package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func drawGroundedPath(rt *rapid.T, label string) string {
	var b strings.Builder
	segs := rapid.IntRange(1, 2).Draw(rt, label+".segs")
	for i := 0; i < segs; i++ {
		b.WriteByte('/')
		b.WriteString(rapid.StringMatching(`[a-z][a-z0-9]{1,5}`).Draw(rt, fmt.Sprintf("%s.word%d", label, i)))
		switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%s.shape%d", label, i)) {
		case 1:
			inner := rapid.StringMatching(`[a-z]{2,5}`).Draw(rt, fmt.Sprintf("%s.paren%d", label, i))
			b.WriteString("_(" + inner + ")")
		case 2:
			b.WriteString(",x;y")
		}
	}
	b.WriteString("/")
	b.WriteString(rapid.StringMatching(`[a-z][a-z0-9]{1,5}`).Draw(rt, label+".tail"))
	return b.String()
}

// TestRapidURLGroundingEntityAndDangerousSchemes checks URL allowlisting,
// HTML-entity decoding and standalone dangerous-scheme blocking invariants
// with anti-vacuity coverage counters.
func TestRapidURLGroundingEntityAndDangerousSchemes(t *testing.T) {
	hosts := []string{"docs.example.org", "example.com", "198.51.100.7"}
	schemes := []string{"https", "http"}
	queries := []string{"?a=1&b=2", "?q=x&p=1"}
	benignProse := []string{
		"Summary data: 100 rows stay in the appendix.",
		"Open about: the plan and ledger notes.",
		"Keep file: config.yaml in the appendix notes.",
		"The java: runtime note stays in the appendix.",
		"Details about: pending review remain in the appendix.",
	}

	var (
		groundedAllowed         int
		entityAllowed           int
		ungroundedReject        int
		forgedRejected          int
		pairedAllowed           int
		missingParenReject      int
		unclosedSourceNoPollute int
		angleUnclosedReject     int
		dangerousRejected       int
		benignAllowed           int
	)

	rapid.Check(t, func(rt *rapid.T) {
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		query := rapid.SampledFrom(queries).Draw(rt, "query")
		path := drawGroundedPath(rt, "path")
		url := scheme + "://" + host + path + query
		encodedURL := strings.ReplaceAll(url, "&", "&amp;")

		bodyRaw := "Proposal citing " + url + " in the source."
		bodyEncoded := "Proposal citing " + encodedURL + " in the source."

		for _, tc := range []struct {
			name string
			body string
			cand string
		}{
			{"bare_raw", bodyRaw, "See " + url + " in the appendix."},
			{"markdown_raw", bodyRaw, "See [ref](" + url + ") in the appendix."},
			{"markdown_encoded", bodyRaw, "See [ref](" + encodedURL + ") in the appendix."},
			{"bare_encoded", bodyRaw, "See " + encodedURL + " in the appendix."},
			{"source_encoded_raw_candidate", bodyEncoded, "See " + url + " in the appendix."},
			{"source_encoded_markdown", bodyEncoded, "See [ref](" + url + ") in the appendix."},
		} {
			if hasInventedURL(tc.cand, tc.body) {
				rt.Fatalf("%s: grounded URL %q rejected for body %q", tc.name, tc.cand, tc.body)
			}
			groundedAllowed++
			if tc.name == "markdown_encoded" || tc.name == "bare_encoded" {
				entityAllowed++
			}
		}

		mutatedHost := strings.Replace(url, host, "evil.example.com", 1)
		if !hasInventedURL("See "+mutatedHost+" in the appendix.", bodyRaw) {
			rt.Fatalf("mutated host URL %q must be rejected", mutatedHost)
		}
		ungroundedReject++
		if !hasInventedURL("See [ref]("+mutatedHost+") in the appendix.", bodyRaw) {
			rt.Fatalf("markdown mutated host URL %q must be rejected", mutatedHost)
		}
		ungroundedReject++

		mutatedQuery := strings.Replace(url, query, query+"&extra=9", 1)
		if !hasInventedURL("See [ref]("+mutatedQuery+") in the appendix.", bodyRaw) {
			rt.Fatalf("mutated query URL %q must be rejected", mutatedQuery)
		}
		ungroundedReject++

		truncatedPath := path[:len(path)-1]
		truncatedURL := strings.Replace(url, path, truncatedPath, 1)
		if !hasInventedURL("See [ref]("+truncatedURL+") in the appendix.", bodyRaw) {
			rt.Fatalf("truncated URL %q must be rejected", truncatedURL)
		}
		ungroundedReject++

		for _, suffix := range []string{"(evil)", ",evil", ";evil"} {
			forged := url + suffix
			if !hasInventedURL("See "+forged+" in the appendix.", bodyRaw) {
				rt.Fatalf("forged bare URL suffix %q must be rejected", forged)
			}
			forgedRejected++
		}

		inner := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "parenInner")
		parenURL := scheme + "://" + host + "/Go_(" + inner + ")"
		parenBody := "Proposal citing " + parenURL + " in the source."
		for _, cand := range []string{
			"See " + parenURL + " in the appendix.",
			"See [Go](" + parenURL + ") in the appendix.",
			"See " + parenURL + ". in the appendix.",
		} {
			if hasInventedURL(cand, parenBody) {
				rt.Fatalf("grounded paired-paren URL candidate %q must be allowed", cand)
			}
			pairedAllowed++
		}
		missingParen := strings.TrimSuffix(parenURL, ")")
		for _, cand := range []string{
			"See " + missingParen + " in the appendix.",
			"See [Go](" + missingParen + ") in the appendix.",
		} {
			if !hasInventedURL(cand, parenBody) {
				rt.Fatalf("missing-paren URL candidate %q must be rejected", cand)
			}
			missingParenReject++
		}

		unclosedSourceBody := "Proposal citing [Go](" + parenURL + " in the source."
		for _, cand := range []string{
			"See " + missingParen + " in the appendix.",
			"See [Go](" + missingParen + ") in the appendix.",
		} {
			if !hasInventedURL(cand, unclosedSourceBody) {
				rt.Fatalf("unclosed source link polluted allowlist for candidate %q", cand)
			}
		}
		for _, cand := range []string{
			"See " + parenURL + " in the appendix.",
			"See [Go](" + parenURL + ") in the appendix.",
		} {
			if hasInventedURL(cand, unclosedSourceBody) {
				rt.Fatalf("grounded paired-paren URL %q rejected for unclosed source body", cand)
			}
		}
		unclosedSourceNoPollute++

		angleTail := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "angleTail")
		angleSourceBody := "Proposal citing [Go](<" + parenURL + ">) in the source."
		if hasInventedURL("See [Go](<"+parenURL+">) in the appendix.", angleSourceBody) {
			rt.Fatalf("grounded angle-bracket link %q must be allowed", parenURL)
		}
		for _, cand := range []string{
			"See [x](<//evil.example/" + angleTail + " (" + inner + ">) in the appendix.",
			"See [x](<//evil.example/" + angleTail + " (" + inner + "> in the appendix.",
			"See [x](<" + parenURL + " (" + angleTail + ">) in the appendix.",
			"See [x](<//evil.example/" + angleTail + "<" + inner + "> in the appendix.",
			"See [x](<//evil.example/" + angleTail + "<" + inner + ">) in the appendix.",
			"See [x](<//evil.example/" + angleTail,
			"See [x](<//evil.example/" + angleTail + "\nin the appendix.",
			"See [x](<//evil.example/" + angleTail + ") in the appendix.",
		} {
			if !hasInventedURL(cand, angleSourceBody) {
				rt.Fatalf("angle-bracket unclosed destination %q must be rejected", cand)
			}
		}
		angleUnclosedReject++

		schemeCases := []struct {
			name    string
			payload string
		}{
			{"javascript", "alert(1)"},
			{"vbscript", "msgbox(1)"},
			{"data", "text/html,hello"},
			{"file", "/etc/passwd"},
			{"about", "blank"},
		}
		sc := schemeCases[rapid.IntRange(0, len(schemeCases)-1).Draw(rt, "schemeCase")]
		sep := rapid.SampledFrom([]string{"\t", "\n", " "}).Draw(rt, "sep")
		pos := rapid.IntRange(1, len(sc.name)).Draw(rt, "insertPos")
		obfuscated := sc.name[:pos] + sep + sc.name[pos:] + ":" + sc.payload
		if !hasStandaloneDangerousScheme(obfuscated) {
			rt.Fatalf("obfuscated scheme %q must be detected", obfuscated)
		}
		if !hasInventedURL("Run "+obfuscated+" in the appendix notes.", "") {
			rt.Fatalf("obfuscated scheme candidate %q must be rejected", obfuscated)
		}
		dangerousRejected++

		prose := rapid.SampledFrom(benignProse).Draw(rt, "benign")
		if hasStandaloneDangerousScheme(prose) {
			rt.Fatalf("benign prose %q falsely flagged", prose)
		}
		if hasInventedURL(prose, "") {
			rt.Fatalf("benign prose %q falsely rejected", prose)
		}
		benignAllowed++
	})

	for _, c := range []struct {
		name  string
		count int
	}{
		{"groundedAllowed", groundedAllowed},
		{"entityAllowed", entityAllowed},
		{"ungroundedReject", ungroundedReject},
		{"forgedRejected", forgedRejected},
		{"pairedAllowed", pairedAllowed},
		{"missingParenReject", missingParenReject},
		{"unclosedSourceNoPollute", unclosedSourceNoPollute},
		{"angleUnclosedReject", angleUnclosedReject},
		{"dangerousRejected", dangerousRejected},
		{"benignAllowed", benignAllowed},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}

// TestRapidInlineCodeSpanStripping checks stripInlineCodeSpans against the
// independent single-line reference implementation and structural invariants.
func TestRapidInlineCodeSpanStripping(t *testing.T) {
	tokens := []string{"`", "``", "```", "````", "abc", " 73829104 ", " KRONOS ", "x", "中"}

	var (
		matchedCount      int
		unmatchedCount    int
		mixedLengthsCount int
	)

	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.IntRange(3, 18).Draw(rt, "parts")
		var sb strings.Builder
		runLens := map[int]bool{}
		for p := 0; p < parts; p++ {
			tok := rapid.SampledFrom(tokens).Draw(rt, fmt.Sprintf("tok%d", p))
			sb.WriteString(tok)
			if tok[0] == '`' {
				runLens[len(tok)] = true
			}
		}
		line := sb.String()
		got := stripInlineCodeSpans(line)
		want := referenceStripInlineCodeLine(line)
		if got != want {
			rt.Fatalf("stripInlineCodeSpans(%q) = %q, want %q", line, got, want)
		}
		if len(got) > len(line) {
			rt.Fatalf("stripInlineCodeSpans grew %q into %q", line, got)
		}
		if len(runLens) >= 2 {
			mixedLengthsCount++
		}
		if got != line {
			matchedCount++
		} else if strings.ContainsRune(line, '`') {
			unmatchedCount++
		}

		runA := rapid.IntRange(1, 4).Draw(rt, "runA")
		runB := rapid.IntRange(1, 4).Draw(rt, "runB")
		if runB == runA {
			runB = runB%4 + 1
		}
		word := rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "word")
		guaranteed := strings.Repeat("`", runA) + word + strings.Repeat("`", runA) +
			" tail " + strings.Repeat("`", runB)
		gotGuaranteed := stripInlineCodeSpans(guaranteed)
		wantGuaranteed := referenceStripInlineCodeLine(guaranteed)
		if gotGuaranteed != wantGuaranteed {
			rt.Fatalf("stripInlineCodeSpans(%q) = %q, want %q", guaranteed, gotGuaranteed, wantGuaranteed)
		}
		if gotGuaranteed == guaranteed {
			rt.Fatalf("matched span in %q was not stripped", guaranteed)
		}
		if !strings.ContainsRune(gotGuaranteed, '`') {
			rt.Fatalf("unmatched backtick run in %q was swallowed: %q", guaranteed, gotGuaranteed)
		}
		matchedCount++
		unmatchedCount++
		mixedLengthsCount++
	})

	for _, c := range []struct {
		name  string
		count int
	}{
		{"matchedCount", matchedCount},
		{"unmatchedCount", unmatchedCount},
		{"mixedLengthsCount", mixedLengthsCount},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}

func referenceStripMarkdownLinks(s string) string {
	var b strings.Builder
	for start := 0; start < len(s); {
		nl := strings.IndexByte(s[start:], '\n')
		var line string
		if nl < 0 {
			line = s[start:]
			start = len(s)
		} else {
			line = s[start : start+nl]
			start += nl + 1
		}
		for i := 0; i < len(line); {
			if line[i] == '[' {
				closeBracket := findSameLineCloseBracket(line, i+1)
				if closeBracket > i && closeBracket+1 < len(line) && line[closeBracket+1] == '(' {
					closeParen := findBalancedSameLineParen(line, closeBracket+2)
					if closeParen > closeBracket+1 {
						inner := strings.TrimSpace(line[closeBracket+2 : closeParen])
						if inner != "" && !strings.ContainsAny(inner, "\n\r") {
							b.WriteByte(' ')
							i = closeParen + 1
							continue
						}
					}
				}
			}
			b.WriteByte(line[i])
			i++
		}
		if nl >= 0 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// TestRapidMarkdownLinkStripping checks stripMarkdownLinks against the
// independent reference implementation and link-removal invariants.
func TestRapidMarkdownLinkStripping(t *testing.T) {
	tokens := []string{"[", "]", "(", ")", "label", "text", "url", " ", "[a](b)", "[x](", "](y)", "((", "))"}
	dests := []string{
		"https://docs.example.org/a",
		"https://docs.example.org/Go_(programming_language)",
		"https://docs.example.org/a,b;c",
	}

	var (
		linksStripped      int
		unmatchedPreserved int
		nestedParenDests   int
	)

	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.IntRange(1, 14).Draw(rt, "parts")
		var sb strings.Builder
		for p := 0; p < parts; p++ {
			sb.WriteString(rapid.SampledFrom(tokens).Draw(rt, fmt.Sprintf("tok%d", p)))
		}
		line := sb.String()
		got := stripMarkdownLinks(line)
		want := referenceStripMarkdownLinks(line)
		if got != want {
			rt.Fatalf("stripMarkdownLinks(%q) = %q, want %q", line, got, want)
		}
		if len(got) > len(line) {
			rt.Fatalf("stripMarkdownLinks grew %q into %q", line, got)
		}
		if got != line && strings.Contains(line, "](") {
			linksStripped++
		}
		if got == line && strings.ContainsAny(line, "[]()") {
			unmatchedPreserved++
		}

		label := rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "label")
		for _, dest := range dests {
			linkLine := "prefix [" + label + "](" + dest + ") suffix"
			gotLink := stripMarkdownLinks(linkLine)
			wantLink := referenceStripMarkdownLinks(linkLine)
			if gotLink != wantLink {
				rt.Fatalf("stripMarkdownLinks(%q) = %q, want %q", linkLine, gotLink, wantLink)
			}
			if strings.Contains(gotLink, dest) || strings.Contains(gotLink, "](") {
				rt.Fatalf("link %q was not stripped: %q", linkLine, gotLink)
			}
			if !strings.HasPrefix(gotLink, "prefix ") || !strings.HasSuffix(gotLink, " suffix") {
				rt.Fatalf("link stripping damaged surrounding text: %q", gotLink)
			}
			linksStripped++
			if strings.Contains(dest, "(") {
				nestedParenDests++
			}
		}
		if got != line && strings.ContainsAny(line, "[]()") {
			unmatchedPreserved++
		}
		unmatchedLine := "plain [text without close"
		gotUnmatched := stripMarkdownLinks(unmatchedLine)
		if gotUnmatched != unmatchedLine || gotUnmatched != referenceStripMarkdownLinks(unmatchedLine) {
			rt.Fatalf("unmatched bracket text changed: %q -> %q", unmatchedLine, gotUnmatched)
		}
		unmatchedPreserved++
	})

	for _, c := range []struct {
		name  string
		count int
	}{
		{"linksStripped", linksStripped},
		{"unmatchedPreserved", unmatchedPreserved},
		{"nestedParenDests", nestedParenDests},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}

// TestRapidParenthesizedBusinessLabelTracking checks the tail-window label
// invariant and the bare-ID suppression behavior across long paddings.
func TestRapidParenthesizedBusinessLabelTracking(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	padTokens := []string{"  ", "é", "id:", "no.", "number ", "code "}
	labels := []string{"Billing", "结算工单"}

	var (
		labeledSuppressed int
		unlabeledFlagged  int
		longPads          int
		multibytePads     int
	)

	rapid.Check(t, func(rt *rapid.T) {
		padLen := rapid.IntRange(260, 320).Draw(rt, "padLen")
		var pad strings.Builder
		pad.WriteString("é")
		for i := 0; i < padLen; i++ {
			pad.WriteString(rapid.SampledFrom(padTokens).Draw(rt, fmt.Sprintf("padTok%d", i)))
		}
		padText := pad.String()
		if len(padText) > 512 {
			longPads++
		}
		if strings.Contains(padText, "é") {
			multibytePads++
		}

		labeledTail := padText + " Billing "
		if !looksLikeBusinessLabelTailBounded(labeledTail, 512) {
			rt.Fatalf("tail window missed trailing label in %q", labeledTail)
		}
		if looksLikeBusinessLabelTailBounded(padText+" ", 512) {
			rt.Fatalf("tail window falsely found label in %q", padText)
		}

		label := rapid.SampledFrom(labels).Draw(rt, "label")
		labeledDoc := "## Background\n(" + padText + " " + label + " 73829104)\n"
		rep := PrecheckProposalDoc(labeledDoc, nil, nil, now)
		if slices.Contains(rep.FlaggedBareIDs(), "73829104") {
			rt.Fatalf("labeled ID was flagged for doc %q: %v", labeledDoc, rep.FlaggedBareIDs())
		}
		labeledSuppressed++

		unlabeledDoc := "## Background\n(" + padText + " 73829104)\n"
		repUnlabeled := PrecheckProposalDoc(unlabeledDoc, nil, nil, now)
		if !slices.Contains(repUnlabeled.FlaggedBareIDs(), "73829104") {
			rt.Fatalf("unlabeled ID was missed for doc %q: %v", unlabeledDoc, repUnlabeled.FlaggedBareIDs())
		}
		unlabeledFlagged++

		multiDoc := "## Background\n(" + padText + " " + label + " 73829104 76543210)\n"
		repMulti := PrecheckProposalDoc(multiDoc, nil, nil, now)
		if slices.Contains(repMulti.FlaggedBareIDs(), "73829104") ||
			slices.Contains(repMulti.FlaggedBareIDs(), "76543210") {
			rt.Fatalf("labeled IDs were flagged for doc %q: %v", multiDoc, repMulti.FlaggedBareIDs())
		}
		labeledSuppressed++

		for _, boundary := range []string{
			strings.Repeat("number ", 75) + "  ",
			strings.Repeat("code ", 104) + "   ",
		} {
			if looksLikeBusinessLabelTailBounded(boundary, 512) {
				rt.Fatalf("tail window split generic tag in %q", boundary)
			}
			boundaryDoc := "## Background\n(" + boundary + "73829104)\n"
			repBoundary := PrecheckProposalDoc(boundaryDoc, nil, nil, now)
			if !slices.Contains(repBoundary.FlaggedBareIDs(), "73829104") {
				rt.Fatalf("generic tag boundary suppressed bare ID: %v", repBoundary.FlaggedBareIDs())
			}
		}
	})

	for _, c := range []struct {
		name  string
		count int
	}{
		{"labeledSuppressed", labeledSuppressed},
		{"unlabeledFlagged", unlabeledFlagged},
		{"longPads", longPads},
		{"multibytePads", multibytePads},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}
