package textfmt

import (
	"strings"
	"unicode/utf8"
)

const (
	minHandoffUserRequestsBudget = 96

	// HandoffSummaryMaxBytes is the shared ceiling for runtime checkpoint and cross-segment
	// handoff summaries. It keeps dense multibyte checkpoints intact while leaving ample room
	// inside the serialized handoff's 256 KiB database envelope.
	HandoffSummaryMaxBytes = 24 << 10
)

// ClipHandoffSummaryBytes truncates a runtime compaction or handoff summary to at most maxBytes
// valid UTF-8 bytes. When the text already fits it is returned trimmed without reordering.
//
// When a structured checkpoint summary exceeds maxBytes (for example an Antigravity checkpoint
// whose leading "# User Requests" section precedes a "<summary>...</summary>" or
// "# Previous Session Summary:" section), the core summary section is placed first so high-density
// decisions, active work, and constraints are never clipped away by raw user requests. Any
// meaningful remaining byte budget is then filled with the most recent entries from
// "# User Requests" in chronological order. Unstructured summaries fall back to ClipBytes.
func ClipHandoffSummaryBytes(s string, maxBytes int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return ""
	}
	core, coreStart, ok := extractHandoffCoreSummary(s)
	if !ok {
		return clipValidUTF8Bytes(s, maxBytes)
	}
	if len(core) >= maxBytes {
		if len(core) == maxBytes {
			return core
		}
		return clipValidUTF8Bytes(core, maxBytes)
	}

	userReqs := extractUserRequestsSection(s[:coreStart])
	if userReqs == "" {
		return core
	}

	const sep = "\n\n"
	rem := maxBytes - len(core) - len(sep)
	if rem < minHandoffUserRequestsBudget {
		return core
	}
	compactedReqs := compactUserRequests(userReqs, rem)
	if compactedReqs == "" {
		return core
	}
	return core + sep + compactedReqs
}

type textLine struct {
	start   int
	end     int
	trimmed string
}

func scanLines(s string) []textLine {
	var out []textLine
	i := 0
	for i < len(s) {
		nl := strings.IndexByte(s[i:], '\n')
		var end, next int
		if nl < 0 {
			end, next = len(s), len(s)
		} else {
			end, next = i+nl, i+nl+1
		}
		lineEnd := end
		if lineEnd > i && s[lineEnd-1] == '\r' {
			lineEnd--
		}
		out = append(out, textLine{
			start:   i,
			end:     lineEnd,
			trimmed: strings.TrimSpace(s[i:lineEnd]),
		})
		i = next
	}
	return out
}

func extractHandoffCoreSummary(s string) (core string, coreStart int, ok bool) {
	lines := scanLines(s)

	xmlStart, xmlEnd, xmlFound := findLastSummaryXMLBlock(s, lines)
	headStart, headEnd, headFound := findLastPreviousSessionSummaryBlock(s, lines)

	// Prefer whichever core summary section occurs later in the checkpoint so a quoted
	// example inside "# User Requests" never shadows the real summary section.
	if headFound && (!xmlFound || headStart >= xmlEnd) {
		core = strings.TrimSpace(s[headStart:headEnd])
		if core != "" {
			return core, headStart, true
		}
	}
	if xmlFound {
		start := xmlStart
		if prevIdx := prevNonBlankLine(lines, lineIndexAt(lines, xmlStart)); prevIdx >= 0 && isPreviousSessionSummaryHeading(lines[prevIdx].trimmed) {
			start = lines[prevIdx].start
		}
		core = strings.TrimSpace(s[start:xmlEnd])
		if core != "" {
			return core, start, true
		}
	}
	return "", 0, false
}

