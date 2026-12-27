package office

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHiddenRunBeginningWithDeletedTextStopsAtItsOwnBoundary(t *testing.T) {
	parts := wordParts(`<w:p>
        <w:r><w:rPr><w:vanish/></w:rPr><w:delText>removed</w:delText><w:t>hidden</w:t></w:r>
        <w:r><w:t>unrelated</w:t></w:r>
        <w:r><w:delText>second</w:delText></w:r>
    </w:p>`)
	file := reviewDoc(t, parts)
	got := reviewed(t, file, "--excerpts")
	if len(got.Findings) != 3 {
		t.Fatal(got)
	}
	for i, want := range []string{"removed", "removedhidden", "second"} {
		if got.Findings[i].Excerpt != want || got.Findings[i].Clipped {
			t.Fatalf("row %d: %+v", i, got.Findings)
		}
	}
	if strings.Contains(reviewRun(t, 0, file, "--excerpts"), "unrelated") {
		t.Fatal("unrelated run leaked into a finding")
	}
}

func TestDeletedInstructionAndHiddenInstructionStayInScope(t *testing.T) {
	parts := wordParts(`<w:p>
        <w:r><w:rPr><w:webHidden/></w:rPr><w:instrText> PRIVATEFIELD </w:instrText></w:r>
        <w:r><w:rPr><w:vanish/></w:rPr><w:delInstrText>EARLIER</w:delInstrText><w:t>hidden tail</w:t></w:r>
        <w:r><w:t>visible tail</w:t></w:r>
    </w:p>`)
	file := reviewDoc(t, parts)
	hidden := reviewed(t, file, "--section", "hidden", "--excerpts")
	if hidden.Totals.Hidden != 2 || len(hidden.Findings) != 2 || hidden.Findings[0].Excerpt != " PRIVATEFIELD " || hidden.Findings[1].Excerpt != "EARLIERhidden tail" {
		t.Fatal(hidden)
	}
	deleted := reviewed(t, file, "--section", "changes", "--excerpts")
	if deleted.Totals.DetachedDeletion != 1 || len(deleted.Findings) != 1 || deleted.Findings[0].Excerpt != "EARLIER" {
		t.Fatal(deleted)
	}
	text := reviewRun(t, 0, file)
	for _, v := range []string{"PRIVATEFIELD", "EARLIER", "hidden tail", "visible tail"} {
		if strings.Contains(text, v) {
			t.Fatal(text)
		}
	}
}

func TestRepeatedHiddenDeletionsFlushBeforeLaterText(t *testing.T) {
	var body strings.Builder
	for i := range 20 {
		body.WriteString(`<w:p><w:r><w:rPr><w:vanish/></w:rPr><w:delText>`)
		body.WriteString(strings.Repeat("界", i+1))
		body.WriteString(`</w:delText><w:t>` + strings.Repeat("x", 130) + `</w:t></w:r><w:r><w:t>public</w:t></w:r></w:p>`)
	}
	got := reviewed(t, reviewDoc(t, wordParts(body.String())), "--excerpts", "--limit", "100")
	if len(got.Findings) != 40 {
		t.Fatal(got.Matches)
	}
	for i, f := range got.Findings {
		if i%2 == 0 {
			if f.Clipped || f.Excerpt != strings.Repeat("界", 1+i/2) {
				t.Fatal(i, f)
			}
		} else if !f.Clipped || utf8.RuneCountInString(f.Excerpt) != 120 || !strings.HasPrefix(f.Excerpt, strings.Repeat("界", 1+i/2)) {
			t.Fatal(i, f)
		}
	}
}
