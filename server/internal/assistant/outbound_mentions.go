package assistant

import (
	"errors"
	"fmt"
	"html"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	maxOutboundMessageBytes        = 16000
	maxOutboundMentions            = 50
	maxOutboundMentionNameRunes    = 80
	maxOutboundNumericMentionBytes = 32
	maxOutboundChatTitleRunes      = 120
	maxOutboundReplyPreviewRunes   = 160
)

// outboundMention is an optional structured @mention entry supplied to message_send.
type outboundMention struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
}

// outboundMentionBinding links a human-readable @token shown in the approval
// card and EditableText to a validated Feishu/Lark user_id and wire name.
type outboundMentionBinding struct {
	userID         string // canonical "all", "ou_...", or numeric "^[0-9]{1,32}$"
	wireName       string // unescaped display name written inside <at>...</at> (XML-escaped on emit)
	token          string // display label without leading '@' used in Summary and EditableText
	isAll          bool
	supportsLarkAt bool // true for "all" and "ou_..."; false for numeric user_id (degrades to plain text on larkcli)
	order          int
}

type parsedOutboundMessage struct {
	wireText      string
	editableText  string
	mentionLabels []string
	bindings      []outboundMentionBinding
}

var (
	outboundExactAtTagRe   = lazyre.New(`^<at\s+user_id="([^"]+)">([^<]*)</at>$`)
	outboundXMLEscaper     = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	errOutboundMentionBad  = errors.New("invalid mention in message_send")
	errOutboundEditedEmpty = errors.New("edited message text must not be blank")
	errOutboundEditedLimit = errors.New("edited message text exceeds the 16000 UTF-8 byte limit")
	errOutboundEditedUTF8  = errors.New("edited message text must be valid UTF-8")
)

func isUnsafeOutboundBidiRune(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

// stripUnsafeOutboundDisplay removes ANSI/CSI/OSC escape sequences, C0/C1
// control characters, Unicode Cf format/BiDi/zero-width controls, and invalid
// UTF-8 from untrusted remote read-only metadata (such as chat titles) or owner
// deny notes. Never call this on outgoing user-approved message text.
func stripUnsafeOutboundDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI: ESC [ <params> <intermediates> <final>
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC: ESC ] ... (BEL or ESC \)
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hasUnsafeOutboundDisplay reports whether s contains ESC/ANSI, disallowed C0/C1
// control characters, Unicode BiDi controls, line/paragraph separators, or
// invalid UTF-8 bytes.
func hasUnsafeOutboundDisplay(s string, allowNewlines bool) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		i += size
		if r == 0x1b || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnsafeOutboundBidiRune(r) || r == 0x2028 || r == 0x2029 {
			return true
		}
		if r < 0x20 {
			if allowNewlines && (r == '\n' || r == '\r' || r == '\t') {
				continue
			}
			return true
		}
	}
	return false
}

// sanitizeOutboundDisplay cleans untrusted remote metadata into a bounded
// single-line display string safe to embed in approval cards.
func sanitizeOutboundDisplay(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

// sanitizeOwnerDenyNote strips ANSI/CSI/OSC, C0/C1 controls, NUL, BiDi
// controls, and invalid UTF-8 from an owner's rejection note and bounds it to
// at most clarifyQuestionRunes (1000) runes before forwarding it to the agent.
func sanitizeOwnerDenyNote(raw string) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(raw)), " ")
	runes := []rune(clean)
	if len(runes) > clarifyQuestionRunes {
		return string(runes[:clarifyQuestionRunes-1]) + "…"
	}
	return clean
}

// isNumericMentionUserID reports whether id is a valid non-zero ASCII decimal
// user_id ("^[0-9]{1,32}$" with at least one non-zero digit).
func isNumericMentionUserID(id string) bool {
	if len(id) == 0 || len(id) > maxOutboundNumericMentionBytes {
		return false
	}
	hasNonZero := false
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		if id[i] != '0' {
			hasNonZero = true
		}
	}
	return hasNonZero
}

// classifyOutboundMentionUserID validates and classifies a Feishu/Lark mention
// identifier into "all" (case-folded), an exact open_id ("ou_" + 1..125 ASCII
// letters/digits/underscore/hyphen), or a pure non-zero numeric user_id
// ("^[0-9]{1,32}$"). Leading or trailing whitespace is rejected fail-closed.
// supportsLarkAt is true only for "all" and "ou_..." (numeric IDs bind on the
// lark connector and degrade honestly to plain text on lark-cli).
func classifyOutboundMentionUserID(raw string) (canon string, isAll bool, supportsLarkAt bool, ok bool) {
	if raw == "" || strings.TrimSpace(raw) != raw || len(raw) > 128 {
		return "", false, false, false
	}
	if strings.EqualFold(raw, "all") {
		return "all", true, true, true
	}
	if strings.HasPrefix(raw, "ou_") {
		if len(raw) < 4 {
			return "", false, false, false
		}
		for _, ch := range raw[3:] {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
				return "", false, false, false
			}
		}
		return raw, false, true, true
	}
	if isNumericMentionUserID(raw) {
		return raw, false, false, true
	}
	return "", false, false, false
}

