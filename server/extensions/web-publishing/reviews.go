package webpublishing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

var errRenderOutputTooLarge = errors.New("rendered review exceeds maximum size")

const jsonHexDigits = "0123456789abcdef"

// jsonContentLenBounded computes the exact byte length of src when encoded as the
// interior of a JSON string with HTML escaping enabled (matching encoding/json).
// When maxBytes >= 0, it stops early and returns (0, false) if the encoded length exceeds maxBytes.
func jsonContentLenBounded[T []byte | string](src T, maxBytes int) (int, bool) {
	if maxBytes >= 0 && len(src) > maxBytes {
		return 0, false
	}
	total := 0
	for i := 0; i < len(src); {
		var add, step int
		if b := src[i]; b < utf8.RuneSelf {
			step = 1
			switch {
			case b >= 0x20 && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&':
				add = 1
			case b == '\\' || b == '"' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
				add = 2
			default:
				add = 6
			}
		} else {
			n := min(len(src)-i, utf8.UTFMax)
			r, size := utf8.DecodeRuneInString(string(src[i : i+n]))
			step = size
			switch {
			case r == utf8.RuneError && size == 1:
				add = utf8.RuneLen(utf8.RuneError)
			case r == '\u2028' || r == '\u2029':
				add = 6
			default:
				add = size
			}
		}
		if maxBytes >= 0 && add > maxBytes-total {
			return 0, false
		}
		total += add
		i += step
	}
	return total, true
}

