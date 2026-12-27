package office

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNotesStrictMarkupCountsOnlyWrittenNotesInExcerpt(t *testing.T) {
	parts := deckTestParts()
	var shapes strings.Builder
	for _, kind := range []string{"dt", "hdr", "ftr", "sldNum", "sldImg"} {
		shapes.WriteString(noteTestShape(kind, noteTestText("private template")))
	}
	shapes.WriteString(noteTestShape("body", `<a:p><a:r><a:t>  First   </a:t></a:r><a:fld><a:t>  second</a:t></a:fld></a:p>`))
	shapes.WriteString(`<p:graphicFrame><a:graphic><a:graphicData><a:tbl><a:tr><a:tc><a:txBody>` +
		noteTestText("private table") + `</a:txBody></a:tc></a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame><p:pic/>`)
	shapes.WriteString(`<p:extLst><p:ext><p:sp><p:txBody>` + noteTestText("private alternative") + `</p:txBody></p:sp></p:ext></p:extLst>`)
	shapes.WriteString(`<foreign:t xmlns:foreign="urn:other">private foreign text</foreign:t>`)
	parts["ppt/written/private name.xml"] = noteTestPage(shapes.String())
	strict := strings.NewReplacer(
		"http://schemas.openxmlformats.org/presentationml/2006/main", "http://purl.oclc.org/ooxml/presentationml/main",
		"http://schemas.openxmlformats.org/drawingml/2006/main", "http://purl.oclc.org/ooxml/drawingml/main",
		"http://schemas.openxmlformats.org/officeDocument/2006/relationships", "http://purl.oclc.org/ooxml/officeDocument/relationships",
		"http://schemas.openxmlformats.org/package/2006/relationships", "http://purl.oclc.org/ooxml/package/relationships",
		"http://schemas.openxmlformats.org/package/2006/content-types", "http://purl.oclc.org/ooxml/package/content-types",
	)
	for name, s := range parts {
		parts[name] = strict.Replace(s)
	}
	raw := notesRun(t, 0, deckTestFile(t, parts), "--slide", "1", "--text")
	r := readNotesReport(t, raw)
	row := r.Slides[0]
	if strings.Contains(raw, "private") || row.Excerpt != "First second" || row.Characters != 11 ||
		row.TemplateParagraphs != 5 || r.TemplateParagraphs != 6 || row.OtherText != 2 || r.OtherText != 2 ||
		row.Pictures != 1 || r.Pictures != 1 || !row.Hidden || row.Paragraphs != 1 {
		t.Fatal(raw)
	}
}

func TestNotesScopeAndChangedFile(t *testing.T) {
	file := deckTestFile(t, deckTestParts())
	for _, args := range [][]string{
		{}, {"private.docx"}, {file, "private.pptx"}, {file, "--text"}, {file, "--slide", "0"},
		{file, "--slide", "1", "--slide", "2"}, {file, "--slide", "-1"}, {file, "--slide", "501"},
		{file, "--slide", "2", "--text", "--text"}, {file, "--revision", "private-value"},
		{file, "--text", "--slide"}, {file, "-o", "private-output.pptx"}, {file, "--private"},
	} {
		notesRun(t, 2, args...)
	}
	if got := notesRun(t, 1, file, "--slide", "4"); !strings.Contains(got, "outside") {
		t.Fatal(got)
	}
	r := readNotesReport(t, notesRun(t, 0, file))
	parts := deckTestParts()
	parts["ppt/written/private name.xml"] = noteTestPage(noteTestShape("body", noteTestText("private change")))
	if err := os.WriteFile(file, makeZip(t, parts), 0600); err != nil {
		t.Fatal(err)
	}
	if got := notesRun(t, 1, file, "--slide", "1", "--text", "--revision", r.Revision); !strings.Contains(got, "changed") {
		t.Fatal(got)
	}
	notesRun(t, 1, filepath.Join(t.TempDir(), "private-missing.pptx"))
}