func findLastSummaryXMLBlock(s string, lines []textLine) (start, end int, ok bool) {
	inDetails := false
	inTaskNotif := false
	openLine := -1

	for i, ln := range lines {
		t := ln.trimmed
		low := strings.ToLower(t)

		// Truncation markers or top-level checkpoint headings break out of any unclosed
		// wrapper left behind by a mid-block truncation inside "# User Requests".
		if strings.HasPrefix(low, "<truncated ") || isTopLevelCheckpointHeading(t) {
			inDetails = false
			inTaskNotif = false
		}

		if openLine < 0 {
			if !inDetails && !inTaskNotif {
				if low == "<summary>" {
					openLine = i
					continue
				}
				if strings.HasPrefix(low, "<summary>") && strings.HasSuffix(low, "</summary>") {
					inner := strings.TrimSpace(t[len("<summary>") : len(t)-len("</summary>")])
					if inner != "" {
						start, end, ok = ln.start, ln.end, true
					}
					continue
				}
			}
			inDetails = updateTagState(inDetails, low, "<details", "</details>")
			inTaskNotif = updateTagState(inTaskNotif, low, "<task-notification", "</task-notification>")
			continue
		}

		if low == "</summary>" {
			inner := strings.TrimSpace(s[lines[openLine].end:ln.start])
			if inner != "" {
				start, end, ok = lines[openLine].start, ln.end, true
			}
			openLine = -1
		}
	}

	// Unclosed standalone <summary>: carry through the end of the summary section.
	if openLine >= 0 {
		blockEnd := trailingSectionBoundary(s, lines, openLine+1)
		inner := strings.TrimSpace(s[lines[openLine].end:blockEnd])
		if inner != "" {
			start, end, ok = lines[openLine].start, blockEnd, true
		}
	}
	return start, end, ok
}

func findLastPreviousSessionSummaryBlock(s string, lines []textLine) (start, end int, ok bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if !isPreviousSessionSummaryHeading(lines[i].trimmed) {
			continue
		}
		blockEnd := trailingSectionBoundary(s, lines, i+1)
		body := strings.TrimSpace(s[lines[i].end:blockEnd])
		if body == "" {
			continue
		}
		return lines[i].start, blockEnd, true
	}
	return 0, 0, false
}

func trailingSectionBoundary(s string, lines []textLine, fromLine int) int {
	for i := fromLine; i < len(lines); i++ {
		if isTrailingMetadataMarker(lines[i].trimmed) {
			return lines[i].start
		}
	}
	return len(s)
}

func updateTagState(cur bool, low, openPrefix, closeTag string) bool {
	openIdx := strings.Index(low, openPrefix)
	closeIdx := strings.Index(low, closeTag)
	if openIdx >= 0 && isTagBoundary(low, openIdx+len(openPrefix)) {
		if closeIdx < 0 || closeIdx < openIdx {
			return true
		}
		return false
	}
	if closeIdx >= 0 {
		return false
	}
	return cur
}

func isTagBoundary(s string, idx int) bool {
	if idx >= len(s) {
		return true
	}
	b := s[idx]
	return b == '>' || b == ' ' || b == '\t' || b == '/'
}

func lineIndexAt(lines []textLine, offset int) int {
	for i, ln := range lines {
		if ln.start == offset {
			return i
		}
	}
	return -1
}

func prevNonBlankLine(lines []textLine, before int) int {
	for i := before - 1; i >= 0; i-- {
		if lines[i].trimmed != "" {
			return i
		}
	}
	return -1
}

func parseMarkdownHeading(trimmed string) (level int, title string, ok bool) {
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 3 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	title = strings.TrimSpace(trimmed[level+1:])
	title = strings.TrimSuffix(title, ":")
	title = strings.TrimSpace(title)
	return level, title, title != ""
}

func isTopLevelCheckpointHeading(trimmed string) bool {
	return isUserRequestsHeading(trimmed) || isPreviousSessionSummaryHeading(trimmed) || isTrailingMetadataMarker(trimmed)
}

func isUserRequestsHeading(trimmed string) bool {
	_, title, ok := parseMarkdownHeading(trimmed)
	return ok && strings.EqualFold(title, "User Requests")
}

