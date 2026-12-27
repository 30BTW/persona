package office

import (
	"errors"
	"os"
	"strings"
	"testing"
)

const (
	relRoot            = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`
	wordHeaderRelation = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/header"
	typesRoot          = `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`
)

func TestReviewFollowsInternalWordPartsOnlyAndCountsEachOnce(t *testing.T) {
	parts := wordParts(`<w:p/>`)
	parts["word/_rels/document.xml.rels"] = relRoot +
		`<Relationship Id="r1" Type="` + wordHeaderRelation + `" Target="extras/private-name.xml"/>
        <Relationship Id="r2" Type="` + wordHeaderRelation + `" Target="/word/extras/private-name.xml"/>
        <Relationship Id="r3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="https://example.com/private-destination" TargetMode="External"/>
        </Relationships>`
	parts["word/extras/private-name.xml"] = wordPart("hdr", `<w:p><w:ins w:author="private name"><w:r><w:t>private edit</w:t></w:r></w:ins></w:p>`)
	parts["[Content_Types].xml"] = typesRoot + `<Override PartName="/word/private-notes.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/></Types>`
	parts["word/private-notes.xml"] = wordPart("comments", `<w:comment w:id="7"><w:p><w:r><w:t>private note</w:t></w:r></w:p></w:comment>`)
	file := reviewDoc(t, parts)
	result := reviewed(t, file)
	if result.Parts["header"] != 1 || result.Parts["comments"] != 1 || result.Totals.Insertions != 1 || result.Totals.Unreferenced != 1 {
		t.Fatal(result)
	}
	if text := reviewRun(t, 0, file); strings.Contains(text, "private") || strings.Contains(text, "example.com") {
		t.Fatal(text)
	}
	// A detached standard part still ships in the file, even without
	// a relationship from the main story.
	parts["word/footer9.xml"] = strings.ReplaceAll(wordPart("ftr", `<w:p><w:del><w:r><w:delText>withdrawn</w:delText></w:r></w:del></w:p>`), wordTestNS, strictWordNamespace)
	final := reviewed(t, reviewDoc(t, parts), "--section", "changes")
	if final.Matches != 2 || final.Totals.Deletions != 1 {
		t.Fatal(final)
	}
}

func TestWordReviewRejectsUnverifiableDetailsWithoutDisclosingNames(t *testing.T) {
	for _, tc := range []struct{ part, text string }{
		{"word/document.xml", `<w:document xmlns:w="wrong"><w:body/></w:document>`},
		{"word/document.xml", wordPart("document", "")},
		{"word/document.xml", wordPart("document", "<w:body/><w:body/>")},
		{"word/document.xml", "<!DOCTYPE private>" + wordPart("document", "<w:body/>")},
		{"word/document.xml", wordPart("document", `<w:body><w:p><w:r><w:rPr><w:vanish w:val="maybe"/></w:rPr></w:r></w:p></w:body>`)},
		{"word/settings.xml", wordPart("settings", "<w:trackRevisions/><w:trackRevisions/>")},
		{"word/comments.xml", wordPart("comments", `<w:comment w:id="2"/><w:comment w:id="02"/>`)},
		{"word/comments.xml", wordPart("comments", `<w:comment w:id="private"/>`)},
		{"word/comments.xml", wordPart("comments", `<w:comment w:id="2" w:id="4"/>`)},
		{"word/header1.xml", `<private>malformed`},
		{"word/_rels/document.xml.rels", relRoot + `<Relationship Id="1" Type="` + wordHeaderRelation + `" Target="https://example.com/private" TargetMode="External"/></Relationships>`},
		{"word/_rels/document.xml.rels", relRoot + `<Relationship Id="2" Type="` + wordHeaderRelation + `" Target="private-missing.xml"/></Relationships>`},
		{"word/_rels/document.xml.rels", relRoot + `<Relationship Id="3" Type="` + wordHeaderRelation + `" Target="../private.xml"/></Relationships>`},
		{"[Content_Types].xml", typesRoot + `<Override PartName="/word/private.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/></Types>`},
	} {
		parts := wordParts("<w:p/>")
		parts[tc.part] = tc.text
		msg := reviewRun(t, 1, reviewDoc(t, parts))
		if strings.Contains(msg, "private") || strings.Contains(msg, "example.com") {
			t.Fatal(msg)
		}
	}
}

func TestReviewUsesSharedLimitsAndNeverWritesOnRejection(t *testing.T) {
	file := reviewDoc(t, wordParts(`<w:p><w:r><w:t>private</w:t></w:r></w:p>`))
	before, _ := os.ReadFile(file)
	for _, limit := range []func(*checkLimits){
		func(l *checkLimits) { l.zipBytes = 2 },
		func(l *checkLimits) { l.zipEntries = 0 },
		func(l *checkLimits) { l.partBytes = 2 },
		func(l *checkLimits) { l.totalBytes = 4 },
		func(l *checkLimits) { l.xmlDepth = 2 },
		func(l *checkLimits) { l.paraDepth = 0 },
	} {
		l := defaultCheckLimits()
		limit(&l)
		if _, err := inspectWord(reviewOptions{file: file, section: "all", limit: 1}, l); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatal("missing budget error", err)
		}
	}
	if after, _ := os.ReadFile(file); string(before) != string(after) {
		t.Fatal("review wrote to its source")
	}
}

func TestReviewRejectsRepeatedPackageMembersAndUnsupportedInput(t *testing.T) {
	doc := wordParts("<w:p/>")["word/document.xml"]
	raw, err := pack([]part{{"word/document.xml", doc}, {"word/document.xml", doc}})
	if err != nil {
		t.Fatal(err)
	}
	file := reviewDoc(t, wordParts(""))
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	reviewRun(t, 1, file)
	reviewRun(t, 1, reviewDoc(t, map[string]string{"xl/workbook.xml": "<workbook/>"}))
	reviewRun(t, 2, "report.xlsx")
	reviewRun(t, 2, file, file)
	reviewRun(t, 2, file, "--section")
}

func TestReviewReportsDetachedMarkersAndParagraphLocations(t *testing.T) {
	p := wordParts(`<w:tbl><w:tr><w:trPr><w:ins w:id="5"/></w:trPr>
    <w:tc><w:tcPr><w:cellDel w:id="6"/></w:tcPr>
    <w:p><w:r><w:rPr><w:vanish/><w:webHidden/></w:rPr><w:t>First</w:t><w:t>Second</w:t></w:r></w:p>
    </w:tc></w:tr></w:tbl>`)
	file := reviewDoc(t, p)
	got := reviewed(t, file, "--section", "changes")
	if got.Totals.Insertions != 1 || got.Totals.Deletions != 1 || got.Totals.Hidden != 1 || len(got.Findings) != 2 ||
		got.Findings[0].Paragraph != 0 || got.Findings[1].Paragraph != 0 {
		t.Fatal(got)
	}
	hidden := reviewed(t, file, "--section", "hidden", "--excerpts")
	if len(hidden.Findings) != 1 || hidden.Findings[0].Excerpt != "FirstSecond" || hidden.Findings[0].Paragraph != 1 {
		t.Fatal(hidden)
	}
	// No comments in the filtered list still leaves review findings elsewhere.
	comments := reviewed(t, file, "--section", "comments")
	if !comments.HasFindings || comments.Matches != 0 || len(comments.Findings) != 0 {
		t.Fatal(comments)
	}
}