// normalizeOutboundMentionUserID validates an outbound mention identifier:
// "all" (case-folded), an exact "ou_..." open_id, or a pure numeric user_id
// ("^[0-9]{1,32}$").
func normalizeOutboundMentionUserID(raw string) (canon string, isAll bool, ok bool) {
	canon, isAll, _, ok = classifyOutboundMentionUserID(raw)
	return canon, isAll, ok
}

// normalizeLarkCLIAtUserID validates strictly those identifiers that lark-cli
// can render as a legal <at user_id="..."> XML tag: only "all" and "ou_...".
// Pure numeric user_id values MUST NOT be rendered as <at> tags for lark-cli.
func normalizeLarkCLIAtUserID(raw string) (canon string, isAll bool, ok bool) {
	canon, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(raw)
	if !ok || !supportsLarkAt {
		return "", false, false
	}
	return canon, isAll, true
}

func isAllOutboundMentionLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "all", "everyone", "所有人", "全体成员", "全員": // i18n-ignore: matches Feishu/Lark localized @all mention labels in input text
		return true
	}
	return false
}

func xmlEscapeOutboundMention(name string) string {
	return outboundXMLEscaper.Replace(name)
}

func formatOutboundAtTag(userID, wireName string) (string, error) {
	canon, _, ok := normalizeLarkCLIAtUserID(userID)
	if !ok {
		return "", fmt.Errorf("%w: invalid lark-cli <at> user_id", errOutboundMentionBad)
	}
	return `<at user_id="` + canon + `">` + xmlEscapeOutboundMention(wireName) + `</at>`, nil
}

func plainOutboundMentionText(b outboundMentionBinding) string {
	if b.wireName != "" {
		return "@" + b.wireName
	}
	if b.token != "" {
		return "@" + b.token
	}
	return "@" + b.userID
}

// formatOutboundMentionForLarkCLI renders a validated binding for lark-cli:
// "ou_..." and "all" become XML-escaped <at user_id="..."> tags; pure numeric
// user_id bindings degrade honestly to plain text "@Name" and never emit an
// invalid <at user_id="12345"> tag.
func formatOutboundMentionForLarkCLI(b outboundMentionBinding) (string, error) {
	if b.supportsLarkAt {
		return formatOutboundAtTag(b.userID, b.wireName)
	}
	return plainOutboundMentionText(b), nil
}

func mentionBaseToken(userID, wireName string, isAll bool) string {
	label := wireName
	if label == "" {
		if isAll {
			label = "all"
		} else {
			label = userID
		}
	}
	if isAll && !isAllOutboundMentionLabel(label) {
		label += " (all)"
	}
	return label
}

type outboundRawLine struct {
	start int
	end   int // exclusive byte offset including eol
	body  string
	eol   string
}

// splitOutboundLines splits text on \r\n, \n, and bare \r uniformly while
// preserving exact byte offsets and original line endings.
func splitOutboundLines(text string) []outboundRawLine {
	var lines []outboundRawLine
	for start := 0; start < len(text); {
		i := start
		for i < len(text) && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		if i >= len(text) {
			lines = append(lines, outboundRawLine{start: start, end: len(text), body: text[start:]})
			break
		}
		eol := text[i : i+1]
		next := i + 1
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			eol = "\r\n"
			next = i + 2
		}
		lines = append(lines, outboundRawLine{start: start, end: next, body: text[start:i], eol: eol})
		start = next
	}
	return lines
}

type outboundSpan struct {
	start int
	end   int
	isAt  bool
}