func appendJSONContent[T []byte | string](dst []byte, src T) []byte {
	start := 0
	for i := 0; i < len(src); {
		if b := src[i]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			dst = append(dst, src[start:i]...)
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', jsonHexDigits[b>>4], jsonHexDigits[b&0xF])
			}
			i++
			start = i
			continue
		}
		n := min(len(src)-i, utf8.UTFMax)
		r, size := utf8.DecodeRuneInString(string(src[i : i+n]))
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, src[start:i]...)
			dst = append(dst, "\ufffd"...)
			i += size
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			dst = append(dst, src[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', jsonHexDigits[r&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	return append(dst, src[start:]...)
}

type boundedReviewWriter struct {
	buf        []byte
	limit      int // <= 0 means unlimited
	encodeJSON bool
	err        error
}

func newBoundedJSONReviewWriter(maxBytes int) boundedReviewWriter {
	w := boundedReviewWriter{limit: maxBytes, encodeJSON: true}
	if maxBytes > 0 && maxBytes < 3 {
		// Even an empty JSON string response (`""\n`) requires 3 bytes.
		w.err = errRenderOutputTooLarge
		return w
	}
	w.grow(1)
	w.buf = append(w.buf, '"')
	return w
}

func (w *boundedReviewWriter) remaining() int {
	if w.limit <= 0 {
		return -1
	}
	maxContent := w.limit
	if w.encodeJSON {
		maxContent -= 2 // reserve closing '"' and trailing '\n'
	}
	if len(w.buf) >= maxContent {
		return 0
	}
	return maxContent - len(w.buf)
}

func (w *boundedReviewWriter) grow(need int) {
	if cap(w.buf)-len(w.buf) >= need {
		return
	}
	newCap := max(cap(w.buf)*2, len(w.buf)+need, 256)
	if w.limit > 0 && newCap > w.limit {
		newCap = w.limit
	}
	next := make([]byte, len(w.buf), newCap)
	copy(next, w.buf)
	w.buf = next
}

func (w *boundedReviewWriter) checkAdd(n int) bool {
	if w.err != nil {
		return false
	}
	if w.limit > 0 && n > w.remaining() {
		w.err = errRenderOutputTooLarge
		return false
	}
	return true
}

func (w *boundedReviewWriter) writeRaw(s string) {
	if !w.checkAdd(len(s)) {
		return
	}
	w.grow(len(s))
	w.buf = append(w.buf, s...)
}

func (w *boundedReviewWriter) writeString(s string) {
	if !w.encodeJSON {
		w.writeRaw(s)
		return
	}
	if w.err != nil {
		return
	}
	needed, ok := jsonContentLenBounded(s, w.remaining())
	if !ok {
		w.err = errRenderOutputTooLarge
		return
	}
	w.grow(needed)
	w.buf = appendJSONContent(w.buf, s)
}

func (w *boundedReviewWriter) writeByte(c byte) {
	if !w.encodeJSON {
		if !w.checkAdd(1) {
			return
		}
		w.grow(1)
		w.buf = append(w.buf, c)
		return
	}
	if c < utf8.RuneSelf {
		switch {
		case c >= 0x20 && c != '\\' && c != '"' && c != '<' && c != '>' && c != '&':
			if !w.checkAdd(1) {
				return
			}
			w.grow(1)
			w.buf = append(w.buf, c)
		case c == '\\' || c == '"':
			if !w.checkAdd(2) {
				return
			}
			w.grow(2)
			w.buf = append(w.buf, '\\', c)
		case c == '\b':
			w.writeRaw(`\b`)
		case c == '\f':
			w.writeRaw(`\f`)
		case c == '\n':
			w.writeRaw(`\n`)
		case c == '\r':
			w.writeRaw(`\r`)
		case c == '\t':
			w.writeRaw(`\t`)
		default:
			if !w.checkAdd(6) {
				return
			}
			w.grow(6)
			w.buf = append(w.buf, '\\', 'u', '0', '0', jsonHexDigits[c>>4], jsonHexDigits[c&0xF])
		}
		return
	}
	w.writeRaw("\ufffd")
}

func (w *boundedReviewWriter) Write(p []byte) (int, error) {
	if !w.encodeJSON {
		if !w.checkAdd(len(p)) {
			return 0, w.err
		}
		w.grow(len(p))
		w.buf = append(w.buf, p...)
		return len(p), nil
	}
	if w.err != nil {
		return 0, w.err
	}
	needed, ok := jsonContentLenBounded(p, w.remaining())
	if !ok {
		w.err = errRenderOutputTooLarge
		return 0, w.err
	}
	w.grow(needed)
	w.buf = appendJSONContent(w.buf, p)
	return len(p), nil
}

func (w *boundedReviewWriter) writeQuoted(prefix, value string) {
	// quoteUntrusted(value) always emits at least len(value)+2 bytes (surrounding quotes plus
	// at least one byte per input byte), and JSON encoding adds at least 2 more bytes for the
	// escaped surrounding quotes, so reject oversized values before allocating the quoted string.
	minAdded := len(prefix) + len(value) + 2
	if w.encodeJSON {
		minAdded += 2
	}
	if !w.checkAdd(minAdded) {
		return
	}
	quoted := quoteUntrusted(value)
	if !w.encodeJSON {
		if !w.checkAdd(len(prefix) + len(quoted)) {
			return
		}
		w.grow(len(prefix) + len(quoted))
		w.buf = append(w.buf, prefix...)
		w.buf = append(w.buf, quoted...)
		return
	}
	rem := w.remaining()
	prefixLen, ok := jsonContentLenBounded(prefix, rem)
	if !ok {
		w.err = errRenderOutputTooLarge
		return
	}
	quotedRem := rem
	if quotedRem >= 0 {
		quotedRem -= prefixLen
	}
	quotedLen, ok := jsonContentLenBounded(quoted, quotedRem)
	if !ok {
		w.err = errRenderOutputTooLarge
		return
	}
	w.grow(prefixLen + quotedLen)
	w.buf = appendJSONContent(w.buf, prefix)
	w.buf = appendJSONContent(w.buf, quoted)
}

func (w *boundedReviewWriter) finishJSON() ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.limit > 0 && len(w.buf)+2 > w.limit {
		w.err = errRenderOutputTooLarge
		return nil, w.err
	}
	w.grow(2)
	w.buf = append(w.buf, '"', '\n')
	return w.buf, nil
}

