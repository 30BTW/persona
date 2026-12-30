package kb

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// SummaryMaxBytes is the hard byte cap for every summary.md (UTF-8 bytes). kb_get truncates its middle around
// 14 KB, so a larger summary loses the context it exists to carry; the cap keeps the whole file readable. Other
// knowledge-base files (log.md, raw archives, minutes, transcripts, mail and documents) are not bounded here.
const SummaryMaxBytes = 14 * 1024

// ErrSummaryTooLarge is returned when an explicit write would make summary.md exceed SummaryMaxBytes.
var ErrSummaryTooLarge = errors.New("summary.md exceeds the 14 KB limit")

// summaryClampMarker is appended to an automatically derived summary that had to be clipped. It tells the next
// model pass where the missing detail moved, without failing the background write and retrying forever.
const summaryClampMarker = "\n\n[clipped to the 14 KB summary limit; move outdated or superseded decisions to log.md or a separate subdocument]\n"

// summaryTooLargeError names the actual size and the limit and tells the caller how to shrink the summary.
func summaryTooLargeError(written int) error {
	return fmt.Errorf("%w: %d bytes (limit %d bytes / 14 KB). Keep only the current effective state in summary.md; "+
		"move outdated or superseded history to log.md or split it into a separate subdocument, then write again",
		ErrSummaryTooLarge, written, SummaryMaxBytes)
}

// checkSummaryBytes enforces the cap for a file named summary.md. Other paths are never checked.
func checkSummaryBytes(path string, data []byte) error {
	if filepath.Base(path) != "summary.md" || len(data) <= SummaryMaxBytes {
		return nil
	}
	return summaryTooLargeError(len(data))
}

// clampSummaryBytes keeps summary.md within SummaryMaxBytes on a UTF-8 boundary and marks the cut. It is for
// background/derived writers (compression, people, topics, recordings), which must land a bounded file instead of
// failing and being retried indefinitely. Explicit kb_update writes are rejected via checkSummaryBytes.
func clampSummaryBytes(data []byte) []byte {
	if len(data) <= SummaryMaxBytes {
		return data
	}
	marker := []byte(summaryClampMarker)
	if len(marker) >= SummaryMaxBytes {
		marker = []byte("\n[clipped]\n")
	}
	limit := SummaryMaxBytes - len(marker)
	cut := 0
	for i, r := range string(data) {
		w := utf8.RuneLen(r)
		if i+w > limit {
			break
		}
		cut = i + w
	}
	return append([]byte(strings.TrimRight(string(data[:cut]), "\r\n")), marker...)
}
