package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	sessionPageSize   = 50
	maxSessionPages   = 4
	maxSessionDocs    = sessionPageSize * maxSessionPages
	maxSessionItems   = 8
	maxSessionMinutes = 180
)

var (
	errSessionInput   = errors.New("choose a reading queue and a budget of 1 to 180 minutes with valid reading preferences")
	errSessionQueue   = errors.New("Reader could not provide a consistent queue, refresh the reading plan")
	errSessionAccount = errors.New("the Reader connection changed, request a new plan")
)

// Keep the selection limited to queue metadata. Missing progress and
// unknown word counts must not turn into an unread or zero-length article.
type queueDocument struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Category string          `json:"category"`
	Location string          `json:"location"`
	Words    *int64          `json:"word_count"`
	Progress json.RawMessage `json:"reading_progress"`
	Saved    string          `json:"saved_at"`
	Parent   string          `json:"parent_id"`
}

type queueSnapshot struct {
	docs         []queueDocument
	total, pages int
	more         bool
}

type queueCoverage struct {
	Total           int   `json:"reported_documents"`
	Loaded          int   `json:"documents_checked"`
	Pages           int   `json:"pages_checked"`
	More            bool  `json:"more_pages"`
	Eligible        int   `json:"eligible"`
	Complete        int   `json:"already_finished"`
	Unsupported     int   `json:"excluded_type_or_child"`
	UnknownLength   int   `json:"unknown_length"`
	UnknownProgress int   `json:"unknown_progress"`
	Remaining       int64 `json:"eligible_words_remaining"`
}

type sessionDocument struct {
	id, title, category string
	saved               time.Time
	progress            *big.Rat
	remaining           int64
	minutes             int
}

type readingStep struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	Category  string `json:"category"`
	Continued bool   `json:"already_started"`
	Remaining int64  `json:"remaining_before"`
	Start     int    `json:"start_minute"`
	Minutes   int    `json:"reading_minutes"`
	Words     int64  `json:"planned_words"`
	Left      int64  `json:"remaining_after"`
	Finish    bool   `json:"estimated_finish"`
}

type readingPlan struct {
	Finishes      int           `json:"estimated_finishes"`
	Continued     int           `json:"resumed_documents"`
	Words         int64         `json:"planned_words"`
	ReadMinutes   int           `json:"reading_minutes"`
	ChangeMinutes int           `json:"switch_minutes"`
	Unused        int           `json:"unused_minutes"`
	Items         []readingStep `json:"items"`
}

type sessionReport struct {
	Preferences sessionRequest `json:"preferences"`
	Queue       queueCoverage  `json:"queue"`
	Finish      readingPlan    `json:"finish_more"`
	Resume      readingPlan    `json:"resume_first"`
}

// The fraction is a decimal in [0,1]. Bound both text and exponent
// before parsing. Exact arithmetic keeps 0.7 of 1,000 from leaving 301
// words after a floating point multiplication and a ceiling.
func readingFraction(raw json.RawMessage) (*big.Rat, bool) {
	if len(raw) == 0 || len(raw) > 32 || raw[0] < '0' || raw[0] > '9' || !json.Valid(raw) {
		return nil, false
	}
	text := string(raw)
	if i := strings.IndexAny(text, "Ee"); i >= 0 {
		exponent, err := strconv.Atoi(text[i+1:])
		if err != nil || exponent < -18 || exponent > 18 {
			return nil, false
		}
	}
	n, ok := new(big.Rat).SetString(text)
	if !ok || n.Sign() < 0 || n.Cmp(big.NewRat(1, 1)) > 0 {
		return nil, false
	}
	return n, true
}

func readableCategory(name string) bool {
	switch name {
	case "article", "rss", "email", "tweet", "epub", "pdf":
		return true
	}
	return false
}

