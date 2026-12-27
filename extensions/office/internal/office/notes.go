package office

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const notesUsage = "usage: office notes file.pptx [--slide N [--text]] [--revision ID]"

var (
	errNotes        = errors.New("cannot inspect the presentation notes reliably")
	errNotesChanged = errors.New("the presentation changed, refresh the notes inventory")
	errNotesSlide   = errors.New("slide number is outside this presentation")
)

type notesOptions struct {
	file, revision string
	slide          int
	text           bool
}

func parseNotes(args []string) (notesOptions, bool) {
	var opt notesOptions
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		switch arg {
		case "--text":
			if opt.text {
				return opt, false
			}
			opt.text = true
		case "--slide":
			if opt.slide != 0 || len(args) == 0 {
				return opt, false
			}
			n, err := strconv.ParseUint(args[0], 10, 32)
			if err != nil || n == 0 || n > maxCheckSlides {
				return opt, false
			}
			opt.slide = int(n)
			args = args[1:]
		case "--revision":
			if opt.revision != "" || len(args) == 0 || len(args[0]) != sha256.Size*2 {
				return opt, false
			}
			if _, err := hex.DecodeString(args[0]); err != nil {
				return opt, false
			}
			opt.revision = strings.ToLower(args[0])
			args = args[1:]
		default:
			if opt.file != "" || arg == "" || strings.HasPrefix(arg, "-") {
				return opt, false
			}
			opt.file = arg
		}
	}
	return opt, strings.EqualFold(filepath.Ext(opt.file), ".pptx") && (!opt.text || opt.slide > 0)
}

type notePage struct {
	Slide              int    `json:"slide"`
	Hidden             bool   `json:"hidden"`
	Linked             bool   `json:"linked"`
	Paragraphs         int    `json:"paragraphs"`
	Characters         int    `json:"non_space_characters"`
	TemplateParagraphs int    `json:"template_paragraphs"`
	OtherText          int    `json:"other_text_nodes"`
	Pictures           int    `json:"pictures"`
	Excerpt            string `json:"excerpt,omitempty"`
	Clipped            bool   `json:"clipped,omitempty"`
}

type notesReport struct {
	Revision           string     `json:"revision"`
	TotalSlides        int        `json:"total_slides"`
	Linked             int        `json:"slides_with_notes_part"`
	WithText           int        `json:"slides_with_text"`
	Hidden             int        `json:"hidden_slides"`
	HiddenWithText     int        `json:"hidden_slides_with_text"`
	Unlinked           int        `json:"unlinked_notes_parts"`
	UnlinkedWithText   int        `json:"unlinked_parts_with_text"`
	OtherText          int        `json:"other_text_nodes"`
	TemplateParagraphs int        `json:"template_paragraphs"`
	Pictures           int        `json:"pictures"`
	Slides             []notePage `json:"slides"`
}

func notesCommand(args []string, stdout, stderr io.Writer) int {
	opt, ok := parseNotes(args)
	if !ok {
		fmt.Fprintln(stderr, notesUsage)
		return 2
	}
	report, err := inspectNotes(opt, defaultCheckLimits())
	if err != nil {
		// Never surface decoder text, relationship targets or local paths.
		safe := errNotes
		for _, known := range []error{errCheckLimitExceeded, errNotesSlide, errNotesChanged} {
			if errors.Is(err, known) {
				safe = known
				break
			}
		}
		fmt.Fprintln(stderr, safe)
		return 1
	}
	return printJSON(stdout, stderr, report)
}

type noteReader struct {
	files map[string]*zip.File
	guard *checkGuard
}

func inspectNotes(opt notesOptions, lim checkLimits) (notesReport, error) {
	f, before, err := openInspectionFile(opt.file, lim)
	if err != nil {
		return notesReport{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, before.Size())); err != nil {
		return notesReport{}, err
	}
	revision := hex.EncodeToString(h.Sum(nil))
	if opt.revision != "" && revision != opt.revision {
		return notesReport{}, errNotesChanged
	}
	z, err := zip.NewReader(f, before.Size())
	if err != nil {
		return notesReport{}, err
	}
	if len(z.File) > lim.zipEntries {
		return notesReport{}, errCheckLimitExceeded
	}
	reader := noteReader{files: map[string]*zip.File{}, guard: newCheckGuard(lim)}
	for _, part := range z.File {
		name := strings.TrimSuffix(part.Name, "/")
		if name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") ||
			path.Clean(name) != name || strings.HasPrefix(name, "../") || reader.files[part.Name] != nil {
			return notesReport{}, errNotes
		}
		reader.files[part.Name] = part
	}
	report, err := reader.inventory(opt)
	if err != nil {
		return notesReport{}, err
	}
	after, err := f.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return notesReport{}, errNotesChanged
	}
	report.Revision = revision
	return report, nil
}

func (r *noteReader) inventory(opt notesOptions) (notesReport, error) {
	ordered, err := r.slideOrder()
	if err != nil {
		return notesReport{}, err
	}
	if opt.slide > len(ordered) {
		return notesReport{}, errNotesSlide
	}
	detached, err := r.noteParts()
	if err != nil {
		return notesReport{}, err
	}
	seen := map[string]bool{}
	report := notesReport{TotalSlides: len(ordered), Slides: []notePage{}}
	for i, slide := range ordered {
		page := notePage{Slide: i + 1}
		page.Hidden, err = r.hidden(slide)
		if err != nil {
			return notesReport{}, err
		}
		if page.Hidden {
			report.Hidden++
		}
		part, err := r.singleTarget(slide, "notesSlide")
		if err != nil {
			return notesReport{}, err
		}
		if part != "" {
			if seen[part] {
				return notesReport{}, errNotes
			}
			seen[part] = true
			delete(detached, part)
			// Some writers omit the backlink. A contradictory backlink
			// must never assign another page's private text to this slide.
			back, err := r.singleTarget(part, "slide")
			if err != nil {
				return notesReport{}, err
			}
			if back != "" && back != slide {
				return notesReport{}, errNotes
			}
			page.Linked = true
			report.Linked++
			if err := r.readNotes(part, &page, opt.text && opt.slide == page.Slide); err != nil {
				return notesReport{}, err
			}
			if page.Paragraphs > 0 {
				report.WithText++
				if page.Hidden {
					report.HiddenWithText++
				}
			}
			report.countExtras(page)
		}
		if opt.slide == 0 || opt.slide == page.Slide {
			report.Slides = append(report.Slides, page)
		}
	}
	for part := range detached {
		var page notePage
		if err := r.readNotes(part, &page, false); err != nil {
			return notesReport{}, err
		}
		report.Unlinked++
		if page.Paragraphs > 0 {
			report.UnlinkedWithText++
		}
		report.countExtras(page)
	}
	return report, nil
}

func (r *notesReport) countExtras(page notePage) {
	r.OtherText += page.OtherText
	r.TemplateParagraphs += page.TemplateParagraphs
	r.Pictures += page.Pictures
}
