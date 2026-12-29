package office

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const wordReviewUsage = "usage: office review file.docx [--excerpts] [--section all|comments|changes|hidden|fields] [--limit 1..100] [--offset N --revision ID]"

var errWordReview = errors.New("cannot review this Word file reliably")

type reviewOptions struct {
	section, revision string
	limit, offset     int
	file              string
	excerpts          bool
}

type wordCounts struct {
	Fields                int `json:"fields"`
	DeletedFields         int `json:"fields_with_deleted_instructions"`
	IncompleteFields      int `json:"incomplete_fields"`
	UnmatchedFieldMarkers int `json:"unmatched_field_markers"`
	DetachedDeletion      int `json:"detached_deleted_text"`
	Comments              int `json:"comment_bodies"`
	References            int `json:"comment_references"`
	Repeated              int `json:"additional_references"`
	WithoutBody           int `json:"ids_without_body"`
	Unreferenced          int `json:"bodies_without_reference"`
	BrokenRanges          int `json:"ids_with_range_issues"`
	Insertions            int `json:"insertions"`
	Deletions             int `json:"deletions"`
	MovedFrom             int `json:"move_sources"`
	MovedTo               int `json:"move_destinations"`
	Formatting            int `json:"property_changes"`
	Hidden                int `json:"hidden_runs"`
}

type wordLocation struct {
	Part       string `json:"part"`
	PartNumber int    `json:"part_number"`
	Paragraph  int    `json:"paragraph,omitempty"`
}

type wordFinding struct {
	FieldKind  string `json:"field_kind,omitempty"`
	FieldForm  string `json:"field_form,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
	Deleted    bool   `json:"deleted_instruction,omitempty"`
	HasResult  bool   `json:"result_separator,omitempty"`
	wordLocation
	Kind       string `json:"kind"`
	CommentID  string `json:"comment_id,omitempty"`
	HasBody    bool   `json:"has_body,omitempty"`
	References int    `json:"references,omitempty"`
	RangeIssue bool   `json:"range_issue,omitempty"`
	Excerpt    string `json:"excerpt,omitempty"`
	Clipped    bool   `json:"clipped,omitempty"`
}

type wordReport struct {
	Section     string         `json:"section"`
	HasFindings bool           `json:"has_findings"`
	Matches     int            `json:"matches"`
	Next        int            `json:"next_offset,omitempty"`
	Parts       map[string]int `json:"parts_scanned"`
	Tracking    bool           `json:"tracking"`
	Totals      wordCounts     `json:"totals"`
	Findings    []wordFinding  `json:"findings"`
	Revision    string         `json:"revision"`
}

type wordScan struct {
	opts     reviewOptions
	report   wordReport
	comments map[string]*wordComment
	guard    *checkGuard
	files    map[string]*zip.File
}

func reviewCommand(args []string, stdout, stderr io.Writer) int {
	opt, ok := parseWordReview(args)
	if !ok {
		fmt.Fprintln(stderr, wordReviewUsage)
		return 2
	}
	report, err := inspectWord(opt, defaultCheckLimits())
	if err != nil {
		// Decoder errors, member names and file paths can contain private
		// information. Keep them out of the command's diagnostics.
		if errors.Is(err, errCheckLimitExceeded) {
			err = errCheckLimitExceeded
		} else if !errors.Is(err, errReviewChanged) {
			err = errWordReview
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	return printJSON(stdout, stderr, report)
}

func inspectWord(opt reviewOptions, lim checkLimits) (wordReport, error) {
	f, before, err := openInspectionFile(opt.file, lim)
	if err != nil {
		return wordReport{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, before.Size())); err != nil {
		return wordReport{}, err
	}
	fmt.Fprintf(h, "/word-review-v2/%t/%s", opt.excerpts, opt.section)
	revision := hex.EncodeToString(h.Sum(nil))
	if opt.revision != "" && opt.revision != revision {
		return wordReport{}, errReviewChanged
	}
	reader, err := zip.NewReader(f, before.Size())
	if err != nil {
		return wordReport{}, err
	}
	if len(reader.File) > lim.zipEntries {
		return wordReport{}, errCheckLimitExceeded
	}
	scan := wordScan{opts: opt, guard: newCheckGuard(lim), files: map[string]*zip.File{}}
	scan.report.Revision = revision
	scan.report.Findings = []wordFinding{}
	for _, f := range reader.File {
		if scan.files[f.Name] != nil {
			return wordReport{}, errWordReview
		}
		scan.files[f.Name] = f
	}
	scan.comments = map[string]*wordComment{}
	if err := scan.stories(); err != nil {
		return wordReport{}, err
	}
	scan.finishComments()
	if !sameSnapshot(opt.file, f, before) {
		return wordReport{}, errReviewChanged
	}
	if err := scan.report.page(opt); err != nil {
		return wordReport{}, err
	}
	return scan.report, nil
}
