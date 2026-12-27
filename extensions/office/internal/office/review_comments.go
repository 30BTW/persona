package office

import (
	"encoding/xml"
	"strconv"
)

// A comment body, a range and a reference are three different pieces of
// one note. Use the canonical decimal ID even when a producer pads it.
type wordComment struct {
	index        int
	hasAnchor    bool
	starts, ends int
	open         bool
	startedIn    wordLocation
	unbalanced   bool
}

func (p *wordPartScan) comment(t xml.StartElement) error {
	raw := wordAttribute(t, "id")
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return errWordReview
	}
	id := strconv.FormatInt(n, 10)
	link := p.comments[id]
	if link == nil {
		index := len(p.report.Findings)
		if index >= maxWordFindings {
			return errCheckLimitExceeded
		}
		link = &wordComment{index: index}
		p.comments[id] = link
		p.report.Findings = append(p.report.Findings, wordFinding{wordLocation: p.wordLocation, Kind: "comment", CommentID: id})
	}
	row := &p.report.Findings[link.index]
	if t.Name.Local == "comment" {
		if p.Part != "comments" || len(p.path) != 2 || row.HasBody {
			return errWordReview
		}
		p.report.Totals.Comments++
		row.HasBody = true
		if p.opts.excerpts {
			p.captures = append(p.captures, reportCapture{depth: len(p.path), index: link.index})
		}
		return nil
	}
	if !link.hasAnchor {
		row.wordLocation = p.wordLocation
		link.hasAnchor = true
	}
	switch t.Name.Local {
	case "commentReference":
		p.report.Totals.References++
		row.References++
	case "commentRangeStart":
		link.starts++
		if link.open {
			link.unbalanced = true
		}
		link.startedIn = p.wordLocation
		link.open = true
	case "commentRangeEnd":
		link.ends++
		if !link.open || link.startedIn.Part != p.Part || link.startedIn.PartNumber != p.PartNumber {
			link.unbalanced = true
		}
		link.open = false
	}
	return nil
}

func (s *wordScan) finishComments() {
	for _, link := range s.comments {
		f := &s.report.Findings[link.index]
		if !f.HasBody {
			s.report.Totals.WithoutBody++
		}
		if f.HasBody && f.References == 0 {
			s.report.Totals.Unreferenced++
		}
		if f.References > 1 {
			s.report.Totals.Repeated += f.References - 1
		}
		if link.unbalanced || link.starts != link.ends || link.starts > 1 {
			f.RangeIssue = true
			s.report.Totals.BrokenRanges++
		}
	}
}
