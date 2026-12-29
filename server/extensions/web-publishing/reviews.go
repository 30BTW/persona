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

type boundedReviewWriter struct {
	b     strings.Builder
	limit int // <= 0 means unlimited
	err   error
}

func (w *boundedReviewWriter) checkAdd(n int) bool {
	if w.err != nil {
		return false
	}
	if w.limit > 0 && n > w.limit-w.b.Len() {
		w.err = errRenderOutputTooLarge
		return false
	}
	return true
}

func (w *boundedReviewWriter) writeString(s string) {
	if !w.checkAdd(len(s)) {
		return
	}
	w.b.WriteString(s)
}

func (w *boundedReviewWriter) writeByte(c byte) {
	if !w.checkAdd(1) {
		return
	}
	w.b.WriteByte(c)
}

func (w *boundedReviewWriter) Write(p []byte) (int, error) {
	if !w.checkAdd(len(p)) {
		return 0, w.err
	}
	return w.b.Write(p)
}

func (w *boundedReviewWriter) writeQuoted(prefix, value string) {
	// quoteUntrusted(value) always emits at least len(value)+2 bytes (surrounding quotes plus
	// at least one byte per input byte), so reject oversized values before allocating the quoted string.
	if !w.checkAdd(len(prefix) + len(value) + 2) {
		return
	}
	quoted := quoteUntrusted(value)
	if !w.checkAdd(len(prefix) + len(quoted)) {
		return
	}
	w.b.WriteString(prefix)
	w.b.WriteString(quoted)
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
	_, _ = fmt.Fprintf(w, "%sid: %s | title: %s | status: %s | token_preview: %s | locked: %t | has_passcode: %t | comments: %d | unread: %d | open: %d | resolved: %d | assets: %d",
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
	)
	if r.SourceMachine != "" {
		_, _ = fmt.Fprintf(w, " | source_machine: %s", safeReviewScalar(r.SourceMachine))
	}
	if r.SourceSession != "" {
		_, _ = fmt.Fprintf(w, " | source_session: %s", safeReviewScalar(r.SourceSession))
	}
	if r.SourceItemID != "" {
		_, _ = fmt.Fprintf(w, " | source_item_id: %s", safeReviewScalar(r.SourceItemID))
	}
	if r.SupersedesSnapshotID != "" {
		_, _ = fmt.Fprintf(w, " | supersedes: %s", safeReviewScalar(r.SupersedesSnapshotID))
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

func formatReviewSharesListBounded(res reviewsListResult, maxBytes int) (string, error) {
	w := boundedReviewWriter{limit: maxBytes}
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

func formatReviewCommentsGetBounded(res reviewsGetResult, includeComments bool, maxBytes int) (string, error) {
	w := boundedReviewWriter{limit: maxBytes}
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
	var quotedSectionTitles map[string]string
	for _, c := range res.Comments {
		_, _ = fmt.Fprintf(&w, "  - id: %s", safeReviewScalar(c.ID))
		if c.ParentID != nil && *c.ParentID != "" {
			_, _ = fmt.Fprintf(&w, " | parent_id: %s", safeReviewScalar(*c.ParentID))
		}
		w.writeQuoted(" | section_key: ", c.SectionKey)
		if secLabel := strings.TrimSpace(c.SectionLabel); secLabel != "" {
			w.writeQuoted(" | section_label: ", secLabel)
		} else if res.SectionTitles != nil {
			quotedLabel, cached := quotedSectionTitles[c.SectionKey]
			if !cached {
				if rawTitle, exists := res.SectionTitles[c.SectionKey]; exists {
					if quotedSectionTitles == nil {
						quotedSectionTitles = make(map[string]string)
					}
					if title := strings.TrimSpace(rawTitle); title != "" {
						if !w.checkAdd(len(" | section_label: ") + len(title) + 2) {
							return "", w.err
						}
						quotedLabel = quoteUntrusted(title)
					}
					quotedSectionTitles[c.SectionKey] = quotedLabel
				}
			}
			if quotedLabel != "" {
				w.writeString(" | section_label: ")
				w.writeString(quotedLabel)
			}
		}
		if c.AuthorRole != "" {
			_, _ = fmt.Fprintf(&w, " | author_role: %s", safeReviewScalar(c.AuthorRole))
		}
		if c.Visibility == "internal" {
			w.writeString(" | visibility: internal")
		}
		if c.ResolutionStatus != "" {
			_, _ = fmt.Fprintf(&w, " | resolution_status: %s", safeReviewScalar(c.ResolutionStatus))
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
				_, _ = fmt.Fprintf(&w, " | resolved_in_snapshot: %s", safeReviewScalar(c.ResolvedInSnapshotID))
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
			_, _ = fmt.Fprintf(&w, "  - comment_id: %s | kind: %s", safeReviewScalar(ev.CommentID), safeReviewScalar(ev.EventKind))
			if ev.ActorRole != "" {
				_, _ = fmt.Fprintf(&w, " | actor_role: %s", safeReviewScalar(ev.ActorRole))
			}
			w.writeQuoted(" | actor: ", ev.ActorName)
			if ev.FromStatus != "" || ev.ToStatus != "" {
				_, _ = fmt.Fprintf(&w, " | transition: %s -> %s", safeReviewScalar(ev.FromStatus), safeReviewScalar(ev.ToStatus))
			}
			if ev.RefSnapshotID != "" {
				_, _ = fmt.Fprintf(&w, " | ref_snapshot: %s", safeReviewScalar(ev.RefSnapshotID))
			}
			if ev.RefSessionID != "" {
				_, _ = fmt.Fprintf(&w, " | ref_session: %s", safeReviewScalar(ev.RefSessionID))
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