// parseMentionFenceOpen parses a CommonMark opening code fence line: optional
// leading spaces/tabs, 3+ identical backticks or tildes; backtick info strings
// must not contain backticks (preventing single-line ```@Alice``` from opening
// a multi-line fence).
func parseMentionFenceOpen(line string) (fenceChar byte, fenceLen int, ok bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	n := i - start
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[i:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

// isMentionFenceClose reports whether line closes an open CommonMark code fence
// of (fenceChar, fenceLen): optional leading spaces/tabs, >= fenceLen matching
// fence characters, and only optional trailing spaces/tabs.
func isMentionFenceClose(line string, fenceChar byte, fenceLen int) bool {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] == fenceChar {
		i++
	}
	if i-start < fenceLen {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i == len(line)
}

func matchHTTPSchemeLen(s string, idx int) int {
	rem := len(s) - idx
	if rem >= 8 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		(s[idx+4] == 's' || s[idx+4] == 'S') &&
		s[idx+5] == ':' && s[idx+6] == '/' && s[idx+7] == '/' {
		return 8
	}
	if rem >= 7 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		s[idx+4] == ':' && s[idx+5] == '/' && s[idx+6] == '/' {
		return 7
	}
	return 0
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func indexCaseFoldCloseAt(s string, from int) int {
	for i := from; i+5 <= len(s); i++ {
		if s[i] == '<' && s[i+1] == '/' &&
			(s[i+2] == 'a' || s[i+2] == 'A') &&
			(s[i+3] == 't' || s[i+3] == 'T') &&
			s[i+4] == '>' {
			return i
		}
	}
	return -1
}

// scanNonFencedOutboundSpans scans chunk [chunkStart, chunkEnd) in linear O(N)
// time for protected non-prose spans: inline code spans (1+ backticks),
// Markdown HTTP(S) links with single-level balanced [...] label and (...) URL,
// bare HTTP(S) URLs bounded cleanly before non-ASCII/CJK punctuation and , ; !,
// and <at ...>...</at> tags.
func scanNonFencedOutboundSpans(text string, chunkStart, chunkEnd int, dst []outboundSpan) []outboundSpan {
	if chunkEnd <= chunkStart {
		return dst
	}
	chunk := text[chunkStart:chunkEnd]
	noBacktickClose := map[int]int{} // tickLen -> exclusive lineEnd where no closing run exists
	noGtFrom := -1
	noAtCloseFrom := -1

	for i := 0; i < len(chunk); {
		switch chunk[i] {
		case '`':
			ticks := 1
			for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
				ticks++
			}
			if endLine, failed := noBacktickClose[ticks]; failed && i < endLine {
				i += ticks
				continue
			}
			k := i + ticks
			found := -1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '`' {
					runLen := 1
					for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
						runLen++
					}
					if runLen == ticks && k > i+ticks {
						found = k + runLen
						break
					}
					k += runLen
					continue
				}
				k++
			}
			if found > 0 {
				dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + found, isAt: false})
				i = found
				continue
			}
			noBacktickClose[ticks] = k
			i += ticks

		case '[':
			// Single-level balanced [...] label on one line, immediately followed by (http(s)://...) with single-level balanced (...).
			depth := 1
			k := i + 1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '[' {
					if depth == 1 {
						depth = 2
					} else {
						depth = -1
						break
					}
				} else if chunk[k] == ']' {
					depth--
					if depth == 0 {
						break
					}
				}
				k++
			}
			if depth == 0 && k > i+1 && k+1 < len(chunk) && chunk[k+1] == '(' {
				urlStart := k + 2
				if schemeLen := matchHTTPSchemeLen(chunk, urlStart); schemeLen > 0 {
					schemeEnd := urlStart + schemeLen
					u := schemeEnd
					parenDepth := 0
					linkEnd := -1
					for u < len(chunk) {
						b := chunk[u]
						if b <= 0x20 || b == 0x7f || b == '<' || b == '>' {
							break
						}
						if b == '(' {
							if parenDepth == 0 {
								parenDepth = 1
							} else {
								break
							}
						} else if b == ')' {
							if parenDepth == 1 {
								parenDepth = 0
							} else {
								if u > schemeEnd {
									linkEnd = u + 1
								}
								break
							}
						}
						u++
					}
					if linkEnd > 0 {
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + linkEnd, isAt: false})
						i = linkEnd
						continue
					}
				}
			}
			i++

		case 'h', 'H':
			if schemeLen := matchHTTPSchemeLen(chunk, i); schemeLen > 0 {
				schemeEnd := i + schemeLen
				u := schemeEnd
				parenDepth := 0
				openParen := -1
				for u < len(chunk) {
					b := chunk[u]
					if b <= 0x20 || b >= 0x7f || b == '<' || b == '>' || b == '"' || b == '\'' || b == ',' || b == ';' || b == '!' {
						break
					}
					if b == '(' {
						if parenDepth == 0 {
							parenDepth = 1
							openParen = u
						} else {
							break
						}
					} else if b == ')' {
						if parenDepth == 1 {
							parenDepth = 0
							openParen = -1
						} else {
							break
						}
					}
					u++
				}
				if parenDepth > 0 && openParen >= schemeEnd {
					u = openParen
				}
				for u > schemeEnd && (chunk[u-1] == '.' || chunk[u-1] == '?' || chunk[u-1] == ':') {
					u--
				}
				if u > schemeEnd {
					dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + u, isAt: false})
					i = u
					continue
				}
			}
			i++

		case '<':
			if i+3 < len(chunk) &&
				(chunk[i+1] == 'a' || chunk[i+1] == 'A') &&
				(chunk[i+2] == 't' || chunk[i+2] == 'T') &&
				(chunk[i+3] == '>' || isASCIIWhitespace(chunk[i+3])) {
				openEnd := -1
				if noGtFrom < 0 || i+3 < noGtFrom {
					if rel := strings.IndexByte(chunk[i+3:], '>'); rel >= 0 {
						openEnd = i + 3 + rel
					} else {
						noGtFrom = i + 3
					}
				}
				if openEnd >= 0 {
					closeIdx := -1
					if noAtCloseFrom < 0 || openEnd+1 < noAtCloseFrom {
						closeIdx = indexCaseFoldCloseAt(chunk, openEnd+1)
						if closeIdx < 0 {
							noAtCloseFrom = openEnd + 1
						}
					}
					if closeIdx >= 0 {
						end := closeIdx + 5
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + end, isAt: true})
						i = end
						continue
					}
				}
			}
			i++

		default:
			i++
		}
	}
	return dst
}

