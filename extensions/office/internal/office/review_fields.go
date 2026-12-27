package office

import (
	"encoding/xml"
	"strings"
)

// Word stores simple instructions in attributes and complex instructions
// in one or more runs between field markers. Keep enough for the category
// even when the caller has not requested text. Never evaluate a field.
type wordInstruction struct {
	index   int
	prefix  []rune
	excerpt reportCapture
	deleted bool
	result  bool
}

type fieldStory struct {
	depth  int
	fields []*wordInstruction
}

type fieldScanner struct {
	stories  []fieldStory
	current  *wordInstruction
	detached bool
}

func (p *wordPartScan) newInstruction(form string) (*wordInstruction, error) {
	index := len(p.report.Findings)
	if index >= maxWordFindings {
		return nil, errCheckLimitExceeded
	}
	row := wordFinding{wordLocation: p.wordLocation, Kind: "field", FieldForm: form}
	p.report.Findings = append(p.report.Findings, row)
	p.report.Totals.Fields++
	return &wordInstruction{index: index, deleted: p.deletedContext()}, nil
}

func (p *wordPartScan) deletedContext() bool {
	for _, name := range p.path {
		if name.Space == p.path[0].Space && (name.Local == "del" || name.Local == "moveFrom" || name.Local == "delInstrText") {
			return true
		}
	}
	return false
}

// Return only allowlisted categories. The instruction keyword itself can
// be arbitrary private document data.
func fieldCategory(prefix string) string {
	keywords := strings.Fields(prefix)
	if len(keywords) == 0 {
		return "unknown"
	}
	switch strings.ToUpper(keywords[0]) {
	case "HYPERLINK", "INCLUDEPICTURE", "INCLUDETEXT", "LINK", "DDE", "DDEAUTO", "DATABASE":
		return "external"
	case "PAGE", "NUMPAGES", "SECTION", "SECTIONPAGES", "PAGEREF":
		return "page"
	case "AUTHOR", "DOCPROPERTY", "FILENAME", "USERNAME", "TITLE", "SUBJECT", "KEYWORDS", "LASTSAVEDBY", "DOCVARIABLE":
		return "property"
	case "DATE", "TIME", "CREATEDATE", "PRINTDATE", "SAVEDATE":
		return "date_time"
	case "MERGEFIELD", "MERGEREC", "MERGESEQ", "ADDRESSBLOCK", "GREETINGLINE":
		return "merge"
	case "REF", "NOTEREF", "TOC", "TOA", "INDEX", "SEQ", "CITATION", "BIBLIOGRAPHY":
		return "reference"
	default:
		return "other"
	}
}

func (f *wordInstruction) feed(text string, excerpts bool) {
	if len(f.prefix) < 48 {
		for _, r := range text {
			if len(f.prefix) == 48 {
				break
			}
			if len(f.prefix) == 0 && (r == ' ' || r == '\t' || r == '\r' || r == '\n') {
				continue
			}
			f.prefix = append(f.prefix, r)
		}
	}
	if excerpts && !f.excerpt.clipped {
		f.excerpt.append(text)
	}
}

func (p *wordPartScan) finishInstruction(f *wordInstruction, incomplete bool) {
	row := &p.report.Findings[f.index]
	row.FieldKind = fieldCategory(string(f.prefix))
	row.Deleted = f.deleted
	row.HasResult = f.result
	row.Incomplete = incomplete || len(f.prefix) == 0
	if row.Incomplete {
		p.report.Totals.IncompleteFields++
	}
	if row.Deleted {
		p.report.Totals.DeletedFields++
	}
	if p.opts.excerpts {
		row.Excerpt = string(f.excerpt.excerpt)
		row.Clipped = f.excerpt.clipped
	}
}

func (p *wordPartScan) orphanFieldMarker() error {
	if len(p.report.Findings) >= maxWordFindings {
		return errCheckLimitExceeded
	}
	p.report.Totals.UnmatchedFieldMarkers++
	p.report.Findings = append(p.report.Findings, wordFinding{wordLocation: p.wordLocation, Kind: "field_marker", Incomplete: true})
	return nil
}

// Complex fields can span paragraphs but never cross a note, comment or
// text box. Save the enclosing field stack while a nested story is read.
func (p *wordPartScan) beginField(t xml.StartElement) error {
	scan := &p.fieldCodes
	if scan.current != nil {
		return errWordReview
	}
	switch t.Name.Local {
	case "footnote", "endnote", "comment", "txbxContent":
		scan.stories = append(scan.stories, fieldStory{depth: len(p.path)})
		return nil
	case "fldSimple":
		f, err := p.newInstruction("simple")
		if err != nil {
			return err
		}
		f.feed(wordAttribute(t, "instr"), p.opts.excerpts)
		p.finishInstruction(f, false)
		return nil
	case "fldChar", "instrText", "delInstrText":
	default:
		return nil
	}
	if len(scan.stories) == 0 {
		scan.stories = append(scan.stories, fieldStory{depth: 1})
	}
	story := &scan.stories[len(scan.stories)-1]
	var top *wordInstruction
	n := len(story.fields)
	if n > 0 {
		top = story.fields[n-1]
	}
	if t.Name.Local != "fldChar" {
		if top == nil || top.result {
			var err error
			top, err = p.newInstruction("detached")
			if err != nil {
				return err
			}
			scan.detached = true
		}
		top.deleted = top.deleted || p.deletedContext()
		scan.current = top
		return nil
	}
	switch wordAttribute(t, "fldCharType") {
	case "begin":
		if n >= maxCheckXMLDepth {
			return errCheckLimitExceeded
		}
		f, err := p.newInstruction("complex")
		if err != nil {
			return err
		}
		story.fields = append(story.fields, f)
	case "separate":
		if top == nil || top.result {
			return p.orphanFieldMarker()
		}
		top.result = true
	case "end":
		if top == nil {
			return p.orphanFieldMarker()
		}
		p.finishInstruction(top, false)
		story.fields = story.fields[:n-1]
	default:
		return p.orphanFieldMarker()
	}
	return nil
}

func (p *wordPartScan) endField(t xml.EndElement) {
	scan := &p.fieldCodes
	if t.Name.Space == p.path[0].Space && (t.Name.Local == "instrText" || t.Name.Local == "delInstrText") {
		if scan.current != nil && scan.detached {
			p.finishInstruction(scan.current, true)
		}
		scan.current = nil
		scan.detached = false
	}
	if n := len(scan.stories); n > 0 && scan.stories[n-1].depth == len(p.path) {
		for _, f := range scan.stories[n-1].fields {
			p.finishInstruction(f, true)
		}
		scan.stories = scan.stories[:n-1]
	}
}
