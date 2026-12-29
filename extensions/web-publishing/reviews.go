package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// jsonEncodedStringWrapperBytes is the fixed framing overhead of json.Marshal(text):
	// opening '"' and closing '"'.
	jsonEncodedStringWrapperBytes = 2
)

var (
	errRenderOutputTooLarge = errors.New("rendered review exceeds maximum size")
	jsonASCIIEncodedLen     [utf8.RuneSelf]int
	jsonInvalidUTF8Len      int
	jsonLineSepEncodedLen   int
	jsonParaSepEncodedLen   int
)

func init() {
	// Derive per-byte/special-rune JSON string lengths directly from encoding/json
	// so budget accounting stays exact across Go standard library versions.
	for b := range utf8.RuneSelf {
		raw, err := json.Marshal(string([]byte{byte(b)}))
		if err != nil {
			panic(err)
		}
		jsonASCIIEncodedLen[b] = len(raw) - jsonEncodedStringWrapperBytes
	}
	for _, entry := range []struct {
		s   string
		dst *int
	}{
		{string([]byte{0x80}), &jsonInvalidUTF8Len},
		{"\u2028", &jsonLineSepEncodedLen},
		{"\u2029", &jsonParaSepEncodedLen},
	} {
		raw, err := json.Marshal(entry.s)
		if err != nil {
			panic(err)
		}
		*entry.dst = len(raw) - jsonEncodedStringWrapperBytes
	}
}

func jsonByteEncodedLen(b byte) int {
	if b < utf8.RuneSelf {
		return jsonASCIIEncodedLen[b]
	}
	return jsonInvalidUTF8Len
}

func jsonContentEncodedLen[Bytes []byte | string](src Bytes) int {
	total := 0
	for i := 0; i < len(src); {
		if b := src[i]; b < utf8.RuneSelf {
			total += jsonASCIIEncodedLen[b]
			i++
			continue
		}
		var tmp [utf8.UTFMax]byte
		n := min(len(src)-i, utf8.UTFMax)
		copy(tmp[:n], src[i:i+n])
		r, size := utf8.DecodeRune(tmp[:n])
		if r == utf8.RuneError && size == 1 {
			total += jsonInvalidUTF8Len
			i++
			continue
		}
		switch r {
		case '\u2028':
			total += jsonLineSepEncodedLen
		case '\u2029':
			total += jsonParaSepEncodedLen
		default:
			total += size
		}
		i += size
	}
	return total
}

// jsonStringEncodedLen returns the exact byte length of encoding s with encoding/json.Marshal
// (default HTML escaping enabled), including the surrounding double quotes.
func jsonStringEncodedLen(s string) int {
	return jsonEncodedStringWrapperBytes + jsonContentEncodedLen(s)
}

type boundedReviewWriter struct {
	b          strings.Builder
	encodedLen int // exact byte length of json.Marshal(b.String()) when limit > 0
	limit      int // <= 0 means unlimited; caps jsonStringEncodedLen(b.String())
	err        error
}

func newBoundedReviewWriter(limit int) boundedReviewWriter {
	w := boundedReviewWriter{
		encodedLen: jsonEncodedStringWrapperBytes,
		limit:      limit,
	}
	if limit > 0 && w.encodedLen > limit {
		w.err = errRenderOutputTooLarge
	}
	return w
}

func (w *boundedReviewWriter) checkAddEncoded(encodedBytes int) bool {
	if w.err != nil {
		return false
	}
	if w.limit > 0 && encodedBytes > w.limit-w.encodedLen {
		w.err = errRenderOutputTooLarge
		return false
	}
	return true
}

func (w *boundedReviewWriter) writeString(s string) {
	if w.err != nil {
		return
	}
	if w.limit > 0 {
		if !w.checkAddEncoded(len(s)) {
			return
		}
		encLen := jsonContentEncodedLen(s)
		if !w.checkAddEncoded(encLen) {
			return
		}
		w.encodedLen += encLen
	}
	w.b.WriteString(s)
}

func (w *boundedReviewWriter) writePreEncoded(s string, encLen int) {
	if !w.checkAddEncoded(encLen) {
		return
	}
	if w.limit > 0 {
		w.encodedLen += encLen
	}
	w.b.WriteString(s)
}

func (w *boundedReviewWriter) writeByte(c byte) {
	if w.err != nil {
		return
	}
	if w.limit > 0 {
		encLen := jsonByteEncodedLen(c)
		if !w.checkAddEncoded(encLen) {
			return
		}
		w.encodedLen += encLen
	}
	w.b.WriteByte(c)
}

