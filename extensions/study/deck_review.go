package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

const (
	deckPageSize         = 8
	recentGradeCount     = 5
	recentAgainThreshold = 2
)

var (
	errDeckArgs   = errors.New("choose a deck review section, exact topic and valid page options")
	errDeckStale  = errors.New("the cards, grades or review page changed, review the deck again")
	errDeckChoice = errors.New("choose only the reviewed card IDs with their exact pause or resume operation")
	errDeckSave   = errors.New("Study could not save the selected changes")
)

type deckCounts struct {
	Cards          int `json:"cards"`
	Paused         int `json:"paused"`
	CopyGroups     int `json:"copy_groups"`
	Copies         int `json:"extra_active_copies"`
	ConflictGroups int `json:"conflicting_groups"`
	Conflicts      int `json:"cards_in_conflicting_groups"`
	Difficult      int `json:"repeated_misses"`
}

type deckRow struct {
	ID          string `json:"card_id"`
	Topic       string `json:"topic,omitempty"`
	Front       string `json:"question_excerpt,omitempty"`
	Paused      bool   `json:"paused"`
	Reviews     uint64 `json:"reviews"`
	Recent      int    `json:"recent_grades"`
	Again       int    `json:"recent_again"`
	Group       string `json:"group_id,omitempty"`
	Keep        string `json:"keep_id,omitempty"`
	KeepReviews uint64 `json:"keep_reviews,omitempty"`
	Variant     int    `json:"answer_variant,omitempty"`
	Variants    int    `json:"distinct_answers,omitempty"`
}

type deckReport struct {
	Counts    deckCounts `json:"counts"`
	Section   string     `json:"section"`
	Revision  string     `json:"revision"`
	Matches   int        `json:"matches"`
	Next      int        `json:"next_offset,omitempty"`
	Operation string     `json:"operation,omitempty"`
	Preview   string     `json:"preview,omitempty"`
	Expires   *time.Time `json:"expires,omitempty"`
	Rows      []deckRow  `json:"rows,omitempty"`
}

type gradeWindow struct {
	Total int
	Again int
}

type deckKey struct{ topic, front string }
type cardGroup struct {
	cards    []*Card
	active   int
	keeper   *Card
	conflict bool
}

// Only exact saved question and answer text can qualify as copies.
// Case, punctuation and internal spaces may matter for the material.
func (g *cardGroup) add(c *Card) {
	if len(g.cards) != 0 && g.cards[0].Back != c.Back {
		g.conflict = true
	}
	g.cards = append(g.cards, c)
	if c.Suspended {
		return
	}
	g.active++
	// Cards arrive in ID order, the final tie breaker.
	keep := g.keeper
	if keep == nil || c.FSRS.Reps > keep.FSRS.Reps || c.FSRS.Reps == keep.FSRS.Reps && c.Created.Before(keep.Created) {
		g.keeper = c
	}
}

// The append-only review log already contains any practice answer
// recorded as a grade. Counting attempts too would double-count it.
func lastGrades(ctx context.Context, s state) (map[string]gradeWindow, error) {
	windows := map[string]gradeWindow{}
	for i := len(s.Reviews) - 1; i >= 0; i-- {
		if i%128 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		review := s.Reviews[i]
		if s.Cards[review.Card] == nil {
			continue
		}
		w := windows[review.Card]
		if w.Total == recentGradeCount || ratingKey(review.Rating) == "" {
			continue
		}
		w.Total++
		if review.Rating == fsrs.Again {
			w.Again++
		}
		windows[review.Card] = w
	}
	return windows, nil
}

func deckExcerpt(s string, limit int) string {
	// Keep presentation text on one line even when a note includes
	// formatting or direction overrides. Matching uses the original.
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return clip(strings.Join(strings.Fields(s), " "), limit)
}

func (r *deckReport) include(q deckQuery, c *Card, w gradeWindow, extra deckRow) {
	r.Matches++
	if r.Matches <= q.offset || len(r.Rows) >= deckPageSize {
		return
	}
	extra.ID, extra.Paused, extra.Reviews = c.ID, c.Suspended, uint64(c.FSRS.Reps)
	extra.Recent, extra.Again = w.Total, w.Again
	if q.questions {
		extra.Front = deckExcerpt(c.Front, 120)
		extra.Topic = deckExcerpt(topicOf(c), maxTopic)
	}
	r.Rows = append(r.Rows, extra)
}