// findProtectedOutboundSpans returns sorted, disjoint non-prose spans: closed
// CommonMark fenced code blocks (backticks and tildes), inline code spans,
// Markdown HTTP(S) links, bare HTTP(S) URLs, and <at ...>...</at> tags outside
// code/links/URLs.
func findProtectedOutboundSpans(text string) []outboundSpan {
	if text == "" {
		return nil
	}
	lines := splitOutboundLines(text)
	var spans []outboundSpan

	chunkStart := 0
	for i := 0; i < len(lines); {
		if fenceChar, fenceLen, ok := parseMentionFenceOpen(lines[i].body); ok {
			j := i + 1
			for j < len(lines) && !isMentionFenceClose(lines[j].body, fenceChar, fenceLen) {
				j++
			}
			if j < len(lines) {
				spans = scanNonFencedOutboundSpans(text, chunkStart, lines[i].start, spans)
				spans = append(spans, outboundSpan{start: lines[i].start, end: lines[j].end, isAt: false})
				chunkStart = lines[j].end
				i = j + 1
				continue
			}
		}
		i++
	}
	spans = scanNonFencedOutboundSpans(text, chunkStart, len(text), spans)
	return spans
}

// prepareOutboundMessage parses valid inline <at user_id="...">Name</at> tags
// and optional structured mentions into a clean human-readable editableText
// (free of raw XML tags), readable mention labels for the approval card summary,
// and the validated Feishu wire text. Invalid or unsafe inline tags are left
// verbatim so nothing is silently hidden from the owner.
func prepareOutboundMessage(rawText string, structured []outboundMention) (parsedOutboundMessage, error) {
	if !utf8.ValidString(rawText) {
		return parsedOutboundMessage{}, errors.New("message text must be valid UTF-8")
	}
	if len(structured) > maxOutboundMentions {
		return parsedOutboundMessage{}, fmt.Errorf("%w: at most %d mentions are allowed", errOutboundMentionBad, maxOutboundMentions)
	}

	spans := findProtectedOutboundSpans(rawText)
	byUser := map[string]*outboundMentionBinding{}
	var ordered []*outboundMentionBinding
	validAt := map[int]string{} // span index -> canonical userID
	inlineBound := map[string]bool{}

	for idx, sp := range spans {
		if !sp.isAt {
			continue
		}
		m := outboundExactAtTagRe.FindStringSubmatch(rawText[sp.start:sp.end])
		if m == nil {
			continue
		}
		canonID, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(m[1])
		if !ok {
			continue
		}
		rawBody := m[2]
		if hasUnsafeOutboundDisplay(rawBody, false) {
			continue
		}
		unescaped := html.UnescapeString(rawBody)
		if hasUnsafeOutboundDisplay(unescaped, false) {
			continue
		}
		name := strings.TrimSpace(unescaped)
		if name != "" && (strings.Contains(name, "@") || utf8.RuneCountInString(name) > maxOutboundMentionNameRunes) {
			continue
		}
		if existing, exists := byUser[canonID]; exists {
			// Reject conflicting inline names (including empty vs non-empty) so
			// card display and wire payload stay strictly 1:1 WYSIWYG.
			if existing.wireName != name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: duplicate user_id has conflicting inline mention names", errOutboundMentionBad)
			}
		} else {
			b := &outboundMentionBinding{
				userID:         canonID,
				wireName:       name,
				isAll:          isAll,
				supportsLarkAt: supportsLarkAt,
				order:          len(ordered),
			}
			byUser[canonID] = b
			ordered = append(ordered, b)
		}
		validAt[idx] = canonID
		inlineBound[canonID] = true
	}

	// Validate structured mentions strictly (fail closed).
	type cleanStructured struct {
		userID         string
		name           string
		isAll          bool
		supportsLarkAt bool
	}
	var extra []cleanStructured
	structByID := map[string]string{}
	structByName := map[string]string{}
	for _, m := range structured {
		canonID, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(m.UserID)
		if !ok {
			return parsedOutboundMessage{}, fmt.Errorf("%w: user_id must be an exact ou_ open_id, numeric user_id, or all", errOutboundMentionBad)
		}
		if m.Name == "" || strings.TrimSpace(m.Name) != m.Name || !utf8.ValidString(m.Name) ||
			hasUnsafeOutboundDisplay(m.Name, false) || strings.Contains(m.Name, "@") ||
			utf8.RuneCountInString(m.Name) > maxOutboundMentionNameRunes {
			return parsedOutboundMessage{}, fmt.Errorf("%w: name must be a single clean non-empty line without @ (at most %d characters)", errOutboundMentionBad, maxOutboundMentionNameRunes)
		}
		if prev, exists := structByID[canonID]; exists {
			if prev != m.Name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: duplicate user_id has conflicting names", errOutboundMentionBad)
			}
			continue
		}
		if prevID, exists := structByName[m.Name]; exists && prevID != canonID {
			return parsedOutboundMessage{}, fmt.Errorf("%w: two mentioned users cannot share the same name", errOutboundMentionBad)
		}
		if existing, exists := byUser[canonID]; exists && existing.wireName != m.Name {
			return parsedOutboundMessage{}, fmt.Errorf("%w: mention name conflicts with inline tag for the same user_id", errOutboundMentionBad)
		}
		for _, existing := range ordered {
			if existing.userID != canonID && existing.wireName == m.Name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: mention name conflicts with another mentioned user", errOutboundMentionBad)
			}
		}
		structByID[canonID] = m.Name
		structByName[m.Name] = canonID
		extra = append(extra, cleanStructured{
			userID:         canonID,
			name:           m.Name,
			isAll:          isAll,
			supportsLarkAt: supportsLarkAt,
		})
	}
	for _, m := range extra {
		if _, exists := byUser[m.userID]; !exists {
			b := &outboundMentionBinding{
				userID:         m.userID,
				wireName:       m.name,
				isAll:          m.isAll,
				supportsLarkAt: m.supportsLarkAt,
				order:          len(ordered),
			}
			byUser[m.userID] = b
			ordered = append(ordered, b)
		}
	}
	if len(ordered) > maxOutboundMentions {
		return parsedOutboundMessage{}, fmt.Errorf("%w: at most %d distinct mentions are allowed", errOutboundMentionBad, maxOutboundMentions)
	}

	// Assign display tokens and resolve all collisions to a fixpoint so every
	// binding has a globally unique @token (preventing @all or cross-user hijack).
	for _, b := range ordered {
		b.token = mentionBaseToken(b.userID, b.wireName, b.isAll)
	}
	for {
		tokenCounts := make(map[string]int, len(ordered))
		for _, b := range ordered {
			tokenCounts[b.token]++
		}
		collided := false
		for _, b := range ordered {
			if tokenCounts[b.token] > 1 {
				b.token = b.token + " (" + b.userID + ")"
				collided = true
			}
		}
		if !collided {
			break
		}
	}

	// Precompute canonical lark-cli wire representations for all bindings
	// (<at user_id="..."> for ou_/all; plain @Name for numeric user_id).
	wireTagByUser := make(map[string]string, len(ordered))
	for _, b := range ordered {
		tag, err := formatOutboundMentionForLarkCLI(*b)
		if err != nil {
			return parsedOutboundMessage{}, err
		}
		wireTagByUser[b.userID] = tag
	}

	// Structured mentions not already embedded via inline <at> tags participate
	// in the single-pass raw prose scan, longest-name first.
	type proseCandidate struct {
		matchName string
		binding   *outboundMentionBinding
		wireTag   string
	}
	var candidates []proseCandidate
	for _, m := range extra {
		if inlineBound[m.userID] {
			continue
		}
		b := byUser[m.userID]
		candidates = append(candidates, proseCandidate{
			matchName: m.name,
			binding:   b,
			wireTag:   wireTagByUser[b.userID],
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if len(candidates[i].matchName) != len(candidates[j].matchName) {
			return len(candidates[i].matchName) > len(candidates[j].matchName)
		}
		return candidates[i].binding.order < candidates[j].binding.order
	})

	// Single-pass scan over rawText: rewrite valid inline <at> spans and raw
	// prose @Name occurrences into editBuf and wireBuf simultaneously while
	// leaving fences, inline code, links, bare URLs, and invalid <at> spans intact.
	var editBuf, wireBuf strings.Builder
	editBuf.Grow(len(rawText))
	wireBuf.Grow(len(rawText))

	matchedInProse := map[string]bool{}
	writeProseGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := rawText[segStart:segEnd]
		if len(candidates) == 0 || !strings.ContainsRune(seg, '@') {
			editBuf.WriteString(seg)
			wireBuf.WriteString(seg)
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' && isMentionLeadingBoundary(rawText, segStart+i) {
				rest := seg[i+1:]
				matched := false
				for _, c := range candidates {
					if strings.HasPrefix(rest, c.matchName) && isMentionTrailingBoundary(rawText[segStart+i+1+len(c.matchName):]) {
						if !isMentionLeadingBoundaryPrefix(editBuf.String()) {
							editBuf.WriteByte(' ')
						}
						editBuf.WriteByte('@')
						editBuf.WriteString(c.binding.token)
						wireBuf.WriteString(c.wireTag)
						matchedInProse[c.binding.userID] = true
						i += 1 + len(c.matchName)
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
			editBuf.WriteByte(seg[i])
			wireBuf.WriteByte(seg[i])
			i++
		}
	}

	pos := 0
	for idx, sp := range spans {
		writeProseGap(pos, sp.start)
		if uid, ok := validAt[idx]; ok {
			b := byUser[uid]
			// Preserve leading boundary in EditableText so editing does not fuse
			// @token onto an invalid leading prefix (e.g. "1.", "cc", or a preceding @token).
			if !isMentionLeadingBoundaryPrefix(editBuf.String()) {
				editBuf.WriteByte(' ')
			}
			editBuf.WriteByte('@')
			editBuf.WriteString(b.token)
			// Preserve trailing boundary in EditableText if the original tag abutted an identifier character.
			if sp.end < len(rawText) && !isMentionTrailingBoundary(rawText[sp.end:]) {
				editBuf.WriteByte(' ')
			}
			if !b.supportsLarkAt && !isMentionLeadingBoundaryPrefix(wireBuf.String()) {
				wireBuf.WriteByte(' ')
			}
			wireBuf.WriteString(wireTagByUser[b.userID])
			if !b.supportsLarkAt && sp.end < len(rawText) && !isMentionTrailingBoundary(rawText[sp.end:]) {
				wireBuf.WriteByte(' ')
			}
		} else {
			raw := rawText[sp.start:sp.end]
			editBuf.WriteString(raw)
			wireBuf.WriteString(raw)
		}
		pos = sp.end
	}
	writeProseGap(pos, len(rawText))

	editableText := editBuf.String()
	wireText := wireBuf.String()

	// Prepend any structured mentions that were neither inline nor matched in raw prose.
	var toPrepend []*outboundMentionBinding
	for _, m := range extra {
		if inlineBound[m.userID] || matchedInProse[m.userID] {
			continue
		}
		toPrepend = append(toPrepend, byUser[m.userID])
	}
	if len(toPrepend) > 0 {
		var editPrefix, wirePrefix strings.Builder
		for _, b := range toPrepend {
			editPrefix.WriteByte('@')
			editPrefix.WriteString(b.token)
			editPrefix.WriteByte(' ')
			wirePrefix.WriteString(wireTagByUser[b.userID])
			wirePrefix.WriteByte(' ')
		}
		editableText = editPrefix.String() + editableText
		wireText = wirePrefix.String() + wireText
	}

	bindings := make([]outboundMentionBinding, len(ordered))
	labels := make([]string, len(ordered))
	for i, b := range ordered {
		bindings[i] = *b
		labels[i] = "@" + b.token
	}
	return parsedOutboundMessage{
		wireText:      wireText,
		editableText:  editableText,
		mentionLabels: labels,
		bindings:      bindings,
	}, nil
}

// applyEditedOutboundText validates owner-edited text and safely restores
// <at user_id="...">escapedName</at> tags for bound @tokens still present in
// prose. Mentions removed by the owner are pruned; unverified @names stay plain
// text; final UTF-8 byte length is enforced after tag restoration (fail-closed).
func applyEditedOutboundText(orig parsedOutboundMessage, edited string) (wireText string, changed bool, err error) {
	if !utf8.ValidString(edited) {
		return "", false, errOutboundEditedUTF8
	}
	if strings.TrimSpace(edited) == "" {
		return "", false, errOutboundEditedEmpty
	}
	if edited == orig.editableText {
		// Unchanged editable body keeps the exact original wire representation.
		if len(orig.wireText) > maxOutboundMessageBytes {
			return "", false, errOutboundEditedLimit
		}
		return orig.wireText, false, nil
	}
	wire := edited
	if len(orig.bindings) > 0 {
		wire, err = replaceOutboundMentionTokens(edited, orig.bindings)
		if err != nil {
			return "", false, err
		}
	}
	if strings.TrimSpace(wire) == "" {
		return "", false, errOutboundEditedEmpty
	}
	if len(wire) > maxOutboundMessageBytes {
		return "", false, errOutboundEditedLimit
	}
	return wire, wire != orig.wireText, nil
}

func isEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func isOutboundCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// isMentionLeadingBoundaryPrefix reports whether a '@' immediately following
// prefix sits at a valid leading mention boundary. Start of text, whitespace,
// CJK characters (e.g. "请@Alice今天看下"), and non-email-local punctuation
// (including CJK punctuation such as "（@Alice）", "：@Alice", "、@Alice")
// are valid. ASCII email-local characters ([A-Za-z0-9._%+-], such as
// "cc@Alice", "user@Alice.example.com", "1.@Alice") and non-CJK letters/digits
// (e.g. "café@Alice") are rejected.
func isMentionLeadingBoundaryPrefix(prefix string) bool {
	if prefix == "" {
		return true
	}
	last := prefix[len(prefix)-1]
	if last < utf8.RuneSelf {
		return !isEmailLocalChar(last)
	}
	r, _ := utf8.DecodeLastRuneInString(prefix)
	if isOutboundCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

// isMentionLeadingBoundary reports whether the '@' at byte offset atIdx in
// text satisfies the unified leading mention boundary rule shared across
// inbox_suggest, inbox_senders_api, and outbound_mentions.
func isMentionLeadingBoundary(text string, atIdx int) bool {
	if atIdx <= 0 {
		return true
	}
	return isMentionLeadingBoundaryPrefix(text[:atIdx])
}

// isMentionTrailingBoundary allows non-spaced CJK prose immediately following a
// mention (e.g. "请@Alice今天看下" or "请@张三今天看下") while still rejecting
// identifier/Latin continuations such as "@AliceSmith", "@Alice_2", "@Alice1",
// "@Alice\u0301", or "@Alicehttps://example.com".
func isMentionTrailingBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if isOutboundCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '_' || r == '-')
}