func (w *boundedReviewWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.limit > 0 {
		if !w.checkAddEncoded(len(p)) {
			return 0, w.err
		}
		encLen := jsonContentEncodedLen(p)
		if !w.checkAddEncoded(encLen) {
			return 0, w.err
		}
		w.encodedLen += encLen
	}
	return w.b.Write(p)
}

func (w *boundedReviewWriter) writeQuoted(prefix, value string) {
	if w.err != nil {
		return
	}
	// quoteUntrusted(value) emits surrounding '"' quotes (encoded as '\"' = 2 bytes each in JSON,
	// so 4 bytes total) plus at least one byte per input byte of value. Reject oversized values
	// before allocating the quoted string.
	if w.limit > 0 && !w.checkAddEncoded(len(prefix)+len(value)+4) {
		return
	}
	quoted := quoteUntrusted(value)
	if w.limit > 0 {
		encLen := jsonContentEncodedLen(prefix) + jsonContentEncodedLen(quoted)
		if !w.checkAddEncoded(encLen) {
			return
		}
		w.encodedLen += encLen
	}
	w.b.WriteString(prefix)
	w.b.WriteString(quoted)
}

func (w *boundedReviewWriter) writeScalar(prefix, value string) {
	if w.err != nil {
		return
	}
	// safeReviewScalar(value) returns either value verbatim (>= len(value) JSON bytes)
	// or quoteUntrusted(value) (>= len(value)+4 JSON bytes).
	if w.limit > 0 && !w.checkAddEncoded(len(prefix)+len(value)) {
		return
	}
	formatted := safeReviewScalar(value)
	if w.limit > 0 {
		encLen := jsonContentEncodedLen(prefix) + jsonContentEncodedLen(formatted)
		if !w.checkAddEncoded(encLen) {
			return
		}
		w.encodedLen += encLen
	}
	w.b.WriteString(prefix)
	w.b.WriteString(formatted)
}

type cachedSectionTitle struct {
	quoted     string
	encodedLen int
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
	w := newBoundedReviewWriter(0)
	writeReviewSummaryTo(&w, indent, r)
	b.WriteString(w.b.String())
}

