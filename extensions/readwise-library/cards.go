package main

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCardRows  = 12
	cardPageSize = 50
	maxCardFront = 600
	maxCardBack  = 2000
	maxCardTopic = 80
	maxCardTable = 64 << 10
)

var (
	errCardsInput     = errors.New("choose one book, page and card direction with an optional short topic")
	errCardsSource    = errors.New("the library did not return a consistent page for this book")
	errCardsStale     = errors.New("the selection or library changed, preview this page again")
	errCardsSelection = errors.New("select 1 to 12 distinct ready row numbers from the same preview")
	errCardsSize      = errors.New("select fewer rows to keep the complete card table within the size limit")
)

type cardStatus struct {
	Row         int    `json:"row"`
	HighlightID int64  `json:"highlight_id"`
	FrontLength int    `json:"front_characters"`
	BackLength  int    `json:"back_characters"`
	Status      string `json:"status"`
	DuplicateOf int    `json:"duplicate_of,omitempty"`
}

type cardPreview struct {
	BookID   int64        `json:"book_id"`
	Page     int          `json:"page"`
	Front    string       `json:"front"`
	HasTopic bool         `json:"has_topic"`
	Total    int          `json:"book_highlight_count"`
	Ready    int          `json:"ready"`
	Rows     []cardStatus `json:"rows"`
	Next     int          `json:"next_page,omitempty"`
	Revision string       `json:"revision"`
}

type cardExport struct {
	Format     string `json:"format"`
	Count      int    `json:"count"`
	Bytes      int    `json:"table_bytes"`
	SourceRows []int  `json:"source_rows"`
	Table      string `json:"table"`
}

type pair struct{ front, back string }

// Keep the text outside the preview projection. A plan lives for a single
// request. The next call re-reads the page and verifies the same revision.
type cardPlan struct {
	report cardPreview
	topic  string
	pairs  map[int]pair
}

func normalizeCell(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n"))
}

func unsafeCardCell(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return r == utf8.RuneError || unicode.IsControl(r) && r != '\t' && r != '\n' ||
			unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
	}) >= 0
}

// The table is for plain-text study tools. Keep possible spreadsheet
// formulas out rather than rewriting a learner's question with a prefix.
func formulaCell(s string) bool {
	return s != "" && strings.ContainsRune("=+-@", rune(s[0]))
}

func (p pair) status(token string) string {
	switch {
	case p.front == "":
		return "empty_front"
	case p.back == "":
		return "empty_back"
	case token != "" && (strings.Contains(p.front, token) || strings.Contains(p.back, token)):
		return "private_value"
	case utf8.RuneCountInString(p.front) > maxCardFront:
		return "front_too_long"
	case utf8.RuneCountInString(p.back) > maxCardBack:
		return "back_too_long"
	case unsafeCardCell(p.front) || unsafeCardCell(p.back):
		return "unsafe_text"
	case formulaCell(p.front) || formulaCell(p.back):
		return "formula_prefix"
	default:
		return "ready"
	}
}

func cardKey(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

func buildCardPlan(q cardRequest, source page[highlight], scope, token string) (cardPlan, error) {
	var empty cardPlan
	offset := (q.Page - 1) * cardPageSize
	if source.Count < 0 || source.Results == nil || len(source.Results) > cardPageSize || offset > source.Count ||
		(offset > 0 && offset == source.Count) || len(source.Results) != min(cardPageSize, source.Count-offset) {
		return empty, errCardsSource
	}
	next := 0
	if offset+len(source.Results) < source.Count {
		next = q.Page + 1
		if nextPage(source.Next, q.Page) != next {
			return empty, errCardsSource
		}
	} else if source.Next != "" {
		return empty, errCardsSource
	}
	if token != "" && strings.Contains(q.Topic, token) {
		return empty, errCardsInput
	}
	report := cardPreview{BookID: q.BookID, Page: q.Page, Front: q.Front, HasTopic: q.Topic != "", Total: source.Count, Next: next, Rows: []cardStatus{}}
	plan := cardPlan{topic: q.Topic, pairs: map[int]pair{}}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	// Deliberately exclude tags, unrelated book metadata and provider
	// URLs. Only the ordered pair source and interpretation can matter.
	if err := enc.Encode([]any{"library-cards-v1", scope, q.BookID, q.Page, q.Front, q.Topic, source.Count}); err != nil {
		return empty, errCardsSource
	}
	ids := map[int64]bool{}
	seen := map[string]int{}
	conflicts := map[string]bool{}
	for i, item := range source.Results {
		if item.ID <= 0 || ids[item.ID] || item.BookID != q.BookID {
			return empty, errCardsSource
		}
		ids[item.ID] = true
		if err := enc.Encode([]any{item.ID, item.Updated, item.Note, item.Text}); err != nil {
			return empty, errCardsSource
		}
		p := pair{front: normalizeCell(item.Note), back: normalizeCell(item.Text)}
		if q.Front == "highlight" {
			p.front, p.back = p.back, p.front
		}
		row := cardStatus{Row: i + 1, HighlightID: item.ID, Status: p.status(token),
			FrontLength: utf8.RuneCountInString(p.front), BackLength: utf8.RuneCountInString(p.back)}
		if row.Status == "ready" {
			key := cardKey(p.front)
			if first := seen[key]; first != 0 {
				if plan.pairs[first].back != p.back {
					conflicts[key] = true
				}
				row.Status, row.DuplicateOf = "duplicate", first
			} else {
				seen[key] = row.Row
				plan.pairs[row.Row] = p
			}
		}
		report.Rows = append(report.Rows, row)
	}
	// A later disagreement invalidates the first occurrence as well as
	// all its copies. Only eligible pairs can ever reach the serializer.
	for i := range report.Rows {
		row := &report.Rows[i]
		first := row.DuplicateOf
		if first == 0 {
			first = row.Row
		}
		if original, ok := plan.pairs[first]; ok && conflicts[cardKey(original.front)] {
			row.Status, row.DuplicateOf = "conflict", 0
		}
	}
	for _, row := range report.Rows {
		if row.Status != "ready" {
			delete(plan.pairs, row.Row)
		}
	}
	report.Ready = len(plan.pairs)
	report.Revision = hex.EncodeToString(hash.Sum(nil))
	plan.report = report
	return plan, nil
}

func (p cardPlan) table(revision string, selection []int) (cardExport, error) {
	if revision == "" || revision != p.report.Revision {
		return cardExport{}, errCardsStale
	}
	if len(selection) == 0 || len(selection) > maxCardRows {
		return cardExport{}, errCardsSelection
	}
	order := slices.Clone(selection)
	slices.Sort(order)
	for i, n := range order {
		if _, ok := p.pairs[n]; !ok || i > 0 && n == order[i-1] {
			return cardExport{}, errCardsSelection
		}
	}
	var b strings.Builder
	writer := csv.NewWriter(&b)
	writer.Comma = '\t'
	header := []string{"front", "back"}
	if p.topic != "" {
		header = append(header, "topic")
	}
	if err := writer.Write(header); err != nil {
		return cardExport{}, errCardsSize
	}
	for _, n := range order {
		pair := p.pairs[n]
		values := []string{pair.front, pair.back}
		if p.topic != "" {
			values = append(values, p.topic)
		}
		if err := writer.Write(values); err != nil {
			return cardExport{}, errCardsSize
		}
	}
	writer.Flush()
	if writer.Error() != nil || b.Len() > maxCardTable {
		return cardExport{}, errCardsSize
	}
	return cardExport{Format: "tsv", Count: len(order), SourceRows: order, Table: b.String(), Bytes: b.Len()}, nil
}