func TestNotesRejectAmbiguousPartsWithoutDisclosingTargets(t *testing.T) {
	const (
		rels    = "ppt/slides/_rels/slide9.xml.rels"
		back    = "ppt/written/_rels/private name.xml.rels"
		written = "ppt/written/private name.xml"
		pres    = "ppt/presentation.xml"
		target  = "../written/private%20name.xml"
	)
	link := func(to string) string { return deckTestLinks(deckTestLink("n", "notesSlide", to)) }
	for name, change := range map[string]func(map[string]string){
		"external": func(p map[string]string) {
			p[rels] = strings.Replace(link(target), "/>", ` TargetMode="External"/>`, 1)
		},
		"url":                func(p map[string]string) { p[rels] = link("https://example.com/private") },
		"outside":            func(p map[string]string) { p[rels] = link("../../private.xml") },
		"escaped separator":  func(p map[string]string) { p[rels] = link("../written%2Fprivate%20name.xml") },
		"encoded traversal":  func(p map[string]string) { p[rels] = link("%2e%2e/written/private%20name.xml") },
		"missing":            func(p map[string]string) { delete(p, written) },
		"ambiguous escaping": func(p map[string]string) { p["ppt/written/private%20name.xml"] = p[written] },
		"shared part":        func(p map[string]string) { p["ppt/slides/_rels/slide1.xml.rels"] = link(target) },
		"wrong backlink":     func(p map[string]string) { p[back] = deckTestLinks(deckTestLink("n", "slide", "../slides/slide5.xml")) },
		"wrong root":         func(p map[string]string) { p[written] = p["ppt/slides/slide1.xml"] },
		"wrong slide":        func(p map[string]string) { p[pres] = strings.Replace(p[pres], `r:id="later"`, `r:id="unknown"`, 1) },
		"duplicate slide":    func(p map[string]string) { p[pres] = strings.Replace(p[pres], `r:id="first"`, `r:id="later"`, 1) },
		"unqualified id":     func(p map[string]string) { p[pres] = strings.Replace(p[pres], `r:id="first"`, `other="first"`, 1) },
		"duplicate relationship": func(p map[string]string) {
			p[rels] = deckTestLinks(deckTestLink("x", "notesSlide", target) + deckTestLink("x", "image", "y"))
		},
		"two notes": func(p map[string]string) {
			p[rels] = deckTestLinks(deckTestLink("x", "notesSlide", target) + deckTestLink("y", "notesSlide", target))
		},
		"empty notes root": func(p map[string]string) { p[written] = `<p:notes ` + pptNS + `/>` },
		"second root":      func(p map[string]string) { p[written] += p[written] },
		"duplicate attribute": func(p map[string]string) {
			p[written] = strings.Replace(p[written], `type="body"`, `type="body" type="hdr"`, 1)
		},
		"directive":      func(p map[string]string) { p[written] = `<!DOCTYPE private>` + p[written] },
		"bad orphan":     func(p map[string]string) { p["ppt/archive/out.xml"] = "<private" },
		"trailing bytes": func(p map[string]string) { p[written] += "private" },
		"nested text": func(p map[string]string) {
			p[written] = noteTestPage(noteTestShape("body", noteTestText("<a:t>private</a:t>")))
		},
		"placeholder too late": func(p map[string]string) {
			p[written] = noteTestPage(`<p:sp><p:txBody>` + noteTestText("private") + `</p:txBody><p:nvSpPr><p:nvPr><p:ph type="hdr"/></p:nvPr></p:nvSpPr></p:sp>`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			parts := deckTestParts()
			change(parts)
			notesRun(t, 1, deckTestFile(t, parts), "--slide", "1", "--text")
		})
	}
}

func TestNotesBindsAllPartsToOneInspectionBudget(t *testing.T) {
	file := deckTestFile(t, deckTestParts())
	for name, tighten := range map[string]func(*checkLimits){
		"file":    func(l *checkLimits) { l.zipBytes = 20 },
		"entries": func(l *checkLimits) { l.zipEntries = 3 },
		"part":    func(l *checkLimits) { l.partBytes = 48 },
		"total":   func(l *checkLimits) { l.totalBytes = 1300 },
		"slides":  func(l *checkLimits) { l.slides = 2 },
		"depth":   func(l *checkLimits) { l.xmlDepth = 6 },
	} {
		t.Run(name, func(t *testing.T) {
			lim := defaultCheckLimits()
			tighten(&lim)
			got, err := inspectNotes(notesOptions{file: file, slide: 1, text: true}, lim)
			if !errors.Is(err, errCheckLimitExceeded) || got.Revision != "" || len(got.Slides) > 0 {
				t.Fatalf("partial result or wrong error: %+v, %v", got, err)
			}
		})
	}
}

func TestNotesRejectsDuplicateMembers(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, s := range deckTestParts() {
		part, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Create("ppt/slides/slide1.xml"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "private-copy.pptx")
	if err := os.WriteFile(file, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	notesRun(t, 1, file)
}

func TestNotesReadsOfficeGeneratedDeckAndLeavesStructuralCheckAlone(t *testing.T) {
	data, err := Pptx([]byte("# Opening\n\nOne\n\n---\n\n# Closing\n\nTwo\n"), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "private-made.pptx")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	r := readNotesReport(t, notesRun(t, 0, file))
	info, err := Check(file)
	if err != nil {
		t.Fatal(err)
	}
	if r.TotalSlides != len(info["slides"].([]map[string]any)) || r.TotalSlides < 2 || r.Linked != 0 ||
		r.WithText != 0 || r.Unlinked != 0 || r.OtherText != 0 || r.Pictures != 0 {
		t.Fatalf("unexpected counts: %+v", r)
	}
	if _, ok := info["revision"]; ok {
		t.Fatal("notes inventory changed the existing check wire format")
	}
}
