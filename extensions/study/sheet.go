package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	sheetLifetime    = 15 * time.Minute
	maxSheetPreviews = 8
)

var (
	errSheetExpired  = errors.New("this preview is unavailable, preview the table again")
	errSheetConflict = errors.New("a selected question is now saved or pending, preview the table again")
	errSheetCapacity = errors.New("not enough draft slots, select fewer rows or review existing drafts")
	errSheetStorage  = errors.New("could not save the draft batch, check Study storage before retrying")
)

type sheetReport struct {
	Layout    sheetLayout `json:"layout"`
	Preview   string      `json:"preview,omitempty"`
	Expires   time.Time   `json:"expires_at,omitzero"`
	Rows      []sheetRow  `json:"rows"`
	Ready     int         `json:"ready"`
	Available int         `json:"available_draft_slots"`
}

type pendingSheet struct {
	layout          sheetLayout
	id              string
	expires         time.Time
	title, language string
	cards           map[int]cardText
}

// Check across sources, including suspended cards. The ordinary card ID
// incorporates a source reference and would miss a match from another notebook.
// Index only the requested questions, never the entire saved deck.
func sheetMatches(ctx context.Context, st state, cards map[int]cardText, title string) (map[int]string, error) {
	index := make(map[string]int, len(cards))
	for n, c := range cards {
		index[normalize(c.Front)] = n
	}
	found := map[int]string{}
	match := func(front, back, topic, sourceTitle, kind string) {
		n, ok := index[normalize(front)]
		if !ok || found[n] == "saved_conflict" {
			return
		}
		old := cardText{Back: strings.TrimSpace(back), Topic: topic}
		if old.Back != cards[n].Back || effectiveSheetTopic(old, sourceTitle) != effectiveSheetTopic(cards[n], title) {
			found[n] = "saved_conflict"
		} else if found[n] == "" || kind == "saved" {
			found[n] = kind
		}
	}
	for _, d := range st.Drafts {
		match(d.Front, d.Back, d.Topic, d.Source.Title, "pending")
	}
	for _, c := range st.Cards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		match(c.Front, c.Back, c.Topic, c.Source.Title, "saved")
	}
	return found, ctx.Err()
}

// Callers hold a.mu. Expired and evicted tickets cannot be used by a later
// confirmation. A process restart deliberately forgets all pending imports.
func (a *app) pruneSheets(now time.Time) {
	a.sheets = slices.DeleteFunc(a.sheets, func(p pendingSheet) bool {
		return !now.Before(p.expires) || now.Before(p.expires.Add(-sheetLifetime))
	})
}

func (a *app) previewSheet(ctx context.Context, raw json.RawMessage) (string, error) {
	in, err := parseSheetInput(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	a.pruneSheets(now)
	if len(in.cards) > 0 {
		matches, err := sheetMatches(ctx, a.st, in.cards, in.title)
		if err != nil {
			return "", err
		}
		for n, status := range matches {
			in.rows[n-1].Status = status
			delete(in.cards, n)
		}
	}
	report := sheetReport{Layout: in.layout, Rows: in.rows, Ready: len(in.cards), Available: max(0, maxDrafts-len(a.st.Drafts))}
	if report.Ready > 0 && report.Available > 0 {
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return "", errSheetExpired
		}
		report.Preview = hex.EncodeToString(token[:])
		report.Expires = now.Add(sheetLifetime)
		if len(a.sheets) >= maxSheetPreviews {
			a.sheets = slices.Delete(a.sheets, 0, 1)
		}
		a.sheets = append(a.sheets, pendingSheet{
			layout: in.layout, id: report.Preview, expires: report.Expires, title: in.title, language: in.language, cards: in.cards,
		})
	}
	data, err := json.Marshal(report)
	return string(data), err
}

type sheetBatch struct {
	layout   sheetLayout
	index    int
	source   Source
	language string
	cards    []cardText
}

// Validate under the same lock for the approval description and the commit.
// Only selected rows need to remain eligible. Unrelated edits are harmless.
func (a *app) selectBatch(ctx context.Context, sel sheetSelection, now time.Time) (sheetBatch, error) {
	if err := ctx.Err(); err != nil {
		return sheetBatch{}, err
	}
	a.pruneSheets(now)
	i := slices.IndexFunc(a.sheets, func(p pendingSheet) bool { return p.id == sel.Preview })
	if i < 0 {
		return sheetBatch{}, errSheetExpired
	}
	p := a.sheets[i]
	if len(sel.Rows) > maxDrafts-len(a.st.Drafts) {
		return sheetBatch{}, errSheetCapacity
	}
	batch := sheetBatch{layout: p.layout, index: i, source: Source{Kind: srcManual, Ref: "sheet", Title: p.title}, language: p.language}
	selected := make(map[int]cardText, len(sel.Rows))
	for _, n := range sel.Rows {
		c, ok := p.cards[n]
		if !ok {
			return sheetBatch{}, errSheetSelection
		}
		selected[n] = c
		batch.cards = append(batch.cards, c)
	}
	matches, err := sheetMatches(ctx, a.st, selected, p.title)
	if err != nil {
		return sheetBatch{}, err
	}
	if len(matches) > 0 {
		return sheetBatch{}, errSheetConflict
	}
	return batch, nil
}

func (a *app) describeSheet(raw json.RawMessage) (string, error) {
	sel, err := readSheetSelection(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	batch, err := a.selectBatch(context.Background(), sel, a.now())
	if err != nil {
		return "", err
	}
	return sheetApproval(batch, sel.Rows), nil
}

func (a *app) saveSheet(ctx context.Context, raw json.RawMessage) (string, error) {
	sel, err := readSheetSelection(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	batch, err := a.selectBatch(ctx, sel, now)
	if err != nil {
		return "", err
	}
	err = a.update(func(s *state) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.addDrafts(batch.cards, batch.source, now) != len(batch.cards) {
			return errSheetConflict
		}
		return ctx.Err()
	})
	if err != nil {
		if errors.Is(err, errSheetConflict) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		// The storage error can include a private filesystem path.
		return "", errSheetStorage
	}
	a.sheets = slices.Delete(a.sheets, batch.index, batch.index+1)
	return sheetSaved(batch), nil
}
