package office

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRejectsXMLDirectivesAndMalformedRootParts(t *testing.T) {
	const doctype = `<!DOCTYPE root [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>`

	cases := []struct {
		name    string
		entries map[string]string
	}{
		{
			name: "docx document directive",
			entries: map[string]string{
				"word/document.xml": doctype + validDocxXML(),
			},
		},
		{
			name: "xlsx workbook directive",
			entries: map[string]string{
				"xl/workbook.xml": doctype + `<workbook ` + spreadMLNS +
					` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
			},
		},
		{
			name: "xlsx workbook rels directive",
			entries: map[string]string{
				"xl/workbook.xml": `<workbook ` + spreadMLNS +
					` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": doctype + `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
			},
		},
		{
			name: "pptx presentation directive",
			entries: map[string]string{
				"ppt/presentation.xml":            doctype + minimalPptxEntries()["ppt/presentation.xml"],
				"ppt/_rels/presentation.xml.rels": minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
				"ppt/slides/slide1.xml":           minimalPptxEntries()["ppt/slides/slide1.xml"],
			},
		},
		{
			name: "pptx rels directive",
			entries: map[string]string{
				"ppt/presentation.xml":            minimalPptxEntries()["ppt/presentation.xml"],
				"ppt/_rels/presentation.xml.rels": doctype + minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
				"ppt/slides/slide1.xml":           minimalPptxEntries()["ppt/slides/slide1.xml"],
			},
		},
		{
			name: "pptx slide directive",
			entries: map[string]string{
				"ppt/presentation.xml":            minimalPptxEntries()["ppt/presentation.xml"],
				"ppt/_rels/presentation.xml.rels": minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
				"ppt/slides/slide1.xml":           doctype + minimalPptxEntries()["ppt/slides/slide1.xml"],
			},
		},
		{
			name: "docx wrong root element",
			entries: map[string]string{
				"word/document.xml": `<evil><p><t>Spoof</t></p></evil>`,
			},
		},
		{
			name: "xlsx workbook wrong root namespace",
			entries: map[string]string{
				"xl/workbook.xml":            `<workbook xmlns="urn:evil" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
			},
		},
		{
			name: "pptx presentation wrong root namespace",
			entries: map[string]string{
				"ppt/presentation.xml":            `<p:presentation xmlns:p="urn:evil" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
				"ppt/_rels/presentation.xml.rels": minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
				"ppt/slides/slide1.xml":           minimalPptxEntries()["ppt/slides/slide1.xml"],
			},
		},
		{
			name: "docx duplicate attributes",
			entries: map[string]string{
				"word/document.xml": `<w:document ` + wordMLNS + `><w:body><w:p><w:pPr><w:pStyle w:val="Heading1" w:val="Normal"/></w:pPr><w:r><w:t>X</w:t></w:r></w:p></w:body></w:document>`,
			},
		},
		{
			name: "pptx slide duplicate attributes",
			entries: map[string]string{
				"ppt/presentation.xml":            minimalPptxEntries()["ppt/presentation.xml"],
				"ppt/_rels/presentation.xml.rels": minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
				"ppt/slides/slide1.xml":           `<p:sld ` + presMLNS + ` show="0" show="1"/>`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Check(writeCheckZip(t, makeZip(t, tc.entries))); err == nil {
				t.Fatalf("Check accepted %s", tc.name)
			}
		})
	}

	t.Run("excessive attributes rejected with limit error", func(t *testing.T) {
		var attrs strings.Builder
		for i := range 130 {
			fmt.Fprintf(&attrs, ` a%d="1"`, i)
		}
		docx := makeZip(t, map[string]string{
			"word/document.xml": `<w:document ` + wordMLNS + `><w:body><w:p` + attrs.String() + `><w:r><w:t>X</w:t></w:r></w:p></w:body></w:document>`,
		})
		if _, err := Check(writeCheckZip(t, docx)); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("docx excessive attrs error = %v, want %v", err, errCheckLimitExceeded)
		}

		pptx := makeZip(t, map[string]string{
			"ppt/presentation.xml":            minimalPptxEntries()["ppt/presentation.xml"],
			"ppt/_rels/presentation.xml.rels": minimalPptxEntries()["ppt/_rels/presentation.xml.rels"],
			"ppt/slides/slide1.xml":           `<p:sld ` + presMLNS + attrs.String() + `/>`,
		})
		if _, err := Check(writeCheckZip(t, pptx)); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("pptx excessive attrs error = %v, want %v", err, errCheckLimitExceeded)
		}
	})
}

