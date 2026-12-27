package office

import (
	"encoding/xml"
	"net/url"
	"path"
	"strings"
)

const (
	notePresentation       = "http://schemas.openxmlformats.org/presentationml/2006/main"
	noteStrictPresentation = "http://purl.oclc.org/ooxml/presentationml/main"
	noteDrawing            = "http://schemas.openxmlformats.org/drawingml/2006/main"
	noteStrictDrawing      = "http://purl.oclc.org/ooxml/drawingml/main"
	noteRel                = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	noteStrictRel          = "http://purl.oclc.org/ooxml/officeDocument/relationships"
	noteContentType        = "application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"
)

func (r *noteReader) walk(member, root string, visit func(partPath, xml.Token) error) error {
	validRoot := func(n xml.Name) bool {
		if n.Local != root {
			return false
		}
		switch root {
		case "Relationships":
			return packageRelationshipNS(n.Space)
		case "Types":
			return n.Space == "http://schemas.openxmlformats.org/package/2006/content-types" ||
				n.Space == "http://purl.oclc.org/ooxml/package/content-types"
		default:
			return n.Space == notePresentation || n.Space == noteStrictPresentation
		}
	}
	return r.guard.walkPart(r.files, member, validRoot, errNotes, visit)
}

// Targets are package references. Resolve relative to the source part,
// never relative to the .rels file, the process directory or the network.
func (r *noteReader) target(source, raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\\?#:\x00") {
		return "", errNotes
	}
	var prefix string
	if strings.HasPrefix(raw, "/") {
		raw = raw[1:]
	} else if source != "" {
		prefix = path.Dir(source)
	} else {
		return "", errNotes
	}
	var rawParts, parts []string
	if prefix != "" {
		rawParts = strings.Split(prefix, "/")
		parts = strings.Split(prefix, "/")
	}
	for segment := range strings.SplitSeq(raw, "/") {
		s, err := url.PathUnescape(segment)
		if err != nil || s == "" || strings.ContainsAny(s, "/\\?#:\x00") {
			return "", errNotes
		}
		switch s {
		case ".", "..":
			if segment != s || prefix == "" {
				return "", errNotes
			}
			if s == ".." {
				if len(parts) <= 1 {
					return "", errNotes
				}
				rawParts, parts = rawParts[:len(rawParts)-1], parts[:len(parts)-1]
			}
		default:
			rawParts = append(rawParts, segment)
			parts = append(parts, s)
		}
	}
	encoded, decoded := strings.Join(rawParts, "/"), strings.Join(parts, "/")
	if !strings.HasPrefix(decoded, "ppt/") {
		return "", errNotes
	}
	if encoded != decoded && r.files[encoded] != nil {
		if r.files[decoded] != nil {
			return "", errNotes
		}
		return encoded, nil
	}
	if r.files[decoded] == nil {
		return "", errNotes
	}
	return decoded, nil
}

func (r *noteReader) targets(source, kind string) (map[string]string, error) {
	member := path.Join(path.Dir(source), "_rels", path.Base(source)+".rels")
	if r.files[member] == nil {
		return nil, nil
	}
	targets := map[string]string{}
	ids := map[string]bool{}
	err := r.walk(member, "Relationships", func(p partPath, token xml.Token) error {
		tag, ok := token.(xml.StartElement)
		if !ok || len(p) == 1 {
			return nil
		}
		if !p.matches("Relationship") {
			return errNotes
		}
		if len(ids) >= r.guard.lim.zipEntries {
			return errCheckLimitExceeded
		}
		id, typ := sheetAttr(tag, "Id"), sheetAttr(tag, "Type")
		if id == "" || len(id) > 512 || ids[id] || typ == "" {
			return errNotes
		}
		ids[id] = true
		if typ != noteRel+"/"+kind && typ != noteStrictRel+"/"+kind {
			return nil
		}
		if mode := sheetAttr(tag, "TargetMode"); mode != "" && mode != "Internal" {
			return errNotes
		}
		target, err := r.target(source, sheetAttr(tag, "Target"))
		if err != nil {
			return err
		}
		targets[id] = target
		return nil
	})
	return targets, err
}

func (r *noteReader) singleTarget(source, kind string) (string, error) {
	targets, err := r.targets(source, kind)
	if err != nil {
		return "", err
	}
	if len(targets) > 1 {
		return "", errNotes
	}
	for _, target := range targets {
		return target, nil
	}
	return "", nil
}

func (r *noteReader) slideOrder() ([]string, error) {
	const file = "ppt/presentation.xml"
	targets, err := r.targets(file, "slide")
	if err != nil {
		return nil, err
	}
	var slides []string
	seen := map[string]bool{}
	list := false
	err = r.walk(file, "presentation", func(p partPath, token xml.Token) error {
		tag, ok := token.(xml.StartElement)
		if !ok {
			return nil
		}
		if p.matches("sldIdLst") {
			if list {
				return errNotes
			}
			list = true
		}
		if !p.matches("sldIdLst", "sldId") {
			if len(p) == 3 && p[:2].matches("sldIdLst") {
				return errNotes
			}
			return nil
		}
		if len(slides) >= r.guard.lim.slides {
			return errCheckLimitExceeded
		}
		var id string
		for _, a := range tag.Attr {
			if a.Name.Local == "id" && (a.Name.Space == noteRel || a.Name.Space == noteStrictRel) {
				if id != "" || a.Value == "" || len(a.Value) > 512 {
					return errNotes
				}
				id = a.Value
			}
		}
		target := targets[id]
		if target == "" || seen[target] {
			return errNotes
		}
		seen[target] = true
		slides = append(slides, target)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !list && len(targets) > 0 {
		return nil, errNotes
	}
	return slides, nil
}

func (r *noteReader) hidden(slide string) (bool, error) {
	hidden := false
	err := r.walk(slide, "sld", func(p partPath, t xml.Token) error {
		if tag, ok := t.(xml.StartElement); ok && len(p) == 1 {
			switch strings.TrimSpace(sheetAttr(tag, "show")) {
			case "", "0", "1", "true", "false":
				hidden = slideHidden(tag)
			default:
				return errNotes
			}
		}
		return nil
	})
	return hidden, err
}

// Keep the conventional directory and explicit content-type overrides as
// a second source. Unlinked pages cannot safely be assigned a slide number.
func (r *noteReader) noteParts() (map[string]bool, error) {
	parts := map[string]bool{}
	for name := range r.files {
		if path.Dir(name) == "ppt/notesSlides" && strings.HasSuffix(name, ".xml") {
			parts[name] = true
		}
	}
	const file = "[Content_Types].xml"
	if r.files[file] == nil {
		return parts, nil
	}
	err := r.walk(file, "Types", func(p partPath, token xml.Token) error {
		tag, ok := token.(xml.StartElement)
		if !ok || !p.matches("Override") || sheetAttr(tag, "ContentType") != noteContentType {
			return nil
		}
		name, err := r.target("", sheetAttr(tag, "PartName"))
		if err != nil {
			return err
		}
		parts[name] = true
		return nil
	})
	return parts, err
}