type reviewShareSummary struct {
	ID                   string    `json:"id"`
	TokenPreview         string    `json:"token_preview"`
	Title                string    `json:"title"`
	Status               string    `json:"status"`
	Locked               bool      `json:"locked"`
	HasPasscode          bool      `json:"has_passcode"`
	SourceMachine        string    `json:"source_machine,omitempty"`
	SourceSession        string    `json:"source_session,omitempty"`
	SourceItemID         string    `json:"source_item_id,omitempty"`
	SupersedesSnapshotID string    `json:"supersedes_snapshot_id,omitempty"`
	CommentCount         int       `json:"comment_count"`
	UnreadCommentCount   int       `json:"unread_comment_count"`
	OpenCommentCount     int       `json:"open_comment_count"`
	ResolvedCommentCount int       `json:"resolved_comment_count"`
	AssetCount           int       `json:"asset_count"`
	ExpiresAt            time.Time `json:"expires_at,omitzero"`
	RevokedAt            time.Time `json:"revoked_at,omitzero"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type reviewShareComment struct {
	ID               string    `json:"id"`
	ParentID         *string   `json:"parent_id,omitempty"`
	SectionKey       string    `json:"section_key"`
	SectionLabel     string    `json:"section_label,omitempty"`
	AuthorName       string    `json:"author_name"`
	AuthorRole       string    `json:"author_role,omitempty"`
	Visibility       string    `json:"visibility,omitempty"`
	InviteLabel      string    `json:"invite_label,omitempty"`
	QuoteText        string    `json:"quote_text,omitempty"`
	QuoteStart       *int      `json:"quote_start,omitempty"`
	QuoteEnd         *int      `json:"quote_end,omitempty"`
	ResolutionStatus string    `json:"resolution_status,omitempty"`
	ResolutionNote   string    `json:"resolution_note,omitempty"`
	ResolvedBy       string    `json:"resolved_by,omitempty"`
	ResolvedAt       time.Time `json:"resolved_at,omitzero"`

	ResolvedInSnapshotID string    `json:"resolved_in_snapshot_id,omitempty"`
	Body                 string    `json:"body"`
	CreatedAt            time.Time `json:"created_at"`
}

type reviewShareCommentEvent struct {
	ID        string `json:"id"`
	CommentID string `json:"comment_id"`
	ActorRole string `json:"actor_role,omitempty"`

	ActorName     string    `json:"actor_name"`
	EventKind     string    `json:"event_kind"`
	FromStatus    string    `json:"from_status,omitempty"`
	ToStatus      string    `json:"to_status,omitempty"`
	Note          string    `json:"note,omitempty"`
	RefSnapshotID string    `json:"ref_snapshot_id,omitempty"`
	RefSessionID  string    `json:"ref_session_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type reviewsListResult struct {
	Reviews []reviewShareSummary `json:"reviews"`
}

type reviewsGetResult struct {
	Review        reviewShareSummary        `json:"review"`
	Comments      []reviewShareComment      `json:"comments"`
	Events        []reviewShareCommentEvent `json:"events,omitempty"`
	SectionTitles map[string]string         `json:"section_titles,omitempty"`
}

func isUnsafeReviewRune(r rune) bool {
	switch {
	case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		return true
	case r == '\u2028' || r == '\u2029' || r == '\ufeff':
		return true
	case r == '\u061c' || r == '\u200e' || r == '\u200f':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	default:
		return false
	}
}

func quoteUntrusted(value string) string {
	var encoded strings.Builder
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	raw := strings.TrimSuffix(encoded.String(), "\n")
	var out strings.Builder
	out.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '<':
			out.WriteString(`\u003c`)
		case r == '>':
			out.WriteString(`\u003e`)
		case isUnsafeReviewRune(r):
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func safeReviewScalar(s string) string {
	if strings.Contains(s, "->") {
		return quoteUntrusted(s)
	}
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || r == '<' || r == '>' || r == '|' || r == '"' || r == '\\' || isUnsafeReviewRune(r) {
			return quoteUntrusted(s)
		}
		i += size
	}
	return s
}

func writeReviewSummary(b *strings.Builder, indent string, r reviewShareSummary) {
	writeReviewSummaryTo(b, indent, r)
}

func writeReviewSummaryTo(w io.Writer, indent string, r reviewShareSummary) {
	if _, err := fmt.Fprintf(w, "%sid: %s | title: %s | status: %s | token_preview: %s | locked: %t | has_passcode: %t | comments: %d | unread: %d | open: %d | resolved: %d | assets: %d",
		indent,
		safeReviewScalar(r.ID),
		quoteUntrusted(r.Title),
		safeReviewScalar(r.Status),
		safeReviewScalar(r.TokenPreview),
		r.Locked,
		r.HasPasscode,
		r.CommentCount,
		r.UnreadCommentCount,
		r.OpenCommentCount,
		r.ResolvedCommentCount,
		r.AssetCount,
	); err != nil {
		return
	}
	if r.SourceMachine != "" {
		if _, err := fmt.Fprintf(w, " | source_machine: %s", safeReviewScalar(r.SourceMachine)); err != nil {
			return
		}
	}
	if r.SourceSession != "" {
		if _, err := fmt.Fprintf(w, " | source_session: %s", safeReviewScalar(r.SourceSession)); err != nil {
			return
		}
	}
	if r.SourceItemID != "" {
		if _, err := fmt.Fprintf(w, " | source_item_id: %s", safeReviewScalar(r.SourceItemID)); err != nil {
			return
		}
	}
	if r.SupersedesSnapshotID != "" {
		if _, err := fmt.Fprintf(w, " | supersedes: %s", safeReviewScalar(r.SupersedesSnapshotID)); err != nil {
			return
		}
	}
	if !r.ExpiresAt.IsZero() {
		if _, err := fmt.Fprintf(w, " | expires_at: %s", r.ExpiresAt.UTC().Format(time.RFC3339)); err != nil {
			return
		}
	}
	if !r.RevokedAt.IsZero() {
		if _, err := fmt.Fprintf(w, " | revoked_at: %s", r.RevokedAt.UTC().Format(time.RFC3339)); err != nil {
			return
		}
	}
	_, _ = fmt.Fprintf(w, " | created_at: %s | updated_at: %s\n",
		r.CreatedAt.UTC().Format(time.RFC3339),
		r.UpdatedAt.UTC().Format(time.RFC3339),
	)
}