func isPreviousSessionSummaryHeading(trimmed string) bool {
	_, title, ok := parseMarkdownHeading(trimmed)
	return ok && strings.EqualFold(title, "Previous Session Summary")
}

func isTrailingMetadataMarker(trimmed string) bool {
	if _, title, ok := parseMarkdownHeading(trimmed); ok {
		if strings.EqualFold(title, "Artifacts") ||
			strings.EqualFold(title, "Conversation Logs") ||
			strings.EqualFold(title, "Running Background Tasks") {
			return true
		}
	}
	low := strings.ToLower(trimmed)
	return strings.HasPrefix(low, "you have the ") && strings.Contains(low, "artifacts written to the artifacts directory")
}

func extractUserRequestsSection(prefix string) string {
	lines := scanLines(prefix)
	for i, ln := range lines {
		if isUserRequestsHeading(ln.trimmed) {
			if strings.TrimSpace(prefix[ln.end:]) == "" {
				return ""
			}
			return strings.TrimSpace(prefix[lines[i].start:])
		}
	}
	return ""
}

func compactUserRequests(section string, budget int) string {
	if len(section) <= budget {
		return section
	}
	lines := scanLines(section)
	if len(lines) < 2 {
		return ""
	}
	header := lines[0].trimmed + "\n"
	bodyBudget := budget - len(header)
	if bodyBudget <= 3 {
		return ""
	}

	bodyStartLine := 1
	for bodyStartLine < len(lines) && lines[bodyStartLine].trimmed == "" {
		bodyStartLine++
	}
	if bodyStartLine < len(lines) && strings.HasPrefix(strings.ToLower(lines[bodyStartLine].trimmed), "the following were user requests") {
		bodyStartLine++
		for bodyStartLine < len(lines) && lines[bodyStartLine].trimmed == "" {
			bodyStartLine++
		}
	}
	if bodyStartLine >= len(lines) {
		return ""
	}

	entries := splitNumberedUserRequests(section, lines[bodyStartLine:])
	if len(entries) > 0 {
		keptStart := len(entries)
		used := 0
		for i := len(entries) - 1; i >= 0; i-- {
			entry := entries[i]
			add := len(entry)
			if used > 0 {
				add++ // "\n"
			}
			if used+add > bodyBudget {
				break
			}
			used += add
			keptStart = i
		}
		if keptStart < len(entries) {
			return header + strings.Join(entries[keptStart:], "\n")
		}
		clipped := clipValidUTF8Bytes(entries[len(entries)-1], bodyBudget)
		if clipped == "" {
			return ""
		}
		return header + clipped
	}

	body := strings.TrimSpace(section[lines[bodyStartLine].start:])
	clipped := clipValidUTF8Bytes(body, bodyBudget)
	if clipped == "" {
		return ""
	}
	return header + clipped
}

func splitNumberedUserRequests(section string, lines []textLine) []string {
	var starts []int
	expected := 1
	for i, ln := range lines {
		num, ok := numberedItemPrefix(ln.trimmed)
		if !ok {
			continue
		}
		if num == expected {
			starts = append(starts, i)
			expected++
		}
	}
	if len(starts) == 0 {
		return nil
	}
	entries := make([]string, 0, len(starts))
	for idx, startLine := range starts {
		endOffset := len(section)
		if idx+1 < len(starts) {
			endOffset = lines[starts[idx+1]].start
		}
		entry := strings.TrimSpace(section[lines[startLine].start:endOffset])
		if entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

func numberedItemPrefix(trimmed string) (int, bool) {
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(trimmed) || trimmed[i] != '.' || trimmed[i+1] != ' ' {
		return 0, false
	}
	n := 0
	for j := 0; j < i; j++ {
		if n > 100000 {
			return 0, false
		}
		n = n*10 + int(trimmed[j]-'0')
	}
	return n, n > 0
}

func clipValidUTF8Bytes(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	if maxBytes <= len(ellipsis) {
		return ""
	}
	n := maxBytes - len(ellipsis)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + ellipsis
}