func (r *deckReport) group(q deckQuery, g cardGroup, windows map[string]gradeWindow) {
	if g.conflict {
		r.Counts.ConflictGroups++
		r.Counts.Conflicts += len(g.cards)
		if q.section != "conflicts" {
			return
		}
		variants := map[string]int{}
		for _, c := range g.cards {
			if _, ok := variants[c.Back]; !ok {
				variants[c.Back] = len(variants) + 1
			}
		}
		for _, c := range g.cards {
			r.include(q, c, windows[c.ID], deckRow{Group: g.cards[0].ID, Variant: variants[c.Back], Variants: len(variants)})
		}
		return
	}
	if g.active < 2 {
		return
	}
	r.Counts.CopyGroups++
	r.Counts.Copies += g.active - 1
	if q.section != "copies" {
		return
	}
	keep := g.keeper
	if q.keep != "" {
		at := slices.IndexFunc(g.cards, func(c *Card) bool { return c.ID == q.keep && !c.Suspended })
		if at < 0 {
			return
		}
		keep = g.cards[at]
	}
	for _, c := range g.cards {
		if c != keep && !c.Suspended {
			r.include(q, c, windows[c.ID], deckRow{Group: g.cards[0].ID, Keep: keep.ID, KeepReviews: uint64(keep.FSRS.Reps)})
		}
	}
}

func reviewDeck(ctx context.Context, s state, q deckQuery) (deckReport, error) {
	var none deckReport
	if err := ctx.Err(); err != nil {
		return none, err
	}
	windows, err := lastGrades(ctx, s)
	if err != nil {
		return none, err
	}
	cards := make([]*Card, 0, len(s.Cards))
	for id, c := range s.Cards {
		if c == nil || id != c.ID || !validReviewID(id) || strings.TrimSpace(c.Front) == "" || strings.TrimSpace(c.Back) == "" {
			return none, errDeckStale
		}
		if q.topic == "" || q.topic == topicOf(c) {
			cards = append(cards, c)
		}
	}
	slices.SortFunc(cards, func(a, b *Card) int { return cmp.Compare(a.ID, b.ID) })
	r := deckReport{Section: q.section}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	// Encode one card at a time, without retaining a second deck or
	// including answers in the report or approval ticket.
	if enc.Encode([]any{"study-deck-v1", q.section, q.topic, q.keep, q.questions, q.language}) != nil {
		return none, errDeckStale
	}
	index := map[deckKey]int{}
	var groups []cardGroup
	var difficult []*Card
	for _, c := range cards {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		w := windows[c.ID]
		if enc.Encode(c) != nil || enc.Encode(w) != nil {
			return none, errDeckStale
		}
		r.Counts.Cards++
		if c.Suspended {
			r.Counts.Paused++
			if q.section == "paused" {
				r.include(q, c, w, deckRow{})
			}
		} else if w.Again >= recentAgainThreshold {
			r.Counts.Difficult++
			if q.section == "difficult" {
				difficult = append(difficult, c)
			}
		}
		key := deckKey{topicOf(c), c.Front}
		i, found := index[key]
		if !found {
			i = len(groups)
			index[key] = i
			groups = append(groups, cardGroup{})
		}
		groups[i].add(c)
	}
	r.Revision = hex.EncodeToString(hash.Sum(nil))
	if q.revision != "" && q.revision != r.Revision {
		return none, errDeckStale
	}
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		r.group(q, g, windows)
	}
	slices.SortFunc(difficult, func(a, b *Card) int {
		x, y := windows[a.ID], windows[b.ID]
		return cmp.Or(cmp.Compare(y.Again, x.Again), cmp.Compare(x.Total, y.Total), cmp.Compare(a.ID, b.ID))
	})
	for _, c := range difficult {
		r.include(q, c, windows[c.ID], deckRow{})
	}
	if q.keep != "" && r.Matches == 0 || q.offset != 0 && q.offset >= r.Matches {
		return none, errDeckArgs
	}
	if end := q.offset + len(r.Rows); end < r.Matches {
		r.Next = end
	}
	if len(r.Rows) > 0 {
		switch q.section {
		case "copies":
			r.Operation = "pause"
		case "paused":
			r.Operation = "resume"
		}
	}
	return r, ctx.Err()
}
