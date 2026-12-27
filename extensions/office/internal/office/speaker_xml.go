package office

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

const (
	speakerMasterPart       = "ppt/notesMasters/notesMaster1.xml"
	speakerMasterType       = "application/vnd.openxmlformats-officedocument.presentationml.notesMaster+xml"
	speakerImagePlaceholder = `<p:ph type="sldImg" idx="2"/>`
	speakerBodyPlaceholder  = `<p:ph type="body" idx="1"/>`
	speakerColors           = `<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>`
)

// Use the deck's portrait notes size (7.5 by 10 inches). The slide image
// placeholder inherits its contents from the corresponding slide. It never
// contains a copy of the slide text or an additional image attachment.
func speakerImage(transform string) string {
	return `<p:sp><p:nvSpPr><p:cNvPr id="2" name="Slide Image"/><p:cNvSpPr><a:spLocks noGrp="1" noRot="1" noChangeAspect="1"/></p:cNvSpPr>` +
		`<p:nvPr>` + speakerImagePlaceholder + `</p:nvPr></p:nvSpPr><p:spPr>` + transform + `</p:spPr></p:sp>`
}

func speakerMasterXML() string {
	const image = `<a:xfrm><a:off x="457200" y="457200"/><a:ext cx="5943600" cy="3343275"/></a:xfrm>`
	const body = `<a:xfrm><a:off x="457200" y="4114800"/><a:ext cx="5943600" cy="4572000"/></a:xfrm>`
	return xmlHead + `<p:notesMaster ` + pptNS + `><p:cSld><p:spTree>` + groupProps +
		speakerImage(image) + placeholder(3, "Notes Body", speakerBodyPlaceholder, body, `<a:p/>`) +
		`</p:spTree></p:cSld>` + speakerColors +
		`<p:notesStyle><a:lvl1pPr marL="0" algn="l"><a:buNone/><a:defRPr sz="1200"/></a:lvl1pPr></p:notesStyle></p:notesMaster>`
}

func addSpeakerMaster(types map[string]string, pres *rels, parts *[]part) string {
	id := pres.add("notesMaster", "notesMasters/notesMaster1.xml", false)
	types[speakerMasterPart] = speakerMasterType
	var links rels
	links.add("theme", "../theme/theme1.xml", false)
	*parts = append(*parts, part{speakerMasterPart, speakerMasterXML()},
		part{"ppt/notesMasters/_rels/notesMaster1.xml.rels", links.xml()})
	return `<p:notesMasterIdLst><p:notesMasterId r:id="` + id + `"/></p:notesMasterIdLst>`
}

func speakerPageXML(text string) string {
	var paragraphs strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			paragraphs.WriteString(`<a:p/>`)
			continue
		}
		paragraphs.WriteString(`<a:p><a:r><a:t>`)
		paragraphs.WriteString(esc(line))
		paragraphs.WriteString(`</a:t></a:r></a:p>`)
	}
	return xmlHead + `<p:notes ` + pptNS + `><p:cSld><p:spTree>` + groupProps + speakerImage("") +
		placeholder(3, "Notes Body", speakerBodyPlaceholder, "", paragraphs.String()) +
		`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>`
}

// Append the relationship after rendering visible content. Image and
// hyperlink IDs on the slide must be the same with and without notes.
func addSpeakerPage(types map[string]string, slideLinks *rels, parts *[]part, number int, text string) {
	file := fmt.Sprintf("notesSlide%d.xml", number)
	types["ppt/notesSlides/"+file] = noteContentType
	slideLinks.add("notesSlide", "../notesSlides/"+file, false)
	var links rels
	links.add("notesMaster", "../notesMasters/notesMaster1.xml", false)
	links.add("slide", fmt.Sprintf("../slides/slide%d.xml", number), false)
	*parts = append(*parts, part{"ppt/notesSlides/" + file, speakerPageXML(text)},
		part{"ppt/notesSlides/_rels/" + file + ".rels", links.xml()})
}

// Check every written paragraph, including blank lines and text after the
// inspection command's excerpt limit. A changed link or an invalid XML
// character must not replace an existing output with a damaged deck.
func verifySpeakerDeck(data []byte, count int, notes map[int]string) error {
	limits := defaultCheckLimits()
	files, err := openCheckZip(bytes.NewReader(data), int64(len(data)), "presentation", limits)
	if err != nil {
		return errSpeakerCheck
	}
	reader := noteReader{files: files, guard: newCheckGuard(limits)}
	report, err := reader.inventory(notesOptions{})
	if err != nil || report.TotalSlides != count || report.Unlinked != 0 ||
		report.WithText != len(notes) || report.Linked != len(notes) || report.OtherText != 0 {
		return errSpeakerCheck
	}
	master, err := reader.singleTarget("ppt/presentation.xml", "notesMaster")
	if err != nil || master != speakerMasterPart {
		return errSpeakerCheck
	}
	if err := reader.walk(master, "notesMaster", func(partPath, xml.Token) error { return nil }); err != nil {
		return errSpeakerCheck
	}
	for _, row := range report.Slides {
		want, ok := notes[row.Slide]
		if row.Linked != ok {
			return errSpeakerCheck
		}
		if !ok {
			continue
		}
		slide := fmt.Sprintf("ppt/slides/slide%d.xml", row.Slide)
		file, err := reader.singleTarget(slide, "notesSlide")
		if err != nil || file == "" {
			return errSpeakerCheck
		}
		parent, err := reader.singleTarget(file, "notesMaster")
		if err != nil || parent != master {
			return errSpeakerCheck
		}
		back, err := reader.singleTarget(file, "slide")
		if err != nil || back != slide {
			return errSpeakerCheck
		}
		var saved strings.Builder
		paragraphs := 0
		err = reader.walk(file, "notes", func(p partPath, token xml.Token) error {
			if len(p) < 2 {
				return nil
			}
			tag := p[len(p)-1]
			switch v := token.(type) {
			case xml.StartElement:
				if isNoteDrawing(tag, "p") {
					if paragraphs > 0 {
						saved.WriteByte('\n')
					}
					paragraphs++
				}
			case xml.CharData:
				if isNoteDrawing(tag, "t") {
					saved.Write(v)
				}
			}
			if saved.Len() > len(want) {
				return errSpeakerCheck
			}
			return nil
		})
		if err != nil || saved.String() != want {
			return errSpeakerCheck
		}
	}
	return nil
}