func formatReviewSharesList(res reviewsListResult) string {
	text, _ := formatReviewSharesListBounded(res, 0)
	return text
}

func formatReviewSharesListBounded(res reviewsListResult, maxBytes int) (string, error) {
	w := boundedReviewWriter{limit: maxBytes}
	if err := writeReviewSharesList(&w, res); err != nil {
		return "", err
	}
	return string(w.buf), nil
}

func formatReviewSharesListJSONBounded(res reviewsListResult, maxBytes int) ([]byte, error) {
	w := newBoundedJSONReviewWriter(maxBytes)
	if err := writeReviewSharesList(&w, res); err != nil {
		return nil, err
	}
	return w.finishJSON()
}

func writeReviewSharesList(w *boundedReviewWriter, res reviewsListResult) error {
	if w.err != nil {
		return w.err
	}
	_, _ = fmt.Fprintf(w, "count: %d\n", len(res.Reviews))
	if w.err != nil {
		return w.err
	}
	for _, r := range res.Reviews {
		writeReviewSummaryTo(w, "  - ", r)
		if w.err != nil {
			return w.err
		}
	}
	return nil
}

func formatReviewCommentsGet(res reviewsGetResult, includeComments bool) string {
	text, _ := formatReviewCommentsGetBounded(res, includeComments, 0)
	return text
}

func formatReviewCommentsGetBounded(res reviewsGetResult, includeComments bool, maxBytes int) (string, error) {
	w := boundedReviewWriter{limit: maxBytes}
	if err := writeReviewCommentsGet(&w, res, includeComments); err != nil {
		return "", err
	}
	return string(w.buf), nil
}

func formatReviewCommentsGetJSONBounded(res reviewsGetResult, includeComments bool, maxBytes int) ([]byte, error) {
	w := newBoundedJSONReviewWriter(maxBytes)
	if err := writeReviewCommentsGet(&w, res, includeComments); err != nil {
		return nil, err
	}
	return w.finishJSON()
}