type proseMentionCandidate struct {
	name  string
	order int
}

type proseMentionHit struct {
	start int // byte offset of '@' in text
	end   int // exclusive byte offset past name in text
	order int // candidate.order
}

// findProseMentionHits is the single shared single-pass prose @mention scanner
// used by inbox_suggest, inbox_senders_api, and outbound_mentions. It skips
// fenced code blocks, inline code spans, Markdown HTTP(S) links, bare HTTP(S)
// URLs, and <at ...>...</at> tags, enforces unified leading and trailing
// mention boundaries, and resolves overlapping names longest-first.
func findProseMentionHits(text string, candidates []proseMentionCandidate) []proseMentionHit {
	if len(candidates) == 0 || text == "" || !strings.ContainsRune(text, '@') {
		return nil
	}
	sorted := make([]proseMentionCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.name != "" {
			sorted = append(sorted, c)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i].name) != len(sorted[j].name) {
			return len(sorted[i].name) > len(sorted[j].name)
		}
		return sorted[i].order < sorted[j].order
	})

	var hits []proseMentionHit
	scanGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := text[segStart:segEnd]
		if !strings.ContainsRune(seg, '@') {
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' && isMentionLeadingBoundary(text, segStart+i) {
				rest := seg[i+1:]
				matched := false
				for _, c := range sorted {
					if strings.HasPrefix(rest, c.name) && isMentionTrailingBoundary(text[segStart+i+1+len(c.name):]) {
						hits = append(hits, proseMentionHit{
							start: segStart + i,
							end:   segStart + i + 1 + len(c.name),
							order: c.order,
						})
						i += 1 + len(c.name)
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
			i++
		}
	}

	spans := findProtectedOutboundSpans(text)
	pos := 0
	for _, sp := range spans {
		scanGap(pos, sp.start)
		pos = sp.end
	}
	scanGap(pos, len(text))
	return hits
}

