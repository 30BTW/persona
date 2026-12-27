package office

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

const noteRelTestNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"

func deckTestLinks(entries string) string {
	return `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + entries + `</Relationships>`
}

func deckTestLink(id, kind, target string) string {
	return `<Relationship Id="` + id + `" Type="` + noteRelTestNS + `/` + kind + `" Target="` + target + `"/>`
}

func noteTestShape(kind, body string) string {
	ph := ""
	if kind != "" {
		ph = `<p:ph type="` + kind + `"/>`
	}
	return `<p:sp><p:nvSpPr><p:nvPr>` + ph + `</p:nvPr></p:nvSpPr><p:txBody>` + body + `</p:txBody></p:sp>`
}

func noteTestPage(shapes string) string {
	return `<p:notes ` + pptNS + `><p:cSld><p:spTree>` + shapes + `</p:spTree></p:cSld></p:notes>`
}

func noteTestText(s string) string {
	return `<a:p><a:r><a:t>` + s + `</a:t></a:r></a:p>`
}

func deckTestParts() map[string]string {
	slide := `<p:sld ` + pptNS + `><p:cSld><p:spTree>` + noteTestShape("title", noteTestText("private slide title")) + `</p:spTree></p:cSld></p:sld>`
	return map[string]string{
		"ppt/presentation.xml": `<p:presentation ` + pptNS + `><p:sldIdLst><p:sldId id="400" r:id="later"/><p:sldId id="256" r:id="first"/><p:sldId id="313" r:id="last"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": deckTestLinks(
			deckTestLink("first", "slide", "slides/slide1.xml") +
				deckTestLink("later", "slide", "/ppt/slides/slide9.xml") +
				deckTestLink("last", "slide", "slides/slide5.xml")),
		"ppt/slides/slide1.xml": slide,
		"ppt/slides/slide5.xml": slide,
		"ppt/slides/slide9.xml": strings.Replace(slide, "<p:sld ", `<p:sld show="false" `, 1),
		"ppt/slides/_rels/slide9.xml.rels": deckTestLinks(
			strings.Replace(deckTestLink("link", "hyperlink", "https://example.com/private"), "/>", ` TargetMode="External"/>`, 1) +
				deckTestLink("notes", "notesSlide", "../written/private%20name.xml")),
		"ppt/slides/_rels/slide5.xml.rels": deckTestLinks(deckTestLink("n", "notesSlide", "../notesSlides/notesSlide11.xml")),
		"ppt/written/private name.xml": noteTestPage(
			noteTestShape("sldImg", noteTestText("private preview")) +
				noteTestShape("body", `<a:p><a:r><a:t>Rec</a:t></a:r><a:r><a:t>ap</a:t></a:r><a:br/><a:r><a:t>plan</a:t></a:r></a:p><a:p/>`) +
				`<p:grpSp>` + noteTestShape("", noteTestText("Discuss &amp; close")) + `</p:grpSp>`),
		"ppt/written/_rels/private name.xml.rels": deckTestLinks(deckTestLink("slide", "slide", "../slides/slide9.xml")),
		"ppt/notesSlides/notesSlide11.xml":        noteTestPage(noteTestShape("sldNum", `<a:p><a:fld><a:t>3</a:t></a:fld></a:p>`) + noteTestShape("body", noteTestText("   "))),
		"ppt/notesSlides/notesSlide99.xml":        noteTestPage(noteTestShape("body", noteTestText("private stray note"))),
		"[Content_Types].xml":                     `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/ppt/archive/out.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"/></Types>`,
		"ppt/archive/out.xml":                     noteTestPage(noteTestShape("body", noteTestText("private detached note"))),
	}
}

func deckTestFile(t *testing.T, parts map[string]string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "private-deck.PPTX")
	if err := os.WriteFile(file, makeZip(t, parts), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func notesRun(t *testing.T, want int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{"notes"}, args...), &stdout, &stderr)
	if code != want {
		t.Fatalf("exit %d, want %d: %s", code, want, stderr.String())
	}
	if code != 0 {
		if stdout.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "private") {
			t.Fatalf("partial or unredacted diagnostic: %q / %q", stdout.String(), stderr.String())
		}
		return stderr.String()
	}
	if stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
		t.Fatalf("bad reply: %s / %s", stdout.String(), stderr.String())
	}
	return stdout.String()
}

func readNotesReport(t *testing.T, text string) notesReport {
	t.Helper()
	var r notesReport
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDeckNotesBodyOrderMetadataAndSinglePagePreview(t *testing.T) {
	file := deckTestFile(t, deckTestParts())
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	raw := notesRun(t, 0, file)
	if strings.Contains(raw, "private") || strings.Contains(raw, "Rec") || strings.Contains(raw, "Discuss") || strings.Contains(raw, "excerpt") {
		t.Fatal("default report leaked text", raw)
	}
	r := readNotesReport(t, raw)
	if len(r.Slides) != 3 || len(r.Revision) != 64 || r.TotalSlides != 3 || r.Linked != 2 || r.WithText != 1 ||
		r.Hidden != 1 || r.HiddenWithText != 1 || r.Unlinked != 2 || r.UnlinkedWithText != 2 {
		t.Fatal(raw)
	}
	first, second, third := r.Slides[0], r.Slides[1], r.Slides[2]
	if first.Slide != 1 || !first.Hidden || !first.Linked || first.Paragraphs != 2 || first.Characters != 22 ||
		first.TemplateParagraphs != 1 || second.Slide != 2 || second.Linked || second.Hidden || third.Slide != 3 ||
		!third.Linked || third.Paragraphs != 0 || third.TemplateParagraphs != 1 {
		t.Fatalf("slide order or placeholder counts: %+v", r.Slides)
	}
	scoped := notesRun(t, 0, "--slide", "1", file)
	if strings.Contains(scoped, "Recap") || len(readNotesReport(t, scoped).Slides) != 1 {
		t.Fatal(scoped)
	}
	raw = notesRun(t, 0, file, "--slide", "1", "--text", "--revision", r.Revision)
	preview := readNotesReport(t, raw)
	if len(preview.Slides) != 1 || preview.TotalSlides != 3 || preview.Revision != r.Revision ||
		preview.Slides[0].Excerpt != "Recap plan\nDiscuss & close" || preview.Slides[0].Clipped || strings.Contains(raw, "private") {
		t.Fatal(raw)
	}
	empty := notesRun(t, 0, file, "--text", "--slide", "3")
	if strings.Contains(empty, "excerpt") || strings.Contains(empty, "Recap") {
		t.Fatal(empty)
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(after, before) {
		t.Fatal("inspection changed deck")
	}
}

func TestDeckNotesPreviewCountsRunesAndKeepsScanning(t *testing.T) {
	parts := deckTestParts()
	parts["ppt/written/private name.xml"] = noteTestPage(noteTestShape("body", noteTestText(strings.Repeat("🗒", maxNotePreview+2))+noteTestText("more")))
	r := readNotesReport(t, notesRun(t, 0, deckTestFile(t, parts), "--text", "--slide", "1"))
	s := r.Slides[0]
	if !s.Clipped || s.Paragraphs != 2 || s.Characters != maxNotePreview+6 || !utf8.ValidString(s.Excerpt) ||
		utf8.RuneCountInString(s.Excerpt) != maxNotePreview || strings.Contains(s.Excerpt, "more") {
		t.Fatalf("truncated totals or broken excerpt: %+v", s)
	}
}