func writeReviewCommentsGet(w *boundedReviewWriter, res reviewsGetResult, includeComments bool) error {
	if w.err != nil {
		return w.err
	}
	w.writeString("review:\n")
	if w.err != nil {
		return w.err
	}
	writeReviewSummaryTo(w, "  ", res.Review)
	if w.err != nil {
		return w.err
	}
	if !includeComments {
		w.writeString("comments: omitted (include_comments=false)\n")
		if w.err != nil {
			return w.err
		}
		return nil
	}
	_, _ = fmt.Fprintf(w, "comments (%d):\n", len(res.Comments))
	if w.err != nil {
		return w.err
	}
	var cachedSectionLabels map[string]string
	for _, c := range res.Comments {
		_, _ = fmt.Fprintf(w, "  - id: %s", safeReviewScalar(c.ID))
		if c.ParentID != nil && *c.ParentID != "" {
			_, _ = fmt.Fprintf(w, " | parent_id: %s", safeReviewScalar(*c.ParentID))
		}
		w.writeQuoted(" | section_key: ", c.SectionKey)
		if secLabel := strings.TrimSpace(c.SectionLabel); secLabel != "" {
			w.writeQuoted(" | section_label: ", secLabel)
		} else if res.SectionTitles != nil {
			cachedLabel, cached := cachedSectionLabels[c.SectionKey]
			if !cached {
				if rawTitle, exists := res.SectionTitles[c.SectionKey]; exists {
					if cachedSectionLabels == nil {
						cachedSectionLabels = make(map[string]string)
					}
					if title := strings.TrimSpace(rawTitle); title != "" {
						const prefix = " | section_label: "
						minAdded := len(prefix) + len(title) + 2
						if w.encodeJSON {
							minAdded += 2
						}
						if !w.checkAdd(minAdded) {
							return w.err
						}
						quoted := quoteUntrusted(title)
						if w.encodeJSON {
							rem := w.remaining()
							if rem >= 0 && len(prefix) > rem {
								w.err = errRenderOutputTooLarge
								return w.err
							}
							quotedRem := rem
							if quotedRem >= 0 {
								quotedRem -= len(prefix)
							}
							quotedLen, ok := jsonContentLenBounded(quoted, quotedRem)
							if !ok {
								w.err = errRenderOutputTooLarge
								return w.err
							}
							buf := make([]byte, 0, len(prefix)+quotedLen)
							buf = append(buf, prefix...)
							buf = appendJSONContent(buf, quoted)
							cachedLabel = string(buf)
						} else {
							if !w.checkAdd(len(prefix) + len(quoted)) {
								return w.err
							}
							cachedLabel = prefix + quoted
						}
					}
					cachedSectionLabels[c.SectionKey] = cachedLabel
				}
			}
			if cachedLabel != "" {
				w.writeRaw(cachedLabel)
			}
		}
		if c.AuthorRole != "" {
			_, _ = fmt.Fprintf(w, " | author_role: %s", safeReviewScalar(c.AuthorRole))
		}
		if c.Visibility == "internal" {
			w.writeString(" | visibility: internal")
		}
		if c.ResolutionStatus != "" {
			_, _ = fmt.Fprintf(w, " | resolution_status: %s", safeReviewScalar(c.ResolutionStatus))
		}
		_, _ = fmt.Fprintf(w, " | created_at: %s\n", c.CreatedAt.UTC().Format(time.RFC3339))
		w.writeQuoted("    author_name: ", c.AuthorName)
		w.writeByte('\n')
		if c.InviteLabel != "" {
			w.writeQuoted("    invite_label: ", c.InviteLabel)
			w.writeByte('\n')
		}
		if c.QuoteText != "" {
			w.writeQuoted("    quote_text: ", c.QuoteText)
			if c.QuoteStart != nil && c.QuoteEnd != nil {
				_, _ = fmt.Fprintf(w, " (range: %d-%d)", *c.QuoteStart, *c.QuoteEnd)
			}
			w.writeByte('\n')
		}
		w.writeQuoted("    body: ", c.Body)
		w.writeByte('\n')
		if c.ResolutionNote != "" || c.ResolvedInSnapshotID != "" || c.ResolvedBy != "" || !c.ResolvedAt.IsZero() {
			w.writeQuoted("    resolution_note: ", c.ResolutionNote)
			if c.ResolvedBy != "" {
				w.writeQuoted(" | resolved_by: ", c.ResolvedBy)
			}
			if !c.ResolvedAt.IsZero() {
				_, _ = fmt.Fprintf(w, " | resolved_at: %s", c.ResolvedAt.UTC().Format(time.RFC3339))
			}
			if c.ResolvedInSnapshotID != "" {
				_, _ = fmt.Fprintf(w, " | resolved_in_snapshot: %s", safeReviewScalar(c.ResolvedInSnapshotID))
			}
			w.writeByte('\n')
		}
		if w.err != nil {
			return w.err
		}
	}
	if len(res.Events) > 0 {
		_, _ = fmt.Fprintf(w, "events (%d):\n", len(res.Events))
		if w.err != nil {
			return w.err
		}
		for _, ev := range res.Events {
			_, _ = fmt.Fprintf(w, "  - comment_id: %s | kind: %s", safeReviewScalar(ev.CommentID), safeReviewScalar(ev.EventKind))
			if ev.ActorRole != "" {
				_, _ = fmt.Fprintf(w, " | actor_role: %s", safeReviewScalar(ev.ActorRole))
			}
			w.writeQuoted(" | actor: ", ev.ActorName)
			if ev.FromStatus != "" || ev.ToStatus != "" {
				_, _ = fmt.Fprintf(w, " | transition: %s -> %s", safeReviewScalar(ev.FromStatus), safeReviewScalar(ev.ToStatus))
			}
			if ev.RefSnapshotID != "" {
				_, _ = fmt.Fprintf(w, " | ref_snapshot: %s", safeReviewScalar(ev.RefSnapshotID))
			}
			if ev.RefSessionID != "" {
				_, _ = fmt.Fprintf(w, " | ref_session: %s", safeReviewScalar(ev.RefSessionID))
			}
			if ev.Note != "" {
				w.writeQuoted(" | note: ", ev.Note)
			}
			_, _ = fmt.Fprintf(w, " | at: %s\n", ev.CreatedAt.UTC().Format(time.RFC3339))
			if w.err != nil {
				return w.err
			}
		}
	}
	return nil
}
