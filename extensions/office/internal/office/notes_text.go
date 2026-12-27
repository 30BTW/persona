package office

import (
	"encoding/xml"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxNotePreview = 1024

// shapePath accepts actual notes shapes, including nested groups. It excludes
// master content, alternate representations and embedded shape previews.
func noteShapePath(p partPath) bool {
	if len(p) < 4 || !p[:3].matches("cSld", "spTree") ||
		p[len(p)-1] != (xml.Name{Space: p[0].Space, Local: "sp"}) {
		return false
	}
	for _, name := range p[3 : len(p)-1] {
		if name != (xml.Name{Space: p[0].Space, Local: "grpSp"}) {
			return false
		}
	}
	return true
}

func isNoteDrawing(n xml.Name, local string) bool {
	return n.Local == local && (n.Space == noteDrawing || n.Space == noteStrictDrawing)
}

type noteShape struct {
	depth                       int
	placeholder, template, body bool
}

type noteTextReader struct {
	page                          *notePage
	preview                       bool
	tree                          bool
	shape                         noteShape
	paragraph, text               int
	known, nonempty, otherCounted bool
	excerpt                       strings.Builder
	written                       int
	separator                     rune
}

func (n *noteTextReader) start(p partPath, tag xml.StartElement) error {
	depth := len(p)
	if n.text != 0 {
		return errNotes
	}
	if p.matches("cSld", "spTree") {
		if n.tree {
			return errNotes
		}
		n.tree = true
	}
	space := p[0].Space
	if tag.Name.Space == space && tag.Name.Local == "pic" {
		n.page.Pictures++
	}
	if noteShapePath(p) {
		n.shape = noteShape{depth: depth}
		return nil
	}
	if n.shape.depth != 0 {
		relative := p[n.shape.depth-1:]
		switch {
		case relative.matches("nvSpPr", "nvPr", "ph"):
			if n.shape.placeholder || n.shape.body {
				return errNotes
			}
			n.shape.placeholder = true
			switch sheetAttr(tag, "type") {
			case "sldImg", "sldNum", "hdr", "ftr", "dt":
				n.shape.template = true
			}
		case relative.matches("txBody"):
			if n.shape.body {
				return errNotes
			}
			n.shape.body = true
		case len(relative) == 3 && relative[:2].matches("txBody") && isNoteDrawing(tag.Name, "p"):
			n.paragraph = depth
			n.nonempty = false
		}
	}
	if n.paragraph != 0 && depth == n.paragraph+1 && isNoteDrawing(tag.Name, "br") && n.nonempty {
		n.separator = ' '
	}
	if isNoteDrawing(tag.Name, "t") {
		n.text = depth
		n.otherCounted = false
		n.known = n.paragraph > 0 && depth == n.paragraph+2 &&
			(isNoteDrawing(p[depth-2], "r") || isNoteDrawing(p[depth-2], "fld"))
	}
	return nil
}

func (n *noteTextReader) end(depth int) {
	switch depth {
	case n.text:
		n.text = 0
	case n.paragraph:
		n.paragraph = 0
	case n.shape.depth:
		n.shape = noteShape{}
	}
}

func (n *noteTextReader) capture(c rune) {
	if !n.preview || n.page.Clipped {
		return
	}
	if n.written >= maxNotePreview || n.separator != 0 && n.written+1 >= maxNotePreview {
		n.page.Clipped = true
		return
	}
	if n.separator != 0 {
		n.excerpt.WriteRune(n.separator)
		n.written++
		n.separator = 0
	}
	n.excerpt.WriteRune(c)
	n.written++
}

// Keep only a requested bounded excerpt. Count non-blank text across run
// boundaries without collecting a full paragraph or inserting spaces at
// formatting changes. An unrecognized drawing text node is never previewed.
func (n *noteTextReader) consume(text xml.CharData) {
	if n.text == 0 {
		return
	}
	for len(text) > 0 {
		c, size := utf8.DecodeRune(text)
		text = text[size:]
		if unicode.IsSpace(c) {
			if n.known && n.nonempty {
				n.separator = ' '
			}
			continue
		}
		if !n.known {
			if !n.otherCounted {
				n.page.OtherText++
				n.otherCounted = true
			}
			return
		}
		if !n.nonempty {
			n.nonempty = true
			if n.shape.template {
				n.page.TemplateParagraphs++
			} else {
				if n.page.Paragraphs > 0 {
					n.separator = '\n'
				} else {
					n.separator = 0
				}
				n.page.Paragraphs++
			}
		}
		if !n.shape.template {
			n.page.Characters++
			n.capture(c)
		}
	}
}

func (r *noteReader) readNotes(file string, page *notePage, preview bool) error {
	reader := noteTextReader{page: page, preview: preview}
	err := r.walk(file, "notes", func(p partPath, t xml.Token) error {
		switch x := t.(type) {
		case xml.StartElement:
			return reader.start(p, x)
		case xml.CharData:
			reader.consume(x)
		case xml.EndElement:
			reader.end(len(p))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !reader.tree {
		return errNotes
	}
	page.Excerpt = reader.excerpt.String()
	return nil
}
