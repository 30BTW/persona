package main

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const (
	maxTagRunes       = 64
	maxTagsPerNote    = 32
	maxScanTags       = 512
	maxTagNoteBytes   = 64 << 10
	maxTagSourceBytes = 1 << 20
	maxTagViewBytes   = 1 << 20
	maxTagViewChips   = 4
	maxTagTimeRunes   = 64
)

var (
	errTagInput   = errors.New("Choose a valid tag and valid page options for this tag view.")
	errTagData    = errors.New("Memos returned an incomplete tag list or an unexpected owner.")
	errTagLimit   = errors.New("Choose a smaller note, fewer pages or a narrower tag view for this tag review.")
	errTagChanged = errors.New("The Memos account or settings changed. Request a fresh tag view.")
)

func isTagRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '-' || r == '_' || r == '/'
}

// tagLeftBoundary reports whether a '#' after r starts a tag. Letters, digits and
// URL anchor glue characters keep the '#' inside a word or address.
func tagLeftBoundary(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
		return false
	}
	switch r {
	case '/', '?', '&', '=', '#':
		return false
	}
	return true
}

func cleanTagText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if isBiDiControl(r) || isLineSeparator(r) || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// normalizeTagBody turns a raw tag (with or without one leading '#') into its
// canonical name. It rejects empty names, names longer than maxTagRunes,
// unsupported runes, empty path segments and names without a letter or digit.
func normalizeTagBody(raw string) (string, bool) {
	if raw == "" || !utf8.ValidString(raw) {
		return "", false
	}
	s := strings.TrimPrefix(raw, "#")
	s = strings.TrimRight(s, "-")
	if strings.HasSuffix(s, "/") {
		s = s[:len(s)-1]
	}
	if s == "" || strings.HasSuffix(s, "/") || strings.HasSuffix(s, "-") || utf8.RuneCountInString(s) > maxTagRunes {
		return "", false
	}
	runes := []rune(s)
	first := runes[0]
	if !(unicode.IsLetter(first) || unicode.IsDigit(first) || first == '_') {
		return "", false
	}
	hasAlnum := false
	prevSlash := false
	for _, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasAlnum = true
			prevSlash = false
			continue
		}
		switch {
		case unicode.IsMark(r):
			prevSlash = false
		case r == '/':
			if prevSlash {
				return "", false
			}
			prevSlash = true
		case r == '-' || r == '_':
			prevSlash = false
		default:
			return "", false
		}
	}
	if !hasAlnum {
		return "", false
	}
	return s, true
}

// parseTagQuery parses a tool query tag: one optional leading '#', a canonical
// tag body, and an optional trailing '/' that selects the tag and its children.
func parseTagQuery(raw string) (base string, subtree bool, err error) {
	if raw == "" || !utf8.ValidString(raw) {
		return "", false, errTagInput
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r) || r == utf8.RuneError {
			return "", false, errTagInput
		}
	}
	s := strings.TrimPrefix(raw, "#")
	if s == "" || strings.HasPrefix(s, "#") {
		return "", false, errTagInput
	}
	if strings.HasSuffix(s, "/") {
		base = strings.TrimSuffix(s, "/")
		if base == "" || strings.HasSuffix(base, "/") {
			return "", false, errTagInput
		}
		subtree = true
	} else {
		base = s
	}
	canonical, ok := normalizeTagBody(base)
	if !ok || canonical != base {
		return "", false, errTagInput
	}
	return base, subtree, nil
}

func tagMatches(tag, base string, subtree bool) bool {
	if tag == base {
		return true
	}
	return subtree && strings.HasPrefix(tag, base+"/")
}

type tagScanState struct {
	seen  map[string]bool
	order []string
	limit int
}

func (s *tagScanState) add(raw string) bool {
	canonical, ok := normalizeTagBody(raw)
	if !ok || s.seen[canonical] {
		return true
	}
	if len(s.order) >= s.limit {
		return false
	}
	s.seen[canonical] = true
	s.order = append(s.order, canonical)
	return true
}