// replaceOutboundMentionTokens rewrites prose occurrences of @<binding.token>
// for lark-cli: valid ou_/all bindings become XML-escaped <at> tags while
// numeric user_id bindings stay plain text "@Name". Protected spans (fenced
// code blocks, inline code, links, bare URLs, and existing <at> tags) and
// invalid leading/trailing boundaries are never rewritten.
func replaceOutboundMentionTokens(text string, bindings []outboundMentionBinding) (string, error) {
	if len(bindings) == 0 || text == "" {
		return text, nil
	}
	rendered := make([]string, len(bindings))
	candidates := make([]proseMentionCandidate, 0, len(bindings))
	for i, b := range bindings {
		tag, err := formatOutboundMentionForLarkCLI(b)
		if err != nil {
			return "", err
		}
		rendered[i] = tag
		if b.token != "" {
			candidates = append(candidates, proseMentionCandidate{name: b.token, order: i})
		}
	}
	hits := findProseMentionHits(text, candidates)
	if len(hits) == 0 {
		return text, nil
	}
	var out strings.Builder
	out.Grow(len(text))
	pos := 0
	for _, h := range hits {
		out.WriteString(text[pos:h.start])
		out.WriteString(rendered[h.order])
		pos = h.end
	}
	out.WriteString(text[pos:])
	return out.String(), nil
}

