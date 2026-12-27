package office

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const (
	beginField  = `<w:r><w:fldChar w:fldCharType="begin"/></w:r>`
	divideField = `<w:r><w:fldChar w:fldCharType="separate"/></w:r>`
	endField    = `<w:r><w:fldChar w:fldCharType="end"/></w:r>`
)

func instruction(s string) string { return "<w:r><w:instrText>" + esc(s) + "</w:instrText></w:r>" }
func resultRun(s string) string   { return "<w:r><w:t>" + esc(s) + "</w:t></w:r>" }

func TestWordFieldsSeparateCodesResultsAndEditorialExcerpts(t *testing.T) {
	body := "<w:p>" + beginField + instruction(" HYPER") + instruction(`LINK "https://example.com/private" `) + divideField +
		resultRun("visible link") + endField + `<w:fldSimple w:instr=" PAGE "><w:r><w:t>42</w:t></w:r></w:fldSimple></w:p>` +
		`<w:p><w:r><w:delInstrText> DOCPROPERTY internal_name </w:delInstrText></w:r></w:p>`
	file := reviewDoc(t, wordParts(body))
	before, _ := os.ReadFile(file)
	public := reviewRun(t, 0, file)
	for _, v := range []string{"visible link", "42</", "HYPERLINK", "example.com", "internal_name", "private", "DOCPROPERTY"} {
		if strings.Contains(public, v) {
			t.Fatal("disclosed field details", v)
		}
	}
	r := reviewed(t, file, "--section", "fields", "--excerpts")
	if len(r.Findings) != 3 || r.Totals.Fields != 3 || r.Totals.DeletedFields != 1 || r.Totals.IncompleteFields != 1 || r.Totals.DetachedDeletion != 1 {
		t.Fatal(r)
	}
	link, page, removed := r.Findings[0], r.Findings[1], r.Findings[2]
	if link.FieldKind != "external" || link.FieldForm != "complex" || link.Excerpt != ` HYPERLINK "https://example.com/private" ` || !link.HasResult || link.Incomplete {
		t.Fatal(link)
	}
	if page.FieldForm != "simple" || page.Excerpt != " PAGE " || page.FieldKind != "page" || page.Paragraph != 1 {
		t.Fatal(page)
	}
	if !removed.Deleted || !removed.Incomplete || removed.FieldKind != "property" || removed.Excerpt != " DOCPROPERTY internal_name " || removed.Paragraph != 2 {
		t.Fatal(removed)
	}
	if text := reviewRun(t, 0, file, "--section", "changes", "--excerpts"); strings.Contains(text, "HYPERLINK") || !strings.Contains(text, "internal_name") {
		t.Fatal(text)
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(before, after) {
		t.Fatal("review edited the document")
	}
}

func TestNestedWordFieldsRetainSeparateInstructionsAcrossParagraphs(t *testing.T) {
	body := "<w:p>" + beginField + instruction(" IF ") + beginField + instruction(" MERGEFIELD private_item ") + divideField + resultRun("nested display") + endField +
		"</w:p><w:p>" + instruction(" suffix ") + divideField + resultRun("outer display") + endField + "</w:p>"
	parts := wordParts(body)
	parts["word/header1.xml"] = wordPart("hdr", "<w:p>"+beginField+instruction("DATE")+endField+"</w:p>")
	file := reviewDoc(t, parts)
	r := reviewed(t, file, "--section", "fields", "--excerpts")
	if len(r.Findings) != 3 || r.Totals.IncompleteFields != 0 {
		t.Fatal(r)
	}
	if r.Findings[0].Excerpt != " IF  suffix " || r.Findings[0].Paragraph != 1 || r.Findings[1].FieldKind != "merge" ||
		r.Findings[1].Excerpt != " MERGEFIELD private_item " || r.Findings[2].Part != "header" || r.Findings[2].FieldKind != "date_time" {
		t.Fatal(r.Findings)
	}
	raw, _ := json.Marshal(r)
	if bytes.Contains(raw, []byte("display")) {
		t.Fatal("field result leaked into code list")
	}
}

func TestUnfinishedWordFieldsCannotCaptureAnotherStory(t *testing.T) {
	parts := wordParts("<w:p>" + beginField + instruction(" REF private ") +
		"<w:r><w:drawing><w:txbxContent><w:p>" + instruction("detached") + endField + "</w:p></w:txbxContent></w:drawing></w:r></w:p>")
	parts["word/footnotes.xml"] = wordPart("footnotes", `<w:footnote w:id="1"><w:p>`+beginField+instruction("PAGE")+`</w:p></w:footnote>
        <w:footnote w:id="2"><w:p>`+instruction("second note")+endField+`</w:p></w:footnote>`)
	out := reviewed(t, reviewDoc(t, parts), "--section", "fields", "--excerpts")
	if out.Totals.Fields != 4 || out.Totals.IncompleteFields != 4 || out.Totals.UnmatchedFieldMarkers != 2 || out.Matches != 6 {
		t.Fatal(out)
	}
	if out.Findings[0].Excerpt != " REF private " || out.Findings[3].Excerpt != "PAGE" {
		t.Fatal(out.Findings)
	}
}

func TestWordReviewPagesFieldInventoryWithoutMixingModes(t *testing.T) {
	parts := wordParts("<w:p>" + strings.Repeat(beginField+instruction("REf "+strings.Repeat("界", 146))+divideField+resultRun("private display")+endField, 5) + "</w:p>")
	file := reviewDoc(t, parts)
	page := reviewed(t, file, "--section", "fields", "--excerpts", "--limit", "2")
	if page.Next != 2 || page.Matches != 5 || page.Totals.Fields != 5 || !page.Findings[0].Clipped || len([]rune(page.Findings[0].Excerpt)) != 120 {
		t.Fatal(page)
	}
	last := reviewed(t, file, "--section", "fields", "--excerpts", "--revision", page.Revision, "--offset", "2")
	if len(last.Findings) != 3 || last.Totals != page.Totals {
		t.Fatal(last)
	}
	reviewRun(t, 1, file, "--section", "fields", "--revision", page.Revision, "--offset", "2")
	reviewRun(t, 1, file, "--section", "changes", "--excerpts", "--revision", page.Revision, "--offset", "2")
}

func TestFieldCategoriesNeverEchoPrivateKeywords(t *testing.T) {
	parts := wordParts(`<w:p>
      <w:fldSimple w:instr="SensitiveKeyword PrivateData"/>
      <w:fldSimple w:instr="   "/>
      <w:del><w:r><w:delInstrText> AUTHOR PrivateData </w:delInstrText></w:r></w:del>
      <w:r><w:fldChar w:fldCharType="separate"/></w:r>
      <w:r><w:fldChar w:fldCharType="unexpected"/></w:r>
    </w:p>`)
	file := reviewDoc(t, parts)
	plain := reviewRun(t, 0, file)
	for _, bad := range []string{"SensitiveKeyword", "PrivateData", "unexpected", "AUTHOR"} {
		if strings.Contains(plain, bad) {
			t.Fatal(plain)
		}
	}
	result := reviewed(t, file, "--section", "fields")
	if result.Totals.UnmatchedFieldMarkers != 2 || result.Totals.DeletedFields != 1 || result.Totals.Fields != 3 || result.Totals.IncompleteFields != 2 ||
		result.Findings[0].FieldKind != "other" || !result.Findings[1].Incomplete || result.Findings[2].FieldKind != "property" {
		t.Fatal(result)
	}
}

func TestHiddenInstructionFirstInRunKeepsBothBoundaries(t *testing.T) {
	parts := wordParts(`<w:p>
      <w:r><w:rPr><w:vanish/></w:rPr>
          <w:delInstrText>REF old</w:delInstrText>
          <w:delInstrText>REF next</w:delInstrText><w:t>current</w:t></w:r>
      <w:r><w:t>outside</w:t></w:r>
    </w:p>`)
	file := reviewDoc(t, parts)
	for _, section := range []string{"fields", "changes"} {
		got := reviewed(t, file, "--section", section, "--excerpts")
		if got.Matches != 2 || got.Findings[0].Excerpt != "REF old" || got.Findings[1].Excerpt != "REF next" {
			t.Fatal(section, got)
		}
	}
	hidden := reviewed(t, file, "--section", "hidden", "--excerpts")
	if hidden.Matches != 1 || hidden.Findings[0].Excerpt != "REF oldREF nextcurrent" {
		t.Fatal(hidden)
	}
}

func TestFieldLogicalDepthHasAnIndependentBound(t *testing.T) {
	// These are XML siblings. An XML depth limit alone does not bound
	// nested Word field markers.
	tooMany := strings.Repeat(beginField, maxCheckXMLDepth+1)
	reviewRun(t, 1, reviewDoc(t, wordParts("<w:p>"+tooMany+"</w:p>")))
	accepted := strings.Repeat(beginField, 4) + instruction("DATE") + strings.Repeat(endField, 4)
	r := reviewed(t, reviewDoc(t, wordParts("<w:p>"+accepted+"</w:p>")), "--section", "fields")
	if r.Totals.Fields != 4 || r.Totals.IncompleteFields != 3 || r.Findings[3].FieldKind != "date_time" {
		t.Fatal(r)
	}
}