// These categories are mutually exclusive. A document whose progress
// proves it is finished needs no word count to be excluded.
func (c *queueCoverage) project(doc queueDocument, q sessionRequest) (sessionDocument, bool) {
	if doc.Parent != "" || !readableCategory(doc.Category) {
		c.Unsupported++
		return sessionDocument{}, false
	}
	progress, ok := readingFraction(doc.Progress)
	if !ok {
		c.UnknownProgress++
		return sessionDocument{}, false
	}
	if progress.Cmp(big.NewRat(1, 1)) == 0 {
		c.Complete++
		return sessionDocument{}, false
	}
	if doc.Words == nil || *doc.Words <= 0 || *doc.Words > 1000000000 {
		c.UnknownLength++
		return sessionDocument{}, false
	}
	// count - floor(count * progress) equals ceil(count * (1-progress)).
	already := new(big.Int).Mul(big.NewInt(*doc.Words), progress.Num())
	already.Quo(already, progress.Denom())
	remaining := *doc.Words - already.Int64()
	saved, _ := time.Parse(time.RFC3339Nano, doc.Saved)
	c.Eligible++
	c.Remaining += remaining
	candidate := sessionDocument{id: doc.ID, category: doc.Category, progress: progress, saved: saved, remaining: remaining,
		minutes: int((remaining + int64(q.Pace) - 1) / int64(q.Pace))}
	if q.Titles {
		candidate.title = clipText(strings.Join(strings.Fields(doc.Title), " "), 160)
	}
	return candidate, true
}

func resumeOrder(a, b sessionDocument) int {
	if n := b.progress.Cmp(a.progress); n != 0 {
		return n
	}
	if a.saved.IsZero() != b.saved.IsZero() {
		if a.saved.IsZero() {
			return 1
		}
		return -1
	}
	return cmp.Or(a.saved.Compare(b.saved), strings.Compare(a.id, b.id))
}

func (p *readingPlan) add(q sessionRequest, item sessionDocument, partial bool) bool {
	overhead := 0
	if len(p.Items) != 0 {
		overhead = q.Switch
	}
	remaining := p.Unused - overhead
	if len(p.Items) >= q.Limit || remaining <= 0 || !partial && remaining < item.minutes {
		return false
	}
	minutes := min(remaining, item.minutes)
	words := min(item.remaining, int64(minutes*q.Pace))
	step := readingStep{ID: item.id, Title: item.title, Category: item.category, Continued: item.progress.Sign() > 0,
		Remaining: item.remaining, Start: q.Minutes - remaining, Minutes: minutes, Words: words, Left: item.remaining - words,
		Finish: words == item.remaining}
	if step.Finish {
		p.Finishes++
	}
	if step.Continued {
		p.Continued++
	}
	p.ChangeMinutes += overhead
	p.ReadMinutes += minutes
	p.Unused -= minutes + overhead
	p.Words += words
	p.Items = append(p.Items, step)
	return true
}

func planReading(ctx context.Context, q sessionRequest, snapshot queueSnapshot) (sessionReport, error) {
	if err := ctx.Err(); err != nil {
		return sessionReport{}, err
	}
	if !q.valid() {
		return sessionReport{}, errSessionInput
	}
	if len(snapshot.docs) > maxSessionDocs || len(snapshot.docs) > snapshot.total || snapshot.more != (len(snapshot.docs) < snapshot.total) {
		return sessionReport{}, errSessionQueue
	}
	r := sessionReport{Preferences: q, Queue: queueCoverage{Total: snapshot.total, Loaded: len(snapshot.docs), Pages: snapshot.pages, More: snapshot.more}}
	var docs []sessionDocument
	ids := map[string]bool{}
	for _, doc := range snapshot.docs {
		if validDocumentID(doc.ID) != nil || ids[doc.ID] || doc.Location != q.Location || q.Category != "" && doc.Category != q.Category {
			return sessionReport{}, errSessionQueue
		}
		ids[doc.ID] = true
		if item, ok := r.Queue.project(doc, q); ok {
			docs = append(docs, item)
		}
	}
	slices.SortFunc(docs, resumeOrder)
	r.Resume = readingPlan{Unused: q.Minutes, Items: []readingStep{}}
	for _, item := range docs {
		r.Resume.add(q, item, q.Partial)
		if len(r.Resume.Items) > 0 && r.Resume.Unused <= q.Switch || len(r.Resume.Items) >= q.Limit {
			break
		}
	}
	finish, err := finishPlan(ctx, q, docs)
	if err != nil {
		return sessionReport{}, err
	}
	r.Finish = finish
	return r, nil
}