// truncateTagSource bounds content to limit bytes, preferring a complete line
// so an incomplete trailing token is never read as a shorter tag.
func truncateTagSource(content string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(content) <= limit {
		return content
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(content[cut]) {
		cut--
	}
	if i := strings.LastIndexByte(content[:cut], '\n'); i >= 0 {
		return content[:i]
	}
	out := content[:cut]
	next, _ := utf8.DecodeRuneInString(content[cut:])
	if isTagRune(next) {
		if i := strings.LastIndexFunc(out, func(r rune) bool { return !isTagRune(r) }); i >= 0 {
			out = out[:i]
		} else {
			out = ""
		}
	}
	return out
}

// maskCodeRegions replaces Markdown code blocks and inline code spans with
// spaces (keeping line breaks) using goldmark's CommonMark parse. Fenced code
// in lists or blockquotes, indented code blocks and multi-line code spans are
// therefore excluded with their container rules.
func maskCodeRegions(content []byte) string {
	root := goldmark.New().Parser().Parse(text.NewReader(content))
	masked := make([]bool, len(content))
	lineStart := func(pos int) int {
		if pos <= 0 {
			return 0
		}
		if pos > len(content) {
			pos = len(content)
		}
		for pos > 0 && content[pos-1] != '\n' {
			pos--
		}
		return pos
	}
	lineEnd := func(pos int) int {
		if pos < 0 {
			pos = 0
		}
		if pos >= len(content) {
			return len(content)
		}
		for pos < len(content) && content[pos] != '\n' {
			pos++
		}
		if pos < len(content) {
			pos++
		}
		return pos
	}
	maskRange := func(from, to int) {
		if from < 0 {
			from = 0
		}
		if to > len(content) {
			to = len(content)
		}
		for i := from; i < to; i++ {
			if content[i] != '\n' {
				masked[i] = true
			}
		}
	}
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.FencedCodeBlock:
			pos := node.Pos()
			if pos < 0 {
				pos = 0
			}
			start := lineStart(pos)
			end := len(content)
			if node.Lines() != nil && node.Lines().Len() > 0 {
				last := node.Lines().At(node.Lines().Len() - 1)
				end = lineEnd(last.Stop)
			} else if pos < len(content) {
				ch := content[pos]
				run := 0
				for pos+run < len(content) && content[pos+run] == ch {
					run++
				}
				found := false
				for scan := lineEnd(start); scan < len(content); {
					next := lineEnd(scan)
					line := strings.TrimRight(string(content[scan:next]), "\r\n")
					if closesFenceLine(line, ch, run) {
						end = next
						found = true
						break
					}
					scan = next
				}
				if !found {
					end = len(content)
				}
			}
			maskRange(start, end)
		case *ast.CodeBlock:
			if node.Lines() == nil || node.Lines().Len() == 0 {
				return ast.WalkContinue, nil
			}
			first := node.Lines().At(0)
			last := node.Lines().At(node.Lines().Len() - 1)
			stop := last.Stop
			if stop > len(content) {
				stop = len(content)
			}
			if stop > 0 && content[stop-1] == '\n' {
				stop--
			}
			maskRange(lineStart(first.Start), lineEnd(stop))
		case *ast.CodeSpan:
			pos := node.Pos()
			if pos < 0 || pos >= len(content) || content[pos] != '`' {
				return ast.WalkContinue, nil
			}
			run := 0
			for pos+run < len(content) && content[pos+run] == '`' {
				run++
			}
			search := pos + run
			if last := node.LastChild(); last != nil {
				if t, ok := last.(*ast.Text); ok && t.Segment.Stop >= search && t.Segment.Stop <= len(content) {
					search = t.Segment.Stop
				}
			}
			end := len(content)
			for i := search; i < len(content); {
				if content[i] != '`' {
					i++
					continue
				}
				j := i
				for j < len(content) && content[j] == '`' {
					j++
				}
				if j-i == run {
					end = j
					break
				}
				i = j
			}
			maskRange(pos, end)
		}
		return ast.WalkContinue, nil
	})
	if !slices.Contains(masked, true) {
		return string(content)
	}
	out := make([]byte, len(content))
	copy(out, content)
	for i, m := range masked {
		if m && out[i] != '\n' {
			out[i] = ' '
		}
	}
	return string(out)
}

// closesFenceLine reports a closing fence line after optional indentation and
// blockquote markers.
func closesFenceLine(line string, ch byte, n int) bool {
	i := 0
	for {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i < len(line) && line[i] == '>' {
			i++
			if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
			continue
		}
		break
	}
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < n {
		return false
	}
	for k := j; k < len(line); k++ {
		if line[k] != ' ' && line[k] != '\t' {
			return false
		}
	}
	return true
}

