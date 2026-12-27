package office

import (
	"encoding/json"
	"strings"
	"testing"
)

func reviewed(t *testing.T, file string, flags ...string) wordReport {
	t.Helper()
	text := reviewRun(t, 0, append([]string{file}, flags...)...)
	var out wordReport
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWordCommentBodiesAndReferencesStayDistinct(t *testing.T) {
	parts := wordParts(`<w:p>
        <w:commentRangeStart w:id="4"/>
        <w:r><w:t>private original</w:t></w:r>
        <w:commentRangeEnd w:id="4"/>
        <w:r><w:commentReference w:id="4"/></w:r>
        <w:r><w:commentReference w:id="04"/></w:r>
        <w:r><w:commentReference w:id="8"/></w:r>
        <w:commentRangeStart w:id="9"/>
    </w:p>`)
	parts["word/comments.xml"] = wordPart("comments", `
        <w:comment w:id="4" w:author="private writer"><w:p><w:r><w:t>replace this</w:t></w:r></w:p></w:comment>
        <w:comment w:id="5"><w:p><w:r><w:t>detached comment</w:t></w:r></w:p></w:comment>`)
	file := reviewDoc(t, parts)
	got := reviewed(t, file)
	if got.Totals.Comments != 2 || got.Totals.References != 3 || got.Totals.Repeated != 1 || got.Totals.WithoutBody != 2 ||
		got.Totals.Unreferenced != 1 || got.Totals.BrokenRanges != 1 {
		t.Fatal(got.Totals)
	}
	if len(got.Findings) != 4 {
		t.Fatal(got.Findings)
	}
	for _, row := range got.Findings {
		if row.Excerpt != "" {
			t.Fatal("excerpt without permission")
		}
		switch row.CommentID {
		case "4":
			if row.References != 2 || row.Part != "document" || row.Paragraph != 1 || !row.HasBody {
				t.Fatal(row)
			}
		case "5":
			if row.Part != "comments" || row.References != 0 || !row.HasBody {
				t.Fatal(row)
			}
		case "8", "9":
			if row.HasBody {
				t.Fatal(row)
			}
		default:
			t.Fatal("unknown comment", row)
		}
	}
	text := reviewRun(t, 0, file, "--excerpts")
	if strings.Contains(text, "private") || !strings.Contains(text, "replace this") || !strings.Contains(text, "detached comment") {
		t.Fatal(text)
	}
}

func TestWordReviewPartLocationAndTracking(t *testing.T) {
	parts := wordParts(`<w:p xmlns:x="urn:example"><x:ins><x:t>ignored</x:t></x:ins>
        <w:r><w:rPr><w:rPrChange><w:rPr><w:vanish/></w:rPr></w:rPrChange></w:rPr><w:t>visible</w:t></w:r>
        <w:r><w:commentReference w:id="3"/></w:r></w:p>`)
	parts["word/header2.xml"] = wordPart("hdr", `<w:p><w:ins><w:r><w:t>Title</w:t></w:r></w:ins></w:p>`)
	parts["word/footer1.xml"] = wordPart("ftr", `<w:p><w:del><w:r><w:delText>Footer</w:delText></w:r></w:del></w:p>`)
	parts["word/endnotes.xml"] = wordPart("endnotes", `<w:endnote><w:p><w:moveTo><w:r><w:t>End</w:t></w:r></w:moveTo></w:p></w:endnote>`)
	parts["word/footnotes.xml"] = wordPart("footnotes", `<w:footnote><w:p><w:moveFrom><w:r><w:delText>Start</w:delText></w:r></w:moveFrom></w:p></w:footnote>`)
	parts["word/settings.xml"] = wordPart("settings", `<w:trackRevisions/>`)
	parts["word/comments.xml"] = wordPart("comments", `<w:comment w:id="3"><w:p><w:r><w:t>Comment</w:t></w:r></w:p></w:comment>`)
	result := reviewed(t, reviewDoc(t, parts), "--excerpts")
	if !result.Tracking || result.Totals.Insertions != 1 || result.Totals.Deletions != 1 || result.Totals.MovedFrom != 1 ||
		result.Totals.MovedTo != 1 || result.Totals.Hidden != 0 || result.Totals.Formatting != 1 || result.Totals.Comments != 1 {
		t.Fatal(result)
	}
	locations := map[string]string{"header": "Title", "footer": "Footer", "endnotes": "End", "footnotes": "Start"}
	for _, f := range result.Findings {
		if want, ok := locations[f.Part]; ok {
			if f.Excerpt != want || f.Paragraph != 1 || f.PartNumber != 1 {
				t.Fatal(f)
			}
			delete(locations, f.Part)
		}
	}
	if len(locations) > 0 {
		t.Fatal(locations)
	}
}
