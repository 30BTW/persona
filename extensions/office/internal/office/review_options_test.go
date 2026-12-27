package office

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWordReviewPagesAreBoundToTheDocumentAndDisclosure(t *testing.T) {
	parts := wordParts(strings.Repeat(`<w:p><w:ins><w:r><w:t>changed word</w:t></w:r></w:ins></w:p>`, 9) +
		`<w:p><w:r><w:rPr><w:webHidden/></w:rPr><w:t>` + strings.Repeat("界", 200) + `</w:t></w:r></w:p>`)
	file := reviewDoc(t, parts)
	first := reviewed(t, file, "--limit", "3")
	if first.Matches != 10 || len(first.Findings) != 3 || first.Next != 3 || first.Totals.Insertions != 9 || len(first.Revision) != 64 {
		t.Fatal(first)
	}
	jump := []string{"--offset", strconv.Itoa(first.Next), "--revision", first.Revision}
	last := reviewed(t, file, jump...)
	if len(last.Findings) != 7 || last.Next != 0 || last.Totals != first.Totals || last.Findings[0].Paragraph != 4 {
		t.Fatal(last)
	}
	for _, extra := range [][]string{{"--excerpts"}, {"--section", "changes"}} {
		args := append([]string{file}, jump...)
		reviewRun(t, 1, append(args, extra...)...)
	}
	hidden := reviewed(t, file, "--section", "hidden", "--excerpts")
	if hidden.Matches != 1 || len(hidden.Findings) != 1 || hidden.Totals != first.Totals || !hidden.Findings[0].Clipped || utf8.RuneCountInString(hidden.Findings[0].Excerpt) != 120 {
		t.Fatal(hidden)
	}
	if err := os.WriteFile(file, makeZip(t, wordParts("")), 0600); err != nil {
		t.Fatal(err)
	}
	if text := reviewRun(t, 1, append([]string{file}, jump...)...); !strings.Contains(text, "changed") {
		t.Fatal(text)
	}
	for _, bad := range [][]string{{"--excerpts", "--excerpts"}, {"--section", "notes"}, {"--limit", "0"}, {"--limit", "101"}, {"--offset", "2"}, {"--offset", "-1"}, {"--revision", "xyz"}, {"--values"}, {"--limit", "1", "--limit", "2"}, {"-o", "out.docx"}} {
		reviewRun(t, 2, append([]string{file}, bad...)...)
	}
}

func TestWordReviewTrackingOnlyAndNormalGeneratedFile(t *testing.T) {
	folder := t.TempDir()
	source := filepath.Join(folder, "test.md")
	if err := os.WriteFile(source, []byte("# Note\n\nPrivate sentence."), 0600); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic strings.Builder
	if code := Main([]string{"docx", source}, &output, &diagnostic); code != 0 {
		t.Fatal(diagnostic.String())
	}
	r := reviewed(t, filepath.Join(folder, "test.docx"))
	if r.Tracking || r.Matches != 0 || r.HasFindings {
		t.Fatal(r)
	}
	p := wordParts("<w:p/>")
	p["word/settings.xml"] = wordPart("settings", "<w:trackRevisions/>")
	r = reviewed(t, reviewDoc(t, p))
	if !r.Tracking || r.HasFindings || r.Matches != 0 {
		t.Fatal("tracking flag treated as retained content", r)
	}
	txt, _ := json.Marshal(r)
	if !strings.Contains(string(txt), `"findings":[]`) {
		t.Fatal("missing empty list")
	}
}

func TestWordReviewSeparatesNestedTextBoxesAndHistoricalFormatting(t *testing.T) {
	p := wordParts(`<w:p><w:r><w:rPr><w:vanish/></w:rPr><w:t>First</w:t>
    <w:drawing><w:txbxContent><w:p><w:r><w:t>Visible inner</w:t></w:r></w:p></w:txbxContent></w:drawing>
    <w:t>Last</w:t></w:r></w:p><w:p><w:r><w:delText>Retained deletion</w:delText></w:r></w:p>
    <w:p><w:r><w:rPr><w:vanish w:val="0"/><w:specVanish/></w:rPr><w:t>Other run</w:t></w:r></w:p>`)
	r := reviewed(t, reviewDoc(t, p), "--excerpts")
	if r.Totals.Hidden != 2 || r.Totals.DetachedDeletion != 1 || len(r.Findings) != 3 ||
		r.Findings[0].Excerpt != "FirstLast" || r.Findings[1].Paragraph != 3 || r.Findings[1].Kind != "deleted_text" || r.Findings[2].Excerpt != "Other run" {
		t.Fatal(r)
	}
}