// preparedOutboundMentions converts validated mention bindings into generic
// connectorwire.OutboundMention entries using the human-readable display token
// that appears literally after '@' in editableText.
func preparedOutboundMentions(bindings []outboundMentionBinding) []connectorwire.OutboundMention {
	if len(bindings) == 0 {
		return nil
	}
	out := make([]connectorwire.OutboundMention, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, connectorwire.OutboundMention{
			Ref:  b.userID,
			Name: b.token,
		})
	}
	return out
}

// preparedOutboundMentionsForConnector returns the mentions that targetConnector
// can bind natively. For larkcli, numeric user_id mentions degrade to plain text
// and are omitted; external connectors (such as lark) receive all bindings.
func preparedOutboundMentionsForConnector(bindings []outboundMentionBinding, targetConnector string) []connectorwire.OutboundMention {
	if len(bindings) == 0 {
		return nil
	}
	out := make([]connectorwire.OutboundMention, 0, len(bindings))
	for _, b := range bindings {
		if targetConnector == "larkcli" && !b.supportsLarkAt {
			continue
		}
		out = append(out, connectorwire.OutboundMention{
			Ref:  b.userID,
			Name: b.token,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// filterLarkCLIOutboundMentions retains only those surviving mentions that
// lark-cli can natively bind as <at user_id="..."> tags ("ou_..." and "all").
func filterLarkCLIOutboundMentions(mentions []connectorwire.OutboundMention) []connectorwire.OutboundMention {
	if len(mentions) == 0 {
		return nil
	}
	var out []connectorwire.OutboundMention
	for _, m := range mentions {
		if canon, _, ok := normalizeLarkCLIAtUserID(m.Ref); ok {
			out = append(out, connectorwire.OutboundMention{Ref: canon, Name: m.Name})
		}
	}
	return out
}

// outboundMentionPreviewLabels splits validated mention bindings into genuinely
// bound @labels and plain-text degraded @labels for approval previews.
func outboundMentionPreviewLabels(bindings []outboundMentionBinding, larkCLIOnly bool) (boundLabels, plainLabels []string) {
	if len(bindings) == 0 {
		return nil, nil
	}
	for _, b := range bindings {
		label := "@" + b.token
		if larkCLIOnly && !b.supportsLarkAt {
			plainLabels = append(plainLabels, label)
		} else {
			boundLabels = append(boundLabels, label)
		}
	}
	return boundLabels, plainLabels
}

// larkCLIDegradedMentionLabels returns deduplicated display labels ("@Name")
// for mentions whose Ref cannot be bound as a lark-cli <at> XML tag (such as
// pure numeric user_id values).
func larkCLIDegradedMentionLabels(mentions []connectorwire.OutboundMention) []string {
	if len(mentions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(mentions))
	var out []string
	for _, m := range mentions {
		if _, _, ok := normalizeLarkCLIAtUserID(m.Ref); ok {
			continue
		}
		name := sanitizeOutboundDisplay(m.Name, maxOutboundMentionNameRunes)
		if name == "" {
			name = sanitizeOutboundDisplay(m.Ref, maxOutboundMentionNameRunes)
		}
		if name == "" {
			continue
		}
		label := "@" + strings.TrimPrefix(name, "@")
		if _, dup := seen[label]; dup {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	return out
}

func formatMentionHintList(labels []string) string {
	const maxListed = 4
	if len(labels) <= maxListed {
		return strings.Join(labels, ", ")
	}
	return strings.Join(labels[:3], ", ") + fmt.Sprintf(" +%d", len(labels)-3)
}

func appendOutboundHint(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if existing == "" {
		return addition
	}
	if strings.Contains(existing, addition) {
		return existing
	}
	if truncated := sanitizeOutboundDisplay(addition, 200); truncated != "" && strings.Contains(existing, truncated) {
		return existing
	}
	return existing + " " + addition
}

// hintContainsMentionTemplate reports whether existing already contains the
// static prefix of the localized hint template key in any supported locale, so
// hints already emitted by a connector (even after 200-rune display truncation
// when combined with reply_as_new) are never appended a second time.
func hintContainsMentionTemplate(existing, key string) bool {
	if existing == "" {
		return false
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		tpl := i18n.T(l, key, i18n.Args{"mentions": "\x00"})
		prefix, suffix, ok := strings.Cut(tpl, "\x00")
		if !ok {
			continue
		}
		if p := strings.TrimSpace(prefix); p != "" && strings.Contains(existing, p) {
			return true
		}
		if s := strings.TrimSpace(suffix); len([]rune(s)) >= 8 && strings.Contains(existing, s) {
			return true
		}
	}
	return false
}

// annotateOutboundMentionHints attaches localized plain-text degradation hints
// to enabled sender options without modifying disabled or excluded options:
//   - For larkcli options: marks mentions whose Ref (e.g. numeric user_id)
//     degrades to plain text via lark-cli (skipped if the connector already
//     attached the hint, preventing bilingual or truncation-induced duplicates).
//   - For any enabled option: marks draft mentions that failed prose/boundary
//     matching and will therefore be sent as plain text.
func annotateOutboundMentionHints(lang i18n.Lang, options []assistantwire.InboxOutboundOption, surviving []connectorwire.OutboundMention, unmatchedPlain []string) {
	if len(options) == 0 {
		return
	}
	larkCLIDegraded := larkCLIDegradedMentionLabels(surviving)
	larkCLIHint := ""
	if len(larkCLIDegraded) > 0 {
		larkCLIHint = i18n.T(lang, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{
			"mentions": formatMentionHintList(larkCLIDegraded),
		})
	}
	boundaryHint := ""
	if len(unmatchedPlain) > 0 {
		boundaryHint = i18n.T(lang, "assistant-outbound.mentions_boundary_plain_text", i18n.Args{
			"mentions": formatMentionHintList(unmatchedPlain),
		})
	}
	if larkCLIHint == "" && boundaryHint == "" {
		return
	}
	for i := range options {
		if options[i].Disabled {
			continue
		}
		if options[i].Connector == "larkcli" && larkCLIHint != "" &&
			!hintContainsMentionTemplate(options[i].Hint, "assistant-outbound.larkcli_mentions_plain_text") {
			options[i].Hint = appendOutboundHint(options[i].Hint, larkCLIHint)
		}
		if boundaryHint != "" &&
			!hintContainsMentionTemplate(options[i].Hint, "assistant-outbound.mentions_boundary_plain_text") {
			options[i].Hint = appendOutboundHint(options[i].Hint, boundaryHint)
		}
	}
}

// survivingOutboundMentions returns only the validated mention bindings whose
// @<token> still appears in prose (outside code fences, inline code, links,
// bare URLs, email addresses, and raw <at> tags) in edited, preserving their
// original binding order and deduplicating repeated occurrences.
func survivingOutboundMentions(edited string, bindings []outboundMentionBinding) []connectorwire.OutboundMention {
	if len(bindings) == 0 || edited == "" || !strings.ContainsRune(edited, '@') {
		return nil
	}
	candidates := make([]proseMentionCandidate, 0, len(bindings))
	for i, b := range bindings {
		if b.token != "" {
			candidates = append(candidates, proseMentionCandidate{name: b.token, order: i})
		}
	}
	hits := findProseMentionHits(edited, candidates)
	if len(hits) == 0 {
		return nil
	}
	survived := make(map[int]bool, len(hits))
	for _, h := range hits {
		survived[h.order] = true
	}
	out := make([]connectorwire.OutboundMention, 0, len(survived))
	for i, b := range bindings {
		if survived[i] {
			out = append(out, connectorwire.OutboundMention{
				Ref:  b.userID,
				Name: b.token,
			})
		}
	}
	return out
}