func TestCheckAndCompareRelationshipBoundsAndConfinement(t *testing.T) {
	t.Run("check relTargets caps relationship count", func(t *testing.T) {
		var rels strings.Builder
		rels.WriteString(`<Relationships ` + relsNS + `>`)
		rels.WriteString(`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/>`)
		for i := 2; i <= 16; i++ {
			fmt.Fprintf(&rels, `<Relationship Id="rId%d" Target="worksheets/sheet1.xml"/>`, i)
		}
		rels.WriteString(`</Relationships>`)
		data := makeZip(t, map[string]string{
			"xl/workbook.xml": `<workbook ` + spreadMLNS +
				` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": rels.String(),
			"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
		})
		lim := defaultCheckLimits()
		lim.zipEntries = 8
		if _, err := checkZipWithLimits(t, data, lim); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("check relTargets count error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("compare targets caps relationship count", func(t *testing.T) {
		var rels strings.Builder
		rels.WriteString(`<Relationships ` + relsNS + `>`)
		rels.WriteString(`<Relationship Id="id1" Target="worksheets/sheet.xml"/>`)
		for i := 2; i <= 16; i++ {
			fmt.Fprintf(&rels, `<Relationship Id="id%d" Target="worksheets/sheet.xml"/>`, i)
		}
		rels.WriteString(`</Relationships>`)
		parts := comparisonParts()
		parts["xl/_rels/workbook.xml.rels"] = rels.String()
		lim := compareLimits()
		lim.zipEntries = 8
		if _, err := readLimitedBook(compareFile(t, makeZip(t, parts)), compareOptions{}, lim); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("compare targets count error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("check relTargets confines targets inside package dir and validates TargetMode", func(t *testing.T) {
		escapedXlsx := makeZip(t, map[string]string{
			"xl/workbook.xml": `<workbook ` + spreadMLNS +
				` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="../outside/sheet1.xml"/></Relationships>`,
			"outside/sheet1.xml":         `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
		})
		if _, err := Check(writeCheckZip(t, escapedXlsx)); err == nil {
			t.Fatal("Check accepted worksheet relationship escaping xl/")
		}

		badModeXlsx := makeZip(t, map[string]string{
			"xl/workbook.xml": `<workbook ` + spreadMLNS +
				` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" TargetMode="Remote" Target="worksheets/sheet1.xml"/></Relationships>`,
			"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
		})
		if _, err := Check(writeCheckZip(t, badModeXlsx)); err == nil {
			t.Fatal("Check accepted non-Internal TargetMode")
		}
	})

	t.Run("checkPptx rejects non-slide relationship types and out-of-dir targets", func(t *testing.T) {
		badType := makeZip(t, map[string]string{
			"ppt/presentation.xml": minimalPptxEntries()["ppt/presentation.xml"],
			"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `>` +
				`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="slides/slide1.xml"/></Relationships>`,
			"ppt/slides/slide1.xml": minimalPptxEntries()["ppt/slides/slide1.xml"],
		})
		if _, err := Check(writeCheckZip(t, badType)); err == nil {
			t.Fatal("Check accepted pptx slide pointing to non-slide relationship type")
		}

		escapedPptx := makeZip(t, map[string]string{
			"ppt/presentation.xml": minimalPptxEntries()["ppt/presentation.xml"],
			"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `>` +
				`<Relationship Id="rId1" Target="../outside/slide1.xml"/></Relationships>`,
			"outside/slide1.xml": minimalPptxEntries()["ppt/slides/slide1.xml"],
		})
		if _, err := Check(writeCheckZip(t, escapedPptx)); err == nil {
			t.Fatal("Check accepted pptx slide relationship escaping ppt/")
		}
	})
}