func writeReviewSummaryTo(w *boundedReviewWriter, indent string, r reviewShareSummary) {
	w.writeString(indent)
	w.writeScalar("id: ", r.ID)
	w.writeQuoted(" | title: ", r.Title)
	w.writeScalar(" | status: ", r.Status)
	w.writeScalar(" | token_preview: ", r.TokenPreview)
	if w.err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, " | locked: %t | has_passcode: %t | comments: %d | unread: %d | open: %d | resolved: %d | assets: %d",
		r.Locked,
		r.HasPasscode,
		r.CommentCount,
		r.UnreadCommentCount,
		r.OpenCommentCount,
		r.ResolvedCommentCount,
		r.AssetCount,
	)
	if r.SourceMachine != "" {
		w.writeScalar(" | source_machine: ", r.SourceMachine)
	}
	if r.SourceSession != "" {
		w.writeScalar(" | source_session: ", r.SourceSession)
	}
	if r.SourceItemID != "" {
		w.writeScalar(" | source_item_id: ", r.SourceItemID)
	}
	if r.SupersedesSnapshotID != "" {
		w.writeScalar(" | supersedes: ", r.SupersedesSnapshotID)
	}
	if !r.ExpiresAt.IsZero() {
		_, _ = fmt.Fprintf(w, " | expires_at: %s", r.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if !r.RevokedAt.IsZero() {
		_, _ = fmt.Fprintf(w, " | revoked_at: %s", r.RevokedAt.UTC().Format(time.RFC3339))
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

func formatReviewSharesListBounded(res reviewsListResult, maxJSONBytes int) (string, error) {
	w := newBoundedReviewWriter(maxJSONBytes)
	if w.err != nil {
		return "", w.err
	}
	_, _ = fmt.Fprintf(&w, "count: %d\n", len(res.Reviews))
	if w.err != nil {
		return "", w.err
	}
	for _, r := range res.Reviews {
		writeReviewSummaryTo(&w, "  - ", r)
		if w.err != nil {
			return "", w.err
		}
	}
	return w.b.String(), nil
}

func formatReviewCommentsGet(res reviewsGetResult, includeComments bool) string {
	text, _ := formatReviewCommentsGetBounded(res, includeComments, 0)
	return text
}

func formatReviewCommentsGetBounded(res reviewsGetResult, includeComments bool, maxJSONBytes int) (string, error) {
	w := newBoundedReviewWriter(maxJSONBytes)
	if w.err != nil {
		return "", w.err
	}
	w.writeString("review:\n")
	writeReviewSummaryTo(&w, "  ", res.Review)
	if w.err != nil {
		return "", w.err
	}
	if !includeComments {
		w.writeString("comments: omitted (include_comments=false)\n")
		if w.err != nil {
			return "", w.err
		}
		return w.b.String(), nil
	}
	_, _ = fmt.Fprintf(&w, "comments (%d):\n", len(res.Comments))
	if w.err != nil {
		return "", w.err
	}
	const sectionLabelPrefix = " | section_label: "
	sectionLabelPrefixEncodedLen := len(sectionLabelPrefix)
	var quotedSectionTitles map[string]cachedSectionTitle
	for _, c := range res.Comments {
		w.writeScalar("  - id: ", c.ID)
		if c.ParentID != nil && *c.ParentID != "" {
			w.writeScalar(" | parent_id: ", *c.ParentID)
		}
		w.writeQuoted(" | section_key: ", c.SectionKey)
		if secLabel := strings.TrimSpace(c.SectionLabel); secLabel != "" {
			w.writeQuoted(sectionLabelPrefix, secLabel)
		} else if res.SectionTitles != nil {
			entry, cached := quotedSectionTitles[c.SectionKey]
			if !cached {
				if rawTitle, exists := res.SectionTitles[c.SectionKey]; exists {
					if quotedSectionTitles == nil {
						quotedSectionTitles = make(map[string]cachedSectionTitle)
					}
					if title := strings.TrimSpace(rawTitle); title != "" {
						if !w.checkAddEncoded(sectionLabelPrefixEncodedLen + len(title) + 4) {
							return "", w.err
						}
						quoted := quoteUntrusted(title)
						entry = cachedSectionTitle{quoted: quoted}
						if w.limit > 0 {
							entry.encodedLen = jsonContentEncodedLen(quoted)
						}
					}
					quotedSectionTitles[c.SectionKey] = entry
				}
			}
			if entry.quoted != "" {
				if !w.checkAddEncoded(sectionLabelPrefixEncodedLen + entry.encodedLen) {
					return "", w.err
				}
				w.writePreEncoded(sectionLabelPrefix, sectionLabelPrefixEncodedLen)
				w.writePreEncoded(entry.quoted, entry.encodedLen)
			}
		}
		if c.AuthorRole != "" {
			w.writeScalar(" | author_role: ", c.AuthorRole)
		}
		if c.Visibility == "internal" {
			w.writeString(" | visibility: internal")
		}
		if c.ResolutionStatus != "" {
			w.writeScalar(" | resolution_status: ", c.ResolutionStatus)
		}
		_, _ = fmt.Fprintf(&w, " | created_at: %s\n", c.CreatedAt.UTC().Format(time.RFC3339))
		w.writeQuoted("    author_name: ", c.AuthorName)
		w.writeByte('\n')
		if c.InviteLabel != "" {
			w.writeQuoted("    invite_label: ", c.InviteLabel)
			w.writeByte('\n')
		}
		if c.QuoteText != "" {
			w.writeQuoted("    quote_text: ", c.QuoteText)
			if c.QuoteStart != nil && c.QuoteEnd != nil {
				_, _ = fmt.Fprintf(&w, " (range: %d-%d)", *c.QuoteStart, *c.QuoteEnd)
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
				_, _ = fmt.Fprintf(&w, " | resolved_at: %s", c.ResolvedAt.UTC().Format(time.RFC3339))
			}
			if c.ResolvedInSnapshotID != "" {
				w.writeScalar(" | resolved_in_snapshot: ", c.ResolvedInSnapshotID)
			}
			w.writeByte('\n')
		}
		if w.err != nil {
			return "", w.err
		}
	}
	if len(res.Events) > 0 {
		_, _ = fmt.Fprintf(&w, "events (%d):\n", len(res.Events))
		if w.err != nil {
			return "", w.err
		}
		for _, ev := range res.Events {
			w.writeScalar("  - comment_id: ", ev.CommentID)
			w.writeScalar(" | kind: ", ev.EventKind)
			if ev.ActorRole != "" {
				w.writeScalar(" | actor_role: ", ev.ActorRole)
			}
			w.writeQuoted(" | actor: ", ev.ActorName)
			if ev.FromStatus != "" || ev.ToStatus != "" {
				w.writeScalar(" | transition: ", ev.FromStatus)
				w.writeScalar(" -> ", ev.ToStatus)
			}
			if ev.RefSnapshotID != "" {
				w.writeScalar(" | ref_snapshot: ", ev.RefSnapshotID)
			}
			if ev.RefSessionID != "" {
				w.writeScalar(" | ref_session: ", ev.RefSessionID)
			}
			if ev.Note != "" {
				w.writeQuoted(" | note: ", ev.Note)
			}
			_, _ = fmt.Fprintf(&w, " | at: %s\n", ev.CreatedAt.UTC().Format(time.RFC3339))
			if w.err != nil {
				return "", w.err
			}
		}
	}
	return w.b.String(), nil
}
