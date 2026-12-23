package main

import (
	"errors"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// recordDigestSanitizeChapters keeps a chapter partition only when every
// chapter is grounded in the same privacy-safe, consent-eligible source view.
// If a credential clip was redacted or a chapter range no longer matches the
// source snapshot, the complete chapter set is omitted atomically.
func recordDigestSanitizeChapters(chapters []recordChapter, in recordDigestInspection) ([]recordChapter, bool) {
	if len(chapters) == 0 || len(chapters) > recordModelV2MaxChapters || len(in.Safe) == 0 {
		return nil, false
	}
	pos := make(map[string]int, len(in.Safe))
	safe := make(map[string]bool, len(in.Safe))
	for i, line := range in.Safe {
		pos[line.ID] = i
		safe[line.ID] = true
	}
	out := make([]recordChapter, 0, len(chapters))
	next := 0
	for _, chapter := range chapters {
		if !safe[chapter.StartID] || !safe[chapter.EndID] || chapter.Title == "" || chapter.Summary == "" || len(chapter.Evidence) == 0 {
			return nil, false
		}
		start, end := pos[chapter.StartID], pos[chapter.EndID]
		if start != next || end < start {
			return nil, false
		}
		seen := map[string]bool{}
		last := -1
		for _, id := range chapter.Evidence {
			i, ok := pos[id]
			if !ok || seen[id] || i < start || i > end || i <= last || in.Forbidden[id] {
				return nil, false
			}
			seen[id] = true
			last = i
		}
		if recordDigestTextHasNeedle(chapter.Title, in.Needles) || recordDigestTextHasNeedle(chapter.Summary, in.Needles) {
			return nil, false
		}
		out = append(out, recordChapter{Title: chapter.Title, StartID: chapter.StartID, EndID: chapter.EndID, Summary: chapter.Summary, Evidence: append([]string(nil), chapter.Evidence...)})
		next = end + 1
	}
	if next != len(in.Safe) {
		return nil, false
	}
	return out, true
}

// recordDigestBuildJournalPageV2 maps the existing host wire Section/Component
// shape to the chapter-aware display candidate. Host SDK 0.19 has no new wire
// chapter type, so chapters remain ordinary text components and rows with the
// existing raw-reader action.
func recordDigestBuildJournalPageV2(recordKey string, digest recordDigest, lines []digestLine, loc *time.Location, day, segmentKey string, page int) ([]wire.Section, recordDisplayV2PageInfo) {
	input, ok := recordDigestV2DisplayInput(recordKey, digest, lines, day, segmentKey)
	if !ok {
		return nil, recordDisplayV2PageInfo{}
	}
	return recordDisplayV2DetailSectionsPage(input, loc, page)
}

func recordDigestV2DisplayInput(recordKey string, digest recordDigest, lines []digestLine, day, segmentKey string) (recordDisplayV2Input, bool) {
	if !recordDisplayV2RecordKey(recordKey) || len(lines) == 0 || len(digest.Chapters) == 0 {
		return recordDisplayV2Input{}, false
	}
	ordered := append([]digestLine(nil), lines...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].At != ordered[j].At {
			return ordered[i].At < ordered[j].At
		}
		if ordered[i].End != ordered[j].End {
			return ordered[i].End < ordered[j].End
		}
		return ordered[i].ID < ordered[j].ID
	})
	chapters := recordDigestV2DisplayChapters(digest.Chapters, ordered)
	if len(chapters) == 0 {
		return recordDisplayV2Input{}, false
	}
	return recordDisplayV2Input{
		Key: recordKey, GeneratedAt: ordered[len(ordered)-1].End, Digest: digest, Lines: ordered,
		Chapters: chapters, NavDay: day, NavSegmentKey: segmentKey,
	}, true
}

func recordDigestV2DisplayChapters(source []recordChapter, ordered []digestLine) []recordDisplayV2Chapter {
	byID := make(map[string]int, len(ordered))
	for i, line := range ordered {
		byID[line.ID] = i
	}
	chapters := make([]recordDisplayV2Chapter, 0, len(source))
	for _, chapter := range source {
		start, okStart := byID[chapter.StartID]
		end, okEnd := byID[chapter.EndID]
		if !okStart || !okEnd || end < start {
			return nil
		}
		ids := make([]string, 0, end-start+1)
		for _, line := range ordered[start : end+1] {
			ids = append(ids, line.ID)
		}
		chapters = append(chapters, recordDisplayV2Chapter{Title: chapter.Title, Summary: digestFact{Text: chapter.Summary, Evidence: append([]string(nil), chapter.Evidence...)}, Lines: ids})
	}
	return chapters
}

// recordDigestBuildJournalPageV2Error is kept as a fixed sentinel for callers
// that need to distinguish an unavailable chapter view without leaking input.
var recordDigestBuildJournalPageV2Error = errors.New("record chapter display: unavailable")

const (
	recordDigestTimelineNextID = "timeline_next"
	recordDigestTimelinePrevID = "timeline_prev"
)