func TestWriteBoundsStopSheetSlideCellAndFormatExhaustion(t *testing.T) {
	t.Run("Xlsx rejects sheet count above maxCheckSheets directly", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString(`{"sheets":[`)
		for i := range maxCheckSheets + 1 {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`{"name":"Same","rows":[[1]]}`)
		}
		sb.WriteString(`]}`)
		if _, err := Xlsx([]byte(sb.String()), "TooManySheets"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("Xlsx 257 sheets error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("Pptx rejects slide count above maxCheckSlides directly", func(t *testing.T) {
		var md strings.Builder
		for i := range maxCheckSlides + 1 {
			fmt.Fprintf(&md, "# Slide %d\n\nBody\n\n", i+1)
		}
		if _, err := Pptx([]byte(md.String()), t.TempDir(), "TooManySlides"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("Pptx 501 slides error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("XlsxFromCSV rejects invalid UTF-8", func(t *testing.T) {
		if _, err := XlsxFromCSV([]byte("a,b\n\xff,1\n"), "CSV", "BadUTF8"); err == nil {
			t.Fatal("XlsxFromCSV accepted invalid UTF-8 bytes")
		}
	})

	t.Run("XlsxFromCSV enforces total cell budget without unbounded allocation", func(t *testing.T) {
		// 501 rows x 1000 cells = 501,000 cells (> 500,000) in only ~500 KiB of CSV.
		row := strings.Repeat(",", 999) + "\n"
		csvData := []byte(strings.Repeat(row, 501))
		if _, err := XlsxFromCSV(csvData, "Bomb", "Bomb"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("XlsxFromCSV bomb error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("Xlsx JSON enforces total cell budget", func(t *testing.T) {
		// 501 rows x 1000 cells = 501,000 cells in ~1 MiB of JSON.
		row := "[" + strings.Repeat("1,", 999) + "1]"
		var sb strings.Builder
		sb.WriteString(`{"sheets":[{"name":"Big","rows":[`)
		for i := range 501 {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(row)
		}
		sb.WriteString(`]}]}`)
		if _, err := Xlsx([]byte(sb.String()), "Big"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("Xlsx cell bomb error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("Xlsx enforces distinct number format limit", func(t *testing.T) {
		var formats, row strings.Builder
		for i := range 4097 {
			if i > 0 {
				formats.WriteByte(',')
				row.WriteByte(',')
			}
			fmt.Fprintf(&formats, `"0.%d"`, i)
			row.WriteByte('1')
		}
		raw := `{"sheets":[{"name":"Fmts","formats":[` + formats.String() + `],"rows":[[` + row.String() + `]]}]}`
		if _, err := Xlsx([]byte(raw), "Fmts"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("Xlsx numFmt bomb error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("Xlsx rejects oversized formats and widths arrays", func(t *testing.T) {
		tooManyFmts := `{"sheets":[{"name":"F","formats":[` + strings.Repeat(`"",`, maxCols) + `""],"rows":[[1]]}]}`
		if _, err := Xlsx([]byte(tooManyFmts), "F"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("oversized formats err = %v, want %v", err, errCheckLimitExceeded)
		}
		tooManyWidths := `{"sheets":[{"name":"W","widths":[` + strings.Repeat(`10,`, maxCols) + `10],"rows":[[1]]}]}`
		if _, err := Xlsx([]byte(tooManyWidths), "W"); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("oversized widths err = %v, want %v", err, errCheckLimitExceeded)
		}
	})
}

func TestSameSnapshotDetectsAtomicReplaceAndInPlaceEdit(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "doc.docx")
	content := makeZip(t, map[string]string{"word/document.xml": validDocxXML()})
	if err := os.WriteFile(target, content, 0o600); err != nil {
		t.Fatal(err)
	}
	f, before, err := openInspectionFile(target, defaultCheckLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !sameSnapshot(target, f, before) {
		t.Fatal("unchanged file failed sameSnapshot")
	}

	// Atomically replace target with a brand-new file of identical bytes and mtime.
	replacement := filepath.Join(dir, "doc.docx.new")
	if err := os.WriteFile(replacement, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, target); err != nil {
		t.Fatal(err)
	}
	if sameSnapshot(target, f, before) {
		t.Fatal("sameSnapshot missed atomic rename replacement with matching size and mtime")
	}
}

func TestSheetNameWithHintMatchesLinearAndDeduplicates(t *testing.T) {
	used := map[string]bool{}
	next := map[string]int{}
	// 5,000 identical names must finish quickly and remain case-insensitively unique.
	for i := range 5000 {
		got := sheetNameWithHint("DuplicateSheetNameLongerThanLimit", i, used, next)
		if excelLen(got) > 31 {
			t.Fatalf("iter %d sheet name %q exceeds 31 UTF-16 units", i, got)
		}
	}
	if len(used) != 5000 {
		t.Fatalf("unique sheet names = %d, want 5000", len(used))
	}
}

func TestReviewFailsFastOnStaleRevisionBeforeXMLParsing(t *testing.T) {
	// A document with an invalid XML body should still report errReviewChanged
	// immediately when the caller supplies a stale --revision, rather than
	// parsing the archive and returning errWordReview or errCheckLimitExceeded.
	file := filepath.Join(t.TempDir(), "changed.docx")
	if err := os.WriteFile(file, makeZip(t, map[string]string{
		"word/document.xml": `<evil>broken`,
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	staleRev := strings.Repeat("a", 64)
	_, err := inspectWord(reviewOptions{
		file:     file,
		section:  "all",
		limit:    10,
		revision: staleRev,
	}, defaultCheckLimits())
	if !errors.Is(err, errReviewChanged) {
		t.Fatalf("inspectWord stale revision err = %v, want %v", err, errReviewChanged)
	}
}

func TestSecurityBoundsSeededProperty(t *testing.T) {
	seeds := [][2]uint64{
		{0x0ff1ce0001, 0x1020304050},
		{0x0ff1ce0002, 0x60708090a0},
		{0x0ff1ce0003, 0xdeadbeef01},
	}

	for si, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed[0], seed[1]))

		t.Run(fmt.Sprintf("seed-%d-xml-guard", si+1), func(t *testing.T) {
			var validHits, directiveHits, relEscapeHits, relCountHits int
			for i := range 40 {
				switch i % 4 {
				case 0:
					// Valid minimal docx / xlsx / pptx must always succeed.
					switch rng.IntN(3) {
					case 0:
						if _, err := Check(writeCheckZip(t, makeZip(t, map[string]string{"word/document.xml": validDocxXML()}))); err != nil {
							t.Fatalf("valid docx rejected: %v", err)
						}
					case 1:
						if _, err := Check(writeCheckZip(t, makeMinimalXlsx(t, `<row r="1"><c r="A1"><v>1</v></c></row>`, nil))); err != nil {
							t.Fatalf("valid xlsx rejected: %v", err)
						}
					case 2:
						if _, err := Check(writeCheckZip(t, makeZip(t, minimalPptxEntries()))); err != nil {
							t.Fatalf("valid pptx rejected: %v", err)
						}
					}
					validHits++
				case 1:
					// Injecting a DOCTYPE directive into any core XML part must be rejected.
					dt := fmt.Sprintf(`<!DOCTYPE d%d>`, rng.IntN(1000))
					var entries map[string]string
					switch rng.IntN(3) {
					case 0:
						entries = map[string]string{"word/document.xml": dt + validDocxXML()}
					case 1:
						entries = map[string]string{
							"xl/workbook.xml":            dt + `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
							"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
							"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
						}
					case 2:
						entries = minimalPptxEntries()
						entries["ppt/slides/slide1.xml"] = dt + entries["ppt/slides/slide1.xml"]
					}
					if _, err := Check(writeCheckZip(t, makeZip(t, entries))); err == nil {
						t.Fatalf("iter %d accepted DOCTYPE directive", i)
					}
					directiveHits++
				case 2:
					// Relationship escaping package subtree must always be rejected.
					outside := fmt.Sprintf("escape%d/part.xml", rng.IntN(100))
					entries := map[string]string{
						"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
						"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="../` + outside + `"/></Relationships>`,
						outside:                      `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
					}
					if _, err := Check(writeCheckZip(t, makeZip(t, entries))); err == nil {
						t.Fatalf("iter %d accepted escaped relationship %q", i, outside)
					}
					relEscapeHits++
				case 3:
					// Exceeding relationship count bound must always return errCheckLimitExceeded.
					capEntries := 4 + rng.IntN(6)
					var rels strings.Builder
					rels.WriteString(`<Relationships ` + relsNS + `>`)
					for j := 1; j <= capEntries+2; j++ {
						fmt.Fprintf(&rels, `<Relationship Id="rId%d" Target="worksheets/sheet1.xml"/>`, j)
					}
					rels.WriteString(`</Relationships>`)
					entries := map[string]string{
						"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
						"xl/_rels/workbook.xml.rels": rels.String(),
						"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
					}
					lim := defaultCheckLimits()
					lim.zipEntries = capEntries
					if _, err := checkZipWithLimits(t, makeZip(t, entries), lim); !errors.Is(err, errCheckLimitExceeded) {
						t.Fatalf("iter %d rel count err = %v, want %v", i, err, errCheckLimitExceeded)
					}
					relCountHits++
				}
			}
			if validHits == 0 || directiveHits == 0 || relEscapeHits == 0 || relCountHits == 0 {
				t.Fatalf("vacuous xml-guard property coverage: valid=%d directive=%d escape=%d relCount=%d",
					validHits, directiveHits, relEscapeHits, relCountHits)
			}
		})

		t.Run(fmt.Sprintf("seed-%d-sheet-dedup", si+1), func(t *testing.T) {
			pool := []string{
				"Report",
				"report",
				"Report (2)",
				"History",
				"'Quoted'",
				strings.Repeat("x", 35),
				"a/b:c*d?e[f]",
				"",
			}
			usedRef, usedHint := map[string]bool{}, map[string]bool{}
			next := map[string]int{}
			var collisionHits, sanitizeHits int
			for i := range 80 {
				raw := pool[rng.IntN(len(pool))]
				ref := sheetName(raw, i, usedRef)
				got := sheetNameWithHint(raw, i, usedHint, next)
				if got != ref {
					t.Fatalf("iter %d sheetNameWithHint(%q) = %q, want %q", i, raw, got, ref)
				}
				if excelLen(got) == 0 || excelLen(got) > 31 {
					t.Fatalf("iter %d invalid sheet name length %q", i, got)
				}
				if strings.Contains(got, " (") {
					collisionHits++
				}
				if raw != got {
					sanitizeHits++
				}
			}
			if collisionHits == 0 || sanitizeHits == 0 || len(usedHint) != 80 {
				t.Fatalf("vacuous sheet-dedup property coverage: collisions=%d sanitized=%d unique=%d",
					collisionHits, sanitizeHits, len(usedHint))
			}
		})
	}
}