// scanTagText extracts tags from text whose code blocks and code spans were
// already masked. A tag starts at '#' at a safe left boundary and is not
// escaped by an odd number of backslashes.
func scanTagText(text string, state *tagScanState) bool {
	runes := []rune(text)
	for i := 0; i < len(runes); {
		if runes[i] != '#' {
			i++
			continue
		}
		if i > 0 && !tagLeftBoundary(runes[i-1]) {
			i++
			continue
		}
		slashes := 0
		for k := i - 1; k >= 0 && runes[k] == '\\'; k-- {
			slashes++
		}
		if slashes%2 == 1 {
			i++
			continue
		}
		j := i + 1
		for j < len(runes) && isTagRune(runes[j]) {
			j++
		}
		if j > i+1 {
			if !state.add(string(runes[i+1 : j])) {
				return false
			}
		}
		i = j
	}
	return true
}

func scanContentTags(content string, state *tagScanState) {
	truncated := len(content) > maxTagNoteBytes
	content = truncateTagSource(content, maxTagNoteBytes)
	masked := maskCodeRegions([]byte(content))
	if truncated && strings.ContainsRune(masked, '`') {
		// A code span cut at the truncation boundary leaves an unmatched
		// backtick; drop the trailing incomplete paragraph so it cannot
		// expose code text as tags.
		if i := strings.LastIndex(masked, "\n\n"); i >= 0 {
			masked = masked[:i]
		} else {
			masked = ""
		}
	}
	scanTagText(masked, state)
}

func extractNoteTags(content string, apiTags []string, max int) []string {
	if max <= 0 {
		max = maxTagsPerNote
	}
	state := &tagScanState{seen: map[string]bool{}, limit: max}
	for _, raw := range apiTags {
		cleaned := cleanTagText(raw)
		if cleaned == "" {
			continue
		}
		if !state.add(cleaned) {
			break
		}
	}
	if len(state.order) < state.limit {
		scanContentTags(content, state)
	}
	out := slices.Clone(state.order)
	slices.Sort(out)
	return out
}

func memoTags(item memo) []string {
	return extractNoteTags(item.Content, item.Tags, maxTagsPerNote)
}

func memoTagsBudget(item memo, budget *int) []string {
	if budget == nil {
		return memoTags(item)
	}
	content := item.Content
	if *budget <= 0 {
		content = ""
	} else {
		limit := min(*budget, maxTagNoteBytes)
		if len(content) > limit {
			content = truncateTagSource(content, limit)
			if strings.ContainsRune(content, '`') {
				if i := strings.LastIndex(content, "\n\n"); i >= 0 {
					content = content[:i]
				} else {
					content = ""
				}
			}
		}
	}
	if *budget > 0 {
		*budget -= len(content)
	}
	return extractNoteTags(content, item.Tags, maxTagsPerNote)
}

type tagEntry struct {
	Tag    string
	Notes  int
	Pinned int
	Latest string
	latest time.Time
}

func (e *tagEntry) observe(item memo) {
	e.Notes++
	if item.Pinned {
		e.Pinned++
	}
	raw := sanitizeSingleLine(clipText(item.CreateTime, maxTagTimeRunes))
	if raw == "" {
		return
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return
	}
	if e.latest.IsZero() || t.After(e.latest) {
		e.latest = t
		e.Latest = t.UTC().Format(time.RFC3339)
	}
}

func sortTagEntries(entries []*tagEntry) {
	slices.SortFunc(entries, func(a, b *tagEntry) int {
		if a.Notes != b.Notes {
			return cmp.Compare(b.Notes, a.Notes)
		}
		al, bl := strings.ToLower(a.Tag), strings.ToLower(b.Tag)
		if al != bl {
			return cmp.Compare(al, bl)
		}
		return cmp.Compare(a.Tag, b.Tag)
	})
}

func topTagNames(counts map[string]int, limit int) []string {
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if counts[a] != counts[b] {
			return cmp.Compare(counts[b], counts[a])
		}
		al, bl := strings.ToLower(a), strings.ToLower(b)
		if al != bl {
			return cmp.Compare(al, bl)
		}
		return cmp.Compare(a, b)
	})
	if limit > 0 && len(names) > limit {
		names = names[:limit]
	}
	return names
}

func formatTagTime(raw string) string {
	s := sanitizeSingleLine(clipText(raw, maxTagTimeRunes))
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
